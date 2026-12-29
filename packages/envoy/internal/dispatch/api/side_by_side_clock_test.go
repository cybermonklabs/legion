//go:build testhooks

package api

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// driveTimes holds each text driveClock made, so that the side-by-side run's recorder can tell a time
// a drive read from its clock from one it read elsewhere.
var driveTimes sync.Map

// driveClock is the time offset from now, in UTC and in layout, for a drive to name in a request. The
// side-by-side run sends its sides the time that lies as far from its own clock.
func driveClock(offset time.Duration, layout string) string {
	text := time.Now().Add(offset).UTC().Format(layout)
	driveTimes.Store(text, sidebyside.ClockTime{Text: text, Offset: offset, Layout: layout})
	return text
}

// clockTimesOf answers each time the request names that a drive read from its clock.
func clockTimesOf(t *testing.T, request sidebyside.Request) []sidebyside.ClockTime {
	t.Helper()
	target, err := url.QueryUnescape(request.Target)
	if err != nil {
		target = request.Target
	}
	var named []sidebyside.ClockTime
	seen := map[string]bool{}
	for _, text := range append(sidebyside.Generated.FindAllString(target, -1), sidebyside.Generated.FindAllString(string(request.Body), -1)...) {
		if read, marked := driveTimes.Load(text); marked && !seen[text] {
			seen[text] = true
			named = append(named, read.(sidebyside.ClockTime))
		}
	}
	return named
}

// The recorder marks the times a drive read from its clock, in a query and in a body, by the drive's
// own mark: a time that only looks like one is left as it is.
func TestTheRecorderMarksEachTimeADriveReadFromItsClock(t *testing.T) {
	t.Parallel()
	to, through := driveClock(time.Minute, time.RFC3339), driveClock(-time.Second, time.RFC3339Nano)
	lines := recordStep(t, "", func(*store.Store) http.HandlerFunc { return func(http.ResponseWriter, *http.Request) {} },
		func(_ *testing.T, _ *sideBySideRecording, send func(string, string, io.Reader)) {
			send(http.MethodPost, "/found?"+url.Values{"from": {"2026-12-20T09:00:00Z"}, "to": {to}}.Encode(), strings.NewReader(`{"through":"`+through+`","at":"2026-12-20T09:00:01Z"}`))
			send(http.MethodGet, "/found?from=2026-12-20T09%3A00%3A00Z", nil)
		})
	if len(lines) != 2 || len(lines[0].Clock) != 2 || len(lines[1].Clock) != 0 {
		t.Fatalf("the recorder wrote %+v, want the first request's two clock times marked and the second's time not", lines)
	}
	want := []sidebyside.ClockTime{{Text: to, Offset: time.Minute, Layout: time.RFC3339}, {Text: through, Offset: -time.Second, Layout: time.RFC3339Nano}}
	if lines[0].Clock[0] != want[0] || lines[0].Clock[1] != want[1] {
		t.Errorf("the marked times are %+v, want %+v", lines[0].Clock, want)
	}
}
