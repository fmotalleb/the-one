package process

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestFastExits(t *testing.T) {
	m := New()
	defer m.Close()
	var children []*Child
	for i := range 48 {
		child, err := m.Start(t.Context(), Spec{Command: []string{"/bin/sh", "-c", "exit 23"}})
		if err != nil {
			t.Fatalf("child %d: %v", i, err)
		}
		children = append(children, child)
	}
	deadline := time.After(5 * time.Second)
	for _, child := range children {
		select {
		case <-child.Done:
			if child.ExitCode != 23 {
				t.Fatalf("exit code: %d", child.ExitCode)
			}
		case <-deadline:
			t.Fatal("missing exit")
		}
	}
}

func TestProcessGroup(t *testing.T) {
	m := New()
	defer m.Close()
	dir := t.TempDir()
	child, err := m.Start(t.Context(), Spec{
		Command: []string{"/bin/sh", "-c", `echo "$VAR"; trap 'exit 42' TERM; echo ready >&2; sleep 60 & wait`},
		Env:     []string{"VAR=hello"}, Dir: dir, Stdout: "out", Stderr: "err",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer child.Signal(syscall.SIGKILL)
	deadline := time.After(3 * time.Second)
	for {
		if b, _ := os.ReadFile(filepath.Join(dir, "err")); string(b) == "ready\n" {
			break
		}
		select {
		case <-deadline:
			t.Fatal("child failed to start")
		case <-time.After(time.Millisecond):
		}
	}
	child.Signal(syscall.SIGTERM)
	select {
	case <-child.Done:
		if child.ExitCode != 42 {
			t.Fatal(child.ExitCode)
		}
	case <-deadline:
		t.Fatal("group did not stop")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "out")); string(b) != "hello\n" {
		t.Fatal(string(b))
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = m.Start(ctx, Spec{Command: []string{"false"}}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
