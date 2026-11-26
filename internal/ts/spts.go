package ts

// Astra compatible SPTS output: the PMT, SDT and EIT p/f are rebuilt for the selected program.

func withCRC(s []byte) []byte {
	l := len(s) + 4 - 3
	s[1] = s[1]&0xf0 | byte(l>>8)&0x0f
	s[2] = byte(l)
	c := CRC32(s)
	return append(s, byte(c>>24), byte(c>>16), byte(c>>8), byte(c))
}

func dropDesc(d []byte, tags ...byte) []byte {
	var out []byte
	walk(d, func(t byte, b []byte) {
		for _, x := range tags {
			if t == x {
				return
			}
		}
		out = append(out, t, byte(len(b)))
		out = append(out, b...)
	})
	return out
}

// privateKnown reports whether a stream_type 0x06 ES carries audio/teletext/subtitles.
func privateKnown(d []byte) bool {
	return hasDesc(d, 0x46, 0x56, 0x59, 0x6a, 0x7a, 0x7b, 0x7c, 0x81)
}

// rewritePMT drops unknown private data ES (like Astra), optionally CA descriptors, and sets the PNR.
func rewritePMT(sec []byte, stripCA bool, pnr uint16) ([]byte, map[uint16]bool) {
	end := len(sec) - 4
	il := int(sec[10]&0x0f)<<8 | int(sec[11])
	if 12+il > end {
		return sec, nil
	}
	pi := sec[12 : 12+il]
	if stripCA {
		pi = dropDesc(pi, 0x09, 0x65)
	}
	s := append([]byte{}, sec[:10]...)
	if pnr != 0 {
		s[3], s[4] = byte(pnr>>8), byte(pnr)
	}
	s = append(s, 0xf0|byte(len(pi)>>8), byte(len(pi)))
	s = append(s, pi...)
	pids := map[uint16]bool{uint16(sec[8]&0x1f)<<8 | uint16(sec[9]): true}
	for i := 12 + il; i+5 <= end; {
		l := int(sec[i+3]&0x0f)<<8 | int(sec[i+4])
		if i+5+l > end {
			break
		}
		d := sec[i+5 : i+5+l]
		pid := uint16(sec[i+1]&0x1f)<<8 | uint16(sec[i+2])
		if sec[i] != 0x06 || privateKnown(d) {
			if stripCA {
				d = dropDesc(d, 0x09)
			}
			s = append(s, sec[i], sec[i+1], sec[i+2], 0xf0|byte(len(d)>>8), byte(len(d)))
			s = append(s, d...)
			pids[pid] = true
		}
		i += 5 + l
	}
	return withCRC(s), pids
}

// filterSDT keeps only the service sid of an SDT actual section (renumbered to pnr).
func filterSDT(sec []byte, sid, pnr uint16, stripCA bool) []byte {
	if len(sec) < 15 || sec[0] != 0x42 {
		return nil
	}
	end := len(sec) - 4
	for i := 11; i+5 <= end; {
		l := int(sec[i+3]&0x0f)<<8 | int(sec[i+4])
		if i+5+l > end {
			return nil
		}
		if uint16(sec[i])<<8|uint16(sec[i+1]) == sid {
			s := append([]byte{}, sec[:11]...)
			s[6], s[7] = 0, 0
			e := append([]byte{}, sec[i:i+5+l]...)
			if pnr != 0 {
				e[0], e[1] = byte(pnr>>8), byte(pnr)
			}
			if stripCA {
				e[3] &^= 0x10
			}
			return withCRC(append(s, e...))
		}
		i += 5 + l
	}
	return nil
}

// filterEIT keeps EIT present/following actual of service sid (renumbered to pnr).
func filterEIT(sec []byte, sid, pnr uint16) []byte {
	if len(sec) < 18 || sec[0] != 0x4e || uint16(sec[3])<<8|uint16(sec[4]) != sid {
		return nil
	}
	if pnr == 0 || pnr == sid {
		return sec
	}
	s := append([]byte{}, sec[:len(sec)-4]...)
	s[3], s[4] = byte(pnr>>8), byte(pnr)
	return withCRC(s)
}
