package backends

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"go.etcd.io/etcd/api/v3/etcdserverpb"
	"google.golang.org/grpc"
)

func TestEtcdReadOptions(t *testing.T) {
	for _, tc := range []struct {
		name         string
		options      string
		serializable bool
		timeout      time.Duration
	}{
		{"defaults", "", false, 3 * time.Second},
		{"local reads", "use_serializable_reads = true\nrequest_timeout = 0", true, 3 * time.Second},
		{"longer timeout", "request_timeout = 10", false, 10 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.URL.Query().Get("quorum"); got != strconv.FormatBool(!tc.serializable) {
					t.Errorf("quorum = %q, want %t", got, !tc.serializable)
				}
				fmt.Fprint(w, `{"action":"get","node":{"key":"/app","value":"ok"}}`)
			}))
			defer v2.Close()
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			v3 := grpc.NewServer()
			etcdserverpb.RegisterKVServer(v3, &testEtcdKV{t: t, serializable: tc.serializable, timeout: tc.timeout})
			go v3.Serve(listener)
			defer v3.Stop()

			for version, node := range map[int]string{2: v2.URL, 3: listener.Addr().String()} {
				var cfg EtcdConfig
				if _, err := toml.Decode(tc.options, &cfg); err != nil {
					t.Fatal(err)
				}
				cfg.Version = version
				cfg.Nodes = []string{node}
				backend, err := cfg.Connect()
				if err != nil {
					t.Fatal(err)
				}
				_, err = backend.GetValues([]string{"/app"})
				backend.Close()
				if err != nil {
					t.Fatalf("etcd v%d: %v", version, err)
				}
			}
		})
	}
}

type testEtcdKV struct {
	etcdserverpb.UnimplementedKVServer
	t            *testing.T
	serializable bool
	timeout      time.Duration
}

func (s *testEtcdKV) Range(ctx context.Context, req *etcdserverpb.RangeRequest) (*etcdserverpb.RangeResponse, error) {
	if req.Serializable != s.serializable {
		s.t.Errorf("serializable = %t, want %t", req.Serializable, s.serializable)
	}
	deadline, ok := ctx.Deadline()
	if remaining := time.Until(deadline); !ok || remaining < s.timeout-time.Second || remaining > s.timeout+time.Second {
		s.t.Errorf("remaining request timeout = %s, want about %s", remaining, s.timeout)
	}
	return &etcdserverpb.RangeResponse{}, nil
}

func TestEtcdRejectsNegativeRequestTimeout(t *testing.T) {
	var cfg EtcdConfig
	if _, err := toml.Decode("request_timeout = -1", &cfg); err == nil {
		t.Fatal("expected a configuration error for a negative request_timeout")
	}
}
