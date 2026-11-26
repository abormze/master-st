package ts

import (
	"sync"
	"time"
)

// Analyzer collects the per second stream statistics shown on the dashboard.
type Analyzer struct {
	mu        sync.Mutex
	lastCC    [8192]int16
	bytes     int64
	ccErr     int
	pesErr    int
	scrambled int
	packets   int
	videoPID  uint16
	since     time.Time

	Bitrate     int // kbit/s over the last window
	CCErrors    int
	PESErrors   int
	IsScrambled bool
	OnAir       bool
	TotalBytes  int64
	LastData    time.Time
}

func NewAnalyzer() *Analyzer {
	a := &Analyzer{since: time.Now()}
	for i := range a.lastCC {
		a.lastCC[i] = -1
	}
	return a
}

func (a *Analyzer) SetVideoPID(pid uint16) {
	a.mu.Lock()
	a.videoPID = pid
	a.mu.Unlock()
}

func (a *Analyzer) Feed(b []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.bytes += int64(len(b))
	a.TotalBytes += int64(len(b))
	a.LastData = time.Now()
	for i := 0; i+PacketSize <= len(b); i += PacketSize {
		p := b[i : i+PacketSize]
		if p[0] != 0x47 {
			continue
		}
		a.packets++
		pid := PID(p)
		if pid == 0x1fff {
			continue
		}
		if HasPayload(p) {
			cc := int16(CC(p))
			disc := p[3]&0x20 != 0 && p[4] > 0 && p[5]&0x80 != 0
			if last := a.lastCC[pid]; last >= 0 && !disc && (last+1)&0x0f != cc && last != cc {
				a.ccErr++
			}
			a.lastCC[pid] = cc
		}
		if Scrambled(p) {
			a.scrambled++
			continue
		}
		if pid == a.videoPID && PUSI(p) {
			pl := Payload(p)
			if len(pl) < 3 || pl[0] != 0 || pl[1] != 0 || pl[2] != 1 {
				a.pesErr++
			}
		}
	}
}

// Tick closes the statistics window; call once per second.
func (a *Analyzer) Tick() {
	a.mu.Lock()
	defer a.mu.Unlock()
	d := time.Since(a.since).Seconds()
	if d <= 0 {
		d = 1
	}
	a.Bitrate = int(float64(a.bytes*8) / d / 1000)
	a.CCErrors = a.ccErr
	a.PESErrors = a.pesErr
	a.IsScrambled = a.packets > 0 && a.scrambled*10 > a.packets
	a.OnAir = a.Bitrate > 0 && !a.IsScrambled
	a.bytes, a.ccErr, a.pesErr, a.scrambled, a.packets = 0, 0, 0, 0, 0
	a.since = time.Now()
}

func (a *Analyzer) Reset() {
	a.mu.Lock()
	for i := range a.lastCC {
		a.lastCC[i] = -1
	}
	a.mu.Unlock()
}
