package config

import (
	"strings"
	"unicode"
)

// Clean maps look-alike characters pasted from chat apps (𝟭𝟭𝟲, ١١٦, １１６, 𝗘𝟳) to ASCII
// and trims invisible spaces, so numbers and BISS keys parse.
func Clean(s string) string {
	ok := true
	for _, r := range s {
		if r > 0x7e {
			ok = false
			break
		}
	}
	if ok {
		return strings.TrimSpace(s)
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 0x1D7CE && r <= 0x1D7FF:
			r = '0' + (r-0x1D7CE)%10
		case r >= 0x1D400 && r <= 0x1D6A3:
			if x := (r - 0x1D400) % 52; x < 26 {
				r = 'A' + x
			} else {
				r = 'a' + x - 26
			}
		case r >= 0xFF01 && r <= 0xFF5E:
			r = r - 0xFF01 + '!'
		case unicode.IsDigit(r) && r > 0x7f:
			r = '0' + digitValue(r)
		case r == 0x200B || r == 0x200C || r == 0x200D || r == 0x200E || r == 0x200F || r == 0xFEFF || r == 0x2066 || r == 0x2067 || r == 0x2068 || r == 0x2069 || r == 0x202A || r == 0x202B || r == 0x202C:
			continue
		case unicode.IsSpace(r):
			r = ' '
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func digitValue(r rune) rune {
	z := r
	for r-z < 9 && unicode.IsDigit(z-1) {
		z--
	}
	return r - z
}

// cleanItem normalizes the fields that must be machine readable.
func cleanItem(key string, m M) {
	switch key {
	case "dvb_tune":
		for k, v := range m {
			if s, ok := v.(string); ok && k != "name" {
				m[k] = Clean(s)
			}
		}
	case "make_stream":
		if in, ok := m["input"].([]any); ok {
			for i, v := range in {
				if s, ok := v.(string); ok {
					in[i] = Clean(s)
				}
			}
		}
	case "softcam":
		for k, v := range m {
			if s, ok := v.(string); ok && k != "name" {
				m[k] = Clean(s)
			}
		}
	}
}

func (c *Config) cleanAll() bool {
	changed := false
	for _, key := range []string{"dvb_tune", "make_stream", "softcam"} {
		arr, _ := c.data[key].([]any)
		for _, x := range arr {
			if m, ok := x.(M); ok {
				before := clone(m)
				cleanItem(key, m)
				if !same(before.(M), m) {
					changed = true
				}
			}
		}
	}
	return changed
}

func same(a, b M) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if s, ok := v.(string); ok {
			if t, ok := b[k].(string); !ok || s != t {
				return false
			}
		} else if l, ok := v.([]any); ok {
			r, ok := b[k].([]any)
			if !ok || len(l) != len(r) {
				return false
			}
			for i := range l {
				if l[i] != r[i] {
					return false
				}
			}
		}
	}
	return true
}
