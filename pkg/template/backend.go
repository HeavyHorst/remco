/*
 * This file is part of remco.
 * © 2016 The Remco Authors
 *
 * For the full copyright and license information, please view the LICENSE
 * file that was distributed with this source code.
 */

package template

import (
	"context"
	"time"

	"github.com/HeavyHorst/memkv"
	berr "github.com/HeavyHorst/remco/pkg/backends/error"
	"github.com/HeavyHorst/remco/pkg/backends/store"
	"github.com/HeavyHorst/remco/pkg/log"
)

// A BackendConnector - Every backend implements this interface.
//
// If Connect is called a new connection to the underlaying kv-store will be established.
//
// Connect should also set the name and the StoreClient of the Backend. The other values of Backend will be loaded from the configuration file.
type BackendConnector interface {
	Connect() (Backend, error)
	GetBackend() *Backend
}

// Backend is the representation of a template backend like etcd or consul
type Backend struct {
	store.ReadWatcher

	// Name is the name of the backend for example etcd or consul.
	// The name is attached to the logs.
	Name string

	// Onetime - render the config file and quit.
	Onetime bool

	// Enable/Disable watch support.
	Watch bool

	// Watch only these keys
	WatchKeys []string

	// The key-path prefix.
	Prefix string

	// The backend polling interval. Can be used as a reconciliation loop for watch or standalone.
	Interval int

	// The backend keys that the template requires to be rendered correctly.
	Keys []string

	store *memkv.Store
}

// connectAllBackends connects to all configured backends.
// This method blocks until a connection to every backend has been established or the context is canceled.
func connectAllBackends(ctx context.Context, bc []BackendConnector) ([]Backend, error) {
	var backendList []Backend
	for _, config := range bc {
	retryloop:
		for {
			select {
			case <-ctx.Done():
				for _, be := range backendList {
					be.Close()
				}
				return backendList, ctx.Err()
			default:
				b, err := config.Connect()
				if err == nil {
					backendList = append(backendList, b)
				} else if err != berr.ErrNilConfig {
					log.WithFields(
						"backend", b.Name,
						"error", err,
					).Error("connect failed")

					//try again after 2 seconds to watch
					if config.GetBackend().Onetime != true {
						time.Sleep(2 * time.Second)
						continue retryloop
					}
				}
				break retryloop
			}
		}
	}

	return backendList, nil
}

type backendUpdate struct {
	backend   Backend
	processed chan bool
}

func (u backendUpdate) send(ctx context.Context, updates chan<- backendUpdate) {
	for delay := 250 * time.Millisecond; ; delay = min(2*delay, 5*time.Second) {
		select {
		case updates <- u:
		case <-ctx.Done():
			return
		}
		if u.processed == nil {
			return
		}
		select {
		case ok := <-u.processed:
			if ok {
				return
			}
		case <-ctx.Done():
			return
		}
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return
		}
	}
}

func (s Backend) watch(ctx context.Context, processChan chan<- backendUpdate, errChan chan<- berr.BackendError) {
	if s.Onetime {
		return
	}

	var lastIndex uint64
	keysPrefix := appendPrefix(s.Prefix, s.Keys)
	if len(s.WatchKeys) > 0 {
		keysPrefix = appendPrefix(s.Prefix, s.WatchKeys)
	}

	update := backendUpdate{backend: s}
	// etcd can replay changes from a revision. Other watches must rearm
	// immediately or they may miss changes while the template is rendering.
	if _, ok := s.ReadWatcher.(interface{ EtcdRevision() int64 }); ok {
		update.processed = make(chan bool, 1)
	}
	for ctx.Err() == nil {
		index, err := s.WatchPrefix(ctx, s.Prefix, store.WithKeys(keysPrefix), store.WithWaitIndex(lastIndex))
		if err != nil {
			if err == store.ErrWatchCanceled {
				continue
			}
			select {
			case errChan <- berr.BackendError{Message: err.Error(), Backend: s.Name}:
			case <-ctx.Done():
				return
			}
			select {
			case <-time.After(2 * time.Second):
			case <-ctx.Done():
				return
			}
		}
		update.send(ctx, processChan)
		if err == nil {
			lastIndex = index
		}
	}
}

func (s Backend) interval(ctx context.Context, processChan chan<- backendUpdate) {
	if s.Onetime {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Duration(s.Interval) * time.Second):
			backendUpdate{backend: s}.send(ctx, processChan)
		}
	}
}
