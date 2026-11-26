package api

import (
	"fmt"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"masterst/internal/config"
	"masterst/internal/engine"
)

type session struct {
	ClientID  int64  `json:"client_id"`
	ChannelID string `json:"channel_id"`
	Name      string `json:"channel_name"`
	Addr      string `json:"addr"`
	UA        string `json:"ua"`
	Login     string `json:"login,omitempty"`
	Kind      string `json:"type"`
	Started   time.Time
	cancel    func()
	bytes     atomic.Int64
}

type sessions struct {
	mu   sync.Mutex
	m    map[int64]*session
	next int64
}

func (ss *sessions) add(s *session) {
	ss.mu.Lock()
	ss.next++
	s.ClientID = time.Now().UnixNano()%100000000 + ss.next
	if ss.m == nil {
		ss.m = map[int64]*session{}
	}
	ss.m[s.ClientID] = s
	ss.mu.Unlock()
}

func (ss *sessions) del(id int64) {
	ss.mu.Lock()
	delete(ss.m, id)
	ss.mu.Unlock()
}

func (ss *sessions) list() []map[string]any {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	out := []map[string]any{}
	for _, s := range ss.m {
		out = append(out, map[string]any{
			"client_id": s.ClientID, "channel_id": s.ChannelID, "channel_name": s.Name, "addr": s.Addr,
			"ua": s.UA, "login": s.Login, "type": s.Kind, "uptime": int(time.Since(s.Started).Seconds()),
			"bytes": s.bytes.Load(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["uptime"].(int) > out[j]["uptime"].(int) })
	return out
}

func (ss *sessions) close(id int64) bool {
	ss.mu.Lock()
	s := ss.m[id]
	ss.mu.Unlock()
	if s != nil && s.cancel != nil {
		s.cancel()
		return true
	}
	return false
}

func (ss *sessions) count(login string) int {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	n := 0
	for _, s := range ss.m {
		if s.Login == login {
			n++
		}
	}
	return n
}

func clientIP(r *http.Request, settings config.M) string {
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	if config.Bool(settings, "x_real_ip") {
		if v := r.Header.Get("X-Real-IP"); v != "" {
			return v
		}
	}
	return ip
}

// playAccess checks http play permissions: global flag or a play user (token / login:pass).
func (s *Server) playAccess(r *http.Request) (string, bool) {
	st := s.Cfg.Settings()
	q := r.URL.Query()
	if tok := q.Get("token"); tok != "" {
		for login, u := range s.Cfg.Users() {
			if config.Str(u, "token") == tok && config.Enabled(u) {
				if lim := int(config.Num(u, "conlimit")); lim > 0 && s.sess.count(login) >= lim {
					return login, false
				}
				return login, true
			}
		}
		return "", false
	}
	if l, _, ok := s.authRequest(r); ok {
		return l, true
	}
	if c, err := r.Cookie("auth"); err == nil {
		if _, ok := s.checkUser(parseToken(c.Value)); ok {
			return "", true
		}
	}
	return "", config.Bool(st, "http_play_stream") || config.Bool(st, "http_play_hls")
}

// handlePlay serves /play/<id>, /play/<id>.m3u8, /play/<id>/index.m3u8 and /play/<id>/<n>.ts
func (s *Server) handlePlay(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/play/")
	id, sub, _ := strings.Cut(rest, "/")
	hls := false
	if strings.HasSuffix(id, ".m3u8") {
		id, hls = strings.TrimSuffix(id, ".m3u8"), true
	}
	id = strings.TrimSuffix(id, ".ts")
	login, ok := s.playAccess(r)
	if !ok {
		http.Error(w, "forbidden", 403)
		return
	}
	st := s.M.Stream(id)
	if st == nil {
		http.NotFound(w, r)
		return
	}
	hcfg := s.Cfg.Section("hls")
	dur, _ := strconv.ParseFloat(config.Str(hcfg, "duration"), 64)
	qty := int(config.Num(hcfg, "quantity"))
	if sub == "index.m3u8" || (hls && sub == "") {
		if hls && r.URL.Query().Has("ts") {
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			fmt.Fprintf(w, "#EXTM3U\n#EXTINF:-1,%s\n%s\n", st.Name, s.baseURL(r)+"/play/"+st.ID+tokenQuery(r))
			return
		}
		h := st.HLS(dur, qty)
		var pl string
		for i := 0; i < 100; i++ {
			if p, ok := h.Playlist(tokenQuery(r)); ok {
				pl = p
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if pl == "" {
			http.Error(w, "stream is not ready", 503)
			return
		}
		if sub == "" {
			pl = strings.ReplaceAll(pl, "\n"+"", "\n")
			lines := strings.Split(pl, "\n")
			for i, l := range lines {
				if strings.HasSuffix(strings.SplitN(l, "?", 2)[0], ".ts") {
					lines[i] = st.ID + "/" + l
				}
			}
			pl = strings.Join(lines, "\n")
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write([]byte(pl))
		s.touchHLS(r, st, login)
		return
	}
	if strings.HasSuffix(sub, ".ts") {
		n, err := strconv.Atoi(strings.TrimSuffix(sub, ".ts"))
		h := st.HLS(dur, qty)
		data := h.Segment(n)
		if err != nil || data == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "video/MP2T")
		w.Write(data)
		return
	}
	se := &session{ChannelID: st.ID, Name: st.Name, Addr: clientIP(r, s.Cfg.Settings()), UA: r.UserAgent(), Login: login, Kind: "http", Started: time.Now()}
	ctx, cancel := contextWithCancel(r)
	se.cancel = cancel
	s.sess.add(se)
	defer s.sess.del(se.ClientID)
	engine.ServeTS(w, r.WithContext(ctx), st)
}

// HLS viewers are tracked as sessions that expire after the session timeout.
func (s *Server) touchHLS(r *http.Request, st *engine.Stream, login string) {
	key := clientIP(r, s.Cfg.Settings()) + "|" + st.ID
	s.hlsMu.Lock()
	defer s.hlsMu.Unlock()
	if s.hlsSess == nil {
		s.hlsSess = map[string]*session{}
	}
	se := s.hlsSess[key]
	if se == nil {
		se = &session{ChannelID: st.ID, Name: st.Name, Addr: clientIP(r, s.Cfg.Settings()), UA: r.UserAgent(), Login: login, Kind: "hls", Started: time.Now()}
		s.sess.add(se)
		s.hlsSess[key] = se
		se.cancel = func() {}
	}
	s.hlsSeen[key] = time.Now()
}

func (s *Server) reapHLSSessions(timeout time.Duration) {
	s.hlsMu.Lock()
	defer s.hlsMu.Unlock()
	for k, t := range s.hlsSeen {
		if time.Since(t) > timeout {
			if se := s.hlsSess[k]; se != nil {
				s.sess.del(se.ClientID)
			}
			delete(s.hlsSess, k)
			delete(s.hlsSeen, k)
		}
	}
}

func tokenQuery(r *http.Request) string {
	if t := r.URL.Query().Get("token"); t != "" {
		return "?token=" + t
	}
	return ""
}

func (s *Server) baseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// handlePlaylist serves /playlist.m3u8 with all streams (HTTP TS or ?hls).
func (s *Server) handlePlaylist(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.playAccess(r); !ok {
		http.Error(w, "forbidden", 403)
		return
	}
	cats := map[string]string{}
	for _, c := range s.Cfg.List("categories") {
		cats[config.Str(c, "id")] = config.Str(c, "name")
	}
	st := s.Cfg.Settings()
	var sb strings.Builder
	sb.WriteString("#EXTM3U")
	if h := config.Str(st, "http_play_m3u_header"); h != "" {
		sb.WriteString(" " + h)
	}
	sb.WriteString("\n")
	base := s.baseURL(r)
	q := tokenQuery(r)
	streams := s.Cfg.List("make_stream")
	sort.SliceStable(streams, func(i, j int) bool {
		a, b := config.Num(streams[i], "lcn"), config.Num(streams[j], "lcn")
		if a != b {
			return a < b
		}
		return config.Str(streams[i], "name") < config.Str(streams[j], "name")
	})
	useHLS := r.URL.Query().Has("hls") || (config.Bool(st, "http_play_hls") && !r.URL.Query().Has("ts"))
	for _, c := range streams {
		if !config.Enabled(c) {
			continue
		}
		id, name := config.Str(c, "id"), config.Str(c, "name")
		extra := ""
		g := cats[config.Str(c, "category")]
		if g == "" {
			g = "-"
		}
		extra += fmt.Sprintf(` group-title="%s"`, g)
		if logo := config.Str(st, "http_play_tvg_logo"); logo != "" {
			extra += fmt.Sprintf(` tvg-logo="%s/%s.png"`, strings.TrimRight(logo, "/"), id)
		}
		fmt.Fprintf(&sb, "#EXTINF:-1%s,%s\n", extra, name)
		if useHLS {
			fmt.Fprintf(&sb, "%s/play/%s/index.m3u8%s\n", base, id, q)
		} else {
			fmt.Fprintf(&sb, "%s/play/%s%s\n", base, id, q)
		}
	}
	w.Header().Set("Content-Type", "application/x-mpegurl")
	w.Write([]byte(sb.String()))
}
