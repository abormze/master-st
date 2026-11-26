// Package csa descrambles DVB-CSA (BISS) transport streams using libdvbcsa,
// loaded at runtime so the panel still starts on hosts without the library.
package csa

/*
#cgo LDFLAGS: -ldl
#include <dlfcn.h>
#include <stdlib.h>
#include <string.h>

typedef void *(*key_alloc_t)(void);
typedef void (*key_free_t)(void *);
typedef void (*key_set_t)(const unsigned char *, void *);
typedef void (*decrypt_t)(const void *, unsigned char *, unsigned int);

static key_alloc_t p_alloc;
static key_free_t p_free;
static key_set_t p_set;
static decrypt_t p_decrypt;

static int csa_load(void) {
	if (p_decrypt) return 1;
	const char *names[] = {"libdvbcsa.so.1", "libdvbcsa.so", NULL};
	void *h = NULL;
	for (int i = 0; names[i] && !h; i++) h = dlopen(names[i], RTLD_NOW);
	if (!h) return 0;
	p_alloc = (key_alloc_t)dlsym(h, "dvbcsa_key_alloc");
	p_free = (key_free_t)dlsym(h, "dvbcsa_key_free");
	p_set = (key_set_t)dlsym(h, "dvbcsa_key_set");
	p_decrypt = (decrypt_t)dlsym(h, "dvbcsa_decrypt");
	return p_alloc && p_free && p_set && p_decrypt;
}

static void *csa_key(const unsigned char *cw) {
	void *k = p_alloc();
	p_set(cw, k);
	return k;
}

static void csa_set(void *k, const unsigned char *cw) { p_set(cw, k); }
static void csa_free(void *k) { p_free(k); }

// decrypts n packets of 188 bytes in place; returns the number of packets still scrambled
static int csa_ts(void *even, void *odd, unsigned char *buf, int n) {
	int left = 0;
	for (int i = 0; i < n; i++) {
		unsigned char *p = buf + i * 188;
		int sc = p[3] >> 6;
		if (sc < 2) continue;
		void *k = sc == 2 ? even : odd;
		if (!k) { left++; continue; }
		int off = 4;
		if (p[3] & 0x20) off += 1 + p[4];
		p[3] &= 0x3f;
		if (!(p[3] & 0x10) || off >= 188) continue;
		p_decrypt(k, p + off, 188 - off);
	}
	return left;
}
*/
import "C"

import (
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"unsafe"
)

var (
	loadOnce sync.Once
	loaded   bool
)

func Available() bool {
	loadOnce.Do(func() { loaded = C.csa_load() == 1 })
	return loaded
}

// Key holds the even and odd control words of a stream.
type Key struct {
	mu        sync.Mutex
	even, odd unsafe.Pointer
}

// ParseBISS accepts a 12 hex digit BISS-1 key (checksums added) or a 16 digit full CW.
func ParseBISS(s string) ([]byte, error) {
	s = strings.ReplaceAll(strings.TrimSpace(s), " ", "")
	b, err := hex.DecodeString(s)
	if err != nil {
		return nil, errors.New("invalid BISS key")
	}
	switch len(b) {
	case 6:
		b = []byte{b[0], b[1], b[2], b[0] + b[1] + b[2], b[3], b[4], b[5], b[3] + b[4] + b[5]}
	case 8:
		b[3] = b[0] + b[1] + b[2]
		b[7] = b[4] + b[5] + b[6]
	default:
		return nil, errors.New("BISS key must be 12 or 16 hex digits")
	}
	return b, nil
}

func NewBISS(s string) (*Key, error) {
	if !Available() {
		return nil, errors.New("libdvbcsa not installed (apt install libdvbcsa1)")
	}
	cw, err := ParseBISS(s)
	if err != nil {
		return nil, err
	}
	k := &Key{}
	k.Set(cw, cw)
	return k, nil
}

// Set replaces the control words (used by softcam/newcamd ECM answers too).
func (k *Key) Set(even, odd []byte) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if even != nil {
		if k.even == nil {
			k.even = C.csa_key((*C.uchar)(unsafe.Pointer(&even[0])))
		} else {
			C.csa_set(k.even, (*C.uchar)(unsafe.Pointer(&even[0])))
		}
	}
	if odd != nil {
		if k.odd == nil {
			k.odd = C.csa_key((*C.uchar)(unsafe.Pointer(&odd[0])))
		} else {
			C.csa_set(k.odd, (*C.uchar)(unsafe.Pointer(&odd[0])))
		}
	}
}

// Decrypt descrambles whole 188 byte packets in place and returns how many stayed scrambled.
func (k *Key) Decrypt(buf []byte) int {
	n := len(buf) / 188
	if n == 0 {
		return 0
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return int(C.csa_ts(k.even, k.odd, (*C.uchar)(unsafe.Pointer(&buf[0])), C.int(n)))
}

func (k *Key) Close() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.even != nil {
		C.csa_free(k.even)
	}
	if k.odd != nil {
		C.csa_free(k.odd)
	}
	k.even, k.odd = nil, nil
}
