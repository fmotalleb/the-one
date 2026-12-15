package config

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadAndPrepare(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("VALUE", "some: value")
	writeFile(t, "service.yml", `services:
  root: {command: [root], lazy: true}
  migration: {command: [db], type: single-shot, lazy: true, requires: [root]}
  unused: {command: [unused], lazy: true}
  disabled: {enabled: false}
`)
	writeFile(t, "config.yaml", `version: 1
include: ["*.yml"]
templates:
  - {source: input, destination: output}
services:
  api:
    command: [server, '{{ env "VALUE" }}']
    requires: [migration]
    env_files: [output/app.env]
    env: {MODE: production}
    restart: {count: 0, delay: 100ms}
`)
	if err := os.Mkdir("input", 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, "input/app.env.template", `MODE=test
VALUE={{ env "VALUE" | b64enc | b64dec }}
`)
	cfg, err := Load(t.Context(), "config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	api := cfg.Services["api"]
	if !slices.Equal(cfg.Order, []string{"root", "migration", "api"}) || api.Command[1] != "some: value" || *api.Restart.Count != 0 || *cfg.Services["migration"].Restart.Count != 3 {
		t.Fatal(cfg.Order, api)
	}
	env, err := cfg.Prepare(true)
	if err != nil || !slices.Contains(env["api"], "MODE=production") || !slices.Contains(env["api"], "VALUE=some: value") || len(env["api"]) != 2 {
		t.Fatal(env, err)
	}
	if _, err = os.Stat("output"); !os.IsNotExist(err) {
		t.Fatal("validation wrote templates")
	}
	if _, err = cfg.Prepare(false); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat("output/app.env"); err != nil {
		t.Fatal(err)
	}
}

func TestInvalidConfig(t *testing.T) {
	t.Chdir(t.TempDir())
	writeFile(t, "child.yaml", "services: {a: {command: [test]}}")
	for input, want := range map[string]string{
		"include: [nope]":     "matched no files",
		"include: [cfg.yaml]": "include cycle",
		"include: [child.yaml]\nservices: {a: {command: [test]}}":                              "duplicate service",
		"services: {a: {command: [test], requires: [b]}}":                                      "b",
		"services: {a: {command: [test], requires: [b]}, b: {command: [test], requires: [a]}}": "cycle",
		"services: {a: {command: [test], wrong: foo}}":                                         "wrong",
		"services: {a: {command: [test], env_files: [bad.env]}}":                               "KEY=value",
		"templates: [{source: missing, destination: out}]\nservices: {a: {command: [test]}}":   "missing",
	} {
		writeFile(t, "bad.env", "BAD")
		writeFile(t, "cfg.yaml", "version: 1\n"+input)
		cfg, err := Load(t.Context(), "cfg.yaml")
		if err == nil {
			_, err = cfg.Prepare(true)
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: wanted %s, got %v", input, want, err)
		}
	}
}

func TestRemoteInclude(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dir/config.yaml" {
			_, _ = w.Write([]byte("version: 1\ninclude: [child.yaml]"))
			return
		}
		if r.URL.Path != "/dir/child.yaml" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("services: {api: {command: [test]}}"))
	}))
	defer srv.Close()
	if _, err := Load(t.Context(), srv.URL+filepath.ToSlash("/dir/config.yaml")); err != nil {
		t.Fatal(err)
	}
}
