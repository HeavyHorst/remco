/*
 * This file is part of remco.
 * © 2016 The Remco Authors
 *
 * For the full copyright and license information, please view the LICENSE
 * file that was distributed with this source code.
 */

package backends

import (
	"errors"
	"time"

	berr "github.com/HeavyHorst/remco/pkg/backends/error"
	"github.com/HeavyHorst/remco/pkg/backends/etcdv2"
	"github.com/HeavyHorst/remco/pkg/log"
	"github.com/HeavyHorst/remco/pkg/template"
)

// EtcdConfig represents the config for the etcd backend.
type EtcdConfig struct {
	// Nodes is list of backend nodes.
	Nodes []string

	// The backend URI scheme (http or https).
	// This is only used when the nodes are discovered via DNS srv records and the api level is 2.
	//
	// The default is http.
	Scheme string

	// The client cert file.
	ClientCert string `toml:"client_cert"`

	// The client key file.
	ClientKey string `toml:"client_key"`

	// The client CA key file.
	ClientCaKeys string `toml:"client_ca_keys"`

	// A DNS server record to discover the etcd nodes.
	SRVRecord SRVRecord `toml:"srv_record"`

	// The username for the basic_auth authentication.
	Username string

	// The password for the basic_auth authentication.
	Password string

	// Allow local reads that may return stale data.
	UseSerializableReads bool `toml:"use_serializable_reads"`

	// Read timeout in seconds. Zero defaults to three seconds.
	RequestTimeout uint32 `toml:"request_timeout"`

	// The etcd api-level to use (2 or 3).
	//
	// The default is 2.
	Version int
	template.Backend
}

// Connect creates a new etcd{2,3}Client and fills the underlying template.Backend with the etcd-Backend specific data.
func (c *EtcdConfig) Connect() (template.Backend, error) {
	if c == nil {
		return template.Backend{}, berr.ErrNilConfig
	}

	// use api version 2 if no version is specified
	if c.Version == 0 {
		c.Version = 2
	}

	if c.Version == 3 {
		c.Backend.Name = "etcdv3"
	} else {
		c.Backend.Name = "etcd"
	}

	// No nodes are set but a SRVRecord is provided
	if len(c.Nodes) == 0 && c.SRVRecord != "" {
		var err error
		if c.Version != 2 {
			// no scheme required for etcdv3
			c.Scheme = ""
		} else if c.Scheme == "" {
			// etcd version is 2 and no scheme is provided
			// use http as default value
			c.Scheme = "http"
		}
		c.Nodes, err = c.SRVRecord.GetNodesFromSRV(c.Scheme)

		if err != nil {
			return c.Backend, err
		}
	}

	log.WithFields(
		"backend", c.Backend.Name,
		"nodes", c.Nodes,
	).Info("set backend nodes")

	if c.Version == 3 {
		client, err := c.connectV3()
		if err != nil {
			return c.Backend, err
		}
		c.Backend.ReadWatcher = client
		return c.Backend, nil
	}

	if c.Version != 2 {
		return c.Backend, errors.New("unknown etcd api level - must be 2 or 3")
	}
	client, err := etcdv2.NewEtcdClient(c.Nodes, c.ClientCert, c.ClientKey, c.ClientCaKeys,
		c.Username != "" && c.Password != "", c.Username, c.Password, c.UseSerializableReads, c.timeout())

	if err != nil {
		return c.Backend, err
	}

	c.Backend.ReadWatcher = client
	return c.Backend, nil
}

func (c *EtcdConfig) timeout() time.Duration {
	if c.RequestTimeout == 0 {
		return 3 * time.Second
	}
	return time.Duration(c.RequestTimeout) * time.Second
}

// return Backend config to allow modification before connect() for onetime param or similar
func (c *EtcdConfig) GetBackend() *template.Backend {
	return &c.Backend
}
