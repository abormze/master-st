package ts

import "testing"

func TestParseSDT(t *testing.T) {
	name := []byte{0x10, 0, 6, 0xc7, 0xe4}
	prov := []byte("BEIN")
	d := append([]byte{0x48, byte(3 + len(prov) + len(name)), 1, byte(len(prov))}, prov...)
	d = append(d, byte(len(name)))
	d = append(d, name...)
	svc := append([]byte{0, 5, 0xfc, 0x90 | byte(len(d)>>8), byte(len(d))}, d...)
	sec := append([]byte{0x42, 0xf0, 0, 0, 7, 0xc1, 0, 0, 0, 1, 0xff}, svc...)
	sec = append(sec, 0, 0, 0, 0)
	id, list := ParseSDT(sec)
	if id != 7 || len(list) != 1 || list[0].SID != 5 || !list[0].FreeCA || list[0].Name != "\u0627\u0644" || list[0].Provider != "BEIN" {
		t.Fatalf("%d %+v", id, list)
	}
}
