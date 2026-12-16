/*
 * This file is part of remco.
 * © 2016 The Remco Authors
 *
 * For the full copyright and license information, please view the LICENSE
 * file that was distributed with this source code.
 */

package template

import (
	"bytes"
	"context"
	"github.com/hashicorp/go-hclog"
	"io/ioutil"
	"os"
	"syscall"
	"testing"
	"time"
)

func TestNew(t *testing.T) {
	command := "echo"
	reloadSignal := "SIGHUP"
	killSignal := "SIGKILL"
	killTimeout := 1
	splay := 0
	logger := hclog.Default()

	exec := NewExecutor(command, reloadSignal, killSignal, killTimeout, splay, logger)

	if exec.killSignal != os.Kill {
		t.Errorf("killSignal should be: %v", os.Kill)
	}

	if exec.reloadSignal != syscall.SIGHUP {
		t.Errorf("reloadSignal should be: %v", syscall.SIGHUP)
	}

	if exec.execCommand != command {
		t.Errorf("execCommand should be: %s", command)
	}

	if exec.killTimeout != time.Duration(killTimeout)*time.Second {
		t.Errorf("killTimeout should be: %v", time.Duration(killTimeout)*time.Second)
	}

	if exec.splay != time.Duration(splay)*time.Second {
		t.Errorf("splay should be: %v", time.Duration(splay)*time.Second)
	}
}

func TestNewDefaults(t *testing.T) {
	exec := NewExecutor("", "", "", 0, 0, hclog.Default())

	if exec.killSignal != syscall.SIGTERM {
		t.Errorf("default killSignal should be: %v", syscall.SIGTERM)
	}

	if exec.reloadSignal != nil {
		t.Error("default reloadSignal should be nil")
	}

	if exec.killTimeout != 10*time.Second {
		t.Errorf("default killTimeout should be: %v", 10*time.Second)
	}
}

func TestNewInvalidSignals(t *testing.T) {
	logger := hclog.New(&hclog.LoggerOptions{Output: ioutil.Discard})
	exec := NewExecutor("", "SIGBLA", "SIGBLA", 0, 0, logger)

	if exec.reloadSignal != nil {
		t.Error("reloadSignal should be nil")
	}

	if exec.killSignal != syscall.SIGTERM {
		t.Errorf("killSignal should be: %v", syscall.SIGTERM)
	}
}

func spawnChild(command string) (Executor, error) {
	reloadSignal := "SIGINT"
	killSignal := "SIGTERM"
	killTimeout := 2
	logger := hclog.New(&hclog.LoggerOptions{Output: ioutil.Discard})

	exec := NewExecutor(command, reloadSignal, killSignal, killTimeout, 0, logger)
	err := exec.SpawnChild()

	return exec, err
}

func spawnTimeOutChild() (Executor, error) {
	command := "bash -c 'sleep 5'"
	return spawnChild(command)
}

func TestStopChildTimeOut(t *testing.T) {
	t.Chdir(t.TempDir())
	exec, err := spawnChild(`bash -c "trap '' SIGTERM; touch ready; exec sleep 10"`)
	if err != nil {
		t.Fatal(err)
	}
	defer exec.StopChild()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat("ready"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child did not install SIGTERM handler")
		}
		time.Sleep(10 * time.Millisecond)
	}
	wait := make(chan bool, 1)
	go func() { wait <- exec.Wait(context.Background()) }()
	start := time.Now()
	exec.StopChild()
	if elapsed := time.Since(start); elapsed < exec.killTimeout || elapsed > 4*time.Second {
		t.Errorf("stop took %v, expected kill timeout %v", elapsed, exec.killTimeout)
	}
	select {
	case failed := <-wait:
		if failed {
			t.Error("intentional stop reported as unexpected exit")
		}
	case <-time.After(time.Second):
		t.Fatal("Wait blocked after StopChild")
	}
}

func TestWait(t *testing.T) {
	exec, err := spawnTimeOutChild()
	if err != nil {
		t.Error(err)
	}
	time.Sleep(1 * time.Second)

	nc := make(chan bool)
	go func() {
		s := exec.Wait(context.Background())
		nc <- s
	}()

	if !<-nc {
		t.Error("the context was not canceled, should be true")
	}
}

func TestWaitCancel(t *testing.T) {
	exec, err := spawnTimeOutChild()
	if err != nil {
		t.Error(err)
	}
	time.Sleep(1 * time.Second)

	nc := make(chan bool)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
		defer cancel()
		s := exec.Wait(ctx)
		nc <- s
	}()

	if <-nc {
		t.Error("the context was canceled, should be false")
	}

	exec.StopChild()
}

func TestReload(t *testing.T) {
	command := "bash -c 'sleep 5'"
	logger := hclog.New(&hclog.LoggerOptions{Output: ioutil.Discard})

	exec := NewExecutor(command, "", "", 0, 0, logger)
	err := exec.SpawnChild()
	if err != nil {
		t.Error(err)
	}

	// exitChan := exec.child.ExitCh()
	exitChan, valid := exec.getExitChan()
	if !valid {
		t.Error("we should have a valid exitChan")
	}

	nc := make(chan bool)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		s := exec.Wait(ctx)
		nc <- s
	}()

	ticker := time.Tick(2 * time.Second)

	err = exec.Reload()
	if err != nil {
		t.Error(err)
	}

	select {
	case <-nc:
		t.Error("exec.Wait returned, that should never happen on a reload")
	case <-ticker:
	}

	// should be different after the reload
	nexitChan, valid := exec.getExitChan()
	if !valid {
		t.Error("we should have a valid exitChan")
	}
	if exitChan == nexitChan {
		t.Error("reload failed")
	}

	exec.StopChild()
}

func TestSignalChild(t *testing.T) {
	command := "bash -c 'sleep 5'"
	logger := hclog.New(&hclog.LoggerOptions{Output: ioutil.Discard})

	exec := NewExecutor(command, "", "", 0, 0, logger)
	err := exec.SpawnChild()
	if err != nil {
		t.Error(err)
	}

	nc := make(chan bool)
	go func() {
		s := exec.Wait(context.Background())
		nc <- s
	}()

	err = exec.SignalChild(os.Interrupt)
	if err != nil {
		t.Error(err)
	}

	// the program should exit when it receives the os.Interrupt
	n := <-nc
	if !n {
		t.Error("the context wasn't canceled, exec.Wait should have returned true")
	}

	exec.StopChild()
}

func TestExecutorLogging(t *testing.T) {
	command := "bash -c 'echo \"Hello\"'"
	var buf bytes.Buffer
	logger := hclog.New(&hclog.LoggerOptions{Output: &buf, DisableTime: true}).With("k1", "v1", "k2", "v2")

	exec := NewExecutor(command, "", "", 0, 0, logger)
	err := exec.SpawnChild()
	if err != nil {
		t.Error(err)
	}
	exec.StopChild()
	s := buf.String()
	if s != `[INFO]  (child) spawning: bash -c echo "Hello": k1=v1 k2=v2
[INFO]  (child) stopping process: k1=v1 k2=v2
` {
		t.Errorf("Log output did not match out expectations. Was '%s'", s)
	}
}

func TestSpawnChildEmptyCommand(t *testing.T) {
	for _, command := range []string{"   ", "	", " 	 "} {
		logger := hclog.New(&hclog.LoggerOptions{Output: ioutil.Discard})
		exec := NewExecutor(command, "", "", 0, 0, logger)
		err := exec.SpawnChild()
		if err == nil {
			t.Errorf("SpawnChild with command %q should return an error, got nil", command)
		}
	}
}
