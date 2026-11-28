package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"masterst/internal/engine"
	"masterst/internal/version"
)

// DefaultUpdateURL is the GitHub Pages mirror of the latest release metadata.
const DefaultUpdateURL = "https://abormze.github.io/MTK-MEDIA/master-st/latest.json"

// FallbackUpdateURL is used when the default mirror is unreachable.
const FallbackUpdateURL = "https://github.com/abormze/master-st/releases/latest/download/latest.json"

// Updater replaces the running binary in place (previous one kept as <bin>.prev) and restarts.
type Updater struct {
	Bin    string
	Before func()
}

type Release struct {
	Version string `json:"version"`
	URL     string `json:"url"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
	Notes   string `json:"notes"`
}

func (u *Updater) Restart() {
	if u.Before != nil {
		u.Before()
	}
	if os.Getenv("INVOCATION_ID") != "" {
		os.Exit(0)
	}
	syscall.Exec(u.Bin, os.Args, os.Environ())
	os.Exit(0)
}

func fetchRelease(url string) (*Release, error) {
	if url == "" {
		rel, err := fetchRelease(DefaultUpdateURL)
		if err != nil {
			rel, err = fetchRelease(FallbackUpdateURL)
		}
		return rel, err
	}
	c := &http.Client{Timeout: 20 * time.Second}
	resp, err := c.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("update server status %d", resp.StatusCode)
	}
	var rel Release
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&rel); err != nil {
		return nil, err
	}
	return &rel, nil
}

// newer compares dotted versions numerically.
func newer(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			fmt.Sscan(pa[i], &x)
		}
		if i < len(pb) {
			fmt.Sscan(pb[i], &y)
		}
		if x != y {
			return x > y
		}
	}
	return false
}

func (u *Updater) Check(url string) (any, error) {
	res := map[string]any{"current": version.Version, "build": version.Build}
	rel, err := fetchRelease(url)
	if err != nil {
		res["error"] = err.Error()
		return res, nil
	}
	res["latest"] = rel.Version
	res["notes"] = rel.Notes
	res["available"] = newer(rel.Version, version.Version)
	return res, nil
}

func (u *Updater) Apply(url string, log *engine.Log) (any, error) {
	rel, err := fetchRelease(url)
	if err != nil {
		return nil, err
	}
	c := &http.Client{Timeout: 10 * time.Minute}
	resp, err := c.Get(rel.URL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("download status %d", resp.StatusCode)
	}
	newBin := u.Bin + ".new"
	f, err := os.OpenFile(newBin, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, 256<<20))
	f.Close()
	if err != nil {
		os.Remove(newBin)
		return nil, err
	}
	if rel.SHA256 != "" && !strings.EqualFold(rel.SHA256, hex.EncodeToString(h.Sum(nil))) {
		os.Remove(newBin)
		return nil, errors.New("checksum mismatch")
	}
	var out []byte
	for i := 0; i < 5; i++ {
		if out, err = exec.Command(newBin, "-version").CombinedOutput(); err == nil {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if err != nil || !strings.Contains(string(out), version.Name) {
		os.Remove(newBin)
		return nil, fmt.Errorf("new binary failed self test: %v %s", err, strings.TrimSpace(string(out)))
	}
	os.Remove(u.Bin + ".prev")
	os.Link(u.Bin, u.Bin+".prev")
	if err := os.Rename(newBin, u.Bin); err != nil {
		return nil, err
	}
	nv := strings.TrimSpace(string(out))
	log.Info("updated to %s, restarting", nv)
	go func() { time.Sleep(700 * time.Millisecond); u.Restart() }()
	return map[string]any{"status": true, "version": nv}, nil
}
