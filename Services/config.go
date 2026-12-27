package Services

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	defaultInterval = 10 * time.Second
	defaultTimeout  = 10 * time.Second
	defaultFailures = 2
	minInterval     = time.Second
)

type Duration time.Duration

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf(`durations are strings such as "5s": %w`, err)
	}
	parsed, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(parsed)
	return nil
}

type Monitor struct {
	ID     string `json:"-"`
	SiteID uint   `json:"-"`

	Name   string `json:"name"`
	URL    string `json:"url"` // may use ${ENV_VAR}
	Method string `json:"method"`
	// Values may use ${ENV_VAR}.
	Headers      map[string]string `json:"headers"`
	ExpectStatus []int             `json:"expect_status"`
	Contains     string            `json:"contains"`
	NoRedirects  bool              `json:"no_redirects"`
	Interval     Duration          `json:"interval"`
	Timeout      Duration          `json:"timeout"`
	// Checks in a row, one second apart, that must agree before the status changes.
	Failures int `json:"failures"`
}

func (m *Monitor) normalize() error {
	m.Name = strings.TrimSpace(m.Name)
	if m.Name == "" {
		return errors.New("name is required")
	}
	normalized, err := NormalizeURL(m.URL)
	if err != nil {
		return err
	}
	m.URL = normalized
	if m.Method == "" {
		m.Method = http.MethodGet
	}
	if m.Interval == 0 {
		m.Interval = Duration(defaultInterval)
	}
	if m.Timeout == 0 {
		m.Timeout = Duration(defaultTimeout)
	}
	if m.Failures == 0 {
		m.Failures = defaultFailures
	}
	if time.Duration(m.Interval) < minInterval || m.Timeout < 0 || m.Failures < 0 {
		return fmt.Errorf("interval must be at least %s, and timeout and failures must be positive", minInterval)
	}
	return nil
}

func NormalizeURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw != "" && !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid url: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", fmt.Errorf("invalid url %q: need an http or https address", raw)
	}
	return raw, nil
}

func LoadMonitors(path string) ([]Monitor, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var monitors []Monitor
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&monitors); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}

	seen := map[string]bool{}
	for i := range monitors {
		m := &monitors[i]
		if m.URL, err = expandEnv(m.URL); err != nil {
			return nil, fmt.Errorf("%s: monitor %q: url %w", path, m.Name, err)
		}
		if err := m.normalize(); err != nil {
			return nil, fmt.Errorf("%s: monitor %d (%s): %w", path, i+1, m.Name, err)
		}
		if seen[m.Name] {
			return nil, fmt.Errorf("%s: two monitors are named %q", path, m.Name)
		}
		seen[m.Name] = true
		m.ID = "file:" + m.Name

		for name, value := range m.Headers {
			if m.Headers[name], err = expandEnv(value); err != nil {
				return nil, fmt.Errorf("%s: monitor %q: header %s %w", path, m.Name, name, err)
			}
		}
	}
	return monitors, nil
}

func expandEnv(value string) (string, error) {
	var missing string
	expanded := os.Expand(value, func(key string) string {
		v := os.Getenv(key)
		if v == "" {
			missing = key
		}
		return v
	})
	if missing != "" {
		return "", fmt.Errorf("needs %s, which is not set", missing)
	}
	return expanded, nil
}
