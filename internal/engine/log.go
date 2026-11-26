package engine

import (
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

const (
	LogError   = 1
	LogWarning = 2
	LogInfo    = 3
	LogDebug   = 4
)

type LogEntry struct {
	Type int    `json:"type"`
	Time int64  `json:"time"`
	Text string `json:"text"`
	ID   int64  `json:"id"`
}

// Log keeps the last entries in memory and appends them to the log file.
type Log struct {
	mu      sync.Mutex
	entries []LogEntry
	next    int64
	out     io.Writer
	Debug   bool
	OnEntry func(LogEntry)
}

func NewLog(path string, stdout bool) *Log {
	l := &Log{next: 1}
	var ws []io.Writer
	if path != "" {
		if f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			ws = append(ws, f)
		}
	}
	if stdout {
		ws = append(ws, os.Stdout)
	}
	l.out = io.MultiWriter(ws...)
	return l
}

var levelName = map[int]string{LogError: "ERROR", LogWarning: "WARNING", LogInfo: "INFO", LogDebug: "DEBUG"}

func (l *Log) Add(t int, format string, a ...any) {
	if t == LogDebug && !l.Debug {
		return
	}
	now := time.Now()
	text := fmt.Sprintf(format, a...)
	l.mu.Lock()
	e := LogEntry{Type: t, Time: now.Unix(), Text: text, ID: l.next}
	l.next++
	l.entries = append(l.entries, e)
	if len(l.entries) > 2000 {
		l.entries = append([]LogEntry{}, l.entries[len(l.entries)-1500:]...)
	}
	fmt.Fprintf(l.out, "%s: %s: %s\n", now.Format("Jan 02 15:04:05"), levelName[t], text)
	cb := l.OnEntry
	l.mu.Unlock()
	if cb != nil {
		cb(e)
	}
}

func (l *Log) Info(f string, a ...any)  { l.Add(LogInfo, f, a...) }
func (l *Log) Warn(f string, a ...any)  { l.Add(LogWarning, f, a...) }
func (l *Log) Error(f string, a ...any) { l.Add(LogError, f, a...) }

func (l *Log) Entries() []LogEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]LogEntry{}, l.entries...)
}
