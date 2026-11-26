package engine

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"masterst/internal/ts"
)

// Source produces raw TS chunks (multiples of 188 bytes) until ctx ends or it fails.
type Source func(ctx context.Context, emit func([]byte)) error

// aligner turns an arbitrary byte stream into whole, sync aligned TS packets.
type aligner struct{ buf []byte }

func (a *aligner) push(b []byte, emit func([]byte)) {
	a.buf = append(a.buf, b...)
	i := 0
	for i < len(a.buf) && a.buf[i] != 0x47 {
		i++
	}
	n := (len(a.buf) - i) / ts.PacketSize * ts.PacketSize
	if n > 0 {
		out := make([]byte, n)
		copy(out, a.buf[i:i+n])
		// resync on corrupted packets
		w := 0
		for r := 0; r+ts.PacketSize <= len(out); r += ts.PacketSize {
			if out[r] == 0x47 {
				if w != r {
					copy(out[w:], out[r:r+ts.PacketSize])
				}
				w += ts.PacketSize
			}
		}
		if w > 0 {
			emit(out[:w])
		}
	}
	rest := a.buf[i+n:]
	a.buf = append(a.buf[:0], rest...)
}

func (m *Manager) source(in InputURL) (Source, error) {
	switch in.Format {
	case "dvb":
		return m.dvbSource(in), nil
	case "udp", "rtp":
		return udpSource(in), nil
	case "http", "https":
		return httpSource(in), nil
	case "file":
		return fileSource(in), nil
	}
	return nil, fmt.Errorf("input format %q is not supported", in.Format)
}

func (m *Manager) dvbSource(in InputURL) Source {
	id := in.Addr
	return func(ctx context.Context, emit func([]byte)) error {
		a := m.adapter(id)
		if a == nil {
			return fmt.Errorf("adapter %q not found", id)
		}
		c := a.hub.Sub(4096)
		defer a.hub.Unsub(c)
		for {
			select {
			case <-ctx.Done():
				return nil
			case b, ok := <-c:
				if !ok {
					return errors.New("adapter stopped")
				}
				emit(b)
			}
		}
	}
}

func udpSource(in InputURL) Source {
	return func(ctx context.Context, emit func([]byte)) error {
		addr := in.Addr
		iface := ""
		if i := strings.Index(addr, "@"); i >= 0 {
			iface, addr = addr[:i], addr[i+1:]
		}
		ua, err := net.ResolveUDPAddr("udp", addr)
		if err != nil {
			return err
		}
		var conn *net.UDPConn
		if ua.IP != nil && ua.IP.IsMulticast() {
			var ifi *net.Interface
			if iface != "" {
				ifi, _ = net.InterfaceByName(iface)
			}
			conn, err = net.ListenMulticastUDP("udp", ifi, ua)
		} else {
			conn, err = net.ListenUDP("udp", ua)
		}
		if err != nil {
			return err
		}
		defer conn.Close()
		conn.SetReadBuffer(8 << 20)
		go func() { <-ctx.Done(); conn.Close() }()
		buf := make([]byte, 65536)
		for {
			conn.SetReadDeadline(time.Now().Add(10 * time.Second))
			n, err := conn.Read(buf)
			if ctx.Err() != nil {
				return nil
			}
			if err != nil {
				return err
			}
			b := buf[:n]
			if len(b) > 12 && b[0]&0xc0 == 0x80 && b[0] != 0x47 { // RTP header
				off := 12 + int(b[0]&0x0f)*4
				if b[0]&0x10 != 0 && len(b) > off+4 {
					off += 4 + (int(b[off+2])<<8|int(b[off+3]))*4
				}
				if off < len(b) {
					b = b[off:]
				}
			}
			n = len(b) / ts.PacketSize * ts.PacketSize
			if n > 0 {
				out := make([]byte, n)
				copy(out, b[:n])
				emit(out)
			}
		}
	}
}

var httpClient = &http.Client{
	Transport: &http.Transport{
		TLSClientConfig:       &tls.Config{InsecureSkipVerify: true},
		ResponseHeaderTimeout: 15 * time.Second,
		IdleConnTimeout:       30 * time.Second,
		Proxy:                 http.ProxyFromEnvironment,
	},
}

func httpGet(ctx context.Context, u string, ua string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	if ua == "" {
		ua = "Master-ST"
	}
	req.Header.Set("User-Agent", ua)
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		return nil, fmt.Errorf("http status %d", resp.StatusCode)
	}
	return resp, nil
}

