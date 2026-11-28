package engine

import (
	"errors"
	"sort"
	"time"

	"masterst/internal/dvb"
	"masterst/internal/ts"
)

// Scan lists the programs on an adapter's transponder by reading PAT, PMT and SDT
// from its running transport stream (the adapter keeps serving its streams).
func (m *Manager) Scan(id string, wait time.Duration) (map[string]any, error) {
	a := m.adapter(id)
	if a == nil {
		return nil, errors.New("adapter not found or disabled")
	}
	deadline := time.Now().Add(wait)
	for {
		a.mu.Lock()
		lock := a.status.Status&dvb.FeHasLock != 0
		passive, aerr := a.passive, a.err
		a.mu.Unlock()
		if lock || passive {
			break
		}
		if time.Now().After(deadline) {
			if aerr != "" {
				return nil, errors.New("no signal: " + aerr)
			}
			return nil, errors.New("no signal (no lock): check frequency, polarization, symbol rate and LNB")
		}
		time.Sleep(300 * time.Millisecond)
	}
	c := a.hub.Sub(4096)
	defer a.hub.Unsub(c)
	var pat, sdt ts.Section
	pmtSec := map[uint16]*ts.Section{}
	pmtPID := map[uint16]uint16{}
	pmts := map[uint16]*ts.PMT{}
	svc := map[uint16]ts.Service{}
	var tsid uint16
	gotPAT, gotSDT := false, false
	end := time.After(12 * time.Second)
	t0 := time.Now()
loop:
	for {
		select {
		case b, ok := <-c:
			if !ok {
				break loop
			}
			for i := 0; i+ts.PacketSize <= len(b); i += ts.PacketSize {
				p := b[i : i+ts.PacketSize]
				if p[0] != 0x47 {
					continue
				}
				pid := ts.PID(p)
				switch {
				case pid == 0:
					for _, s := range pat.Push(p) {
						id, progs := ts.ParsePAT(s)
						if len(progs) > 0 {
							tsid, gotPAT = id, true
							for _, pr := range progs {
								if _, ok := pmtSec[pr.PMT]; !ok {
									pmtSec[pr.PMT] = &ts.Section{}
								}
								pmtPID[pr.PNR] = pr.PMT
							}
						}
					}
				case pid == 0x11:
					for _, s := range sdt.Push(p) {
						if _, list := ts.ParseSDT(s); list != nil {
							for _, sv := range list {
								svc[sv.SID] = sv
							}
							gotSDT = true
						}
					}
				default:
					if sec := pmtSec[pid]; sec != nil {
						for _, s := range sec.Push(p) {
							if pm := ts.ParsePMT(s); pm != nil {
								pmts[pm.PNR] = pm
							}
						}
					}
				}
			}
			if gotPAT && len(pmts) >= len(pmtPID) && (gotSDT || time.Since(t0) > 6*time.Second) {
				break loop
			}
		case <-end:
			break loop
		}
	}
	if !gotPAT {
		return nil, errors.New("signal locked but no programs found (no PAT)")
	}
	var out []map[string]any
	for pnr, pid := range pmtPID {
		sv := svc[pnr]
		ch := map[string]any{"pnr": pnr, "pmt": pid, "name": sv.Name, "provider": sv.Provider}
		scr := sv.FreeCA
		if pm := pmts[pnr]; pm != nil {
			var es []map[string]any
			for _, e := range pm.Streams {
				es = append(es, map[string]any{"pid": e.PID, "type": ts.ESKind(e.Type), "codec": ts.CodecName(e.Type), "lang": e.Lang})
			}
			ch["es"] = es
			if len(pm.CAIDs) > 0 {
				scr = true
				ch["caid"] = pm.CAIDs
			}
		}
		ch["scrambled"] = scr
		out = append(out, ch)
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["pnr"].(uint16) < out[j]["pnr"].(uint16) })
	return map[string]any{"tsid": tsid, "channels": out}, nil
}
