package backends

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/HeavyHorst/remco/pkg/backends/store"
	"github.com/HeavyHorst/remco/pkg/template"
	"go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/mvccpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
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
	revision := int64(42)
	if string(req.Key) == "/second" {
		if req.Revision != 42 {
			s.t.Errorf("second prefix requested at revision %d, want 42", req.Revision)
		}
		revision = 48
	}
	return &etcdserverpb.RangeResponse{
		Header: &etcdserverpb.ResponseHeader{Revision: revision},
		Kvs:    []*mvccpb.KeyValue{{Key: req.Key, Value: []byte("ok"), Version: 2}},
	}, nil
}

func (s *testEtcdKV) Watch(stream etcdserverpb.Watch_WatchServer) error {
	req, err := stream.Recv()
	if err != nil {
		return err
	}
	w := req.GetCreateRequest()
	if string(w.Key) != "/app" || string(w.RangeEnd) != "/apq" || w.StartRevision != 43 {
		s.t.Errorf("unexpected watch: %v", w)
	}
	header := &etcdserverpb.ResponseHeader{Revision: 49}
	if err := stream.Send(&etcdserverpb.WatchResponse{Header: header, Created: true, WatchId: 1}); err != nil {
		return err
	}
	if err := stream.Send(&etcdserverpb.WatchResponse{Header: header, WatchId: 1, Events: []*mvccpb.Event{
		{Kv: &mvccpb.KeyValue{Key: w.Key, Version: 3, ModRevision: 49}},
	}}); err != nil {
		return err
	}
	<-stream.Context().Done()
	return nil
}

