package services

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestMarkerWarnerThrottlesPerMarker(t *testing.T) {
	now := time.Unix(0, 0)
	w := newMarkerWarner(func() time.Time { return now })

	if !w.allow("https://a.example/m.png") {
		t.Fatal("first failure of a marker must be logged")
	}
	if w.allow("https://a.example/m.png") {
		t.Fatal("a repeat within the interval must not be logged")
	}
	if !w.allow("https://b.example/m.png") {
		t.Fatal("another marker is throttled on its own")
	}
	now = now.Add(markerWarnInterval)
	if !w.allow("https://a.example/m.png") {
		t.Fatal("after the interval the marker must be logged again")
	}
}

func TestMarkerWarnerCapsTrackedMarkers(t *testing.T) {
	now := time.Unix(0, 0)
	w := newMarkerWarner(func() time.Time { return now })
	for i := 0; i < maxMarkerWarnSources; i++ {
		if !w.allow(fmt.Sprintf("https://x.example/%d.png", i)) {
			t.Fatalf("marker %d under the cap was refused", i)
		}
	}
	if w.allow("https://x.example/new.png") {
		t.Fatal("a new marker past the cap must not be logged while every entry is live")
	}
	if len(w.last) != maxMarkerWarnSources {
		t.Fatalf("tracked %d markers, want the cap %d", len(w.last), maxMarkerWarnSources)
	}
	now = now.Add(markerWarnInterval)
	if !w.allow("https://x.example/new.png") {
		t.Fatal("once entries expire a new marker must be logged")
	}
	if len(w.last) != 1 {
		t.Fatalf("expired entries kept: %d tracked, want 1", len(w.last))
	}
}

func TestWarnMarkerFailureLogsMarkerAndError(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	prevWarner := globalMarkerWarner
	globalMarkerWarner = newMarkerWarner(time.Now)
	t.Cleanup(func() { globalMarkerWarner = prevWarner })

	long := "https://a.example/" + strings.Repeat("x", 2*maxLoggedMarkerLen)
	// A fetch error quotes its URL, so the error and the fallback must be
	// shortened as well as the marker.
	WarnMarkerFailure(long, errors.New("failed to load file. Got 503"),
		"fallback", long, "fallback_error", fmt.Errorf("Get %q: timeout", long))
	WarnMarkerFailure(long, errors.New("failed to load file. Got 503"))

	out := buf.String()
	if n := strings.Count(out, "Marker left off the map"); n != 1 {
		t.Fatalf("logged %d times, want 1:\n%s", n, out)
	}
	for _, want := range []string{"Got 503", "marker=", "fallback=", "fallback_error=", "https://a.example/xxx"} {
		if !strings.Contains(out, want) {
			t.Fatalf("log lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, strings.Repeat("x", maxLoggedMarkerLen)) {
		t.Fatalf("a long value must be shortened:\n%s", out)
	}
}
