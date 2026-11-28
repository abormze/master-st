package engine

import (
	"context"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"masterst/internal/config"
	"masterst/internal/csa"
	"masterst/internal/ts"
)

// Stream is one make_stream entry: inputs with failover, remux, descrambling and outputs.
type Stream struct {
	ID   string
	Name string
	cfg  config.M
	m    *Manager
	Hub  *Hub

	cancel context.CancelFunc
	done   chan struct{}

	mu       sync.Mutex
	active   int // 1 based input index
	an       *ts.Analyzer
	remux    *ts.Remux
	started  time.Time
	switchAt time.Time
	hls      *HLS
	lastPSI  []byte // PAT+PMT to send first to new clients
}

func (m *Manager) newStream(c config.M) *Stream {
	return &Stream{ID: config.Str(c, "id"), Name: config.Str(c, "name"), cfg: c, m: m, Hub: NewHub(), done: make(chan struct{}), an: ts.NewAnalyzer()}
}

func (s *Stream) inputs() []string {
	var out []string
	if arr, ok := s.cfg["input"].([]any); ok {
		for _, x := range arr {
			if v, ok := x.(string); ok {
				out = append(out, v)
			}
		}
	}
	return out
}

// enabledInput reports whether an input is active; disabled inputs are stored prefixed (e.g. "!udp://")
func enabledInput(s string) bool { return s != "" && !strings.HasPrefix(s, "!") && !strings.HasPrefix(s, "#") }

func (s *Stream) start() {
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.started = time.Now()
	go s.run(ctx)
	go s.outputs(ctx)
}

func (s *Stream) stop() {
	if s.cancel != nil {
		s.cancel()
		if !waitDone(s.done, stopTimeout) {
			s.m.Log.Warn("[%s] stream did not stop in %v, detached", s.Name, stopTimeout)
		}
	}
	s.mu.Lock()
	if s.hls != nil {
		s.hls.Stop()
		s.hls = nil
	}
	s.mu.Unlock()
	s.Hub.Close()
}

func (s *Stream) num(k string, def float64) float64 {
	if v := config.Num(s.cfg, k); v > 0 {
		return v
	}
	return def
}

func (s *Stream) run(ctx context.Context) {
	defer close(s.done)
	ins := s.inputs()
	var enabled []int
	for i, x := range ins {
		if enabledInput(x) {
			enabled = append(enabled, i)
		}
	}
	if len(enabled) == 0 {
		s.m.Log.Warn("[%s] no enabled inputs", s.Name)
		<-ctx.Done()
		return
	}
	startDelay := time.Duration(s.num("backup_start_delay", 5)) * time.Second
	returnDelay := time.Duration(s.num("backup_return_delay", 0)) * time.Second
	backupType := config.Str(s.cfg, "backup_type") // "" (active), "passive", "disable"
	cur := 0
	for ctx.Err() == nil {
		idx := enabled[cur]
		ok := s.playInput(ctx, idx, ins[idx], startDelay, func() bool {
			// return to the primary input after the return delay
			return cur > 0 && returnDelay > 0 && time.Since(s.switchAt) > returnDelay
		})
		if ctx.Err() != nil {
			return
		}
		if ok && cur > 0 && returnDelay > 0 {
			cur = 0
		} else if backupType != "disable" && len(enabled) > 1 {
			cur = (cur + 1) % len(enabled)
		}
		s.switchAt = time.Now()
		sleepCtx(ctx, time.Second)
	}
}

// playInput runs one input; returns true when it was stopped to go back to the primary.
func (s *Stream) playInput(ctx context.Context, idx int, raw string, timeout time.Duration, goBack func() bool) bool {
	in := ParseInput(raw)
	src, err := s.m.source(in)
	if err != nil {
		s.m.Log.Error("[%s i/%d] %v", s.Name, idx+1, err)
		sleepCtx(ctx, 5*time.Second)
		return false
	}
	ictx, cancel := context.WithCancel(ctx)
	defer cancel()
	r := &ts.Remux{
		PNR:      uint16(atoi(in.Opt("pnr"))),
		SetPNR:   uint16(atoi(firstNonEmpty(in.Opt("set_pnr"), config.Str(s.cfg, "set_pnr")))),
		SetTSID:  uint16(atoi(config.Str(s.cfg, "set_tsid"))),
		PassSDT:  config.Bool(s.cfg, "pass_sdt"),
		PassEIT:  config.Bool(s.cfg, "pass_eit"),
		NoFilter: in.Flag("no_filter"),
		NoSDT:    config.Bool(s.cfg, "no_sdt"),
		NoEIT:    config.Bool(s.cfg, "no_eit"),
	}
	if config.Str(s.cfg, "type") == "mpts" {
		r.PNR = 0
	}
	r.StripCA = in.Opt("cam") != ""
	var key *csa.Key
	adBiss := ""
	if in.Format == "dvb" {
		adBiss = config.Str(s.m.Cfg.Find("dvb_tune", in.Addr), "biss")
	}
	if b := firstNonEmpty(in.Opt("biss"), config.Str(s.cfg, "biss"), adBiss); b != "" {
		key, err = csa.NewBISS(b)
		if err != nil {
			s.m.Log.Error("[%s i/%d] %v", s.Name, idx+1, err)
		} else {
			defer key.Close()
			r.StripCA = true
		}
	}
	an := ts.NewAnalyzer()
	s.mu.Lock()
	s.active = idx + 1
	s.an = an
	s.remux = r
	s.mu.Unlock()
	s.m.Log.Info("[%s] Active input #%d", s.Name, idx+1)

	data := make(chan []byte, 2048)
	errc := make(chan error, 1)
	go func() {
		errc <- src(ictx, func(b []byte) {
			select {
			case data <- b:
			default:
			}
		})
	}()
	tk := time.NewTicker(time.Second)
	defer tk.Stop()
	lastData := time.Now()
	var videoSet bool
	for {
		select {
		case <-ctx.Done():
			return false
		case err := <-errc:
			if ctx.Err() == nil {
				msg := "stopped"
				if err != nil {
					msg = err.Error()
				}
				s.m.Log.Error("[%s i/%d] %s", s.Name, idx+1, msg)
				s.emitStatus(idx+1, an, false)
			}
			return false
		case b := <-data:
			out := r.Process(b, make([]byte, 0, len(b)))
			if key != nil && len(out) > 0 {
				key.Decrypt(out)
			}
			if len(out) == 0 {
				continue
			}
			if !videoSet && r.PMT != nil {
				for _, es := range r.PMT.Streams {
					if ts.ESKind(es.Type) == "video" {
						an.SetVideoPID(es.PID)
						videoSet = true
						break
					}
				}
			}
			an.Feed(out)
			lastData = time.Now()
			s.Hub.Send(out)
			s.mu.Lock()
			h := s.hls
			s.mu.Unlock()
			if h != nil {
				h.Feed(out)
			}
		case <-tk.C:
			an.Tick()
			s.emitStatus(idx+1, an, true)
			if an.Bitrate == 0 && time.Since(lastData) > timeout {
				s.m.Log.Error("[%s i/%d] Bitrate:0Kbit/s PES:%d CC:%d", s.Name, idx+1, an.PESErrors, an.CCErrors)
				s.emitStatus(idx+1, an, false)
				return false
			}
			if goBack() {
				return true
			}
		}
	}
}

