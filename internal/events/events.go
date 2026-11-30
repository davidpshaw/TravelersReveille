// Package events passes live updates (a device came online, a scan
// finished, a wake succeeded) from the background workers to every open
// browser tab. The web package turns them into Server-Sent Events.
package events

import "sync"

// Event is one live update.
type Event struct {
	// Type says what changed: "devices", "scan", "wake" or "schedules".
	Type string `json:"type"`
	// Data is the details, sent to the browser as JSON.
	Data any `json:"data"`
}

// Hub fans events out to any number of subscribers.
//
// Publishing never blocks: a subscriber that falls more than its buffer
// behind misses events rather than slowing everyone else down. The UI
// refreshes from the API when it gets an event, so a missed one only delays
// an update until the next.
type Hub struct {
	mu   sync.Mutex
	subs map[chan Event]struct{}
}

// NewHub creates an empty hub.
//
// Parameters: none.
//
// Returns:
//   - *Hub: a hub with no subscribers.
func NewHub() *Hub {
	return &Hub{subs: map[chan Event]struct{}{}}
}

// Publish sends an event to every current subscriber.
//
// Parameters:
//   - typ: the event type, e.g. "devices".
//   - data: the details; must be encodable as JSON.
//
// Returns: nothing.
func (h *Hub) Publish(typ string, data any) {
	ev := Event{Type: typ, Data: data}
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- ev:
		default: // subscriber is behind; drop rather than block
		}
	}
}

// Subscribe registers a new listener.
//
// Parameters: none.
//
// Returns:
//   - <-chan Event: receives every event published from now on.
//   - func(): call it to unsubscribe; the channel is then closed.
func (h *Hub) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 32)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			h.mu.Lock()
			delete(h.subs, ch)
			close(ch)
			h.mu.Unlock()
		})
	}
}
