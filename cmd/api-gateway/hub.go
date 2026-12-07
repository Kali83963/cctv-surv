package main

import "sync"

// hub fans live frames out to SSE clients per floor and keeps the latest frame.
type hub struct {
	mu     sync.Mutex
	subs   map[string]map[chan []byte]struct{}
	latest map[string][]byte
}

func newHub() *hub {
	return &hub{subs: map[string]map[chan []byte]struct{}{}, latest: map[string][]byte{}}
}

// subscribe returns a channel of frames for floor, the latest frame (if any) and a cancel func.
func (h *hub) subscribe(floor string) (<-chan []byte, []byte, func()) {
	ch := make(chan []byte, 8)
	h.mu.Lock()
	if h.subs[floor] == nil {
		h.subs[floor] = map[chan []byte]struct{}{}
	}
	h.subs[floor][ch] = struct{}{}
	latest := h.latest[floor]
	h.mu.Unlock()
	return ch, latest, func() {
		h.mu.Lock()
		delete(h.subs[floor], ch)
		h.mu.Unlock()
	}
}

// broadcast delivers to every subscriber; slow clients drop frames rather than block.
func (h *hub) broadcast(floor string, data []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.latest[floor] = data
	for ch := range h.subs[floor] {
		select {
		case ch <- data:
		default:
		}
	}
}