func (s *Stream) emitStatus(input int, an *ts.Analyzer, live bool) {
	onair := live && an.OnAir
	s.m.emit("stream_event", map[string]any{
		"channel_id": s.ID, "input_id": input, "onair": onair, "bitrate": an.Bitrate,
		"scrambled": an.IsScrambled, "cc_error": an.CCErrors, "pes_error": an.PESErrors,
	})
}

// Info returns current status plus program details for the API/UI.
func (s *Stream) Info() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	an := s.an
	res := map[string]any{
		"channel_id": s.ID, "input_id": s.active, "onair": an.OnAir, "bitrate": an.Bitrate,
		"scrambled": an.IsScrambled, "cc_error": an.CCErrors, "pes_error": an.PESErrors,
		"clients": s.Hub.Count(), "uptime": int(time.Since(s.started).Seconds()),
	}
	if s.remux != nil && s.remux.PMT != nil {
		var es []map[string]any
		for _, e := range s.remux.PMT.Streams {
			es = append(es, map[string]any{"pid": e.PID, "type": ts.ESKind(e.Type), "codec": ts.CodecName(e.Type), "lang": e.Lang})
		}
		res["pnr"] = s.remux.PMT.PNR
		res["pcr"] = s.remux.PMT.PCR
		res["es"] = es
	}
	return res
}

func (s *Stream) outputs(ctx context.Context) {
	arr, _ := s.cfg["output"].([]any)
	for _, x := range arr {
		o, _ := x.(string)
		if !enabledInput(o) {
			continue
		}
		u := ParseInput(o)
		switch u.Format {
		case "udp", "rtp":
			go s.udpOut(ctx, u)
		case "http":
			s.m.httpOutput(ctx, s, u)
		}
	}
}

func (s *Stream) udpOut(ctx context.Context, u InputURL) {
	addr := u.Addr
	var laddr *net.UDPAddr
	if i := strings.Index(addr, "@"); i >= 0 {
		if ifi, err := net.InterfaceByName(addr[:i]); err == nil {
			if as, _ := ifi.Addrs(); len(as) > 0 {
				if ipn, ok := as[0].(*net.IPNet); ok {
					laddr = &net.UDPAddr{IP: ipn.IP}
				}
			}
		}
		addr = addr[i+1:]
	}
	ra, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		s.m.Log.Error("[%s] output %s: %v", s.Name, u.Raw, err)
		return
	}
	conn, err := net.DialUDP("udp", laddr, ra)
	if err != nil {
		s.m.Log.Error("[%s] output %s: %v", s.Name, u.Raw, err)
		return
	}
	defer conn.Close()
	c := s.Hub.Sub(4096)
	defer s.Hub.Unsub(c)
	rtp := u.Format == "rtp"
	var seq uint16
	pkt := make([]byte, 0, 12+7*188)
	for {
		select {
		case <-ctx.Done():
			return
		case b, ok := <-c:
			if !ok {
				return
			}
			for i := 0; i < len(b); i += 7 * 188 {
				j := min(i+7*188, len(b))
				pkt = pkt[:0]
				if rtp {
					t := uint32(time.Now().UnixNano() / 11111)
					pkt = append(pkt, 0x80, 33, byte(seq>>8), byte(seq), byte(t>>24), byte(t>>16), byte(t>>8), byte(t), 0, 0, 0, 1)
					seq++
				}
				pkt = append(pkt, b[i:j]...)
				conn.Write(pkt)
			}
		}
	}
}

func atoi(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	return n
}

func firstNonEmpty(a ...string) string {
	for _, x := range a {
		if x != "" {
			return x
		}
	}
	return ""
}
