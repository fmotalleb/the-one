package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/fmotalleb/the-one/internal/render"
)

type loader struct {
	cfg      Config
	visiting map[string]bool
	loaded   map[string]bool
}

// Load resolves includes, expands templates and validates the complete graph.
func Load(ctx context.Context, path string) (*Config, error) {
	l := loader{visiting: map[string]bool{}, loaded: map[string]bool{}}
	l.cfg.Services = make(map[string]*Service)
	l.cfg.Contacts = make(map[string]Contact)
	if !httpAddress(path) {
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		path = abs
	}
	if err := l.load(ctx, path, true); err != nil {
		return nil, err
	}
	if err := l.cfg.build(); err != nil {
		return nil, err
	}
	return &l.cfg, nil
}

func (l *loader) load(ctx context.Context, path string, root bool) error {
	if l.visiting[path] {
		return fmt.Errorf("include cycle at %s", path)
	}
	if l.loaded[path] {
		return nil
	}
	l.visiting[path] = true
	defer delete(l.visiting, path)
	cfg, err := read(ctx, path)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if root {
		l.cfg.Version = cfg.Version
		l.cfg.API = cfg.API
		l.cfg.ShutdownTimeout = cfg.ShutdownTimeout
	} else if cfg.Version != 0 && cfg.Version != l.cfg.Version || cfg.API != (API{}) || cfg.ShutdownTimeout != 0 {
		return fmt.Errorf("%s: included documents must use root version and leave API and shutdown settings to root", path)
	}
	for _, inc := range cfg.Include {
		paths, err := resolve(path, inc)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		for _, file := range paths {
			if err := l.load(ctx, file, false); err != nil {
				return err
			}
		}
	}
	return l.merge(cfg, path)
}

func (l *loader) merge(cfg *Config, path string) error {
	for name, s := range cfg.Services {
		if _, ok := l.cfg.Services[name]; ok {
			return fmt.Errorf("%s: duplicate service %q", path, name)
		}
		l.cfg.Services[name] = s
	}
	for name, c := range cfg.Contacts {
		if _, ok := l.cfg.Contacts[name]; ok {
			return fmt.Errorf("%s: duplicate contact %q", path, name)
		}
		l.cfg.Contacts[name] = c
	}
	l.cfg.Templates = append(l.cfg.Templates, cfg.Templates...)
	l.loaded[path] = true
	return nil
}

func resolve(parent, inc string) ([]string, error) {
	if httpAddress(inc) {
		return []string{inc}, nil
	}
	if httpAddress(parent) {
		base, err := url.Parse(parent)
		if err != nil {
			return nil, err
		}
		u, err := base.Parse(inc)
		if err != nil {
			return nil, err
		}
		if !httpAddress(u.String()) {
			return nil, fmt.Errorf("unsupported include %q", inc)
		}
		return []string{u.String()}, nil
	}
	if !filepath.IsAbs(inc) {
		inc = filepath.Join(filepath.Dir(parent), inc)
	}
	matches, err := filepath.Glob(inc)
	if err != nil {
		return nil, err
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("include %q matched no files", inc)
	}
	return matches, nil
}

func openSource(ctx context.Context, path string) (io.ReadCloser, error) {
	if !httpAddress(path) {
		return os.Open(filepath.Clean(path))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	const fetchTimeout = 15 * time.Second
	client := http.Client{Timeout: fetchTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("HTTP %s", resp.Status)
	}
	return resp.Body, nil
}

func read(ctx context.Context, path string) (*Config, error) {
	source, err := openSource(ctx, path)
	if err != nil {
		return nil, err
	}
	defer source.Close()
	var doc yaml.Node
	dec := yaml.NewDecoder(source)
	if err = dec.Decode(&doc); err != nil {
		return nil, err
	}
	if err = dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, errors.New("expected one YAML document")
	}
	if err = expand(&doc); err != nil {
		return nil, err
	}
	data, err := yaml.Marshal(&doc)
	if err != nil {
		return nil, err
	}
	var cfg Config
	dec = yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err = dec.Decode(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Interpolate scalar strings only, so values containing YAML syntax stay data.
func expand(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode && node.ShortTag() == "!!str" && strings.Contains(node.Value, "{{") {
		value, err := render.Evaluate(node.Value)
		if err != nil {
			return fmt.Errorf("line %d: %w", node.Line, err)
		}
		node.SetString(value)
	}
	for _, child := range node.Content {
		if err := expand(child); err != nil {
			return err
		}
	}
	return nil
}
