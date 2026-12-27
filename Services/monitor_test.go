package Services

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeChannel struct {
	mu       sync.Mutex
	failures int
	got      []Alert
}

func (f *fakeChannel) Name() string { return "fake" }
func (f *fakeChannel) Send(_ context.Context, a Alert) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failures > 0 {
		f.failures--
		return errors.New("provider down")
	}
	f.got = append(f.got, a)
	return nil
}

func newTestService(t *testing.T, statePath string) (*MonitorService, *fakeChannel) {
	t.Helper()
	ch := &fakeChannel{}
	ms := NewMonitorService(NewNotifier([]Channel{ch}), statePath, 0)
	ms.confirmGap = time.Millisecond
	ms.online = func(context.Context) bool { return true }
	return ms, ch
}

func (f *fakeChannel) kinds(ms *MonitorService) []AlertKind {
	ms.Notifier.pending.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	kinds := []AlertKind{}
	for _, a := range f.got {
		kinds = append(kinds, a.Kind)
	}
	return kinds
}

func expect(t *testing.T, got []AlertKind, want ...AlertKind) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("alerts = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("alerts = %v, want %v", got, want)
		}
	}
}

func site(t *testing.T) (Monitor, *atomic.Int32) {
	t.Helper()
	var status atomic.Int32
	status.Store(200)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(status.Load()))
	}))
	t.Cleanup(srv.Close)
	m := Monitor{ID: "file:site", Name: "site", URL: srv.URL}
	if err := m.normalize(); err != nil {
		t.Fatal(err)
	}
	return m, &status
}

func TestAlertsOncePerChange(t *testing.T) {
	ms, ch := newTestService(t, "")
	m, status := site(t)
	ctx := context.Background()

	ms.runOnce(ctx, m)
	expect(t, ch.kinds(ms))
	status.Store(500)
	ms.runOnce(ctx, m)
	ms.runOnce(ctx, m)
	expect(t, ch.kinds(ms), AlertDown)
	status.Store(200)
	ms.runOnce(ctx, m)
	ms.runOnce(ctx, m)
	expect(t, ch.kinds(ms), AlertDown, AlertUp)
}

func TestAlreadyDownAtStartupAlerts(t *testing.T) {
	ms, ch := newTestService(t, "")
	m, status := site(t)
	status.Store(503)
	ms.runOnce(context.Background(), m)
	expect(t, ch.kinds(ms), AlertDown)
}

func TestBlipIsIgnored(t *testing.T) {
	ms, ch := newTestService(t, "")
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 2 {
			w.WriteHeader(502)
		}
	}))
	defer srv.Close()
	m := Monitor{ID: "file:x", Name: "x", URL: srv.URL}
	_ = m.normalize()
	for range 3 {
		ms.runOnce(context.Background(), m)
	}
	expect(t, ch.kinds(ms))
}

func TestReminder(t *testing.T) {
	ms, ch := newTestService(t, "")
	ms.RemindEvery = 20 * time.Millisecond
	m, status := site(t)
	status.Store(500)
	ms.runOnce(context.Background(), m)
	ms.runOnce(context.Background(), m)
	expect(t, ch.kinds(ms), AlertDown)
	time.Sleep(30 * time.Millisecond)
	ms.runOnce(context.Background(), m)
	expect(t, ch.kinds(ms), AlertDown, AlertStillDown)
}

func TestNoraOfflineIsNotAnOutage(t *testing.T) {
	ms, ch := newTestService(t, "")
	m := Monitor{ID: "file:x", Name: "x", URL: "http://127.0.0.1:1"}
	_ = m.normalize()

	ms.online = func(context.Context) bool { return false }
	ms.runOnce(context.Background(), m)
	expect(t, ch.kinds(ms))
	ms.online = func(context.Context) bool { return true }
	ms.runOnce(context.Background(), m)
	expect(t, ch.kinds(ms), AlertDown)
}

func TestErrorResponseNeedsNoOnlineCheck(t *testing.T) {
	ms, ch := newTestService(t, "")
	ms.online = func(context.Context) bool { return false }
	m, status := site(t)
	status.Store(500)
	ms.runOnce(context.Background(), m)
	expect(t, ch.kinds(ms), AlertDown)
}

func TestStateSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	m, status := site(t)
	status.Store(500)
	before, ch := newTestService(t, path)
	before.runOnce(context.Background(), m)
	expect(t, ch.kinds(before), AlertDown)

	after, ch := newTestService(t, path)
	after.runOnce(context.Background(), m)
	expect(t, ch.kinds(after))
	status.Store(200)
	after.runOnce(context.Background(), m)
	expect(t, ch.kinds(after), AlertUp)
}

