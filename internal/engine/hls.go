package engine

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"time"

	"masterst/internal/ts"
)

type segment struct {
	seq  int
	dur  float64
	data []byte
}

// HLS cuts the live stream into in-memory segments on keyframes.
type HLS struct {
	mu       sync.Mutex
	segs     []segment
	cur      bytes.Buffer
	curStart time.Time
	seq      int
	target   float64
	keep     int
	lastUse  time.Time
	pat, pmt []byte
	stopped  bool
}

func NewHLS(duration float64, quantity int) *HLS {
	if duration <= 0 {
		duration = 3
	}
	if quantity <= 0 {
		quantity = 4
	}
	return &HLS{target: duration, keep: quantity, lastUse: time.Now()}
}

func (h *HLS) Feed(b []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopped {
		return
	}
	for i := 0; i+ts.PacketSize <= len(b); i += ts.PacketSize {
		p := b[i : i+ts.PacketSize]
		pid := ts.PID(p)
		if ts.PUSI(p) {
			if pl := ts.Payload(p); len(pl) > 1 && int(pl[0])+1 < len(pl) {
				switch tid := pl[int(pl[0])+1]; {
				case pid == 0 && tid == 0x00:
					h.pat = append(h.pat[:0], p...)
				case tid == 0x02:
					h.pmt = append(h.pmt[:0], p...)
				}
			}
		}
		if h.curStart.IsZero() {
			h.curStart = time.Now()
		}
		el := time.Since(h.curStart).Seconds()
		if h.cur.Len() > 0 && ((ts.RandomAccess(p) && el >= h.target) || el >= h.target*3) {
			h.cut(el)
		}
		if h.cur.Len() == 0 && len(h.pat) > 0 && pid != 0 {
			h.cur.Write(h.pat)
			h.cur.Write(h.pmt)
		}
		h.cur.Write(p)
	}
}

func (h *HLS) cut(dur float64) {
	h.segs = append(h.segs, segment{seq: h.seq, dur: dur, data: append([]byte{}, h.cur.Bytes()...)})
	h.seq++
	if len(h.segs) > h.keep+2 {
		h.segs = h.segs[len(h.segs)-h.keep-2:]
	}
	h.cur.Reset()
	h.curStart = time.Now()
}

func (h *HLS) Touch() { h.mu.Lock(); h.lastUse = time.Now(); h.mu.Unlock() }

func (h *HLS) Idle() time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	return time.Since(h.lastUse)
}

func (h *HLS) Stop() { h.mu.Lock(); h.stopped = true; h.segs = nil; h.mu.Unlock() }

// Playlist renders the media playlist with segment URLs relative to the playlist.
func (h *HLS) Playlist(query string) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lastUse = time.Now()
	n := len(h.segs)
	if n == 0 {
		return "", false
	}
	start := 0
	if n > h.keep {
		start = n - h.keep
	}
	var sb strings.Builder
	maxd := h.target
	for _, s := range h.segs[start:] {
		if s.dur > maxd {
			maxd = s.dur
		}
	}
	fmt.Fprintf(&sb, "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:%d\n#EXT-X-MEDIA-SEQUENCE:%d\n", int(maxd+0.999), h.segs[start].seq)
	for _, s := range h.segs[start:] {
		fmt.Fprintf(&sb, "#EXTINF:%.3f,\n%d.ts%s\n", s.dur, s.seq, query)
	}
	return sb.String(), true
}

func (h *HLS) Segment(seq int) []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lastUse = time.Now()
	for _, s := range h.segs {
		if s.seq == seq {
			return s.data
		}
	}
	return nil
}

// HLS returns the stream segmenter, creating it on first use.
func (s *Stream) HLS(duration float64, quantity int) *HLS {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hls == nil {
		s.hls = NewHLS(duration, quantity)
	}
	return s.hls
}

// ReapHLS drops segmenters nobody requested for the timeout.
func (m *Manager) ReapHLS(timeout time.Duration) {
	for _, s := range m.Streams() {
		s.mu.Lock()
		h := s.hls
		if h != nil && h.Idle() > timeout {
			h.Stop()
			s.hls = nil
		}
		s.mu.Unlock()
	}
}
