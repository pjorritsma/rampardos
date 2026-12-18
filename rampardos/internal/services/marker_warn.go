package services

import (
	"log/slog"
	"strings"
	"sync"
	"time"
)

// A marker that cannot be fetched or decoded is left off the map, and
// the map is served without it. That is by design, but it left nothing
// in the log to say which marker went missing or why: an operator saw a
// map without its marker and a "generic" error count, no more.
//
// The warning is throttled per marker. Poracle repeats the same marker
// URL on every request, and a failed download is not cached, so a dead
// marker host would otherwise log on every render. The URL is the
// requester's, so the set of markers tracked is capped as well: past
// the cap a new marker is not logged (its failure is still counted in
// the metrics) until an entry expires.
const (
	markerWarnInterval   = 10 * time.Minute
	maxMarkerWarnSources = 1024
	maxLoggedMarkerLen   = 256
)

type markerWarner struct {
	mu   sync.Mutex
	last map[string]time.Time
	now  func() time.Time
}

func newMarkerWarner(now func() time.Time) *markerWarner {
	return &markerWarner{last: make(map[string]time.Time), now: now}
}

var globalMarkerWarner = newMarkerWarner(time.Now)

// allow reports whether a failure of marker may be logged now, and if
// so records that it was.
func (w *markerWarner) allow(marker string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	if t, ok := w.last[marker]; ok {
		if now.Sub(t) < markerWarnInterval {
			return false
		}
	} else if len(w.last) >= maxMarkerWarnSources {
		for k, t := range w.last {
			if now.Sub(t) >= markerWarnInterval {
				delete(w.last, k)
			}
		}
		if len(w.last) >= maxMarkerWarnSources {
			return false
		}
	}
	w.last[marker] = now
	return true
}

// WarnMarkerFailure logs that marker (its URL, or its name under
// Markers/) was left off a map because of err. attrs are extra slog
// key/value pairs. A marker that keeps failing logs once per
// markerWarnInterval.
//
// Every value is shortened: the URLs come from a request body, and a
// fetch error quotes its URL in full.
func WarnMarkerFailure(marker string, err error, attrs ...any) {
	if !globalMarkerWarner.allow(marker) {
		return
	}
	args := []any{"marker", shortenForLog(marker), "error", shortenForLog(errText(err))}
	for i := 0; i+1 < len(attrs); i += 2 {
		v := attrs[i+1]
		switch x := v.(type) {
		case string:
			v = shortenForLog(x)
		case error:
			v = shortenForLog(x.Error())
		}
		args = append(args, attrs[i], v)
	}
	slog.Warn("Marker left off the map", args...)
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func shortenForLog(s string) string {
	if len(s) <= maxLoggedMarkerLen {
		return s
	}
	return strings.ToValidUTF8(s[:maxLoggedMarkerLen], "") + "…"
}
