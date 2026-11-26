// Package engine runs adapters and streams from the configuration.
package engine

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"masterst/internal/config"
)

type Manager struct {
	Cfg     *config.Config
	Log     *Log
	Passive bool // never tune frontends; only read adapters owned by another program
	OnEvent func(scope string, data map[string]any)

	mu       sync.Mutex
	adapters map[string]*Adapter
	streams  map[string]*Stream
	httpOut  map[string]*httpListener
}

func New(cfg *config.Config, log *Log) *Manager {
	return &Manager{Cfg: cfg, Log: log, adapters: map[string]*Adapter{}, streams: map[string]*Stream{}, httpOut: map[string]*httpListener{}}
}

func (m *Manager) emit(scope string, data map[string]any) {
	if m.OnEvent != nil {
		data["scope"] = scope
		m.OnEvent(scope, data)
	}
}

func same(a, b config.M) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// Apply starts, restarts and stops adapters/streams to match the configuration.
func (m *Manager) Apply() {
	m.mu.Lock()
	defer m.mu.Unlock()
	want := map[string]config.M{}
	for _, a := range m.Cfg.List("dvb_tune") {
		if config.Enabled(a) {
			want[config.Str(a, "id")] = a
		}
	}
	changedAdapters := map[string]bool{}
	for id, a := range m.adapters {
		if c, ok := want[id]; !ok || !same(c, a.cfg) {
			a.stop()
			delete(m.adapters, id)
			changedAdapters[id] = true
		}
	}
	for id, c := range want {
		if _, ok := m.adapters[id]; !ok {
			a := m.newAdapter(c)
			m.adapters[id] = a
			a.start()
		}
	}
	ws := map[string]config.M{}
	for _, s := range m.Cfg.List("make_stream") {
		if config.Enabled(s) {
			ws[config.Str(s, "id")] = s
		}
	}
	for id, s := range m.streams {
		c, ok := ws[id]
		if !ok || !same(c, s.cfg) || usesAdapter(s, changedAdapters) {
			s.stop()
			delete(m.streams, id)
		}
	}
	for id, c := range ws {
		if _, ok := m.streams[id]; !ok {
			s := m.newStream(c)
			m.streams[id] = s
			s.start()
		}
	}
}

func usesAdapter(s *Stream, ids map[string]bool) bool {
	for _, in := range s.inputs() {
		u := ParseInput(in)
		if u.Format == "dvb" && ids[u.Addr] {
			return true
		}
	}
	return false
}

func (m *Manager) RestartAdapter(id string) {
	m.mu.Lock()
	a := m.adapters[id]
	if a != nil {
		a.stop()
		delete(m.adapters, id)
	}
	for sid, s := range m.streams {
		if usesAdapter(s, map[string]bool{id: true}) {
			s.stop()
			delete(m.streams, sid)
		}
	}
	m.mu.Unlock()
	m.Apply()
}

func (m *Manager) RestartStream(id string) {
	m.mu.Lock()
	if s := m.streams[id]; s != nil {
		s.stop()
		delete(m.streams, id)
	}
	m.mu.Unlock()
	m.Apply()
}

func (m *Manager) StopAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, s := range m.streams {
		s.stop()
		delete(m.streams, id)
	}
	for id, a := range m.adapters {
		a.stop()
		delete(m.adapters, id)
	}
}

func (m *Manager) adapter(id string) *Adapter {
	for i := 0; i < 50; i++ {
		m.mu.Lock()
		a := m.adapters[id]
		m.mu.Unlock()
		if a != nil {
			return a
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}

func (m *Manager) Stream(id string) *Stream {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.streams[id]; s != nil {
		return s
	}
	for _, s := range m.streams {
		if s.Name == id || slug(s.Name) == id {
			return s
		}
	}
	return nil
}

func (m *Manager) Streams() []*Stream {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Stream, 0, len(m.streams))
	for _, s := range m.streams {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (m *Manager) Status() (adapters, streams []map[string]any) {
	m.mu.Lock()
	as := make([]*Adapter, 0, len(m.adapters))
	for _, a := range m.adapters {
		as = append(as, a)
	}
	ss := make([]*Stream, 0, len(m.streams))
	for _, s := range m.streams {
		ss = append(ss, s)
	}
	m.mu.Unlock()
	for _, a := range as {
		adapters = append(adapters, a.Info())
	}
	for _, s := range ss {
		streams = append(streams, s.Info())
	}
	return
}

func slug(s string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), " ", "-"))
}

// http outputs: "http://0.0.0.0:8001/path" on extra listeners
type httpListener struct {
	srv   *http.Server
	mu    sync.Mutex
	paths map[string]*Stream
}

func (m *Manager) httpOutput(ctx context.Context, s *Stream, u InputURL) {
	hostport, path := u.Addr, "/"
	if i := strings.Index(hostport, "/"); i >= 0 {
		hostport, path = hostport[:i], hostport[i:]
	}
	if _, _, err := net.SplitHostPort(hostport); err != nil {
		hostport += ":80"
	}
	m.mu.Lock()
	l := m.httpOut[hostport]
	if l == nil {
		l = &httpListener{paths: map[string]*Stream{}}
		l.srv = &http.Server{Addr: hostport, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			l.mu.Lock()
			st := l.paths[r.URL.Path]
			l.mu.Unlock()
			if st == nil {
				http.NotFound(w, r)
				return
			}
			ServeTS(w, r, st)
		})}
		m.httpOut[hostport] = l
		go func() {
			if err := l.srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				m.Log.Error("[%s] http output %s: %v", s.Name, hostport, err)
			}
		}()
	}
	m.mu.Unlock()
	l.mu.Lock()
	l.paths[path] = s
	l.mu.Unlock()
	go func() {
		<-ctx.Done()
		l.mu.Lock()
		if l.paths[path] == s {
			delete(l.paths, path)
		}
		l.mu.Unlock()
	}()
}

// ServeTS streams live TS to an HTTP client until it disconnects.
func ServeTS(w http.ResponseWriter, r *http.Request, s *Stream) {
	c := s.Hub.Sub(2048)
	defer s.Hub.Unsub(c)
	var first []byte
	select {
	case first = <-c:
	case <-time.After(8 * time.Second):
		http.Error(w, "stream is off air", http.StatusServiceUnavailable)
		return
	case <-r.Context().Done():
		return
	}
	w.Header().Set("Content-Type", "video/MP2T")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(200)
	fl, _ := w.(http.Flusher)
	if _, err := w.Write(first); err != nil {
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case b, ok := <-c:
			if !ok {
				return
			}
			if _, err := w.Write(b); err != nil {
				return
			}
			if fl != nil && len(c) == 0 {
				fl.Flush()
			}
		}
	}
}
