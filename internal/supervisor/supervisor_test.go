package supervisor

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fmotalleb/the-one/internal/config"
)

func setup(t *testing.T, yaml string) (*Manager, string) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(file, []byte("version: 1\nshutdown_timeout: 400ms\nservices:\n"+yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(t.Context(), file)
	if err != nil {
		t.Fatal(err)
	}
	for _, svc := range cfg.Services {
		svc.WorkingDir = dir
	}
	env, err := cfg.Prepare(true)
	if err != nil {
		t.Fatal(err)
	}
	return New(cfg, env), dir
}

func start(t *testing.T, m *Manager) (context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx, nil) }()
	return cancel, done
}

func read(dir, name string) string {
	b, _ := fs.ReadFile(os.DirFS(dir), name)
	return string(b)
}

func waitFor(t *testing.T, dir string, n int) {
	const name = "log"
	t.Helper()
	deadline := time.After(3 * time.Second)
	for strings.Count(read(dir, name), "\n") < n {
		select {
		case <-deadline:
			t.Fatalf("waiting for %d lines of %s: got %q", n, name, read(dir, name))
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func TestDiamond(t *testing.T) {
	m, dir := setup(t, `  root:
    type: one-shot
    command: [/bin/sh, -c, "sleep .03; echo root >> log"]
  a:
    type: one-shot
    requires: [root]
    command: [/bin/sh, -c, "sleep .05; echo a >> log"]
  b:
    type: one-shot
    requires: [root]
    instances: 2
    command: [/bin/sh, -c, "echo b >> log"]
  leaf:
    type: one-shot
    requires: [a,b]
    command: [/bin/sh, -c, "echo leaf >> log"]
`)
	cancel, done := start(t, m)
	waitFor(t, dir, 5)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got := read(dir, "log")
	if !strings.HasPrefix(got, "root\n") || !strings.HasSuffix(got, "leaf\n") || strings.Count(got, "leaf") != 1 {
		t.Fatalf("order: %q", got)
	}
}

func TestRetryOnlyFailedShotInstance(t *testing.T) {
	m, dir := setup(t, `  setup:
    type: one-shot
    instances: 2
    restart: {count: 1, delay: 10ms}
    command: [/bin/sh, -c, "echo try >> log; if mkdir first 2>/dev/null; then sleep .05; exit 1; fi; echo ok >> log"]
  leaf:
    type: one-shot
    requires: [setup]
    command: [/bin/sh, -c, "echo done >> log"]
`)
	cancel, done := start(t, m)
	waitFor(t, dir, 6)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got := read(dir, "log")
	if strings.Count(got, "try") != 3 || strings.Count(got, "ok") != 2 || !strings.HasSuffix(got, "done\n") {
		t.Fatal(got)
	}
}

func TestRetryExhaustion(t *testing.T) {
	for _, failure := range []string{
		`    type: one-shot
    command: [/bin/sh, -c, "echo try >> tries; exit 1"]`,
		`    command: [/bin/sh, -c, "echo try >> tries; exec sleep 60"]
    health_check:
      type: cmd
      command: [/bin/sh, -c, "sleep .05; exit 1"]
      attempts: 1`,
		`    type: one-shot
    command: [/bin/sh, -c, "echo try >> tries; exec sleep 60"]
    timeout: 100ms`,
	} {
		m, dir := setup(t, "  bad:\n"+failure+`
    restart: {count: 2, delay: 5ms}
  dependent:
    requires: [bad]
    command: [/bin/sh, -c, "echo broken > broken"]
`)
		_, done := start(t, m)
		if err := <-done; err == nil || !strings.Contains(err.Error(), "bad instance 0 exhausted 2 retries") {
			t.Fatalf("failed policy: %v", err)
		}
		if read(dir, "broken") != "" || read(dir, "tries") != strings.Repeat("try\n", 3) {
			t.Fatal(read(dir, "tries"), read(dir, "broken"))
		}
	}
}

func TestMultiShotRecovery(t *testing.T) {
	m, dir := setup(t, `  server:
    command: [/bin/sh, -c, "echo up >> count; if [ $(wc -l <count) -lt 4 ]; then sleep .03; else exec sleep 60; fi"]
    restart: {delay: 5ms}
  task:
    type: multi-shot
    requires: [server]
    command: [/bin/sh, -c, "echo start >> log; sleep .35; echo end >> log"]
`)
	cancel, done := start(t, m)
	waitFor(t, dir, 4)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := read(dir, "log"); got != "start\nend\nstart\nend\n" {
		t.Fatal(got)
	}
}

func TestProbes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ready")) }))
	defer srv.Close()
	m, dir := setup(t, fmt.Sprintf(`  web:
    command: [sleep, "60"]
    health_check: {type: http, address: "%s", output_matcher: "ready"}
  tcp:
    command: [sleep, "60"]
    health_check: {type: tcp, address: "%s"}
  cmd:
    command: [sleep, "60"]
    health_check: {type: cmd, command: [/bin/sh, -c, "echo yes; exit 3"], ok_exit_codes: [3], output_matcher: "yes"}
  leaf:
    type: one-shot
    requires: [web, tcp, cmd]
    command: [/bin/sh, -c, "echo done > log"]
`, srv.URL, srv.Listener.Addr()))
	cancel, done := start(t, m)
	waitFor(t, dir, 1)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestCancellation(t *testing.T) {
	m, dir := setup(t, `  probe:
    command: [sleep, "60"]
    health_check: {type: cmd, command: [/bin/sh, -c, "echo probe >> log; exec sleep 60"]}
  retry:
    command: [/bin/sh, -c, "echo retry >> log; exit 2"]
    restart: {delay: 10s}
`)
	cancel, done := start(t, m)
	waitFor(t, dir, 2)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown blocked")
	}
}

func TestSlowNotificationDoesNotMaskFailure(t *testing.T) {
	release := make(chan struct{})
	called := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		called <- struct{}{}
		<-release
	}))
	defer srv.Close()
	defer close(release)
	m, _ := setup(t, `  fail:
    command: [/bin/sh, -c, "exit 4"]
    restart: {count: 0}
`)
	m.cfg.Contacts["ops"] = config.Contact{Webhook: srv.URL}
	m.cfg.Services["fail"].Notify = []string{"ops"}
	_, done := start(t, m)
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "exit code 4") {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("notification blocked exit")
	}
	if len(called) != 1 || m.Snapshot().Services["fail"].State != Failed {
		t.Fatal("failure not reported")
	}
}

func TestBackoff(t *testing.T) {
	var slot instance
	for _, n := range []int{1, 1, 2, 3, 5, 8, 13, 16, 16, 16} {
		if d := slot.nextDelay(config.Restart{Delay: time.Second, MaxDelay: 16 * time.Second}); d != time.Duration(n)*time.Second {
			t.Fatal(d, n)
		}
	}
}
