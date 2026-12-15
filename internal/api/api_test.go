package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fmotalleb/the-one/internal/config"
	"github.com/fmotalleb/the-one/internal/supervisor"
)

func TestStatusAndMetrics(t *testing.T) {
	const serviceName = "web"
	snap := &supervisor.Snapshot{Count: 1, Services: map[string]supervisor.Status{
		serviceName: {Name: serviceName, State: supervisor.Healthy, Type: config.Normal, Instances: []supervisor.InstanceStatus{{PID: 42, State: supervisor.Healthy}}},
	}}
	mux := handler("test", func() *supervisor.Snapshot { return snap })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	cfg := &config.Config{API: config.API{Enabled: true, Listen: srv.Listener.Addr().String()}, Order: []string{serviceName}, Services: map[string]*config.Service{serviceName: {Type: config.Normal}}}
	var out bytes.Buffer
	if err := Status(t.Context(), cfg, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "healthy") || !strings.Contains(out.String(), "[42]") {
		t.Fatal(out.String())
	}
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	for _, metric := range []string{`the_one_service_state{service="web",state="healthy"} 1`, `the_one_service_count{state="healthy"} 1`, `the_one_engine_info{version="test"} 1`} {
		if !strings.Contains(response.Body.String(), metric) {
			t.Errorf("missing metric %s", metric)
		}
	}
	response = httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/services", nil))
	var got supervisor.Snapshot
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || got.Count != 1 || got.Services[serviceName].State != "healthy" {
		t.Fatal(got, err)
	}
	srv.Close()
	out.Reset()
	if err := Status(t.Context(), cfg, &out); err != nil || !strings.Contains(out.String(), "unknown") {
		t.Fatal(err, out.String())
	}
}
