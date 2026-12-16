//go:build unix

package plugin

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestFailedInitReapsPlugin(t *testing.T) {
	t.Chdir(t.TempDir())
	const script = `#!/bin/sh
echo $$ > pid
read -r request
echo '{"id":0,"error":"init failed","result":null}'
read -r request
`
	if err := os.WriteFile("plugin", []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	p := Plugin{Path: "./plugin"}
	if _, err := p.Connect(); err == nil || err.Error() != "init failed" {
		t.Fatalf("unexpected init result: %v", err)
	}
	data, err := os.ReadFile("pid")
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		if time.Now().After(deadline) {
			syscall.Kill(pid, syscall.SIGKILL)
			t.Fatal("plugin still running after Init error")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
