/*
 * This file is part of easyKV.
 * Based on code from confd.
 * https://github.com/kelseyhightower/confd/blob/5e4438f2e7c2e04fee7981548ccc775181377a8b/backends/zookeeper/client.go
 * Users who have contributed to this file
 * © 2013 Kelsey Hightower
 * © 2014 github.com/sheepkiller
 * © 2015 cinience@hotmail.com
 *
 * © 2016 The easyKV Authors
 *
 * For the full copyright and license information, please view the LICENSE
 * file that was distributed with this source code.
 */

package zookeeper

import (
	"context"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/HeavyHorst/remco/pkg/backends/store"
	zk "github.com/tevino/go-zookeeper/zk"
)

// Client provides a wrapper around the zookeeper client
type Client struct {
	client *zk.Conn
}

// New returns an *zookeeper.Client with a connection to named machines.
// It returns an error if a connection to the cluster cannot be made.
func New(machines []string) (*Client, error) {
	c, _, err := zk.Connect(machines, time.Second)
	if err != nil {
		panic(err)
	}
	return &Client{c}, nil
}

// Close closes the zookeper client connection.
func (c *Client) Close() {
	if c.client != nil {
		c.client.Close()
	}
}

func nodeWalk(prefix string, c *Client, vars map[string]string) error {
	l, stat, err := c.client.Children(prefix)
	if err != nil {
		return err
	}

	if stat.NumChildren == 0 {
		b, _, err := c.client.Get(prefix)
		if err != nil {
			return err
		}
		vars[prefix] = string(b)

	} else {
		for _, key := range l {
			s := prefix + "/" + key
			_, stat, err := c.client.Exists(s)
			if err != nil {
				return err
			}
			if stat.NumChildren == 0 {
				b, _, err := c.client.Get(s)
				if err != nil {
					return err
				}
				vars[s] = string(b)
			} else {
				nodeWalk(s, c, vars)
			}
		}
	}
	return nil
}

// GetValues is used to lookup all keys with a prefix.
// Several prefixes can be specified in the keys array.
func (c *Client) GetValues(keys []string) (map[string]string, error) {
	vars := make(map[string]string)
	for _, v := range keys {
		v = strings.Replace(v, "/*", "", -1)
		_, _, err := c.client.Exists(v)
		if err != nil {
			return vars, err
		}
		if v == "/" {
			v = ""
		}
		err = nodeWalk(v, c, vars)
		if err != nil {
			return vars, err
		}
	}
	return vars, nil
}

type watchResponse struct {
	waitIndex uint64
	err       error
}

type watchConn interface {
	GetW(string) ([]byte, *zk.Stat, *zk.Watcher, error)
	ChildrenW(string) ([]string, *zk.Stat, *zk.Watcher, error)
	RemoveWatcher(*zk.Watcher) bool
}

func watch(ctx context.Context, conn watchConn, key string, responses chan<- watchResponse) {
	send := func(r watchResponse) {
		select {
		case responses <- r:
		case <-ctx.Done():
		}
	}

	_, _, keyWatcher, err := conn.GetW(key)
	if err != nil {
		send(watchResponse{0, err})
		return
	}
	defer conn.RemoveWatcher(keyWatcher)
	if ctx.Err() != nil {
		return
	}
	_, _, childWatcher, err := conn.ChildrenW(key)
	if err != nil {
		send(watchResponse{0, err})
		return
	}
	defer conn.RemoveWatcher(childWatcher)

	// ZooKeeper closes each one-shot watch after delivering its event.
	data, children := keyWatcher.EvtCh, childWatcher.EvtCh
	for data != nil || children != nil {
		select {
		case e, ok := <-data:
			if !ok {
				data = nil
			} else if e.Err != nil || e.Type == zk.EventNodeDataChanged || e.Type == zk.EventNodeDeleted {
				send(watchResponse{1, e.Err})
				return
			}
		case e, ok := <-children:
			if !ok {
				children = nil
			} else if e.Err != nil || e.Type == zk.EventNodeChildrenChanged || e.Type == zk.EventNodeDeleted {
				send(watchResponse{1, e.Err})
				return
			}
		case <-ctx.Done():
			return
		}
	}
	send(watchResponse{0, zk.ErrConnectionClosed})
}

// WatchPrefix watches a specific prefix for changes.
func (c *Client) WatchPrefix(ctx context.Context, prefix string, opts ...store.WatchOption) (uint64, error) {
	var options store.WatchOptions
	for _, o := range opts {
		o(&options)
	}

	// List the childrens first
	entries, err := c.GetValues([]string{prefix})
	if err != nil {
		return 0, err
	}
	return watchEntries(ctx, c.client, entries, options)
}

const missingRangeRetry = 5 * time.Second

func watchEntries(ctx context.Context, conn watchConn, entries map[string]string, options store.WatchOptions) (uint64, error) {
	respChan := make(chan watchResponse)
	var wg sync.WaitGroup
	ctx, cancel := context.WithCancel(ctx)
	defer wg.Wait()
	defer cancel()
	start := func(key string) {
		wg.Go(func() {
			if ctx.Err() == nil {
				watch(ctx, conn, key, respChan)
			}
		})
	}

	//watch all subfolders for changes
	watchMap := make(map[string]struct{})
	for k := range entries {
		for _, v := range options.Keys {
			if strings.HasPrefix(k, v) {
				for dir := path.Dir(k); dir != "/" && dir != "."; dir = path.Dir(dir) {
					if _, ok := watchMap[dir]; !ok {
						watchMap[dir] = struct{}{}
						start(dir)
					}
				}
				break
			}
		}
	}

	// Overlapping ranges can match the same leaf. Watch it once, but
	// account for every range when deciding whether to retry.
	matched := make([]bool, len(options.Keys))
	for k := range entries {
		watchKey := false
		for i, v := range options.Keys {
			if strings.HasPrefix(k, v) {
				matched[i] = true
				watchKey = true
			}
		}
		if watchKey {
			start(k)
		}
	}

	// A missing range has no leaf to watch. Request a fresh snapshot
	// after a delay, while still accepting changes from live watches.
	var retry <-chan time.Time
	if slices.Contains(matched, false) {
		retry = time.After(missingRangeRetry)
	}

	select {
	case <-ctx.Done():
		return options.WaitIndex, nil
	case <-retry:
		return 1, nil
	case r := <-respChan:
		return r.waitIndex, r.err
	}
}
