// Package dvb tunes Linux DVB frontends and reads the full transport stream from the demux.
package dvb

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	feGetInfo        = 0x80a86f3d
	feDiseqcMaster   = 0x40076f3f
	feDiseqcBurst    = 0x6f41
	feSetTone        = 0x6f42
	feSetVoltage     = 0x6f43
	feReadStatus     = 0x80046f45
	feReadBER        = 0x80046f46
	feReadSignal     = 0x80026f47
	feReadSNR        = 0x80026f48
	feReadUNC        = 0x80046f49
	feSetProperty    = 0x40106f52
	feGetProperty    = 0x80106f53
	dmxStop          = 0x6f2a
	dmxSetPESFilter  = 0x40146f2c
	dmxSetBufferSize = 0x6f2d

	dtvTune           = 1
	dtvClear          = 2
	dtvFrequency      = 3
	dtvModulation     = 4
	dtvBandwidth      = 5
	dtvInversion      = 6
	dtvSymbolRate     = 8
	dtvInnerFEC       = 9
	dtvPilot          = 12
	dtvRolloff        = 13
	dtvDeliverySystem = 17
	dtvGuardInterval  = 38
	dtvTransmission   = 39
	dtvHierarchy      = 40
	dtvStreamID       = 42
	dtvStatSignal     = 62
	dtvStatCNR        = 63

	sysDVBC  = 1
	sysDVBT  = 3
	sysDVBS  = 5
	sysDVBS2 = 6
	sysATSC  = 11
	sysDVBT2 = 16
	sysDVBC2 = 19 // not in mainline, kept for drivers that expose it

	FeHasSignal  = 0x01
	FeHasCarrier = 0x02
	FeHasViterbi = 0x04
	FeHasSync    = 0x08
	FeHasLock    = 0x10
)

// dtv_property is packed: cmd(4) reserved(12) union(56) result(4)
type dtvProperty struct {
	Cmd      uint32
	Reserved [3]uint32
	U        [56]byte
	Result   int32
}

type dtvProperties struct {
	Num   uint32
	_     uint32
	Props uintptr
}

func ioctl(fd int, req uintptr, arg unsafe.Pointer) error {
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, uintptr(arg))
	if e != 0 {
		return e
	}
	return nil
}

func ioctlInt(fd int, req uintptr, arg uintptr) error {
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, arg)
	if e != 0 {
		return e
	}
	return nil
}

func prop(cmd, val uint32) dtvProperty {
	p := dtvProperty{Cmd: cmd}
	*(*uint32)(unsafe.Pointer(&p.U[0])) = val
	return p
}

func setProps(fd int, ps []dtvProperty) error {
	d := dtvProperties{Num: uint32(len(ps)), Props: uintptr(unsafe.Pointer(&ps[0]))}
	return ioctl(fd, feSetProperty, unsafe.Pointer(&d))
}

// Device describes an adapter found in /dev/dvb.
type Device struct {
	Adapter  int    `json:"adapter"`
	Device   int    `json:"device"`
	Frontend string `json:"frontend"`
	Type     string `json:"type"`
	MAC      string `json:"mac,omitempty"`
	Busy     bool   `json:"busy"`
}

func fePath(a, d int) string  { return fmt.Sprintf("/dev/dvb/adapter%d/frontend%d", a, d) }
func dmxPath(a, d int) string { return fmt.Sprintf("/dev/dvb/adapter%d/demux%d", a, d) }

var hungFrontends sync.Map