func httpSource(in InputURL) Source {
	return func(ctx context.Context, emit func([]byte)) error {
		u := in.HTTPURL()
		resp, err := httpGet(ctx, u, in.Opt("ua"))
		if err != nil {
			return err
		}
		br := bufio.NewReaderSize(resp.Body, 1<<16)
		head, _ := br.Peek(7)
		ct := resp.Header.Get("Content-Type")
		if string(head) == "#EXTM3U" || strings.Contains(strings.ToLower(ct), "mpegurl") {
			resp.Body.Close()
			return hlsLoop(ctx, u, in.Opt("ua"), emit)
		}
		defer resp.Body.Close()
		return readTS(ctx, br, resp.Body, emit)
	}
}

func readTS(ctx context.Context, r io.Reader, c io.Closer, emit func([]byte)) error {
	go func() { <-ctx.Done(); c.Close() }()
	var al aligner
	buf := make([]byte, 188*350)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			al.push(buf[:n], emit)
		}
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			if err == io.EOF {
				return errors.New("connection closed")
			}
			return err
		}
	}
}

func hlsLoop(ctx context.Context, playlist, ua string, emit func([]byte)) error {
	seen := map[string]bool{}
	var al aligner
	first := true
	for ctx.Err() == nil {
		resp, err := httpGet(ctx, playlist, ua)
		if err != nil {
			return err
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		base, _ := url.Parse(resp.Request.URL.String())
		lines := strings.Split(strings.ReplaceAll(string(body), "\r", ""), "\n")
		var segs []string
		target := 4.0
		variant := ""
		bestBW := -1
		for i, l := range lines {
			l = strings.TrimSpace(l)
			switch {
			case strings.HasPrefix(l, "#EXT-X-STREAM-INF"):
				bw := 0
				if j := strings.Index(l, "BANDWIDTH="); j >= 0 {
					bw, _ = strconv.Atoi(strings.SplitN(l[j+10:], ",", 2)[0])
				}
				if i+1 < len(lines) && bw > bestBW {
					bestBW, variant = bw, strings.TrimSpace(lines[i+1])
				}
			case strings.HasPrefix(l, "#EXT-X-TARGETDURATION:"):
				target, _ = strconv.ParseFloat(l[22:], 64)
			case l != "" && !strings.HasPrefix(l, "#"):
				segs = append(segs, l)
			}
		}
		if variant != "" {
			r, _ := base.Parse(variant)
			playlist = r.String()
			continue
		}
		if first && len(segs) > 3 {
			for _, s := range segs[:len(segs)-3] {
				seen[s] = true
			}
		}
		first = false
		got := false
		for _, s := range segs {
			if seen[s] {
				continue
			}
			seen[s] = true
			got = true
			r, _ := base.Parse(s)
			sr, err := httpGet(ctx, r.String(), ua)
			if err != nil {
				continue
			}
			buf := make([]byte, 188*350)
			for {
				n, err := sr.Body.Read(buf)
				if n > 0 {
					al.push(buf[:n], emit)
				}
				if err != nil {
					break
				}
			}
			sr.Body.Close()
		}
		if len(seen) > 500 {
			keep := map[string]bool{}
			for _, s := range segs {
				keep[s] = true
			}
			seen = keep
		}
		wait := time.Duration(target*1000/2) * time.Millisecond
		if got {
			wait = time.Duration(target*1000/3) * time.Millisecond
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
	return nil
}

// fileSource plays an MPEG-TS file in real time using its PCR.
func fileSource(in InputURL) Source {
	return func(ctx context.Context, emit func([]byte)) error {
		path := in.Addr
		for {
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			err = playFile(ctx, f, emit)
			f.Close()
			if err != nil || ctx.Err() != nil || !in.Flag("loop") {
				if err == nil && ctx.Err() == nil {
					return errors.New("end of file")
				}
				return err
			}
		}
	}
}

func playFile(ctx context.Context, f *os.File, emit func([]byte)) error {
	br := bufio.NewReaderSize(f, 1<<20)
	var al aligner
	var pcr0 uint64
	var t0 time.Time
	var pcrPID int = -1
	buf := make([]byte, 188*70)
	for ctx.Err() == nil {
		n, err := io.ReadFull(br, buf)
		if n > 0 {
			al.push(buf[:n], func(b []byte) {
				for i := 0; i+188 <= len(b); i += 188 {
					p := b[i : i+188]
					if v, ok := ts.PCR(p); ok && (pcrPID < 0 || int(ts.PID(p)) == pcrPID) {
						pcrPID = int(ts.PID(p))
						if t0.IsZero() || v < pcr0 {
							pcr0, t0 = v, time.Now()
						} else if d := time.Duration((v-pcr0)/27) * time.Microsecond - time.Since(t0); d > 0 {
							if d > 2*time.Second {
								pcr0, t0 = v, time.Now()
							} else {
								time.Sleep(d)
							}
						}
					}
				}
				emit(b)
			})
		}
		if err != nil {
			return nil
		}
	}
	return nil
}
