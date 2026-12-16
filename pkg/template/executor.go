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
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hashicorp/consul-template/signals"
	"github.com/hashicorp/go-hclog"
	"github.com/mattn/go-shellwords"
)

// ExecConfig represents the configuration values for the exec mode.
type ExecConfig struct {
	// Command is the command to execute.	// Backtick parsing is supported:
	//   ./foo `echo $SHELL`
	Command string `json:"command"`

	// ReloadSignal is the Signal that is sended to the subpocess if we want to reload it.
	// If no signal is specified the child process will be killed (gracefully) and started again.
	ReloadSignal string `toml:"reload_signal" json:"reload_signal"`

	// KillSignal defines the signal sent to the child process when remco is gracefully shutting down.
	//
	// The application needs to exit before the kill_timeout, it will be terminated otherwise (like kill -9).
	// The default value is “SIGTERM”.
	KillSignal string `toml:"kill_signal" json:"kill_signal"`

	// KillTimeout - the maximum amount of time in seconds to wait for the child process to gracefully terminate.
	KillTimeout int `toml:"kill_timeout" json:"kill_timeout"`

	// A random splay to wait before killing the command.
	// May be useful in large clusters to prevent all child processes to reload at the same time when configuration changes occur.
	Splay int `json:"splay"`
}

type childState struct {
	mu      sync.Mutex
	args    []string
	process *os.Process
	done    <-chan struct{}
}

// An Executor controls a subprocess.
// It can control the whole process lifecycle and can
// reload and stop the process gracefully or send other signals to
// the child process.
type Executor struct {
	execCommand  string
	reloadSignal os.Signal
	killSignal   os.Signal
	killTimeout  time.Duration
	splay        time.Duration
	logger       hclog.Logger

	child *childState
}

// NewExecutor creates a new Executor.
func NewExecutor(execCommand, reloadSignal, killSignal string, killTimeout, splay int, logger hclog.Logger) Executor {
	var rs, ks os.Signal
	var err error

	if logger == nil {
		logger = hclog.Default()
	}

	if reloadSignal != "" {
		rs, err = signals.Parse(reloadSignal)
		if err != nil {
			logger.Error("failed to parse reload signal", err)
		}
	}

	// default killSignal is SIGTERM
	if killSignal == "" {
		killSignal = "SIGTERM"
	}
	ks, err = signals.Parse(killSignal)
	if err != nil {
		logger.Error("failed to parse kill signal", err)
		ks = syscall.SIGTERM
	}

	// set killTimeout to 10 if its not defined
	if killTimeout == 0 {
		killTimeout = 10
	}

	return Executor{
		execCommand:  execCommand,
		reloadSignal: rs,
		killSignal:   ks,
		killTimeout:  time.Duration(killTimeout) * time.Second,
		splay:        time.Duration(splay) * time.Second,
		logger:       logger,
		child:        &childState{},
	}
}

// SpawnChild parses e.execCommand and starts the child process accordingly.
// Backtick parsing is supported:
//
//	./foo `echo $SHELL`
//
// only call this once !
func (e *Executor) SpawnChild() error {
	if e.execCommand == "" {
		return nil
	}
	p := shellwords.NewParser()
	p.ParseBacktick = true
	args, err := p.Parse(e.execCommand)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return fmt.Errorf("exec_command %q parsed to no tokens", e.execCommand)
	}
	e.child.mu.Lock()
	defer e.child.mu.Unlock()
	e.child.args = args
	return e.start()
}

func (e *Executor) start() error {
	c := e.child
	e.logger.Info("(child) spawning: " + strings.Join(c.args, " "))
	cmd := exec.Command(c.args[0], c.args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("error starting child: %w", err)
	}
	done := make(chan struct{})
	c.process, c.done = cmd.Process, done
	// Only this goroutine reaps the process. Stop and Wait share its notification.
	go func() {
		cmd.Wait()
		close(done)
	}()
	return nil
}

// SignalChild forwards the os.Signal to the child process.
func (e *Executor) SignalChild(s os.Signal) error {
	c := e.child
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.process == nil {
		return nil
	}
	switch s {
	case e.reloadSignal:
		e.delay()
	case e.killSignal:
		e.terminate()
		return nil
	}
	return c.signal(s)
}

func (c *childState) signal(s os.Signal) error {
	if s == signals.SIGNULL {
		return nil
	}
	err := c.process.Signal(s)
	if err == os.ErrProcessDone {
		return nil
	}
	return err
}

func (e *Executor) delay() {
	if e.splay > 0 {
		select {
		case <-e.child.done:
		case <-time.After(rand.N(e.splay)):
		}
	}
}

func (e *Executor) terminate() {
	c := e.child
	if err := c.signal(e.killSignal); err != nil {
		e.logger.Error("failed to signal child", "error", err)
	} else {
		select {
		case <-c.done:
			return
		case <-time.After(e.killTimeout):
		}
	}
	if err := c.signal(os.Kill); err != nil {
		e.logger.Error("failed to kill child", "error", err)
		return
	}
	<-c.done
}

// StopChild stops the child process.
//
// It blocks until the child quits or the killTimeout is reached.
// The child will be killed if it takes longer than killTimeout to stop it.
func (e *Executor) StopChild() {
	c := e.child
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.process != nil {
		e.logger.Info("(child) stopping process")
		e.delay()
		e.terminate()
		c.process, c.done = nil, nil
	}
}

// Reload reloads the child process.
// If a reloadSignal is provided it will send this signal to the child.
// The child process will be killed and restarted otherwise.
func (e *Executor) Reload() error {
	if e.reloadSignal != nil {
		return e.SignalChild(e.reloadSignal)
	}
	c := e.child
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.process == nil {
		return nil
	}
	e.delay()
	e.terminate()
	return e.start()
}

func (e *Executor) getExitChan() (<-chan struct{}, bool) {
	e.child.mu.Lock()
	defer e.child.mu.Unlock()
	return e.child.done, e.child.done != nil
}

// Wait waits for the child to stop.
// Returns true if the command stops unexpectedly and false if the context is canceled.
//
// Wait ignores reloads.
func (e *Executor) Wait(ctx context.Context) bool {
	for done, valid := e.getExitChan(); valid; done, valid = e.getExitChan() {
		select {
		case <-ctx.Done():
			return false
		case <-done:
			// Reload holds the lock until the replacement is running.
			if current, _ := e.getExitChan(); current == done {
				return ctx.Err() == nil
			}
		}
	}
	return false
}
