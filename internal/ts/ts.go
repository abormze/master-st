// Package ts has the MPEG-TS helpers used by the stream engine:
// PSI parsing, single program (SPTS) remuxing and stream analysis.
package ts


const PacketSize = 188

func PID(p []byte) uint16      { return uint16(p[1]&0x1f)<<8 | uint16(p[2]) }
func PUSI(p []byte) bool       { return p[1]&0x40 != 0 }
func Scrambled(p []byte) bool  { return p[3]&0xc0 != 0 }
func HasPayload(p []byte) bool { return p[3]&0x10 != 0 }
func CC(p []byte) byte         { return p[3] & 0x0f }

// Payload returns the payload part of the packet (nil when there is none).
func Payload(p []byte) []byte {
	if !HasPayload(p) {
		return nil
	}
	off := 4
	if p[3]&0x20 != 0 {
		off += 1 + int(p[4])
	}
	if off >= PacketSize {
		return nil
	}
	return p[off:PacketSize]
}

// RandomAccess reports the adaptation field random_access_indicator (keyframe start).
func RandomAccess(p []byte) bool {
	return p[3]&0x20 != 0 && p[4] > 0 && p[5]&0x40 != 0
}

// PCR returns the program clock reference in 27MHz units.
func PCR(p []byte) (uint64, bool) {
	if p[3]&0x20 == 0 || p[4] < 7 || p[5]&0x10 == 0 {
		return 0, false
	}
	b := uint64(p[6])<<25 | uint64(p[7])<<17 | uint64(p[8])<<9 | uint64(p[9])<<1 | uint64(p[10])>>7
	ext := uint64(p[10]&1)<<8 | uint64(p[11])
	return b*300 + ext, true
}

var crcTable = makeCRCTable()

func makeCRCTable() *[256]uint32 {
	var t [256]uint32
	for i := 0; i < 256; i++ {
		c := uint32(i) << 24
		for j := 0; j < 8; j++ {
			if c&0x80000000 != 0 {
				c = c<<1 ^ 0x04c11db7
			} else {
				c <<= 1
			}
		}
		t[i] = c
	}
	return &t
}


// CRC32 is the MPEG-2 CRC used by PSI sections.
func CRC32(b []byte) uint32 {
	c := uint32(0xffffffff)
	for _, x := range b {
		c = c<<8 ^ crcTable[byte(c>>24)^x]
	}
	return c
}

// Section assembles PSI sections for one PID.
type Section struct {
	buf  []byte
	need int
}

// Push feeds a packet and returns complete sections (table_id ... CRC).
func (s *Section) Push(p []byte) [][]byte {
	pl := Payload(p)
	if pl == nil {
		return nil
	}
	var out [][]byte
	if PUSI(p) {
		ptr := int(pl[0])
		if 1+ptr > len(pl) {
			s.buf = nil
			return nil
		}
		if s.buf != nil {
			s.buf = append(s.buf, pl[1:1+ptr]...)
			out = s.drain(out)
		}
		s.buf = append([]byte{}, pl[1+ptr:]...)
		s.need = 0
	} else if s.buf != nil {
		s.buf = append(s.buf, pl...)
	}
	return s.drain(out)
}

func (s *Section) drain(out [][]byte) [][]byte {
	for s.buf != nil {
		if len(s.buf) < 3 || s.buf[0] == 0xff {
			if len(s.buf) > 0 && s.buf[0] == 0xff {
				s.buf = nil
			}
			return out
		}
		n := 3 + (int(s.buf[1]&0x0f)<<8 | int(s.buf[2]))
		if len(s.buf) < n {
			if n > 4096 {
				s.buf = nil
			}
			return out
		}
		sec := s.buf[:n]
		if n >= 7 && CRC32(sec) == 0 {
			out = append(out, append([]byte{}, sec...))
		}
		s.buf = s.buf[n:]
		if len(s.buf) == 0 {
			s.buf = nil
		}
	}
	return out
}

type Program struct {
	PNR uint16
	PMT uint16
}

// ParsePAT returns programs (PNR 0 = NIT is skipped) and the transport stream id.
func ParsePAT(sec []byte) (tsid uint16, progs []Program) {
	if len(sec) < 12 || sec[0] != 0 {
		return 0, nil
	}
	tsid = uint16(sec[3])<<8 | uint16(sec[4])
	for i := 8; i+4 <= len(sec)-4; i += 4 {
		pnr := uint16(sec[i])<<8 | uint16(sec[i+1])
		pid := uint16(sec[i+2]&0x1f)<<8 | uint16(sec[i+3])
		if pnr != 0 {
			progs = append(progs, Program{pnr, pid})
		}
	}
	return
}

type ES struct {
	Type byte
	PID  uint16
	Lang string
}

type PMT struct {
	PNR     uint16
	PCR     uint16
	Streams []ES
	CAIDs   []uint16
}