func TestEtcdRevisionAndWatch(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	kv := &testEtcdKV{t: t, timeout: 3 * time.Second}
	etcdserverpb.RegisterKVServer(server, kv)
	etcdserverpb.RegisterWatchServer(server, kv)
	go server.Serve(listener)
	defer server.Stop()
	cfg := EtcdConfig{Version: 3, Nodes: []string{listener.Addr().String()}}
	cfg.Keys = []string{"/app", "/second"}
	cfg.Onetime = true
	dir := t.TempDir()
	r := &template.Renderer{Src: filepath.Join(dir, "input"), Dst: filepath.Join(dir, "output")}
	if err := os.WriteFile(r.Src, []byte(`{{ etcdRevision }}:{{ getv("/second") }}`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	resource, err := template.NewResourceFromResourceConfig(ctx, &sync.RWMutex{}, template.ResourceConfig{
		Connectors: []template.BackendConnector{&cfg}, Template: []*template.Renderer{r},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resource.Close()
	resource.Monitor(ctx)
	if got, err := os.ReadFile(r.Dst); err != nil || string(got) != "42:ok" {
		t.Fatalf("rendered %q, want 42:ok (error: %v)", got, err)
	}
	index, err := cfg.WatchPrefix(ctx, "", store.WithKeys([]string{"/app"}))
	if err != nil || index != 49 {
		t.Fatalf("watch returned %d, %v", index, err)
	}
}

func TestEtcdRejectsNegativeRequestTimeout(t *testing.T) {
	var cfg EtcdConfig
	if _, err := toml.Decode("request_timeout = -1", &cfg); err == nil {
		t.Fatal("expected a configuration error for a negative request_timeout")
	}
}

type recoveringEtcd struct {
	etcdserverpb.UnimplementedKVServer
	t        *testing.T
	dst      string
	reads    atomic.Int32
	resumed  chan int64
	scenario string
	blocked  chan struct{}
}

func (s *recoveringEtcd) Range(ctx context.Context, req *etcdserverpb.RangeRequest) (*etcdserverpb.RangeResponse, error) {
	rev := int64(49)
	n := s.reads.Add(1)
	switch {
	case n == 1:
		rev = 42
	case s.scenario == "cancel":
		close(s.blocked)
		<-ctx.Done()
		return nil, ctx.Err()
	case s.scenario == "reload":
		// The reads succeed, but each reload command fails once.
	case n == 2:
		return nil, status.Error(codes.Internal, "temporary read failure")
	case n == 3:
		rev = 48 // serializable read from a follower behind the watch
	case n == 4:
		if data, err := os.ReadFile(s.dst); err != nil || string(data) != "42" {
			s.t.Errorf("stale refresh changed output: %q, %v", data, err)
		}
	}
	return &etcdserverpb.RangeResponse{Header: &etcdserverpb.ResponseHeader{Revision: rev},
		Kvs: []*mvccpb.KeyValue{{Key: req.Key, Value: []byte(strconv.FormatInt(rev, 10))}}}, nil
}

func (s *recoveringEtcd) Watch(stream etcdserverpb.Watch_WatchServer) error {
	for {
		req, err := stream.Recv()
		if err != nil {
			return err
		}
		w := req.GetCreateRequest()
		if w == nil {
			continue
		}
		if w.StartRevision != 43 || s.reads.Load() > 1 {
			s.resumed <- w.StartRevision
			<-stream.Context().Done()
			return nil
		}
		header := &etcdserverpb.ResponseHeader{Revision: 49}
		if err := stream.Send(&etcdserverpb.WatchResponse{Header: header, Created: true, WatchId: 1}); err != nil {
			return err
		}
		resp := &etcdserverpb.WatchResponse{Header: header, WatchId: 1}
		if s.scenario == "compact" {
			resp.Canceled, resp.CompactRevision = true, 49
		} else {
			resp.Events = []*mvccpb.Event{{Kv: &mvccpb.KeyValue{Key: w.Key, ModRevision: 49}}}
		}
		if err := stream.Send(resp); err != nil {
			return err
		}
	}
}

func TestEtcdMonitorRetriesRefreshBeforeResuming(t *testing.T) {
	for _, scenario := range []string{"event", "compact", "cancel", "reload"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			r := &template.Renderer{Src: filepath.Join(dir, "in"), Dst: filepath.Join(dir, "out")}
			if err := os.WriteFile(r.Src, []byte(`{{ getv("/app") }}`), 0600); err != nil {
				t.Fatal(err)
			}
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			server := grpc.NewServer()
			kv := &recoveringEtcd{t: t, dst: r.Dst, resumed: make(chan int64, 1), scenario: scenario, blocked: make(chan struct{})}
			etcdserverpb.RegisterKVServer(server, kv)
			etcdserverpb.RegisterWatchServer(server, kv)
			go server.Serve(listener)
			defer server.Stop()
			cfg := EtcdConfig{Version: 3, Nodes: []string{listener.Addr().String()}, UseSerializableReads: true}
			cfg.Watch, cfg.Keys = true, []string{"/app"}
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			var reload string
			if scenario == "reload" {
				t.Chdir(dir)
				r.ReloadCmd = `if [ "$(cat out)" = 49 ]; then echo file >> attempts; [ -f file ] || { touch file; exit 1; }; fi`
				reload = `echo resource >> attempts; [ -f resource ] || { touch resource; exit 1; }`
			}
			resource, err := template.NewResourceFromResourceConfig(ctx, &sync.RWMutex{}, template.ResourceConfig{
				Connectors: []template.BackendConnector{&cfg}, Template: []*template.Renderer{r}, ReloadCmd: reload,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer resource.Close()
			done := make(chan struct{})
			go func() { resource.Monitor(ctx); close(done) }()
			defer func() { cancel(); <-done }()
			select {
			case <-kv.blocked:
				cancel()
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Fatal("monitor waited for the etcd request timeout")
				}
			case rev := <-kv.resumed:
				data, err := os.ReadFile(r.Dst)
				if rev != 50 || string(data) != "49" || err != nil {
					t.Fatalf("watch resumed at %d with output %q, %v; want 50 after rendering 49", rev, data, err)
				}
				if scenario == "reload" {
					if got, err := os.ReadFile("attempts"); err != nil || string(got) != "file\nfile\nresource\nresource\n" {
						t.Fatalf("unexpected reload attempts: %q, %v", got, err)
					}
				}
			case <-ctx.Done():
				t.Fatalf("watch did not resume after %d reads", kv.reads.Load())
			}
		})
	}
}
