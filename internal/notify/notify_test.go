package notify

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fmotalleb/the-one/internal/config"
)

func TestWebhook(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data map[string]string
		if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
			t.Error(err)
		}
		if r.Method != http.MethodPut || r.Header.Get("X-Alert") != "yes" || data["message"] != "failure" || data["subject"] != "the-one: web failed" || data["time"] == "" {
			t.Errorf("%s: %v", r.Method, data)
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	Failure(t.Context(), map[string]config.Contact{"ops": {Webhook: srv.URL, Method: http.MethodPut, Headers: map[string]string{"X-Alert": "yes"}}}, []string{"ops"}, "web", errors.New("failure"))
}

func TestSMTP(t *testing.T) {
	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	captured := make(chan string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		_, _ = fmt.Fprintln(conn, "220 localhost\r")
		input := bufio.NewScanner(conn)
		var body strings.Builder
		for input.Scan() {
			switch input.Text() {
			case "DATA":
				_, _ = fmt.Fprintln(conn, "354 send\r")
				for input.Scan() && input.Text() != "." {
					body.WriteString(input.Text())
				}
				captured <- body.String()
			case "QUIT":
				_, _ = fmt.Fprintln(conn, "221 bye\r")
				return
			}
			_, _ = fmt.Fprintln(conn, "250 ok\r")
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	c := config.Contact{SMTP: listener.Addr().String(), From: "ops@example.com", To: []string{"test@example.com"}}
	if err := email(ctx, c, "subject", "failure"); err != nil {
		t.Fatal(err)
	}
	if b := <-captured; !strings.Contains(b, "Subject: subject") || !strings.Contains(b, "failure") {
		t.Fatal(b)
	}
}
