// Package config loads the service graph and resolves boot-time inputs.
package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/fmotalleb/the-one/internal/render"
)

const (
	Normal    = "normal"
	OneShot   = "one-shot"
	MultiShot = "multi-shot"
)

type Config struct {
	Version         int
	Include         []string
	Services        map[string]*Service
	Templates       []render.Directory
	Contacts        map[string]Contact
	API             API
	ShutdownTimeout time.Duration `yaml:"shutdown_timeout"`
	// Order contains just the enabled services needed at runtime, parents first.
	Order []string `yaml:"-"`
}

type API struct {
	Enabled bool
	Listen  string
}

type Contact struct {
	Webhook  string
	Method   string
	Headers  map[string]string
	Telegram string
	ChatIDs  []int64 `yaml:"chat_ids"`
	SMTP     string
	Username string
	Password string
	From     string
	To       []string
}

type Service struct {
	Type        string
	Command     []string
	Enabled     *bool
	Lazy        bool
	Requires    []string
	Instances   int
	WorkingDir  string   `yaml:"working_dir"`
	InheritEnv  bool     `yaml:"inherit_env"`
	EnvFiles    []string `yaml:"env_files"`
	Env         map[string]string
	Stdout      string
	Stderr      string
	Timeout     time.Duration
	Restart     Restart
	HealthCheck *Probe `yaml:"health_check"`
	Notify      []string
}

type Restart struct {
	Count    *int
	Delay    time.Duration
	MaxDelay time.Duration `yaml:"max_delay"`
}

type Probe struct {
	Type          string
	Address       string
	Command       []string
	Interval      time.Duration
	Timeout       time.Duration
	Attempts      int
	OutputMatcher string         `yaml:"output_matcher"`
	OKExitCodes   []int          `yaml:"ok_exit_codes"`
	Pattern       *regexp.Regexp `yaml:"-"`
}

func (s *Service) Active() bool { return s.Enabled == nil || *s.Enabled }

func (s *Service) defaults() error {
	if len(s.Command) == 0 || s.Command[0] == "" {
		return fmt.Errorf("command must contain an executable")
	}
	if s.Type == "" {
		s.Type = Normal
	}
	if s.Type == "single-shot" {
		s.Type = OneShot
	}
	if s.Type != Normal && s.Type != OneShot && s.Type != MultiShot {
		return fmt.Errorf("unknown type %q", s.Type)
	}
	if s.Instances == 0 {
		s.Instances = 1
	}
	if s.Instances < 1 || s.Timeout < 0 {
		return fmt.Errorf("invalid instances or timeout")
	}
	r := &s.Restart
	if r.Count == nil && s.Type != Normal {
		count := 3
		r.Count = &count
	}
	if r.Delay == 0 {
		r.Delay = time.Second
	}
	if r.MaxDelay == 0 {
		r.MaxDelay = 16 * time.Second
	}
	if r.Count != nil && *r.Count < 0 || r.Delay < 0 || r.MaxDelay < r.Delay {
		return fmt.Errorf("invalid restart settings")
	}
	for k, v := range s.Env {
		if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, 0) {
			return fmt.Errorf("invalid environment entry %q", k)
		}
	}
	if s.HealthCheck != nil {
		if s.Type != Normal {
			return fmt.Errorf("health_check requires a normal service")
		}
		return s.HealthCheck.validate()
	}
	return nil
}

func (p *Probe) validate() error {
	if p.Interval == 0 {
		p.Interval = time.Second
	}
	if p.Timeout == 0 {
		p.Timeout = 30 * time.Second
	}
	if p.Attempts == 0 {
		p.Attempts = 30
	}
	if p.Attempts < 1 || p.Interval < 0 || p.Timeout < 0 {
		return fmt.Errorf("invalid health_check timing")
	}
	switch p.Type {
	case "http":
		if !httpAddress(p.Address) {
			return fmt.Errorf("invalid HTTP health_check address")
		}
	case "tcp":
		if _, _, err := net.SplitHostPort(p.Address); err != nil {
			return err
		}
	case "cmd":
		if len(p.Command) == 0 || p.Command[0] == "" {
			return fmt.Errorf("health_check command required")
		}
		if len(p.OKExitCodes) == 0 {
			p.OKExitCodes = []int{0}
		}
	default:
		return fmt.Errorf("unknown health_check type %q", p.Type)
	}
	if p.OutputMatcher != "" {
		re, err := regexp.Compile(p.OutputMatcher)
		if err != nil {
			return err
		}
		p.Pattern = re
	}
	return nil
}