func probeDevice(f string, a, d int) Device {
	dev := Device{Adapter: a, Device: d}
	if b, err := os.ReadFile(fmt.Sprintf("/sys/class/net/dvb%d_%d/address", a, d)); err == nil {
		dev.MAC = strings.TrimSpace(string(b))
	}
	if _, hung := hungFrontends.Load(f); hung {
		dev.Frontend = "hung (driver fault)"
		dev.Busy = true
		return dev
	}
	ch := make(chan Device, 1)
	go func() {
		res := dev
		fd, err := syscall.Open(f, syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err == nil {
			var info [168]byte
			if ioctl(fd, feGetInfo, unsafe.Pointer(&info[0])) == nil {
				res.Frontend = strings.TrimRight(string(info[:128]), "\x00")
				switch *(*uint32)(unsafe.Pointer(&info[128])) {
				case 0:
					res.Type = "S"
				case 1:
					res.Type = "C"
				case 2:
					res.Type = "T"
				case 3:
					res.Type = "ATSC"
				}
			}
			syscall.Close(fd)
		}
		if fd, err := syscall.Open(f, syscall.O_RDWR|syscall.O_NONBLOCK, 0); err != nil {
			res.Busy = errors.Is(err, syscall.EBUSY)
		} else {
			syscall.Close(fd)
		}
		ch <- res
	}()
	select {
	case res := <-ch:
		return res
	case <-time.After(400 * time.Millisecond):
		hungFrontends.Store(f, true)
		dev.Frontend = "hung (driver fault)"
		dev.Busy = true
		return dev
	}
}

// List scans /dev/dvb for frontends without blocking on hung kernel drivers.
func List() []Device {
	fes, _ := filepath.Glob("/dev/dvb/adapter*/frontend*")
	if len(fes) == 0 {
		return nil
	}
	out := make([]Device, len(fes))
	var wg sync.WaitGroup
	for i, f := range fes {
		var a, d int
		fmt.Sscanf(f, "/dev/dvb/adapter%d/frontend%d", &a, &d)
		wg.Add(1)
		go func(idx int, path string, ad, dv int) {
			defer wg.Done()
			out[idx] = probeDevice(path, ad, dv)
		}(i, f, a, d)
	}
	wg.Wait()
	return out
}

// Tune is the adapter configuration (dvb_tune entry).
type Tune struct {
	Adapter      int
	Device       int
	Type         string // S, S2, T, T2, C, ATSC
	Frequency    int    // MHz (S) / MHz (T/C)
	SymbolRate   int    // ksym/s
	Polarization string // H V L R
	LOF1, LOF2   int    // MHz
	SLOF         int
	LNBSharing   bool
	Diseqc       int
	Tone         bool
	Modulation   string
	FEC          string
	Rolloff      string
	StreamID     int
	Bandwidth    int
	Budget       bool
	BufferSize   int
}

// Frontend is an opened adapter.
type Frontend struct {
	fe, dmx int
	t       Tune
	Passive bool // frontend is held by another program; only reading the stream
}

var ErrBusy = errors.New("adapter busy")

func Open(t Tune, allowPassive bool) (*Frontend, error) {
	f := &Frontend{fe: -1, dmx: -1, t: t}
	fd, err := syscall.Open(fePath(t.Adapter, t.Device), syscall.O_RDWR|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.EBUSY) {
		if !allowPassive {
			return nil, ErrBusy
		}
		fd, err = syscall.Open(fePath(t.Adapter, t.Device), syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
		f.Passive = true
	}
	if err != nil {
		return nil, fmt.Errorf("open frontend: %w", err)
	}
	f.fe = fd
	if !f.Passive {
		if err := f.tune(); err != nil {
			f.Close()
			return nil, err
		}
	}
	return f, nil
}

func (f *Frontend) tune() error {
	t := f.t
	var ps []dtvProperty
	ps = append(ps, prop(dtvClear, 0))
	switch strings.ToUpper(t.Type) {
	case "S", "S2", "":
		lof1, lof2, slof := t.LOF1, t.LOF2, t.SLOF
		freq := t.Frequency
		if lof1 == 0 && freq < 5000 {
			lof1, lof2, slof = 5150, 0, 0 // standard C-band LNB
		} else if lof1 == 0 {
			lof1, lof2, slof = 9750, 10600, 11700
		}
		hi := lof2 > 0 && slof > 0 && freq >= slof
		var ifreq int
		switch {
		case freq < lof1 && freq < 5000: // C-band
			ifreq = lof1 - freq
		case hi:
			ifreq = freq - lof2
		default:
			ifreq = freq - lof1
		}
		if ifreq < 0 {
			ifreq = -ifreq
		}
		v := uintptr(0) // 13V
		if p := strings.ToUpper(t.Polarization); p == "H" || p == "L" {
			v = 1 // 18V
		}
		ioctlInt(f.fe, feSetTone, 1)
		ioctlInt(f.fe, feSetVoltage, v)
		time.Sleep(20 * time.Millisecond)
		if t.Diseqc > 0 {
			pos := byte(t.Diseqc-1) & 3
			b := byte(0xf0) | pos<<2
			if v == 1 {
				b |= 2
			}
			if hi {
				b |= 1
			}
			cmd := [7]byte{0xe0, 0x10, 0x38, b, 0, 0, 4}
			ioctl(f.fe, feDiseqcMaster, unsafe.Pointer(&cmd[0]))
			time.Sleep(20 * time.Millisecond)
			ioctlInt(f.fe, feDiseqcBurst, uintptr(pos&1))
			time.Sleep(20 * time.Millisecond)
		}
		tone := uintptr(1)
		if hi || t.Tone {
			tone = 0
		}
		ioctlInt(f.fe, feSetTone, tone)
		sys := uint32(sysDVBS)
		if strings.ToUpper(t.Type) == "S2" {
			sys = sysDVBS2
		}
		ps = append(ps,
			prop(dtvDeliverySystem, sys),
			prop(dtvFrequency, uint32(ifreq*1000)),
			prop(dtvSymbolRate, uint32(t.SymbolRate*1000)),
			prop(dtvInnerFEC, fecValue(t.FEC)),
			prop(dtvInversion, 2),
		)
		if sys == sysDVBS2 {
			ps = append(ps, prop(dtvModulation, modValue(t.Modulation, 9)), prop(dtvRolloff, rolloffValue(t.Rolloff)), prop(dtvPilot, 2))
			if t.StreamID > 0 {
				ps = append(ps, prop(dtvStreamID, uint32(t.StreamID)))
			}
		} else {
			ps = append(ps, prop(dtvModulation, 0))
		}
	case "T", "T2":
		sys := uint32(sysDVBT)
		if strings.ToUpper(t.Type) == "T2" {
			sys = sysDVBT2
		}
		bw := t.Bandwidth
		if bw == 0 {
			bw = 8
		}
		ps = append(ps, prop(dtvDeliverySystem, sys), prop(dtvFrequency, uint32(t.Frequency*1000000)),
			prop(dtvBandwidth, uint32(bw*1000000)), prop(dtvInversion, 2), prop(dtvModulation, modValue(t.Modulation, 6)))
		if sys == sysDVBT2 && t.StreamID > 0 {
			ps = append(ps, prop(dtvStreamID, uint32(t.StreamID)))
		}
	case "C", "C/A", "C/AC":
		sr := t.SymbolRate
		if sr == 0 {
			sr = 6900
		}
		ps = append(ps, prop(dtvDeliverySystem, sysDVBC), prop(dtvFrequency, uint32(t.Frequency*1000000)),
			prop(dtvSymbolRate, uint32(sr*1000)), prop(dtvInnerFEC, 9), prop(dtvInversion, 2), prop(dtvModulation, modValue(t.Modulation, 3)))
	case "ATSC":
		ps = append(ps, prop(dtvDeliverySystem, sysATSC), prop(dtvFrequency, uint32(t.Frequency*1000000)), prop(dtvModulation, 7))
	default:
		return fmt.Errorf("unsupported adapter type %q", t.Type)
	}
	ps = append(ps, prop(dtvTune, 0))
	if err := setProps(f.fe, ps); err != nil {
		return fmt.Errorf("tune: %w", err)
	}
	return nil
}

func modValue(s string, def uint32) uint32 {
	switch strings.ToUpper(s) {
	case "QPSK":
		return 0
	case "QAM16":
		return 1
	case "QAM32":
		return 2
	case "QAM64":
		return 3
	case "QAM128":
		return 4
	case "QAM256":
		return 5
	case "AUTO":
		return 6
	case "8PSK", "PSK8":
		return 9
	case "16APSK", "APSK16":
		return 10
	case "32APSK", "APSK32":
		return 11
	}
	return def
}

func fecValue(s string) uint32 {
	m := map[string]uint32{"NONE": 0, "1/2": 1, "2/3": 2, "3/4": 3, "4/5": 4, "5/6": 5, "6/7": 6, "7/8": 7, "8/9": 8, "AUTO": 9, "3/5": 10, "9/10": 11}
	if v, ok := m[strings.ToUpper(s)]; ok {
		return v
	}
	return 9
}

func rolloffValue(s string) uint32 {
	switch s {
	case "35":
		return 0
	case "20":
		return 1
	case "25":
		return 2
	}
	return 3
}

// Status is the frontend signal report (Astra adapter_event compatible).
type Status struct {
	Status   int `json:"status"`
	Signal   int `json:"signal"`    // 0..100
	SNR      int `json:"snr"`       // 0..100
	SignalDB int `json:"signal_db"` // dBm*100
	SNRDB    int `json:"snr_db"`    // dB*100
	BER      int `json:"ber"`
	UNC      int `json:"unc"`
}

func (f *Frontend) Status() Status {
	var s Status
	var st uint32
	if ioctl(f.fe, feReadStatus, unsafe.Pointer(&st)) == nil {
		s.Status = int(st & 0x1f)
	}
	ps := []dtvProperty{{Cmd: dtvStatSignal}, {Cmd: dtvStatCNR}}
	d := dtvProperties{Num: 2, Props: uintptr(unsafe.Pointer(&ps[0]))}
	if ioctl(f.fe, feGetProperty, unsafe.Pointer(&d)) == nil {
		for i, p := range ps {
			// dtv_fe_stats: len(1) then dtv_stats{scale(1), value(8)} packed
			if p.U[0] == 0 {
				continue
			}
			scale := p.U[1]
			val := *(*int64)(unsafe.Pointer(&p.U[2]))
			switch {
			case scale == 1 && i == 0:
				s.SignalDB = int(val / 10)
				s.Signal = clamp(int((val/1000+100)*100/80), 0, 100)
			case scale == 2 && i == 0:
				s.Signal = int(val * 100 / 65535)
			case scale == 1 && i == 1:
				s.SNRDB = int(val / 10)
				s.SNR = clamp(int(val/1000*100/20), 0, 100)
			case scale == 2 && i == 1:
				s.SNR = int(val * 100 / 65535)
			}
		}
	}
	if s.Signal == 0 {
		var v uint16
		if ioctl(f.fe, feReadSignal, unsafe.Pointer(&v)) == nil {
			s.Signal = int(v) * 100 / 65535
		}
	}
	if s.SNR == 0 {
		var v uint16
		if ioctl(f.fe, feReadSNR, unsafe.Pointer(&v)) == nil {
			s.SNR = int(v) * 100 / 65535
		}
	}
	var v uint32
	if ioctl(f.fe, feReadBER, unsafe.Pointer(&v)) == nil {
		s.BER = int(v)
	}
	if ioctl(f.fe, feReadUNC, unsafe.Pointer(&v)) == nil {
		s.UNC = int(v)
	}
	return s
}

func clamp(v, a, b int) int {
	if v < a {
		return a
	}
	if v > b {
		return b
	}
	return v
}

// OpenStream opens the demux with a budget (all PIDs) filter and returns a reader of TS packets.
func (f *Frontend) OpenStream() (*os.File, error) {
	// Non-blocking so the runtime poller serves reads and Close can interrupt them;
	// a blocking read on a demux without signal can hang for hours in some drivers.
	fd, err := syscall.Open(dmxPath(f.t.Adapter, f.t.Device), syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open demux: %w", err)
	}
	size := f.t.BufferSize
	if size <= 0 {
		size = 4 << 20
	}
	ioctlInt(fd, dmxSetBufferSize, uintptr(size))
	// struct dmx_pes_filter_params { u16 pid; (pad) u32 input; u32 output; u32 pes_type; u32 flags; }
	var p [20]byte
	*(*uint16)(unsafe.Pointer(&p[0])) = 0x2000
	*(*uint32)(unsafe.Pointer(&p[4])) = 0  // DMX_IN_FRONTEND
	*(*uint32)(unsafe.Pointer(&p[8])) = 3  // DMX_OUT_TSDEMUX_TAP
	*(*uint32)(unsafe.Pointer(&p[12])) = 20 // DMX_PES_OTHER
	*(*uint32)(unsafe.Pointer(&p[16])) = 4 // DMX_IMMEDIATE_START
	if err := ioctl(fd, dmxSetPESFilter, unsafe.Pointer(&p[0])); err != nil {
		syscall.Close(fd)
		return nil, fmt.Errorf("demux filter: %w", err)
	}
	f.dmx = fd
	return os.NewFile(uintptr(fd), "demux"), nil
}

func (f *Frontend) Close() {
	if f.dmx >= 0 {
		// No DMX_STOP: it can block in the driver; closing the demux file releases the filter.
		f.dmx = -1 // the *os.File owns the descriptor
	}
	if f.fe >= 0 {
		syscall.Close(f.fe)
		f.fe = -1
	}
}

// StatusText renders fe status flags like Astra ("SCVYL").
func StatusText(st int) string {
	b := []byte("_____")
	for i, c := range "SCVYL" {
		if st&(1<<i) != 0 {
			b[i] = byte(c)
		}
	}
	return string(b)
}

func Atoi(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	return n
}
