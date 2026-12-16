package zookeeper

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/HeavyHorst/remco/pkg/backends/store"
	zk "github.com/tevino/go-zookeeper/zk"
)

type fakeWatchConn struct {
	data, children map[string]*zk.Watcher
	mu             sync.Mutex
	removed        map[*zk.Watcher]int
}

func newFakeWatchConn(keys ...string) *fakeWatchConn {
	c := &fakeWatchConn{
		data:     make(map[string]*zk.Watcher),
		children: make(map[string]*zk.Watcher),
		removed:  make(map[*zk.Watcher]int),
	}
	for _, key := range keys {
		c.data[key] = &zk.Watcher{EvtCh: make(chan zk.Event, 1)}
		c.children[key] = &zk.Watcher{EvtCh: make(chan zk.Event, 1)}
	}
	return c
}

func (c *fakeWatchConn) GetW(key string) ([]byte, *zk.Stat, *zk.Watcher, error) {
	if c.data[key] == nil {
		return nil, nil, nil, zk.ErrNoNode
	}
	return nil, nil, c.data[key], nil
}

func (c *fakeWatchConn) ChildrenW(key string) ([]string, *zk.Stat, *zk.Watcher, error) {
	if c.children[key] == nil {
		return nil, nil, nil, zk.ErrNoAuth
	}
	return nil, nil, c.children[key], nil
}

func (c *fakeWatchConn) RemoveWatcher(w *zk.Watcher) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.removed[w]++
	return true
}

func (c *fakeWatchConn) checkRemoved(t *testing.T) {
	t.Helper()
	if len(c.removed) != len(c.data)+len(c.children) {
		t.Errorf("unexpected watcher removals: %v", c.removed)
	}
	for _, watches := range []map[string]*zk.Watcher{c.data, c.children} {
		for key, w := range watches {
			if n := c.removed[w]; n != 1 {
				t.Errorf("watcher for %s removed %d times, want once", key, n)
			}
		}
	}
}

func TestWatchSetupFailure(t *testing.T) {
	for _, want := range []error{zk.ErrNoNode, zk.ErrNoAuth} {
		synctest.Test(t, func(t *testing.T) {
			c := newFakeWatchConn("/key")
			delete(c.children, "/key")
			if want == zk.ErrNoNode {
				delete(c.data, "/key")
			}
			index, err := watchEntries(t.Context(), c, map[string]string{"/key": ""}, store.WatchOptions{Keys: []string{"/"}})
			if index != 0 || err != want {
				t.Fatalf("got (%d, %v), want (0, %v)", index, err, want)
			}
			c.checkRemoved(t)
		})
	}
}

func TestWatchEntries(t *testing.T) {
	for _, scenario := range []string{"data", "children", "deleted", "closed", "concurrent", "cancel"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				c := newFakeWatchConn("/app", "/app/a", "/app/b")
				entries := map[string]string{"/app/a": "", "/app/b": "", "/other": ""}
				opts := store.WatchOptions{Keys: []string{"/app"}, WaitIndex: 42}
				done := make(chan watchResponse, 1)
				go func() {
					index, err := watchEntries(ctx, c, entries, opts)
					done <- watchResponse{index, err}
				}()
				synctest.Wait()
				want := watchResponse{1, nil}
				switch scenario {
				case "data":
					want.err = zk.ErrConnectionClosed
					c.data["/app/a"].EvtCh <- zk.Event{Type: zk.EventNodeDataChanged, Err: want.err}
				case "children":
					close(c.data["/app"].EvtCh)
					c.children["/app"].EvtCh <- zk.Event{Type: zk.EventNodeChildrenChanged}
				case "deleted":
					c.data["/app/a"].EvtCh <- zk.Event{Type: zk.EventNodeDeleted}
				case "closed":
					close(c.data["/app"].EvtCh)
					close(c.children["/app"].EvtCh)
					want = watchResponse{0, zk.ErrConnectionClosed}
				case "concurrent":
					for _, w := range c.data {
						w.EvtCh <- zk.Event{Type: zk.EventNodeDataChanged}
					}
				case "cancel":
					want.waitIndex = opts.WaitIndex
					cancel()
				}
				if got := <-done; got != want {
					t.Errorf("got %v, want %v", got, want)
				}
				c.checkRemoved(t)
			})
		})
	}
}

func TestWatchDeleteThenRecreate(t *testing.T) {
	for _, scenario := range []string{"missing", "partially missing"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				opts := store.WatchOptions{Keys: []string{"/app/db"}}
				var live []string
				if scenario == "partially missing" {
					opts.Keys = append(opts.Keys, "/app/other")
					live = []string{"/app", "/app/other"}
				}
				entries := map[string]string{"/app/db": "old", "/app/other": ""}
				check := func(c *fakeWatchConn, delay time.Duration) {
					t.Helper()
					start := time.Now()
					index, err := watchEntries(t.Context(), c, entries, opts)
					if index != 1 || err != nil || time.Since(start) != delay {
						t.Fatalf("got (%d, %v) after %v, want (1, nil) after %v", index, err, time.Since(start), delay)
					}
					c.checkRemoved(t)
				}

				keys := append([]string{"/app/db"}, live...)
				if len(live) == 0 {
					keys = append(keys, "/app")
				}
				c := newFakeWatchConn(keys...)
				time.AfterFunc(time.Second, func() {
					c.data["/app/db"].EvtCh <- zk.Event{Type: zk.EventNodeDeleted}
				})
				check(c, time.Second)

				delete(entries, "/app/db")
				check(newFakeWatchConn(live...), missingRangeRetry)

				// The next snapshot includes the recreated key. Once all ranges
				// match, wait for an actual event even beyond the retry interval.
				entries["/app/db"] = "new"
				c = newFakeWatchConn(keys...)
				time.AfterFunc(2*missingRangeRetry, func() {
					c.data["/app/db"].EvtCh <- zk.Event{Type: zk.EventNodeDataChanged}
				})
				check(c, 2*missingRangeRetry)
			})
		})
	}
}

func TestCancelBlockedWatchSend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		c := newFakeWatchConn("/key")
		delete(c.children, "/key")
		go watch(ctx, c, "/key", make(chan watchResponse))
		synctest.Wait() // ChildrenW failed and no receiver is waiting.
		cancel()
		synctest.Wait()
		c.checkRemoved(t)
	})
}
