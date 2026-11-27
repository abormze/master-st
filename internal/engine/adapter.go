package engine

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"masterst/internal/config"
	"masterst/internal/dvb"
)

// Adapter runs one dvb_tune entry and fans its full transport stream out to streams.
type Adapter struct {
	ID   string
	Name string
	cfg  config.M
	hub  *Hub
	m    *Manager

	cancel context.CancelFunc
	done   chan struct{}

	mu      sync.Mutex
	status  dvb.Status
	bytes   int64
	bitrate int
	passive bool
	err     string
}

func (m *Manager) newAdapter(c config.M) *Adapter {
	return &Adapter{ID: config.Str(c, "id"), Name: config.Str(c, "name"), cfg: c, hub: NewHub(), m: m, done: make(chan struct{})}
}

func tuneFrom(c config.M) dvb.Tune {
	n := func(k string) int { return int(config.Num(c, k)) }
	t := dvb.Tune{
		Adapter: n("adapter"), Device: n("device"), Type: strings.ToUpper(config.Str(c, "type")),
		Frequency: n("frequency"), SymbolRate: n("symbolrate"), Polarization: config.Str(c, "polarization"),
		LOF1: n("lof1"), LOF2: n("lof2"), SLOF: n("slof"), Diseqc: n("diseqc"), Tone: config.Bool(c, "tone"),
		Modulation: config.Str(c, "modulation"), FEC: config.Str(c, "fec"), Rolloff: config.Str(c, "rolloff"),
		StreamID: n("stream_id"), Bandwidth: n("bandwidth"), Budget: config.Bool(c, "budget"),
		BufferSize: n("buffer_size") * 1024,
	}
	if lnb := config.Str(c, "lnb"); lnb != "" && t.LOF1 == 0 {
		p := strings.Split(lnb, ":")
		if len(p) == 3 {
			t.LOF1, t.LOF2, t.SLOF = dvb.Atoi(p[0]), dvb.Atoi(p[1]), dvb.Atoi(p[2])
		}
	}
	return t
}

func (a *Adapter) start() {
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	go a.run(ctx)
}

func (a *Adapter) stop() {
	if a.cancel != nil {
		a.cancel()
		if !waitDone(a.done, stopTimeout) {
			a.m.Log.Warn("[%s] adapter did not stop in %v, detached", a.label(), stopTimeout)
		}
	}
	a.hub.Close()
}

func (a *Adapter) label() string {
	t := tuneFrom(a.cfg)
	return fmt.Sprintf("dvb_input %d:%d", t.Adapter, t.Device)
}

func (a *Adapter) run(ctx context.Context) {
	defer close(a.done)
	t := tuneFrom(a.cfg)
	for ctx.Err() == nil {
		fe, err := dvb.Open(t, true)
		if err == nil && fe.Passive && !a.m.Passive && !config.Bool(a.cfg, "shared") {
			// someone else owns the tuner; read only when allowed
			a.m.Log.Warn("[%s] frontend busy, reading in shared mode", a.label())
		}
		if err == nil && !fe.Passive && a.m.Passive {
			fe.Close()
			err = fmt.Errorf("adapter is free but the panel runs in passive mode; not tuning")
		}
		if err != nil {
			a.setErr(err.Error())
			a.m.Log.Error("[%s] %v", a.label(), err)
			sleepCtx(ctx, 5*time.Second)
			continue
		}
		a.mu.Lock()
		a.passive = fe.Passive
		a.err = ""
		a.mu.Unlock()
		if !fe.Passive {
			a.m.Log.Info("[%s] %s frequency:%d %s symbolrate:%d", a.label(), t.Type, t.Frequency, t.Polarization, t.SymbolRate)
		}
		a.session(ctx, fe)
		fe.Close()
		sleepCtx(ctx, time.Second)
	}
}

func (a *Adapter) setErr(s string) {
	a.mu.Lock()
	a.err = s
	a.mu.Unlock()
}

// session reads until the context ends or the lock is lost for too long.
func (a *Adapter) session(ctx context.Context, fe *dvb.Frontend) {
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r, err := fe.OpenStream()
	if err != nil {
		a.m.Log.Error("[%s] %v", a.label(), err)
		sleepCtx(ctx, 5*time.Second)
		return
	}
	go func() { <-sctx.Done(); r.Close() }()
	go func() {
		defer cancel()
		var al aligner
		buf := make([]byte, 188*512)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				a.mu.Lock()
				a.bytes += int64(n)
				a.mu.Unlock()
				al.push(buf[:n], a.hub.Send)
			}
			if err != nil {
				if sctx.Err() == nil && !isOverflow(err) {
					a.m.Log.Error("[%s] read: %v", a.label(), err)
					return
				}
				if sctx.Err() != nil {
					return
				}
			}
		}
	}()
	noLock := 0
	tk := time.NewTicker(time.Second)
	defer tk.Stop()
	last := time.Now()
	for {
		select {
		case <-sctx.Done():
			return
		case <-tk.C:
		}
		st := fe.Status()
		a.mu.Lock()
		d := time.Since(last).Seconds()
		last = time.Now()
		a.bitrate = int(float64(a.bytes*8) / d / 1000)
		a.bytes = 0
		a.status = st
		br := a.bitrate
		a.mu.Unlock()
		a.m.emit("adapter_event", map[string]any{
			"dvb_id": a.ID, "status": st.Status, "signal": st.Signal, "snr": st.SNR,
			"signal_db": st.SignalDB, "snr_db": st.SNRDB, "ber": st.BER, "unc": st.UNC, "bitrate": br,
		})
		if st.Status&dvb.FeHasLock == 0 {
			noLock++
			if noLock%10 == 1 {
				a.m.Log.Warn("[%s] fe has no lock. status:%s", a.label(), dvb.StatusText(st.Status))
			}
			if noLock >= 30 && !fe.Passive && !config.Bool(a.cfg, "no_restart") {
				a.m.Log.Warn("[%s] restarting adapter", a.label())
				return
			}
		} else {
			if noLock > 0 {
				a.m.Log.Info("[%s] fe has lock. signal:%d%% snr:%d%%", a.label(), st.Signal, st.SNR)
			}
			noLock = 0
		}
	}
}

// stopTimeout bounds how long Apply waits for a stopping adapter or stream, so a
// hung driver call can never hold the manager lock.
const stopTimeout = 5 * time.Second

func waitDone(done <-chan struct{}, d time.Duration) bool {
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

func isOverflow(err error) bool {
	return strings.Contains(err.Error(), "overflow")
}

func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// Info returns the current adapter state for the API.
func (a *Adapter) Info() map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := a.status
	return map[string]any{
		"dvb_id": a.ID, "status": st.Status, "signal": st.Signal, "snr": st.SNR, "signal_db": st.SignalDB,
		"snr_db": st.SNRDB, "ber": st.BER, "unc": st.UNC, "bitrate": a.bitrate, "shared": a.passive, "error": a.err,
	}
}
