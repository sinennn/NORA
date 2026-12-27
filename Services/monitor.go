package Services

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/syrillings/nora-backend/Models"
)

type State struct {
	Status    Models.SiteStatus `json:"status"`
	Since     time.Time         `json:"since"`
	LastAlert time.Time         `json:"last_alert"`
}

type MonitorService struct {
	Notifier    *Notifier
	StatePath   string
	RemindEvery time.Duration
	OnResult    func(m Monitor, r Result, status Models.SiteStatus, changed bool)

	confirmGap time.Duration
	online     func(context.Context) bool

	mu      sync.Mutex
	states  map[string]State
	running map[string]runningMonitor
}

type runningMonitor struct {
	monitor Monitor
	cancel  context.CancelFunc
}

func NewMonitorService(notifier *Notifier, statePath string, remindEvery time.Duration) *MonitorService {
	ms := &MonitorService{
		Notifier:    notifier,
		StatePath:   statePath,
		RemindEvery: remindEvery,
		confirmGap:  time.Second,
		online:      Online,
		states:      map[string]State{},
		running:     map[string]runningMonitor{},
	}
	ms.loadStates()
	return ms
}

func (ms *MonitorService) Sync(ctx context.Context, prefix string, monitors []Monitor) {
	ms.mu.Lock()
	defer ms.mu.Unlock()

	wanted := map[string]Monitor{}
	for _, m := range monitors {
		wanted[m.ID] = m
	}
	for id, r := range ms.running {
		if !strings.HasPrefix(id, prefix) {
			continue
		}
		if m, ok := wanted[id]; !ok || !reflect.DeepEqual(m, r.monitor) {
			r.cancel()
			delete(ms.running, id)
		}
	}
	for id := range ms.states {
		if _, ok := wanted[id]; !ok && strings.HasPrefix(id, prefix) {
			delete(ms.states, id)
		}
	}
	for id, m := range wanted {
		if _, ok := ms.running[id]; ok {
			continue
		}
		mctx, cancel := context.WithCancel(ctx)
		ms.running[id] = runningMonitor{monitor: m, cancel: cancel}
		log.Printf("watching %s (%s) every %s", m.Name, m.URL, time.Duration(m.Interval))
		go ms.watch(mctx, m)
	}
}

func (ms *MonitorService) watch(ctx context.Context, m Monitor) {
	ticker := time.NewTicker(time.Duration(m.Interval))
	defer ticker.Stop()
	for {
		ms.runOnce(ctx, m)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (ms *MonitorService) runOnce(ctx context.Context, m Monitor) {
	ms.mu.Lock()
	state, known := ms.states[m.ID]
	ms.mu.Unlock()

	wasDown := known && state.Status == Models.StatusDown
	started := time.Now()
	result := Check(ctx, m)

	if result.OK == wasDown {
		for i := 1; i < m.Failures; i++ {
			select {
			case <-ctx.Done():
				return
			case <-time.After(ms.confirmGap):
			}
			next := Check(ctx, m)
			if next.OK != result.OK {
				log.Printf("%s: ignored a blip (%s)", m.Name, result.Error+next.Error)
				return
			}
			result = next
		}
		// No response at all may be NORA's own connection failing.
		if !result.OK && result.StatusCode == 0 && !ms.online(ctx) {
			if ctx.Err() == nil {
				log.Printf("%s: check failed, but NORA itself looks offline, so not calling it down: %s", m.Name, result.Error)
			}
			return
		}
	}
	if ctx.Err() != nil {
		return
	}

	status := Models.StatusUp
	if !result.OK {
		status = Models.StatusDown
	}
	changed := !known || state.Status != status
	now := time.Now()

	var alert *Alert
	switch {
	case changed && status == Models.StatusDown:
		alert = &Alert{Kind: AlertDown, Monitor: m, Reason: result.Error, Since: started, At: now}
		state = State{Status: status, Since: started, LastAlert: now}
	case changed:
		if wasDown {
			alert = &Alert{Kind: AlertUp, Monitor: m, Since: state.Since, At: now}
		}
		state = State{Status: status, Since: started}
	case status == Models.StatusDown && ms.RemindEvery > 0 && now.Sub(state.LastAlert) >= ms.RemindEvery:
		alert = &Alert{Kind: AlertStillDown, Monitor: m, Reason: result.Error, Since: state.Since, At: now}
		state.LastAlert = now
	}

	if alert != nil {
		ms.Notifier.Send(*alert)
	}
	if changed || alert != nil {
		log.Printf("%s is %s %s", m.Name, status, result.Error)
		ms.saveState(ctx, m.ID, state)
	}
	if ms.OnResult != nil {
		go ms.OnResult(m, result, status, changed)
	}
}

func (ms *MonitorService) loadStates() {
	if ms.StatePath == "" {
		return
	}
	data, err := os.ReadFile(ms.StatePath)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err == nil {
		err = json.Unmarshal(data, &ms.states)
	}
	if err != nil || ms.states == nil {
		log.Printf("ignoring unreadable state file %s: %v", ms.StatePath, err)
		ms.states = map[string]State{}
	}
}

func (ms *MonitorService) saveState(ctx context.Context, id string, state State) {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	// Sync cancels under this lock, so a removed monitor can't write itself back.
	if ctx.Err() != nil {
		return
	}
	ms.states[id] = state
	if ms.StatePath == "" {
		return
	}
	data, err := json.MarshalIndent(ms.states, "", "  ")
	if err == nil {
		tmp := ms.StatePath + ".tmp"
		if err = os.WriteFile(tmp, data, 0o600); err == nil {
			err = os.Rename(tmp, ms.StatePath)
		}
	}
	if err != nil {
		log.Printf("could not save state: %v", err)
	}
}
