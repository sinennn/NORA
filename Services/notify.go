package Services

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

type AlertKind int

const (
	AlertDown AlertKind = iota
	AlertStillDown
	AlertUp
	AlertTest
)

type Alert struct {
	Kind    AlertKind
	Monitor Monitor
	Reason  string
	Since   time.Time // when the outage began
	At      time.Time
}

func (a Alert) Headline() string {
	name := oneLine(a.Monitor.Name)
	switch a.Kind {
	case AlertDown:
		return "🔴 " + name + " is DOWN"
	case AlertStillDown:
		return "🔴 " + name + " is STILL DOWN after " + a.outage()
	case AlertUp:
		return "🟢 " + name + " is back UP after " + a.outage()
	default:
		return "🔔 NORA test alert"
	}
}

func (a Alert) Details() string {
	const layout = "2 Jan 2006 15:04:05 MST"
	switch a.Kind {
	case AlertUp:
		return fmt.Sprintf("%s went down at %s and recovered at %s", a.Monitor.URL, a.Since.Format(layout), a.At.Format(layout))
	case AlertTest:
		return "If you can read this, alerts reach you here. Sent at " + a.At.Format(layout)
	default:
		return fmt.Sprintf("%s | %s | down since %s", truncate(oneLine(a.Reason), 400), a.Monitor.URL, a.Since.Format(layout))
	}
}

func (a Alert) Text() string {
	return a.Headline() + "\n\n" + strings.ReplaceAll(a.Details(), " | ", "\n")
}

func (a Alert) outage() string { return a.At.Sub(a.Since).Round(time.Second).String() }

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func truncate(s string, max int) string {
	if r := []rune(s); len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}

type Channel interface {
	Name() string
	Send(ctx context.Context, a Alert) error
}

type Notifier struct {
	Channels []Channel
	retries  []time.Duration
	pending  sync.WaitGroup
}

func NewNotifier(channels []Channel) *Notifier {
	return &Notifier{Channels: channels, retries: []time.Duration{
		2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second,
		time.Minute, 2 * time.Minute, 5 * time.Minute,
	}}
}

const sendTimeout = 20 * time.Second

func (n *Notifier) Send(a Alert) {
	for _, ch := range n.Channels {
		n.pending.Add(1)
		go func() {
			defer n.pending.Done()
			for attempt := 0; ; attempt++ {
				err := sendOnce(ch, a)
				if err == nil {
					log.Printf("sent to %s: %s", ch.Name(), a.Headline())
					return
				}
				if attempt == len(n.retries) {
					log.Printf("GAVE UP sending to %s: %s: %v", ch.Name(), a.Headline(), err)
					return
				}
				log.Printf("could not send to %s, retrying in %s: %v", ch.Name(), n.retries[attempt], err)
				time.Sleep(n.retries[attempt])
			}
		}()
	}
}

func (n *Notifier) SendNow(a Alert) error {
	errs := make([]error, len(n.Channels))
	var wg sync.WaitGroup
	for i, ch := range n.Channels {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := sendOnce(ch, a); err != nil {
				errs[i] = fmt.Errorf("%s: %w", ch.Name(), err)
			}
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (n *Notifier) Wait(max time.Duration) {
	done := make(chan struct{})
	go func() { n.pending.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(max):
		log.Println("stopping with alerts still unsent")
	}
}

func sendOnce(ch Channel, a Alert) error {
	ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
	defer cancel()
	return ch.Send(ctx, a)
}

func ChannelsFromEnv() ([]Channel, error) {
	var channels []Channel

	if to := splitList(os.Getenv("ALERT_EMAILS")); len(to) > 0 {
		if err := requireEnv("ALERT_EMAILS", "SMTP_HOST", "SMTP_FROM"); err != nil {
			return nil, err
		}
		from, err := mail.ParseAddress(os.Getenv("SMTP_FROM"))
		if err != nil {
			return nil, fmt.Errorf("SMTP_FROM: %w", err)
		}
		for _, raw := range to {
			addr, err := mail.ParseAddress(raw)
			if err != nil {
				return nil, fmt.Errorf("ALERT_EMAILS: %q: %w", raw, err)
			}
			channels = append(channels, &Email{
				Host: os.Getenv("SMTP_HOST"), Port: envOr("SMTP_PORT", "587"),
				Username: os.Getenv("SMTP_USERNAME"), Password: os.Getenv("SMTP_PASSWORD"),
				From: from, To: addr,
			})
		}
	}

	if to := splitList(os.Getenv("ALERT_WHATSAPP")); len(to) > 0 {
		if err := requireEnv("ALERT_WHATSAPP", "WHATSAPP_TOKEN", "WHATSAPP_PHONE_NUMBER_ID"); err != nil {
			return nil, err
		}
		for _, number := range to {
			channels = append(channels, &WhatsApp{
				BaseURL:       envOr("WHATSAPP_API_URL", "https://graph.facebook.com/v27.0"),
				Token:         os.Getenv("WHATSAPP_TOKEN"),
				PhoneNumberID: os.Getenv("WHATSAPP_PHONE_NUMBER_ID"),
				Template:      envOr("WHATSAPP_TEMPLATE", "nora_alert"),
				Language:      envOr("WHATSAPP_TEMPLATE_LANGUAGE", "en"),
				To:            number,
			})
		}
	}

	if to := splitList(os.Getenv("ALERT_TELEGRAM")); len(to) > 0 {
		if err := requireEnv("ALERT_TELEGRAM", "TELEGRAM_BOT_TOKEN"); err != nil {
			return nil, err
		}
		for _, chat := range to {
			channels = append(channels, &Telegram{
				BaseURL: envOr("TELEGRAM_API_URL", "https://api.telegram.org"),
				Token:   os.Getenv("TELEGRAM_BOT_TOKEN"),
				ChatID:  chat,
			})
		}
	}

	for i, webhook := range splitList(os.Getenv("ALERT_DISCORD")) {
		u, err := url.Parse(webhook)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return nil, fmt.Errorf("ALERT_DISCORD: entry %d is not an https webhook URL", i+1)
		}
		channels = append(channels, &Discord{WebhookURL: webhook, Number: i + 1})
	}
	return channels, nil
}

func requireEnv(because string, names ...string) error {
	for _, name := range names {
		if os.Getenv(name) == "" {
			return fmt.Errorf("%s is set, so %s is required too", because, name)
		}
	}
	return nil
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

type Email struct {
	Host, Port, Username, Password string
	From, To                       *mail.Address
}

func (e *Email) Name() string { return "email " + e.To.Address }

func (e *Email) Send(ctx context.Context, a Alert) error {
	addr := net.JoinHostPort(e.Host, e.Port)
	tlsConfig := &tls.Config{ServerName: e.Host}

	var conn net.Conn
	var err error
	if e.Port == "465" {
		conn, err = (&tls.Dialer{Config: tlsConfig}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return err
	}
	defer conn.Close()
	// net/smtp ignores contexts; without this a silent server hangs the alert forever.
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return err
		}
	}

	c, err := smtp.NewClient(conn, e.Host)
	if err != nil {
		return err
	}
	if e.Port != "465" {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(tlsConfig); err != nil {
				return err
			}
		}
	}
	if e.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", e.Username, e.Password, e.Host)); err != nil {
			return err
		}
	}
	if err := c.Mail(e.From.Address); err != nil {
		return err
	}
	if err := c.Rcpt(e.To.Address); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(e.message(a)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	// Already accepted: a failed goodbye must not cause a duplicate.
	_ = c.Quit()
	return nil
}

