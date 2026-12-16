package backends

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
)

func TestVaultTLSVerification(t *testing.T) {
	t.Setenv("VAULT_SKIP_VERIFY", "true")
	t.Setenv("VAULT_MAX_RETRIES", "0")
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":{}}`)
	}))
	server.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	server.StartTLS()
	defer server.Close()

	// Reuse the local server's test key pair as the required client certificate.
	cert := server.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cfg := VaultConfig{Node: server.URL, AuthType: "token", AuthToken: "test",
		ClientCert: filepath.Join(dir, "cert.pem"), ClientKey: filepath.Join(dir, "key.pem")}
	if err := os.WriteFile(cfg.ClientCert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.ClientKey, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Connect(); !errors.As(err, new(x509.UnknownAuthorityError)) {
		t.Fatalf("expected untrusted server certificate, got %v", err)
	}
	cfg.ClientCaKeys = cfg.ClientCert
	b, err := cfg.Connect()
	if err != nil {
		t.Fatal(err)
	}
	b.Close()
}

func TestVaultKV1OverlappingRoots(t *testing.T) {
	var mu sync.Mutex
	counts := make(map[string]int)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uri := r.URL.RequestURI()
		if uri == "/v1/auth/token/lookup-self" {
			fmt.Fprint(w, `{"data":{}}`)
			return
		}
		mu.Lock()
		counts[uri]++
		mu.Unlock()
		switch uri {
		case "/v1/app?list=true":
			fmt.Fprint(w, `{"data":{"keys":["db","db/"]}}`)
		case "/v1/app/db?list=true":
			fmt.Fprint(w, `{"data":{"keys":["host"]}}`)
		case "/v1/app/db", "/v1/app/db/host":
			fmt.Fprint(w, `{"data":{"value":"present"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	cfg := VaultConfig{Node: server.URL, AuthType: "token", AuthToken: "test"}
	b, err := cfg.Connect()
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	want := map[string]string{"/app/db": "present", "/app/db/host": "present"}
	for batch := 1; batch <= 2; batch++ {
		got, err := b.GetValues([]string{"/app", "/app/db/", "/app//db/host", "app/db", "/app/*"})
		if err != nil || !maps.Equal(got, want) {
			t.Fatalf("got %v, %v; want %v", got, err, want)
		}
		mu.Lock()
		if !maps.Equal(counts, map[string]int{
			"/v1/app": batch, "/v1/app?list=true": batch,
			"/v1/app/db": batch, "/v1/app/db?list=true": batch,
			"/v1/app/db/host": batch, "/v1/app/db/host?list=true": batch,
		}) {
			t.Errorf("expected %d requests per operation, got %v", batch, counts)
		}
		mu.Unlock()
	}
}

func TestVaultKV(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Vault-Token") != "test" {
			t.Error("missing configured token")
		}
		switch r.URL.RequestURI() {
		case "/v1/auth/token/lookup-self":
			fmt.Fprint(w, `{"data":{}}`)
		case "/v1/legacy/db?list=true":
			w.WriteHeader(http.StatusForbidden)
		case "/v1/legacy/db":
			fmt.Fprint(w, `{"data":{"value":"legacy"}}`)
		case "/v1/secret/data/db":
			fmt.Fprint(w, `{"data":{"data":{"host":"db1","nested":{"port":"5432"}},"metadata":{"version":3}}}`)
		case "/v1/team/metadata/app?list=true":
			fmt.Fprint(w, `{"data":{"keys":["a","sub/"]}}`)
		case "/v1/team/metadata/app/sub?list=true":
			fmt.Fprint(w, `{"data":{"keys":["b","deleted"]}}`)
		case "/v1/team/data/app/a", "/v1/team/data/app/sub/b":
			fmt.Fprint(w, `{"data":{"data":{"value":"current"}}}`)
		case "/v1/team/data/app/sub/deleted":
			fmt.Fprint(w, `{"data":{"data":null,"metadata":{"version":4}}}`)
		case "/v1/secret/metadata/private?list=true":
			w.WriteHeader(http.StatusForbidden)
		default:
			t.Errorf("unexpected Vault request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	for _, tc := range []struct {
		options, key string
		want         map[string]string
	}{
		{"", "/legacy/db", map[string]string{"/legacy/db": "legacy"}},
		{"kv_version = 2", "/db", map[string]string{"/db/host": "db1", "/db/nested/port": "5432"}},
		{"kv_version = 2\nmount = 'team'", "/app/*", map[string]string{"/app/a": "current", "/app/sub/b": "current"}},
		{"kv_version = 2", "/private/*", nil},
	} {
		t.Run(tc.key, func(t *testing.T) {
			cfg := VaultConfig{Node: server.URL, AuthType: "token", AuthToken: "test"}
			if _, err := toml.Decode(tc.options, &cfg); err != nil {
				t.Fatal(err)
			}
			b, err := cfg.Connect()
			if err != nil {
				t.Fatal(err)
			}
			defer b.Close()
			got, err := b.GetValues([]string{tc.key})
			if (err != nil) != (tc.want == nil) || !maps.Equal(got, tc.want) {
				t.Fatalf("got %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestVaultAppRoleRenewal(t *testing.T) {
	var logins atomic.Int32
	renewed := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/approle/login":
			if r.Header.Get("X-Vault-Token") != "" {
				t.Error("login should not send a previous token")
			}
			if logins.Add(1) == 1 {
				fmt.Fprint(w, `{"auth":{"client_token":"first","renewable":true,"lease_duration":60}}`)
			} else {
				fmt.Fprint(w, `{"auth":{"client_token":"second","lease_duration":60}}`)
			}
		case "/v1/auth/token/renew-self":
			if r.Header.Get("X-Vault-Token") != "first" {
				t.Error("wrong renewal token")
			}
			// Vault has reached the maximum lease duration.
			fmt.Fprint(w, `{"auth":{"client_token":"first","lease_duration":0}}`)
			renewed <- struct{}{}
		case "/v1/secret/data/app":
			fmt.Fprintf(w, `{"data":{"data":{"value":%q}}}`, r.Header.Get("X-Vault-Token"))
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	}))
	defer server.Close()
	cfg := VaultConfig{Node: server.URL, AuthType: "approle", RoleID: "role", SecretID: "test", KVVersion: 2}
	b, err := cfg.Connect()
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	select {
	case <-renewed:
	case <-time.After(3 * time.Second):
		t.Fatal("no automatic renewal")
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		values, err := b.GetValues([]string{"/app"})
		if err != nil {
			t.Fatal(err)
		}
		if values["/app"] == "second" && logins.Load() == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("expected a fresh AppRole login after renewal ended")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestVaultAppRoleExpiryDuringRead(t *testing.T) {
	var logins atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/approle/login":
			fmt.Fprintf(w, `{"auth":{"client_token":"test-%d"}}`, logins.Add(1))
		case "/v1/secret/data/denied":
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"errors":["permission denied"]}`)
		default:
			token := r.Header.Get("X-Vault-Token")
			if r.URL.Path == "/v1/secret/data/b" && token == "test-1" {
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"errors":["permission denied", "invalid token"]}`)
				return
			}
			fmt.Fprintf(w, `{"data":{"data":{"value":%q}}}`, token)
		}
	}))
	defer server.Close()
	cfg := VaultConfig{Node: server.URL, AuthType: "approle", RoleID: "role", SecretID: "test", KVVersion: 2}
	b, err := cfg.Connect()
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	got, err := b.GetValues([]string{"/a", "/b"})
	if err != nil || got["/a"] != "test-2" || got["/b"] != "test-2" {
		t.Fatalf("expected full batch after reauthentication, got %v, %v", got, err)
	}
	if _, err := b.GetValues([]string{"/denied"}); err == nil || logins.Load() != 2 {
		t.Fatalf("policy denial should fail without reauthentication: %v, %d logins", err, logins.Load())
	}
}
