package backends

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/HeavyHorst/remco/pkg/backends/store"
	"go.etcd.io/etcd/client/pkg/v3/transport"
	clientv3 "go.etcd.io/etcd/client/v3"
)

// Keep the revision of the last complete read, not a watch event's per-key version.
type etcdV3 struct {
	client       *clientv3.Client
	timeout      time.Duration
	serializable bool
	revision     atomic.Int64
	observed     atomic.Int64
}

func (c *EtcdConfig) connectV3() (*etcdV3, error) {
	cfg := clientv3.Config{Endpoints: c.Nodes, DialTimeout: 5 * time.Second}
	if c.Username != "" && c.Password != "" {
		cfg.Username, cfg.Password = c.Username, c.Password
	}
	if c.ClientCaKeys != "" || c.ClientCert != "" || c.ClientKey != "" {
		info := transport.TLSInfo{TrustedCAFile: c.ClientCaKeys, CertFile: c.ClientCert, KeyFile: c.ClientKey}
		tls, err := info.ClientConfig()
		if err != nil {
			return nil, err
		}
		cfg.TLS = tls
	}
	client, err := clientv3.New(cfg)
	if err != nil {
		return nil, err
	}
	return &etcdV3{client: client, timeout: c.timeout(), serializable: c.UseSerializableReads}, nil
}

func (c *etcdV3) Close() { c.client.Close() }

func (c *etcdV3) EtcdRevision() int64 { return c.revision.Load() }

func (c *etcdV3) GetValues(keys []string) (map[string]string, error) {
	return c.GetValuesContext(c.client.Ctx(), keys)
}

func (c *etcdV3) GetValuesContext(ctx context.Context, keys []string) (map[string]string, error) {
	values := make(map[string]string)
	var revision int64
	for _, key := range keys {
		opts := []clientv3.OpOption{clientv3.WithPrefix(), clientv3.WithRev(revision)}
		if c.serializable {
			opts = append(opts, clientv3.WithSerializable())
		}
		requestCtx, cancel := context.WithTimeout(ctx, c.timeout)
		resp, err := c.client.Get(requestCtx, key, opts...)
		cancel()
		if err != nil {
			return nil, err
		}
		// Later responses can report a newer cluster revision even for a
		// historical read. Pin every prefix to the first response.
		if revision == 0 {
			if resp.Header == nil {
				return nil, fmt.Errorf("etcd range response has no revision")
			}
			revision = resp.Header.Revision
			// A serializable read may reach a follower behind the watch.
			if minRev := max(c.observed.Load(), c.revision.Load()); revision < minRev {
				return nil, fmt.Errorf("etcd snapshot at revision %d is behind revision %d", revision, minRev)
			}
		}
		for _, pair := range resp.Kvs {
			values[string(pair.Key)] = string(pair.Value)
		}
	}
	c.revision.Store(revision)
	return values, nil
}

func (c *etcdV3) WatchPrefix(ctx context.Context, prefix string, opts ...store.WatchOption) (uint64, error) {
	var options store.WatchOptions
	for _, opt := range opts {
		opt(&options)
	}
	keys := options.Keys
	if len(keys) == 0 {
		keys = []string{prefix}
	}
	start := max(c.revision.Load(), int64(options.WaitIndex))
	if start > 0 {
		start++
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Subscribe only to the configured ranges: an empty backend prefix
	// would otherwise require read permission on the entire cluster.
	result := make(chan clientv3.WatchResponse, len(keys))
	for _, key := range keys {
		go func() {
			for resp := range c.client.Watch(ctx, key, clientv3.WithPrefix(), clientv3.WithRev(start)) {
				if resp.Err() != nil || len(resp.Events) > 0 {
					result <- resp
					return
				}
			}
			result <- clientv3.WatchResponse{}
		}()
	}
	resp := <-result
	if ctx.Err() != nil {
		return 0, store.ErrWatchCanceled
	}
	if resp.CompactRevision > 0 {
		// The missing events cannot be replayed. Trigger a full refresh.
		c.observed.Store(resp.CompactRevision)
		return uint64(resp.CompactRevision), nil
	}
	if err := resp.Err(); err != nil {
		return 0, err
	}
	if len(resp.Events) == 0 {
		return 0, fmt.Errorf("etcd watch closed")
	}
	revision := resp.Events[len(resp.Events)-1].Kv.ModRevision
	c.observed.Store(revision)
	return uint64(revision), nil
}
