package engine

import "sync"

// Hub fans out TS chunks to subscribers; slow subscribers drop data instead of blocking the source.
type Hub struct {
	mu   sync.Mutex
	subs map[chan []byte]struct{}
}

func NewHub() *Hub { return &Hub{subs: map[chan []byte]struct{}{}} }

func (h *Hub) Sub(size int) chan []byte {
	if size <= 0 {
		size = 1024
	}
	c := make(chan []byte, size)
	h.mu.Lock()
	h.subs[c] = struct{}{}
	h.mu.Unlock()
	return c
}

func (h *Hub) Unsub(c chan []byte) {
	h.mu.Lock()
	if _, ok := h.subs[c]; ok {
		delete(h.subs, c)
		close(c)
	}
	h.mu.Unlock()
}

func (h *Hub) Count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

// Send publishes b; b must not be modified afterwards.
func (h *Hub) Send(b []byte) {
	h.mu.Lock()
	for c := range h.subs {
		select {
		case c <- b:
		default:
		}
	}
	h.mu.Unlock()
}

func (h *Hub) Close() {
	h.mu.Lock()
	for c := range h.subs {
		close(c)
		delete(h.subs, c)
	}
	h.mu.Unlock()
}
