package ts

import "testing"

func sec(b ...byte) []byte {
	s := append([]byte{}, b...)
	return withCRC(s)
}

func TestSPTSLikeAstra(t *testing.T) {
	pat := BuildPAT(5, 0, []Program{{1, 0x800}, {2, 0x900}})
	// PMT pnr 1: CA+scrambling desc, video 0x200 (CA desc), mp2 0x1010, s302m 0x1030 (BSSD), AC3 private 0x1050
	pmt := sec(0x02, 0xb0, 0, 0x00, 0x01, 0xc1, 0, 0, 0xe2, 0x00, 0xf0, 9,
		0x09, 4, 0x26, 0x10, 0xe0, 0x20, 0x65, 1, 0x10,
		0x1b, 0xe2, 0x00, 0xf0, 6, 0x09, 4, 0x26, 0x10, 0xe0, 0x20,
		0x03, 0xf0, 0x10, 0xf0, 0,
		0x06, 0xf0, 0x30, 0xf0, 6, 0x05, 4, 'B', 'S', 'S', 'D',
		0x06, 0xf0, 0x50, 0xf0, 3, 0x6a, 1, 0)
	sdt := sec(0x42, 0xf0, 0, 0, 5, 0xc1, 0, 0, 0, 1, 0xff,
		0x00, 0x02, 0xfc, 0x80, 0,
		0x00, 0x01, 0xfc, 0x90, 3, 0x48, 1, 0)
	eit1 := sec(0x4e, 0xf0, 0, 0x00, 0x01, 0xc1, 0, 0, 0, 5, 0, 1, 0, 0x4e)
	eit2 := sec(0x4e, 0xf0, 0, 0x00, 0x02, 0xc1, 0, 0, 0, 5, 0, 1, 0, 0x4e)
	var cc byte
	var in []byte
	for _, x := range []struct {
		pid uint16
		s   []byte
	}{{0, pat}, {0x800, pmt}, {0x11, sdt}, {0x12, eit1}, {0x12, eit2}, {1, sec(0x01, 0xb0, 0, 0xff, 0xff, 0xc1, 0, 0)}, {0x14, []byte{0x70, 0x70, 5, 1, 2, 3, 4, 5}}} {
		in = append(in, Packetize(x.pid, x.s, &cc)...)
	}
	for _, pid := range []uint16{0x200, 0x1010, 0x1030, 0x1050} {
		p := make([]byte, 188)
		p[0], p[1], p[2], p[3] = 0x47, byte(pid>>8), byte(pid), 0x10
		in = append(in, p...)
	}
	r := &Remux{PNR: 1, StripCA: true}
	out := r.Process(append(in, in...), nil)
	got := map[uint16]int{}
	var pmts, sdts, eits Section
	var opmt, osdt []byte
	neit := 0
	for i := 0; i+188 <= len(out); i += 188 {
		p := out[i : i+188]
		got[PID(p)]++
		switch PID(p) {
		case 0x800:
			for _, s := range pmts.Push(p) {
				opmt = s
			}
		case 0x11:
			for _, s := range sdts.Push(p) {
				osdt = s
			}
		case 0x12:
			for _, s := range eits.Push(p) {
				if s[4] != 1 {
					t.Fatalf("foreign EIT %x", s[:5])
				}
				neit++
			}
		}
	}
	for _, pid := range []uint16{1, 0x14, 0x1030} {
		if got[pid] != 0 {
			t.Errorf("pid %#x must be dropped", pid)
		}
	}
	for _, pid := range []uint16{0, 0x800, 0x11, 0x12, 0x200, 0x1010, 0x1050} {
		if got[pid] == 0 {
			t.Errorf("pid %#x missing", pid)
		}
	}
	m := ParsePMT(opmt)
	if m == nil || len(m.Streams) != 3 || len(m.CAIDs) != 0 || hasDesc(opmt[12:12+int(opmt[11])], 0x65) {
		t.Fatalf("pmt %x", opmt)
	}
	if osdt == nil || len(osdt) != 11+8+4 || osdt[11] != 0 || osdt[12] != 1 || osdt[14]&0x10 != 0 {
		t.Fatalf("sdt %x", osdt)
	}
	if neit == 0 {
		t.Fatal("no EIT")
	}
}
