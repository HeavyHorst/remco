/*
 * This file is part of remco.
 * © 2016 The Remco Authors
 *
 * For the full copyright and license information, please view the LICENSE
 * file that was distributed with this source code.
 */

package backends

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"strings"

	berr "github.com/HeavyHorst/remco/pkg/backends/error"
	"github.com/HeavyHorst/remco/pkg/backends/store"
	"github.com/HeavyHorst/remco/pkg/log"
	"github.com/HeavyHorst/remco/pkg/template"
	"github.com/hashicorp/vault/api"
)

// VaultConfig represents the config for the vault backend.
type VaultConfig struct {
	// The address of the vault server.
	Node      string
	KVVersion uint8 `toml:"kv_version"`
	Mount     string

	// The vault authentication type.
	//   (token, approle, app-id, userpass, github, cert, kubernetes)
	AuthType string `toml:"auth_type"`

	// The vault app ID.
	// Only used with auth_type=app-id.
	AppID string `toml:"app_id"`
	// The vault user ID.
	// Only used with auth_type=app-id.
	UserID string `toml:"user_id"`

	// The vault RoleID.
	// Only used with auth_type=approle and kubernetes.
	RoleID string `toml:"role_id"`
	// The vault SecretID.
	// Only used with auth_type=approle.
	SecretID string `toml:"secret_id"`

	// The username for the userpass authentication.
	Username string
	// The password for the userpass authentication.
	Password string

	// The vault authentication token. Only used with auth_type=token and github.
	AuthToken string `toml:"auth_token"`

	ClientCert   string `toml:"client_cert"`
	ClientKey    string `toml:"client_key"`
	ClientCaKeys string `toml:"client_ca_keys"`
	template.Backend
}

// Connect creates a new vaultClient and fills the underlying template.Backend with the vault-Backend specific data.
func (c *VaultConfig) Connect() (template.Backend, error) {
	if c == nil {
		return template.Backend{}, berr.ErrNilConfig
	}

	c.Backend.Name = "vault"
	log.WithFields(
		"backend", c.Backend.Name,
		"nodes", []string{c.Node},
	).Info("set backend nodes")

	if c.KVVersion > 2 {
		return c.Backend, errors.New("vault kv_version must be 1 or 2")
	}
	if c.KVVersion == 2 && c.Mount == "" {
		c.Mount = "secret"
	}
	cfg := api.DefaultConfig()
	cfg.Address = c.Node
	if err := cfg.ConfigureTLS(&api.TLSConfig{ClientCert: c.ClientCert, ClientKey: c.ClientKey, CACert: c.ClientCaKeys}); err != nil {
		return c.Backend, err
	}
	// DefaultConfig honors VAULT_SKIP_VERIFY and ConfigureTLS only ever enables it.
	cfg.HttpClient.Transport.(*http.Transport).TLSClientConfig.InsecureSkipVerify = false
	client, err := api.NewClient(cfg)
	if err != nil {
		return c.Backend, err
	}
	v := &vaultReader{client: client, config: c}
	if err := v.login(); err != nil {
		return c.Backend, err
	}
	c.Backend.ReadWatcher = v

	if c.Backend.Watch {
		log.WithFields(
			"backend", c.Backend.Name,
		).Warn("Watch is not supported, using interval instead")
		c.Backend.Watch = false
	}

	return c.Backend, nil
}

// return Backend config to allow modification before connect() for onetime param or similar
func (c *VaultConfig) GetBackend() *template.Backend {
	return &c.Backend
}

type vaultReader struct {
	client  *api.Client
	config  *VaultConfig
	watcher *api.LifetimeWatcher
}

func (v *vaultReader) login() error {
	c := v.config
	v.client.ClearToken()
	endpoint := "auth/" + c.AuthType + "/login"
	var params map[string]any
	switch c.AuthType {
	case "token":
		if c.AuthToken == "" {
			return errors.New("missing vault auth_token")
		}
		v.client.SetToken(c.AuthToken)
		_, err := v.client.Auth().Token().LookupSelf()
		return err
	case "approle":
		params = map[string]any{"role_id": c.RoleID, "secret_id": c.SecretID}
	case "app-id":
		params = map[string]any{"app_id": c.AppID, "user_id": c.UserID}
	case "github":
		params = map[string]any{"token": c.AuthToken}
	case "userpass":
		if c.Username == "" || strings.Contains(c.Username, "/") {
			return errors.New("invalid vault username")
		}
		endpoint += "/" + c.Username
		params = map[string]any{"password": c.Password}
	case "kubernetes":
		jwt, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/token")
		if err != nil {
			return err
		}
		params = map[string]any{"role": c.RoleID, "jwt": string(jwt)}
	case "cert":
	default:
		return fmt.Errorf("unsupported vault auth_type %q", c.AuthType)
	}
	for name, value := range params {
		if value == "" {
			return fmt.Errorf("missing vault login parameter %s", name)
		}
	}
	secret, err := v.client.Logical().Write(endpoint, params)
	if err != nil {
		return err
	}
	if secret == nil || secret.Auth == nil || secret.Auth.ClientToken == "" {
		return errors.New("vault login returned no token")
	}
	v.client.SetToken(secret.Auth.ClientToken)
	if c.AuthType == "approle" && !c.Onetime && secret.Auth.LeaseDuration > 0 {
		v.watcher, err = v.client.NewLifetimeWatcher(&api.LifetimeWatcherInput{Secret: secret})
		if err != nil {
			return err
		}
		go v.watcher.Start()
	}
	return nil
}

