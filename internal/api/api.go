// Package api exposes read-only service snapshots and Prometheus metrics.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sort"
	"text/tabwriter"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/fmotalleb/the-one/internal/config"
	"github.com/fmotalleb/the-one/internal/supervisor"
)

// Source returns a consistent view of every active service.
type Source func() *supervisor.Snapshot

// Start binds the API before child startup and serves requests asynchronously.
func Start(ctx context.Context, address, version string, source Source) (*http.Server, error) {
	listener, err := new(net.ListenConfig).Listen(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	const headerTimeout = 5 * time.Second
	const writeTimeout = 10 * time.Second
	srv := &http.Server{Handler: handler(version, source), ReadHeaderTimeout: headerTimeout, WriteTimeout: writeTimeout}
	go func() {
		if err := srv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("API server", "error", err)
		}
	}()
	return srv, nil
}

func handler(version string, source Source) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /services", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(source())
	})
	registry := prometheus.NewRegistry()
	registry.MustRegister(&metrics{
		version: version, source: source,
		state: prometheus.NewDesc("the_one_service_state", "Current service state.", []string{"service", "state"}, nil),
		count: prometheus.NewDesc("the_one_service_count", "Services by state.", []string{"state"}, nil),
		info:  prometheus.NewDesc("the_one_engine_info", "Engine build information.", []string{"version"}, nil),
	})
	mux.Handle("GET /metrics", promhttp.HandlerFor(registry, promhttp.HandlerOpts{}))
	return mux
}

type metrics struct {
	version            string
	source             Source
	state, count, info *prometheus.Desc
}

func (m *metrics) Describe(ch chan<- *prometheus.Desc) {
	ch <- m.state
	ch <- m.count
	ch <- m.info
}

func (m *metrics) Collect(ch chan<- prometheus.Metric) {
	ch <- prometheus.MustNewConstMetric(m.info, prometheus.GaugeValue, 1, m.version)
	snap := m.source()
	for _, state := range []string{supervisor.Waiting, supervisor.Starting, supervisor.Running, supervisor.Healthy, supervisor.Backoff, supervisor.Failed, supervisor.Stopping, supervisor.Stopped} {
		count := 0.0
		for name, s := range snap.Services {
			value := 0.0
			if s.State == state {
				count++
				value = 1
			}
			ch <- prometheus.MustNewConstMetric(m.state, prometheus.GaugeValue, value, name, state)
		}
		ch <- prometheus.MustNewConstMetric(m.count, prometheus.GaugeValue, count, state)
	}
}

func live(ctx context.Context, addr string) (*supervisor.Snapshot, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if host == "" || host == "0.0.0.0" {
		host = "127.0.0.1"
	}
	if host == "::" {
		host = "::1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/services", nil)
	if err != nil {
		return nil, err
	}
	const statusTimeout = 3 * time.Second
	client := http.Client{Timeout: statusTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New(resp.Status)
	}
	var snap supervisor.Snapshot
	if err = json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		return nil, err
	}
	return &snap, nil
}

// Status prints a live table or the configured names when the API is unavailable.
func Status(ctx context.Context, cfg *config.Config, out io.Writer) error {
	var snap *supervisor.Snapshot
	if cfg.API.Enabled {
		var err error
		snap, err = live(ctx, cfg.API.Listen)
		if err != nil {
			slog.Warn("live status unavailable", "error", err)
		}
	}
	if snap == nil {
		snap = &supervisor.Snapshot{Services: map[string]supervisor.Status{}}
		for _, name := range cfg.Order {
			snap.Services[name] = supervisor.Status{Type: cfg.Services[name].Type, State: "unknown"}
		}
	}
	names := make([]string, 0, len(snap.Services))
	for name := range snap.Services {
		names = append(names, name)
	}
	sort.Strings(names)
	const tabWidth, padding = 4, 2
	table := tabwriter.NewWriter(out, 0, tabWidth, padding, ' ', 0)
	_, _ = fmt.Fprintln(table, "SERVICE\tTYPE\tSTATE\tPIDS")
	for _, name := range names {
		status := snap.Services[name]
		var pids []int
		for _, inst := range status.Instances {
			if inst.PID != 0 {
				pids = append(pids, inst.PID)
			}
		}
		_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%v\n", name, status.Type, status.State, pids)
	}
	return table.Flush()
}