func TestSyncStartsRestartsAndStops(t *testing.T) {
	ms, _ := newTestService(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m, _ := site(t)
	other := m
	other.ID = "site:1"

	ms.Sync(ctx, "file:", []Monitor{m})
	ms.Sync(ctx, "site:", []Monitor{other})
	if len(ms.running) != 2 {
		t.Fatalf("running = %d, want 2", len(ms.running))
	}
	ms.Sync(ctx, "site:", nil)
	if _, ok := ms.running[m.ID]; !ok || len(ms.running) != 1 {
		t.Fatal("removing a site must not touch the file's monitors")
	}
}

func TestCheckJudgesResponses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/key":
			if r.Header.Get("X-API-Key") == "" {
				w.WriteHeader(500)
				return
			}
			w.WriteHeader(401)
			_, _ = io.WriteString(w, `{"code":"invalid_api_key"}`)
		case "/redirect":
			http.Redirect(w, r, "/broken", http.StatusFound)
		case "/slow":
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		default:
			w.WriteHeader(500)
		}
	}))
	defer srv.Close()
	tls := httptest.NewTLSServer(http.NotFoundHandler())
	defer tls.Close()

	tests := []struct {
		name string
		m    Monitor
		ok   bool
	}{
		{"expected status and text", Monitor{URL: srv.URL + "/key", Headers: map[string]string{"X-API-Key": "x"}, ExpectStatus: []int{401}, Contains: "invalid_api_key"}, true},
		{"wrong text", Monitor{URL: srv.URL + "/key", Headers: map[string]string{"X-API-Key": "x"}, ExpectStatus: []int{401}, Contains: "other"}, false},
		{"wrong status", Monitor{URL: srv.URL + "/key", ExpectStatus: []int{401}}, false},
		{"redirect judged itself", Monitor{URL: srv.URL + "/redirect", NoRedirects: true, ExpectStatus: []int{302}}, true},
		{"redirect followed", Monitor{URL: srv.URL + "/redirect"}, false},
		{"hang", Monitor{URL: srv.URL + "/slow", Timeout: Duration(50 * time.Millisecond)}, false},
		{"untrusted certificate", Monitor{URL: tls.URL, ExpectStatus: []int{404}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.m.Name = tt.name
			if err := tt.m.normalize(); err != nil {
				t.Fatal(err)
			}
			if r := Check(context.Background(), tt.m); r.OK != tt.ok {
				t.Fatalf("OK = %v (%s), want %v", r.OK, r.Error, tt.ok)
			}
		})
	}
}

func TestNotifierRetries(t *testing.T) {
	ch := &fakeChannel{failures: 2}
	n := NewNotifier([]Channel{ch})
	n.retries = []time.Duration{time.Millisecond, time.Millisecond}
	n.Send(Alert{Kind: AlertTest})
	n.Wait(time.Second)
	if len(ch.got) != 1 {
		t.Fatalf("delivered %d, want 1", len(ch.got))
	}
}

func TestWhatsAppRequest(t *testing.T) {
	var path, auth string
	var body map[string]any
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(status)
	}))
	defer srv.Close()
	w := &WhatsApp{BaseURL: srv.URL, Token: "tok", PhoneNumberID: "123", Template: "nora_alert", Language: "en", To: "234"}
	alert := Alert{Kind: AlertDown, Monitor: Monitor{Name: "a\nb", URL: "https://x"}, Reason: "line\nbreak\t    spaces"}
	if err := w.Send(context.Background(), alert); err != nil {
		t.Fatal(err)
	}
	if path != "/123/messages" || auth != "Bearer tok" || body["type"] != "template" {
		t.Fatalf("path=%s auth=%s body=%v", path, auth, body)
	}
	params := body["template"].(map[string]any)["components"].([]any)[0].(map[string]any)["parameters"].([]any)
	if len(params) != 2 {
		t.Fatalf("params = %v", params)
	}
	for _, p := range params {
		if text := p.(map[string]any)["text"].(string); strings.ContainsAny(text, "\n\t") || strings.Contains(text, "    ") {
			t.Fatalf("Meta rejects this parameter: %q", text)
		}
	}
	status = 401
	if err := w.Send(context.Background(), alert); err == nil {
		t.Fatal("a rejected message must be an error")
	}
}

func TestTelegramRequest(t *testing.T) {
	var path string
	var body map[string]any
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(status)
	}))
	tg := &Telegram{BaseURL: srv.URL, Token: "123:SECRET", ChatID: "42"}
	alert := Alert{Kind: AlertDown, Monitor: Monitor{Name: "shop", URL: "https://x"}, Reason: "HTTP 500"}
	if err := tg.Send(context.Background(), alert); err != nil {
		t.Fatal(err)
	}
	if path != "/bot123:SECRET/sendMessage" || body["chat_id"] != "42" || !strings.Contains(body["text"].(string), "shop is DOWN") {
		t.Fatalf("path=%s body=%v", path, body)
	}
	status = 400
	if err := tg.Send(context.Background(), alert); err == nil {
		t.Fatal("a rejected message must be an error")
	}
	srv.Close()
	for _, base := range []string{srv.URL, "http://bad host"} {
		tg.BaseURL = base
		err := tg.Send(context.Background(), alert)
		if err == nil || strings.Contains(err.Error(), "SECRET") {
			t.Fatalf("want an error without the token, got %v", err)
		}
	}
}

