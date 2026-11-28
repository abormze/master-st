package ts

// Service is one SDT entry.
type Service struct {
	SID      uint16
	Name     string
	Provider string
	Type     byte
	FreeCA   bool
}

// ParseSDT parses an SDT actual (table 0x42) section.
func ParseSDT(sec []byte) (tsid uint16, out []Service) {
	if len(sec) < 15 || sec[0] != 0x42 {
		return 0, nil
	}
	tsid = uint16(sec[3])<<8 | uint16(sec[4])
	end := len(sec) - 4
	for i := 11; i+5 <= end; {
		sv := Service{SID: uint16(sec[i])<<8 | uint16(sec[i+1]), FreeCA: sec[i+3]&0x10 != 0}
		l := int(sec[i+3]&0x0f)<<8 | int(sec[i+4])
		d := sec[i+5 : min(i+5+l, end)]
		walk(d, func(t byte, b []byte) {
			if t != 0x48 || len(b) < 2 {
				return
			}
			sv.Type = b[0]
			pl := int(b[1])
			if 2+pl > len(b) {
				return
			}
			sv.Provider = dvbText(b[2 : 2+pl])
			if 3+pl <= len(b) {
				nl := int(b[2+pl])
				if 3+pl+nl <= len(b) {
					sv.Name = dvbText(b[3+pl : 3+pl+nl])
				}
			}
		})
		out = append(out, sv)
		i += 5 + l
	}
	return
}

// dvbText decodes the common DVB string encodings (Latin, UTF-8, Arabic ISO 8859-6).
func dvbText(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	arabic := false
	switch {
	case b[0] == 0x15:
		b = b[1:]
		return clean(string(b))
	case b[0] == 0x10 && len(b) >= 3:
		arabic = b[2] == 6
		b = b[3:]
	case b[0] == 0x07:
		arabic = true
		b = b[1:]
	case b[0] < 0x20:
		b = b[1:]
	}
	r := make([]rune, 0, len(b))
	for _, c := range b {
		switch {
		case c >= 0x80 && c < 0xa0:
			continue
		case arabic && c >= 0xa0:
			r = append(r, rune(c)+0x0560)
		default:
			r = append(r, rune(c))
		}
	}
	return clean(string(r))
}

func clean(s string) string {
	out := make([]rune, 0, len(s))
	for _, c := range s {
		if c >= 0x20 && c != 0xfffd {
			out = append(out, c)
		}
	}
	return string(out)
}
