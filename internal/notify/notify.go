// Package notify delivers terminal failure alerts within the shutdown budget.
package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/smtp"
	"strings"
	"sync"
	"time"

	"github.com/fmotalleb/the-one/internal/config"
)

// Failure fans out independently so a slow destination cannot delay another.
func Failure(ctx context.Context, contacts map[string]config.Contact, names []string, service string, cause error) {
	subject := "the-one: " + service + " failed"
	message := cause.Error()
	var wg sync.WaitGroup
	for _, name := range names {
		c := contacts[name]
		send := func(kind string, deliver func() error) {
			wg.Go(func() {
				if err := deliver(); err != nil {
					slog.Warn("notification failed", "contact", name, "transport", kind, "error", err)
				}
			})
		}
		if c.Webhook != "" {
			send("webhook", func() error {
				return post(ctx, c.Method, c.Webhook, c.Headers, map[string]any{"subject": subject, "message": message, "time": time.Now().UTC().Format(time.RFC3339)})
			})
		}
		if c.Telegram != "" {
			for _, id := range c.ChatIDs {
				send("telegram", func() error {
					return post(ctx, http.MethodPost, "https://api.telegram.org/bot"+c.Telegram+"/sendMessage", nil, map[string]any{"chat_id": id, "text": subject + "\n" + message})
				})
			}
		}
		if c.SMTP != "" {
			send("smtp", func() error { return email(ctx, c, subject, message) })
		}
	}
	wg.Wait()
}

func post(ctx context.Context, method, url string, headers map[string]string, payload any) error {
	if method == "" {
		method = http.MethodPost
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(data))
	if err != nil {
		return errors.New("invalid notification request")
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return errors.New("notification request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return errors.New(resp.Status)
	}
	return nil
}

func email(ctx context.Context, c config.Contact, subject, message string) error {
	host, _, err := net.SplitHostPort(c.SMTP)
	if err != nil {
		return err
	}
	conn, err := new(net.Dialer).DialContext(ctx, "tcp", c.SMTP)
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer client.Close()
	if ok, _ := client.Extension("STARTTLS"); ok {
		if err = client.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
			return err
		}
	}
	if c.Username != "" {
		if err = client.Auth(smtp.PlainAuth("", c.Username, c.Password, host)); err != nil {
			return err
		}
	}
	if err = client.Mail(c.From); err != nil {
		return err
	}
	for _, to := range c.To {
		if err = client.Rcpt(to); err != nil {
			return err
		}
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	subject = strings.NewReplacer("\r", " ", "\n", " ").Replace(subject)
	if _, err = fmt.Fprintf(w, "From: %s\r\nTo: %s\r\nSubject: %s\r\n\r\n%s\r\n", c.From, strings.Join(c.To, ", "), subject, message); err != nil {
		return err
	}
	if err = w.Close(); err != nil {
		return err
	}
	return client.Quit()
}
