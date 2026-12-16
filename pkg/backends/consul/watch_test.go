package consul

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/HeavyHorst/remco/pkg/backends/store"
)

func TestWatchPrefixCancelsRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if index := r.URL.Query().Get("index"); index != "42" {
			t.Errorf("request index = %q, want 42", index)
		}
		cancel()
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
			t.Error("Consul request remained open after watch cancellation")
		}
	}))
	defer server.Close()

	c, err := New([]string{server.URL}, WithScheme("http"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	index, err := c.WatchPrefix(ctx, "config", store.WithWaitIndex(42))
	if index != 42 || err != store.ErrWatchCanceled {
		t.Fatalf("WatchPrefix returned (%d, %v), want (42, %v)", index, err, store.ErrWatchCanceled)
	}
}