func httpAddress(addr string) bool {
	u, err := url.Parse(addr)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func (c *Config) build() error {
	if c.Version != 1 {
		return fmt.Errorf("expected version: 1")
	}
	if c.ShutdownTimeout == 0 {
		c.ShutdownTimeout = 30 * time.Second
	}
	if c.ShutdownTimeout < 0 {
		return fmt.Errorf("negative shutdown_timeout")
	}
	if c.API.Listen == "" {
		c.API.Listen = "127.0.0.1:9700"
	}
	if _, _, err := net.SplitHostPort(c.API.Listen); err != nil {
		return err
	}
	for name, contact := range c.Contacts {
		if err := contact.validate(); err != nil {
			return fmt.Errorf("contact %q: %w", name, err)
		}
	}
	var names []string
	for name, s := range c.Services {
		if name == "" || s == nil {
			return fmt.Errorf("invalid service %q", name)
		}
		if !s.Active() {
			continue
		}
		if err := s.defaults(); err != nil {
			return fmt.Errorf("service %q: %w", name, err)
		}
		for _, key := range s.Notify {
			if _, ok := c.Contacts[key]; !ok {
				return fmt.Errorf("%s: unknown contact %q", name, key)
			}
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return c.graph(names)
}

func (c Contact) validate() error {
	if c.Webhook == "" && c.Telegram == "" && c.SMTP == "" {
		return fmt.Errorf("missing notification transport")
	}
	if c.Webhook != "" && !httpAddress(c.Webhook) {
		return fmt.Errorf("invalid webhook")
	}
	if c.Telegram != "" && len(c.ChatIDs) == 0 {
		return fmt.Errorf("missing chat_ids")
	}
	if c.SMTP != "" {
		if _, _, err := net.SplitHostPort(c.SMTP); err != nil {
			return err
		}
		if c.From == "" || len(c.To) == 0 {
			return fmt.Errorf("missing SMTP sender or recipients")
		}
	}
	return nil
}

func (c *Config) graph(names []string) error {
	visiting := map[string]bool{}
	seen := map[string]bool{}
	var visit func(string) error
	visit = func(name string) error {
		if visiting[name] {
			return fmt.Errorf("dependency cycle at %s", name)
		}
		if seen[name] {
			return nil
		}
		s := c.Services[name]
		visiting[name] = true
		for _, parent := range s.Requires {
			if p := c.Services[parent]; p == nil || !p.Active() {
				return fmt.Errorf("%s requires missing or disabled service %q", name, parent)
			}
			if err := visit(parent); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		delete(visiting, name)
		seen[name] = true
		c.Order = append(c.Order, name)
		return nil
	}
	for _, name := range names {
		if !c.Services[name].Lazy {
			if err := visit(name); err != nil {
				return err
			}
		}
	}
	if len(c.Order) == 0 {
		return fmt.Errorf("no active services")
	}
	active := len(c.Order)
	for _, name := range names {
		if err := visit(name); err != nil {
			return err
		}
	}
	c.Order = c.Order[:active]
	return nil
}

// Prepare resolves the environment once for every instance and probe.
func (c *Config) Prepare(dryRun bool) (map[string][]string, error) {
	generated, err := render.Prepare(c.Templates, dryRun)
	if err != nil {
		return nil, err
	}
	envs := make(map[string][]string)
	for _, name := range c.Order {
		svc := c.Services[name]
		envs[name], err = svc.environment(generated)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	return envs, nil
}

func (s *Service) environment(generated map[string]string) ([]string, error) {
	env := []string{}
	if s.InheritEnv {
		env = os.Environ()
	}
	for _, file := range s.EnvFiles {
		if !filepath.IsAbs(file) {
			file = filepath.Join(s.WorkingDir, file)
		}
		content, ok := generated[file]
		if !ok {
			data, err := os.ReadFile(file)
			if err != nil {
				return nil, err
			}
			content = string(data)
		}
		for i, line := range strings.Split(content, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			key, _, found := strings.Cut(line, "=")
			if !found || key == "" || strings.ContainsAny(key, " \t") || strings.ContainsRune(line, 0) {
				return nil, fmt.Errorf("%s:%d: expected KEY=value", file, i+1)
			}
			env = append(env, line)
		}
	}
	for k, v := range s.Env {
		env = append(env, k+"="+v)
	}
	// os.StartProcess preserves duplicates. Keep only the last value of each key.
	seen := map[string]bool{}
	result := []string{}
	for i := len(env) - 1; i >= 0; i-- {
		k, _, _ := strings.Cut(env[i], "=")
		if !seen[k] {
			seen[k] = true
			result = append(result, env[i])
		}
	}
	return result, nil
}