func ParsePMT(sec []byte) *PMT {
	if len(sec) < 16 || sec[0] != 2 {
		return nil
	}
	m := &PMT{PNR: uint16(sec[3])<<8 | uint16(sec[4]), PCR: uint16(sec[8]&0x1f)<<8 | uint16(sec[9])}
	il := int(sec[10]&0x0f)<<8 | int(sec[11])
	end := len(sec) - 4
	i := 12
	m.CAIDs = append(m.CAIDs, caids(sec[i:min(i+il, end)])...)
	i += il
	for i+5 <= end {
		es := ES{Type: sec[i], PID: uint16(sec[i+1]&0x1f)<<8 | uint16(sec[i+2])}
		l := int(sec[i+3]&0x0f)<<8 | int(sec[i+4])
		d := sec[i+5 : min(i+5+l, end)]
		es.Lang = lang(d)
		if es.Type == 6 && hasDesc(d, 0x6a, 0x7a, 0x81) {
			es.Type = 0x81
		}
		m.CAIDs = append(m.CAIDs, caids(d)...)
		m.Streams = append(m.Streams, es)
		i += 5 + l
	}
	return m
}

func walk(d []byte, f func(tag byte, body []byte)) {
	for i := 0; i+2 <= len(d); {
		l := int(d[i+1])
		if i+2+l > len(d) {
			return
		}
		f(d[i], d[i+2:i+2+l])
		i += 2 + l
	}
}

func caids(d []byte) (out []uint16) {
	walk(d, func(t byte, b []byte) {
		if t == 9 && len(b) >= 2 {
			out = append(out, uint16(b[0])<<8|uint16(b[1]))
		}
	})
	return
}

func lang(d []byte) (s string) {
	walk(d, func(t byte, b []byte) {
		if t == 0x0a && len(b) >= 3 && s == "" {
			s = string(b[:3])
		}
	})
	return
}

func hasDesc(d []byte, tags ...byte) (ok bool) {
	walk(d, func(t byte, _ []byte) {
		for _, x := range tags {
			if t == x {
				ok = true
			}
		}
	})
	return
}

// ESKind classifies an elementary stream type.
func ESKind(t byte) string {
	switch t {
	case 0x01, 0x02, 0x10, 0x1b, 0x24, 0x42, 0xea:
		return "video"
	case 0x03, 0x04, 0x0f, 0x11, 0x81, 0x87:
		return "audio"
	}
	return "data"
}

func CodecName(t byte) string {
	switch t {
	case 0x01:
		return "MPEG-1"
	case 0x02:
		return "MPEG-2"
	case 0x1b:
		return "H.264"
	case 0x24:
		return "HEVC"
	case 0x03, 0x04:
		return "MP2"
	case 0x0f:
		return "AAC"
	case 0x11:
		return "AAC-LATM"
	case 0x81:
		return "AC-3"
	case 0x87:
		return "E-AC-3"
	case 0x06:
		return "Private"
	}
	return "Data"
}

// Packetize splits a PSI section into TS packets on pid, advancing *cc.
func Packetize(pid uint16, sec []byte, cc *byte) []byte {
	var out []byte
	first := true
	for len(sec) > 0 || first {
		p := make([]byte, PacketSize)
		p[0] = 0x47
		p[1] = byte(pid>>8) & 0x1f
		p[2] = byte(pid)
		p[3] = 0x10 | (*cc & 0x0f)
		*cc++
		i := 4
		if first {
			p[1] |= 0x40
			p[4] = 0
			i = 5
			first = false
		}
		n := copy(p[i:], sec)
		sec = sec[n:]
		for j := i + n; j < PacketSize; j++ {
			p[j] = 0xff
		}
		out = append(out, p...)
	}
	return out
}

// BuildPAT makes a single program PAT section.
func BuildPAT(tsid uint16, version byte, progs []Program) []byte {
	l := 5 + 4*len(progs) + 4
	s := []byte{0x00, 0xb0 | byte(l>>8), byte(l), byte(tsid >> 8), byte(tsid), 0xc1 | (version&0x1f)<<1, 0, 0}
	for _, p := range progs {
		s = append(s, byte(p.PNR>>8), byte(p.PNR), 0xe0|byte(p.PMT>>8), byte(p.PMT))
	}
	c := CRC32(s)
	return append(s, byte(c>>24), byte(c>>16), byte(c>>8), byte(c))
}

// SetSectionPNR rewrites a PMT program number and fixes the CRC.
func SetSectionPNR(sec []byte, pnr uint16) []byte {
	s := append([]byte{}, sec[:len(sec)-4]...)
	s[3], s[4] = byte(pnr>>8), byte(pnr)
	c := CRC32(s)
	return append(s, byte(c>>24), byte(c>>16), byte(c>>8), byte(c))
}
