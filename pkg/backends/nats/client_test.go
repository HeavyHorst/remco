/*
 * This file is part of easyKV.
 * © 2022 The easyKV Authors
 *
 * For the full copyright and license information, please view the LICENSE
 * file that was distributed with this source code.
 */

package nats

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/HeavyHorst/remco/pkg/backends/internal/testutils"
	"github.com/HeavyHorst/remco/pkg/backends/store"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	. "gopkg.in/check.v1"
)

// Hook up gocheck into the "go test" runner.
func Test(t *testing.T) {
	opts := &server.Options{
		JetStream: true,
		Host:      "127.0.0.1",
		Port:      -1,
		StoreDir:  t.TempDir(),
	}

	// Initialize new server with options
	ns, err := server.NewServer(opts)

	if err != nil {
		t.Fatal(err)
	}
	defer ns.Shutdown()

	// Start the server via goroutine
	go ns.Start()
	// Wait for server to be ready for connections
	if !ns.ReadyForConnections(4 * time.Second) {
		t.Fatal("not ready for connection")
	}

	t.Run("missing bucket closes connection", func(t *testing.T) {
		before := ns.NumClients()
		_, err := New([]string{ns.ClientURL()}, "missing")
		if !errors.Is(err, nats.ErrBucketNotFound) {
			t.Fatalf("New returned %v, want %v", err, nats.ErrBucketNotFound)
		}
		deadline := time.Now().Add(3 * time.Second)
		for ns.NumClients() != before {
			if time.Now().After(deadline) {
				t.Fatalf("server has %d clients after failed New, want %d", ns.NumClients(), before)
			}
			time.Sleep(10 * time.Millisecond)
		}
	})

	nc, err := nats.Connect(ns.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()

	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}

	buckets := []string{"config"}
	for _, bucket := range buckets {
		_, err = js.CreateKeyValue(&nats.KeyValueConfig{
			Bucket:  bucket,
			History: 1,
			Storage: nats.MemoryStorage,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	suite.url = ns.ClientURL()
	TestingT(t)
}

type FilterSuite struct{ url string }

var suite = &FilterSuite{}
var _ = Suite(suite)

func (s *FilterSuite) TestGetValues(t *C) {
	c, err := New([]string{s.url}, "config")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	c.kv.PutString("premtest.database.url", "www.google.de")
	c.kv.PutString("premtest.database.user", "Boris")
	c.kv.PutString("remtest.database.hosts.0.name", "test1")
	c.kv.PutString("remtest.database.hosts.0.ip", "192.168.0.1")
	c.kv.PutString("remtest.database.hosts.0.size", "60")
	c.kv.PutString("remtest.database.hosts.1.name", "test2")
	c.kv.PutString("remtest.database.hosts.1.ip", "192.168.0.2")
	c.kv.PutString("remtest.database.hosts.1.size", "80")

	testutils.GetValues(t, c)
}

func (s *FilterSuite) TestWatchEmptyPrefix(t *C) {
	c, err := New([]string{s.url}, "config")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	wg := sync.WaitGroup{}
	wg.Add(1)
	go func() {
		defer wg.Done()
		testutils.WatchPrefix(context.Background(), t, c, "", []string{"/"})
	}()

	time.Sleep(100 * time.Millisecond)
	c.kv.Put("remtest.database.hosts.192.168.0.3", []byte("test3"))
	c.kv.Delete("remtest.database.hosts.192.168.0.3")
	wg.Wait()
}

func (s *FilterSuite) TestWatchPrefix(t *C) {
	c, err := New([]string{s.url}, "config")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	wg := sync.WaitGroup{}
	wg.Add(1)
	go func() {
		defer wg.Done()
		testutils.WatchPrefix(context.Background(), t, c, "/remtest/database", []string{"/remtest/database/hosts"})
	}()

	time.Sleep(100 * time.Millisecond)
	c.kv.Put("remtest.database.hosts.192.168.0.3", []byte("test3"))
	c.kv.Delete("remtest.database.hosts.192.168.0.3")
	wg.Wait()
}

func (s *FilterSuite) TestWatchPrefixCancel(t *C) {
	c, err := New([]string{s.url}, "config")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	canceled, stop := context.WithCancel(context.Background())
	stop()
	_, err = c.WatchPrefix(canceled, "")
	t.Assert(err, Equals, store.ErrWatchCanceled)

	ctx, cancel := context.WithCancel(context.Background())
	wg := sync.WaitGroup{}
	wg.Add(1)
	go func() {
		defer wg.Done()
		testutils.WatchPrefix(ctx, t, c, "", []string{"/"})
	}()

	cancel()
	wg.Wait()
}
