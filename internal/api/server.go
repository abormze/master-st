// Package api serves the Astra compatible control API (/control/), the event
// websocket (/control/event/), HTTP play / HLS and the web interface.
package api

import (
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"masterst/internal/config"
	"masterst/internal/dvb"
	"masterst/internal/engine"
	"masterst/internal/version"
)

type Server struct {
	Cfg     *config.Config
	M       *engine.Manager
	Log     *engine.Log
	Web     fs.FS
	Updater *Updater
	Started time.Time

	sess    sessions
	hlsMu   sync.Mutex
	hlsSess map[string]*session
	hlsSeen map[string]time.Time

	wsMu    sync.Mutex
	clients map[*wsClient]struct{}
	scans   scans
}

type wsClient struct {
	c  *websocket.Conn
	mu sync.Mutex
}

func (s *Server) Handler() http.Handler {
	s.hlsSeen = map[string]time.Time{}
	s.clients = map[*wsClient]struct{}{}
	mux := http.NewServeMux()
	mux.HandleFunc("/control/", s.handleControl)
	mux.HandleFunc("/control/event/", s.handleEvents)
	mux.HandleFunc("/play/", s.handlePlay)
	mux.HandleFunc("/playlist.m3u8", s.handlePlaylist)
	mux.HandleFunc("/playlist.xspf", s.handlePlaylist)
	mux.Handle("/", http.FileServer(http.FS(s.Web)))
	go s.loop()
	return s.headers(mux)
}

func (s *Server) headers(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := config.Str(s.Cfg.Settings(), "http_server_name")
		if name == "" {
			name = "Master-ST"
		}
		w.Header().Set("Server", name)
		h.ServeHTTP(w, r)
	})
}

func (s *Server) loop() {
	tk := time.NewTicker(time.Second)
	var prev cpuTimes
	for range tk.C {
		timeout := time.Duration(config.Num(s.Cfg.Section("hls"), "session_timeout")) * time.Second
		if timeout <= 0 {
			timeout = 30 * time.Second
		}
		s.M.ReapHLS(timeout)
		s.reapHLSSessions(timeout)
		cur := readCPU()
		if s.wsCount() > 0 {
			s.Broadcast(sysinfo(prev, cur, s.Started))
		}
		prev = cur
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func (s *Server) handleControl(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
	login, user, ok := s.authRequest(r)
	if !ok {
		if r.Header.Get("X-Requested-With") == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="Master ST"`)
		}
		http.Error(w, "unauthorized", 401)
		return
	}
	var req map[string]any
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request", 400)
		return
	}
	cmd, _ := req["cmd"].(string)
	t := userType(user)
	readOnly := map[string]bool{"load": true, "status": true, "version": true, "sessions": true, "log": true,
		"stream-status": true, "adapter-status": true, "update-check": true, "scan-check": true, "dvb-list": true}
	if t != 1 && !readOnly[cmd] && !(cmd == "set-user" && req["id"] == login) {
		http.Error(w, "forbidden", 403)
		return
	}
	res, err := s.command(cmd, req, login, user)
	if err != nil {
		writeJSON(w, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, res)
}

func (s *Server) Broadcast(v map[string]any) {
	b, _ := json.Marshal(v)
	s.wsMu.Lock()
	cs := make([]*wsClient, 0, len(s.clients))
	for c := range s.clients {
		cs = append(cs, c)
	}
	s.wsMu.Unlock()
	for _, c := range cs {
		c.mu.Lock()
		c.c.SetWriteDeadline(time.Now().Add(5 * time.Second))
		err := c.c.WriteMessage(websocket.TextMessage, b)
		c.mu.Unlock()
		if err != nil {
			c.c.Close()
		}
	}
}

func (s *Server) wsCount() int {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	return len(s.clients)
}

var upgrader = websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	c, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer c.Close()
	c.SetReadDeadline(time.Now().Add(15 * time.Second))
	var msg map[string]any
	if err := c.ReadJSON(&msg); err != nil {
		return
	}
	tok, _ := msg["auth"].(string)
	if _, ok := s.checkUser(parseToken(tok)); !ok {
		c.WriteJSON(map[string]any{"scope": "auth", "error": "unauthorized"})
		return
	}
	c.WriteJSON(map[string]any{"scope": "auth", "id": time.Now().UnixNano() % 100000000})
	wc := &wsClient{c: c}
	s.wsMu.Lock()
	s.clients[wc] = struct{}{}
	s.wsMu.Unlock()
	defer func() {
		s.wsMu.Lock()
		delete(s.clients, wc)
		s.wsMu.Unlock()
	}()
	c.SetReadDeadline(time.Time{})
	for {
		if _, _, err := c.ReadMessage(); err != nil {
			return
		}
	}
}

func contextWithCancel(r *http.Request) (context.Context, func()) {
	return context.WithCancel(r.Context())
}

func (s *Server) status() map[string]any {
	host, _ := os.Hostname()
	var nets []map[string]any
	var ifl []string
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		n := map[string]any{"name": i.Name, "index": i.Index, "mac": i.HardwareAddr.String(), "up": i.Flags&net.FlagUp != 0,
			"loopback": i.Flags&net.FlagLoopback != 0, "multicast": i.Flags&net.FlagMulticast != 0}
		var v4 []string
		as, _ := i.Addrs()
		for _, a := range as {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
				v4 = append(v4, ipn.IP.String())
			}
		}
		if len(v4) > 0 {
			n["ipv4"] = v4
		}
		nets = append(nets, n)
		ifl = append(ifl, i.Name)
	}
	devs := dvb.List()
	if devs == nil {
		devs = []dvb.Device{}
	}
	return map[string]any{
		"status": "ok", "hostname": host, "version": version.Version, "commit": version.Name + " " + version.Version + " (" + version.Build + ")",
		"uptime": int(time.Since(s.Started).Seconds()), "dvb_list": devs, "net_list": nets, "if_list": ifl,
		"license": map[string]any{"type": 2, "message": "Master ST — no license required"},
		"product": version.Name, "go": runtime.Version(), "passive": s.M.Passive,
	}
}

func idStr(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatInt(int64(x), 10)
	}
	return ""
}

func asMap(v any) config.M {
	m, _ := v.(map[string]any)
	return m
}

func trimLower(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
