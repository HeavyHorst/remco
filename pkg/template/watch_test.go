package template

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/HeavyHorst/remco/pkg/backends/store"
)

type recreatedKey struct {
	reads    int
	deleted  chan struct{}
	restored chan struct{}
}

func (c *recreatedKey) GetValues([]string) (map[string]string, error) {
	c.reads++
	switch c.reads {
	case 1:
		return map[string]string{"/app/db": "before"}, nil
	case 2:
		close(c.deleted)
		return nil, errors.New("node no longer exists")
	case 3:
		close(c.restored)
	}
	return map[string]string{"/app/db": "after"}, nil
}

func (c *recreatedKey) WatchPrefix(ctx context.Context, _ string, opts ...store.WatchOption) (uint64, error) {
	var options store.WatchOptions
	for _, opt := range opts {
		opt(&options)
	}
	if options.WaitIndex == 0 {
		return 1, nil
	}
	// The key reappears before the next registration. No new event follows.
	select {
	case <-c.deleted:
	case <-ctx.Done():
	}
	<-ctx.Done()
	return 1, store.ErrWatchCanceled
}

func (*recreatedKey) Close() {}

func TestWatchRetriesReadAfterRecreation(t *testing.T) {
	dir := t.TempDir()
	r := &Renderer{Src: filepath.Join(dir, "src"), Dst: filepath.Join(dir, "dst")}
	if err := os.WriteFile(r.Src, []byte(`{{ getv("/app/db") }}`), 0600); err != nil {
		t.Fatal(err)
	}
	c := &recreatedKey{deleted: make(chan struct{}), restored: make(chan struct{})}
	b := Backend{Name: "zookeeper", Watch: true, Keys: []string{"/app/db"}, ReadWatcher: c}
	resource, err := NewResource([]Backend{b}, []*Renderer{r}, "test", NewExecutor("", "", "", 0, 0, nil), "", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	go func() {
		select {
		case <-ctx.Done():
		case <-c.restored:
			cancel()
		}
	}()
	resource.Monitor(ctx)
	if data, err := os.ReadFile(r.Dst); err != nil || string(data) != "after" {
		t.Fatalf("output after recreation: %q, %v, reads: %d", data, err, c.reads)
	}
}