func (v *vaultReader) Close() {
	if v.watcher != nil {
		v.watcher.Stop()
		v.watcher = nil
	}
}

func (v *vaultReader) WatchPrefix(context.Context, string, ...store.WatchOption) (uint64, error) {
	return 0, store.ErrWatchNotSupported
}

func (v *vaultReader) GetValues(keys []string) (map[string]string, error) {
	// The watcher stops before the maximum TTL. Reauthenticate on demand
	// rather than spending SecretID uses while the resource is idle.
	if v.watcher != nil {
		select {
		case <-v.watcher.DoneCh():
			v.watcher = nil
			v.client.ClearToken()
		default:
		}
	}
	if v.client.Token() == "" {
		if err := v.login(); err != nil {
			return nil, err
		}
	}
	values, err := v.readAll(keys)
	// A short lease may expire mid-read before the watcher signals completion.
	// Retry the entire batch once, never a generic policy denial.
	if v.config.AuthType == "approle" && !v.config.Onetime && invalidVaultToken(err) {
		v.Close()
		if err := v.login(); err != nil {
			return nil, err
		}
		return v.readAll(keys)
	}
	return values, err
}

func invalidVaultToken(err error) bool {
	var response *api.ResponseError
	if errors.As(err, &response) && response.StatusCode == 403 {
		for _, message := range response.Errors {
			if strings.Contains(message, "invalid token") {
				return true
			}
		}
	}
	return false
}

func (v *vaultReader) readAll(keys []string) (map[string]string, error) {
	values := make(map[string]string)
	visited := make(map[string]bool)
	for _, key := range keys {
		if v.config.KVVersion != 2 {
			key = path.Clean(strings.TrimSuffix(key, "*"))
		}
		if err := v.read(key, values, visited); err != nil {
			return nil, err
		}
	}
	return values, nil
}

func (v *vaultReader) read(key string, values map[string]string, visited map[string]bool) error {
	v2 := v.config.KVVersion == 2
	if !v2 {
		// A KV v1 path can be both a secret and a directory. Each visit does both operations.
		normalized := path.Join("/", key)
		if visited[normalized] {
			return nil
		}
		visited[normalized] = true
	}
	listOnly := v2 && (key == "/" || key == "*" || strings.HasSuffix(key, "/*"))
	if !v2 || listOnly {
		dir := key
		listPath := strings.TrimPrefix(dir, "/")
		if v2 {
			dir = strings.TrimSuffix(key, "*")
			listPath = path.Join(v.config.Mount, "metadata", dir)
		}
		list, err := v.client.Logical().List(listPath)
		// Existing KV v1 policies may grant read but not list.
		if err != nil && (v2 || invalidVaultToken(err)) {
			return err
		}
		if list != nil {
			children, _ := list.Data["keys"].([]any)
			for _, child := range children {
				name, _ := child.(string)
				base := strings.TrimSuffix(name, "/")
				if base == "" || base == "." || base == ".." || strings.Contains(base, "/") {
					return errors.New("invalid Vault list entry")
				}
				next := path.Join(dir, base)
				if v2 && strings.HasSuffix(name, "/") {
					next += "/*"
				}
				if err := v.read(next, values, visited); err != nil {
					return err
				}
			}
		}
		if listOnly {
			return nil
		}
	}
	var data map[string]any
	if v2 {
		secret, err := v.client.KVv2(strings.Trim(v.config.Mount, "/")).Get(context.Background(), strings.TrimPrefix(key, "/"))
		if errors.Is(err, api.ErrSecretNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		data = secret.Data
	} else {
		secret, err := v.client.Logical().Read(strings.TrimPrefix(key, "/"))
		if err != nil || secret == nil {
			return err
		}
		data = secret.Data
	}
	if value, ok := data["value"].(string); ok && len(data) == 1 {
		values[key] = value
	} else {
		flattenVault(key, data, values)
	}
	return nil
}

func flattenVault(key string, data map[string]any, values map[string]string) {
	for field, value := range data {
		switch value := value.(type) {
		case string:
			values[path.Join(key, field)] = value
		case map[string]any:
			flattenVault(path.Join(key, field), value, values)
		}
	}
}