func (e *Email) message(a Alert) []byte {
	_, domain, _ := strings.Cut(e.From.Address, "@")
	var b bytes.Buffer
	fmt.Fprintf(&b, "From: %s\r\nTo: %s\r\n", e.From, e.To)
	fmt.Fprintf(&b, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", a.Headline()))
	fmt.Fprintf(&b, "Date: %s\r\nMessage-ID: <%s@%s>\r\n", a.At.Format(time.RFC1123Z), rand.Text(), domain)
	b.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: base64\r\n\r\n")
	body := base64.StdEncoding.EncodeToString([]byte(a.Text() + "\n"))
	for len(body) > 76 {
		b.WriteString(body[:76] + "\r\n")
		body = body[76:]
	}
	b.WriteString(body + "\r\n")
	return b.Bytes()
}

// Uses an approved template: WhatsApp drops free-form messages to anyone who
// hasn't written to the sender in the last 24 hours.
type WhatsApp struct {
	BaseURL, Token, PhoneNumberID, Template, Language, To string
}

func (w *WhatsApp) Name() string { return "whatsapp " + w.To }

func (w *WhatsApp) Send(ctx context.Context, a Alert) error {
	return postJSON(ctx, w.BaseURL+"/"+w.PhoneNumberID+"/messages", w.Token, map[string]any{
		"messaging_product": "whatsapp",
		"recipient_type":    "individual",
		"to":                w.To,
		"type":              "template",
		"template": map[string]any{
			"name":     w.Template,
			"language": map[string]string{"code": w.Language},
			"components": []any{map[string]any{
				"type": "body",
				// Meta rejects parameters with line breaks.
				"parameters": []any{
					map[string]string{"type": "text", "text": a.Headline()},
					map[string]string{"type": "text", "text": a.Details()},
				},
			}},
		},
	})
}

type Telegram struct {
	BaseURL, Token, ChatID string
}

func (t *Telegram) Name() string { return "telegram " + t.ChatID }

func (t *Telegram) Send(ctx context.Context, a Alert) error {
	return postJSON(ctx, t.BaseURL+"/bot"+t.Token+"/sendMessage", "", map[string]any{
		"chat_id":              t.ChatID,
		"text":                 a.Text(),
		"link_preview_options": map[string]bool{"is_disabled": true},
	})
}

type Discord struct {
	WebhookURL string
	Number     int
}

// The URL is a secret, so logs get a number instead.
func (d *Discord) Name() string { return fmt.Sprintf("discord webhook %d", d.Number) }

func (d *Discord) Send(ctx context.Context, a Alert) error {
	const suppressEmbeds = 1 << 2
	return postJSON(ctx, d.WebhookURL, "", map[string]any{
		"content": truncate(a.Text(), 1900),
		"flags":   suppressEmbeds,
		// A monitor's name or error must not be able to ping @everyone.
		"allowed_mentions": map[string]any{"parse": []string{}},
	})
}

func postJSON(ctx context.Context, endpoint, bearer string, body any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return errors.New("invalid API address or token")
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		// url.Error prints the address, and Telegram's and Discord's contain a secret.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			return urlErr.Err
		}
		return err
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, oneLine(string(answer)))
	}
	return nil
}
