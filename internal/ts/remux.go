package ts

// Remux selects one program (SPTS) from a multi program stream and rewrites PAT,
// or passes the whole transport stream through (MPTS) while still learning PSI.
type Remux struct {
	PNR      uint16 // 0 = keep all programs
	SetPNR   uint16
	SetTSID  uint16
	PassSDT  bool
	PassEIT  bool
	NoFilter bool // pass all PIDs of the program's transport stream
	NoSDT    bool
	NoEIT    bool
	StripCA  bool // input is descrambled: drop CA descriptors

	sdtSec, eitSec      Section
	pmtCC, sdtCC, eitCC byte

	patSec  Section
	pmtSec  Section
	tsid    uint16
	pmtPID  uint16
	pids    map[uint16]bool
	patCC   byte
	patVer  byte
	lastPAT []byte
	pmtVer  int

	PMT      *PMT
	Programs []Program
}

// Process returns the output packets for a chunk of input packets.
func (r *Remux) Process(in []byte, out []byte) []byte {
	if r.pids == nil {
		r.pids = map[uint16]bool{}
		r.pmtVer = -1
	}
	for i := 0; i+PacketSize <= len(in); i += PacketSize {
		p := in[i : i+PacketSize]
		if p[0] != 0x47 {
			continue
		}
		pid := PID(p)
		switch {
		case pid == 0:
			for _, sec := range r.patSec.Push(p) {
				r.onPAT(sec)
			}
			if r.PNR == 0 {
				out = append(out, p...)
			} else if PUSI(p) && r.lastPAT != nil {
				out = append(out, Packetize(0, r.lastPAT, &r.patCC)...)
			}
			continue
		case pid == r.pmtPID && r.pmtPID != 0:
			for _, sec := range r.pmtSec.Push(p) {
				r.onPMT(sec)
				if r.PNR != 0 && !r.NoFilter && r.PMT != nil && r.PMT.PNR == r.PNR {
					ns, pids := rewritePMT(sec, r.StripCA, r.SetPNR)
					if pids != nil {
						r.pids = pids
					}
					out = append(out, Packetize(r.pmtPID, ns, &r.pmtCC)...)
				}
			}
			if r.PNR == 0 || r.NoFilter {
				out = append(out, p...)
			}
			continue
		}
		switch {
		case r.PNR == 0 || r.NoFilter || r.pids[pid] || pid == 0x14:
			out = append(out, p...)
		case pid == 0x11 && r.PassSDT, pid == 0x12 && r.PassEIT:
			out = append(out, p...)
		case pid == 0x11 && !r.NoSDT:
			for _, sec := range r.sdtSec.Push(p) {
				if ns := filterSDT(sec, r.PNR, r.SetPNR, r.StripCA); ns != nil {
					out = append(out, Packetize(0x11, ns, &r.sdtCC)...)
				}
			}
		case pid == 0x12 && !r.NoEIT:
			for _, sec := range r.eitSec.Push(p) {
				if ns := filterEIT(sec, r.PNR, r.SetPNR); ns != nil {
					out = append(out, Packetize(0x12, ns, &r.eitCC)...)
				}
			}
		}
	}
	return out
}

func (r *Remux) onPAT(sec []byte) {
	tsid, progs := ParsePAT(sec)
	r.tsid = tsid
	r.Programs = progs
	want := r.PNR
	for _, pr := range progs {
		if want == 0 && r.pmtPID == 0 {
			r.pmtPID = pr.PMT // learn the first program for analysis in MPTS mode
		}
		if want != 0 && pr.PNR == want {
			if r.pmtPID != pr.PMT {
				r.pmtPID = pr.PMT
				r.pmtSec = Section{}
				r.patVer++
			}
		}
	}
	if want != 0 && r.pmtPID != 0 {
		pnr := want
		if r.SetPNR != 0 {
			pnr = r.SetPNR
		}
		t := tsid
		if r.SetTSID != 0 {
			t = r.SetTSID
		}
		r.lastPAT = BuildPAT(t, r.patVer, []Program{{pnr, r.pmtPID}})
	}
}

func (r *Remux) onPMT(sec []byte) {
	m := ParsePMT(sec)
	if m == nil || (r.PNR != 0 && m.PNR != r.PNR) {
		return
	}
	r.PMT = m
	pids := map[uint16]bool{m.PCR: true}
	for _, es := range m.Streams {
		pids[es.PID] = true
	}
	r.pids = pids
}