func TestDiscordRequest(t *testing.T) {
	var body map[string]any
	status := 204
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(status)
	}))
	d := &Discord{WebhookURL: srv.URL + "/api/webhooks/1/SECRET", Number: 1}
	alert := Alert{Kind: AlertDown, Monitor: Monitor{Name: "@everyone " + strings.Repeat("x", 3000), URL: "https://x"}}
	if err := d.Send(context.Background(), alert); err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(body["content"].(string))); n > 2000 {
		t.Fatalf("Discord rejects messages over 2000 characters, got %d", n)
	}
	if parse := body["allowed_mentions"].(map[string]any)["parse"].([]any); len(parse) != 0 {
		t.Fatalf("mentions allowed: %v", parse)
	}
	status = 404
	if err := d.Send(context.Background(), alert); err == nil {
		t.Fatal("a rejected message must be an error")
	}
	srv.Close()
	if err := d.Send(context.Background(), alert); err == nil || strings.Contains(err.Error()+d.Name(), "SECRET") {
		t.Fatalf("want an error without the webhook's secret, got %v", err)
	}
}

func TestEmailOverSMTP(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	received := make(chan string, 1)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		reply := func(s string) { _, _ = io.WriteString(conn, s+"\r\n") }
		reply("220 test")
		var data strings.Builder
		inData := false
		for sc := bufio.NewScanner(conn); sc.Scan(); {
			line := sc.Text()
			switch {
			case inData && line == ".":
				inData = false
				received <- data.String()
				reply("250 ok")
			case inData:
				data.WriteString(line + "\r\n")
			case line == "DATA":
				inData = true
				reply("354 go")
			case line == "QUIT":
				reply("221 bye")
				return
			default:
				reply("250 ok")
			}
		}
	}()
	host, port, _ := net.SplitHostPort(l.Addr().String())
	e := &Email{Host: host, Port: port, From: &mail.Address{Name: "NORA", Address: "n@x.test"}, To: &mail.Address{Address: "me@x.test"}}
	alert := Alert{Kind: AlertDown, Monitor: Monitor{Name: "shop\r\nBcc: evil@x.test", URL: "https://x"}, Reason: "HTTP 500", At: time.Now()}
	if err := e.Send(context.Background(), alert); err != nil {
		t.Fatal(err)
	}
	msg, err := mail.ReadMessage(strings.NewReader(<-received))
	if err != nil {
		t.Fatal(err)
	}
	if msg.Header.Get("Bcc") != "" {
		t.Fatal("a monitor name injected a header")
	}
	body, _ := io.ReadAll(base64.NewDecoder(base64.StdEncoding, msg.Body))
	if !strings.Contains(string(body), "is DOWN") || !strings.Contains(string(body), "HTTP 500") {
		t.Fatalf("body = %q", body)
	}
}

func TestLoadMonitors(t *testing.T) {
	for _, name := range []string{"API", "DASHBOARD", "FILES", "ADMIN", "STORAGE"} {
		t.Setenv("INTERLUDE_"+name+"_URL", "https://interlude.test")
	}
	if monitors, err := LoadMonitors("../monitors.json"); err != nil || len(monitors) == 0 {
		t.Fatalf("shipped monitors.json: %d monitors, %v", len(monitors), err)
	}
	t.Setenv("NORA_TEST_KEY", "secret")
	path := filepath.Join(t.TempDir(), "m.json")
	load := func(s string) ([]Monitor, error) {
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		return LoadMonitors(path)
	}
	got, err := load(`[{"name":"a","url":"example.com","interval":"5s","headers":{"K":"Bearer ${NORA_TEST_KEY}"}}]`)
	if err != nil || got[0].URL != "https://example.com" || got[0].Headers["K"] != "Bearer secret" || got[0].Failures != 2 {
		t.Fatalf("got %+v, %v", got, err)
	}
	for name, bad := range map[string]string{
		"typo":         `[{"name":"a","url":"x.com","contians":"y"}]`,
		"duplicate":    `[{"name":"a","url":"x.com"},{"name":"a","url":"y.com"}]`,
		"scheme":       `[{"name":"a","url":"ftp://x.com"}]`,
		"unset secret": `[{"name":"a","url":"x.com","headers":{"K":"${NORA_NOT_SET}"}}]`,
		"unset url":    `[{"name":"a","url":"${NORA_NOT_SET}"}]`,
		"interval":     `[{"name":"a","url":"x.com","interval":"1ms"}]`,
	} {
		if _, err := load(bad); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
