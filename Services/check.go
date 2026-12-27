package Services

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

const maxBodyBytes = 1 << 20

type Result struct {
	OK         bool
	StatusCode int // 0 when no response arrived
	Latency    time.Duration
	Error      string
}

// New connection per check, so a broken DNS record or certificate isn't hidden by an old one.
var checkTransport = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DisableKeepAlives = true
	return t
}()

func Check(ctx context.Context, m Monitor) Result {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(m.Timeout))
	defer cancel()

	start := time.Now()
	fail := func(status int, format string, args ...any) Result {
		return Result{StatusCode: status, Latency: time.Since(start), Error: fmt.Sprintf(format, args...)}
	}

	req, err := http.NewRequestWithContext(ctx, m.Method, m.URL, nil)
	if err != nil {
		return fail(0, "bad request: %v", err)
	}
	req.Header.Set("User-Agent", "NORA-uptime-monitor/1.0")
	req.Header.Set("Cache-Control", "no-cache")
	for name, value := range m.Headers {
		req.Header.Set(name, value)
	}

	client := &http.Client{Transport: checkTransport}
	if m.NoRedirects {
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}

	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return fail(0, "no response within %s", time.Duration(m.Timeout))
		}
		return fail(0, "%v", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return fail(resp.StatusCode, "HTTP %d, but the response was cut off: %v", resp.StatusCode, err)
	}

	if len(m.ExpectStatus) > 0 {
		if !slices.Contains(m.ExpectStatus, resp.StatusCode) {
			return fail(resp.StatusCode, "HTTP %s, expected %s", resp.Status, joinInts(m.ExpectStatus))
		}
	} else if resp.StatusCode >= 400 {
		return fail(resp.StatusCode, "HTTP %s", resp.Status)
	}
	if m.Contains != "" && !strings.Contains(string(body), m.Contains) {
		return fail(resp.StatusCode, "HTTP %d, but the response does not contain %q", resp.StatusCode, m.Contains)
	}
	return Result{OK: true, StatusCode: resp.StatusCode, Latency: time.Since(start)}
}

func joinInts(values []int) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = fmt.Sprint(v)
	}
	return strings.Join(parts, " or ")
}

// Two companies, so one having an outage doesn't look like NORA being offline.
var canaries = []string{"https://www.google.com/generate_204", "https://1.1.1.1/cdn-cgi/trace"}

func Online(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	answers := make(chan bool, len(canaries))
	for _, url := range canaries {
		go func() {
			r := Check(ctx, Monitor{Method: http.MethodGet, URL: url, Timeout: Duration(3 * time.Second)})
			answers <- r.StatusCode != 0
		}()
	}
	for range canaries {
		if <-answers {
			return true
		}
	}
	return false
}
