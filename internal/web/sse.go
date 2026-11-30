package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// heartbeat is how often an idle event stream sends a comment line, so
// proxies and browsers don't close it as dead.
const heartbeat = 25 * time.Second

// events answers GET /api/events with a Server-Sent Events stream.
//
// Each event is written as "event: <type>" plus "data: <json>". Browsers read
// it with the built-in EventSource, which reconnects by itself (after the
// "retry" delay sent here) if the connection drops.
//
// Parameters:
//   - w: the response writer; must support flushing.
//   - r: the request; the stream ends when the browser disconnects.
//
// Returns: nothing.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no") // tell nginx-style proxies not to buffer
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "retry: 5000\n\n")
	flusher.Flush()

	ch, unsubscribe := s.Hub.Subscribe()
	defer unsubscribe()
	tick := time.NewTicker(heartbeat)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
			fmt.Fprint(w, ": ping\n\n")
		case ev, ok := <-ch:
			if !ok {
				return
			}
			data, err := json.Marshal(ev.Data)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, data)
		}
		flusher.Flush()
	}
}
