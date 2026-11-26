package csa

import (
	"bytes"
	"testing"
)

func TestParseBISS(t *testing.T) {
	cw, err := ParseBISS("112233445566")
	if err != nil {
		t.Fatal(err)
	}
	want := []byte{0x11, 0x22, 0x33, 0x66, 0x44, 0x55, 0x66, 0xff}
	if !bytes.Equal(cw, want) {
		t.Fatalf("got %x want %x", cw, want)
	}
	if _, err := ParseBISS("zz"); err == nil {
		t.Fatal("expected error")
	}
}
