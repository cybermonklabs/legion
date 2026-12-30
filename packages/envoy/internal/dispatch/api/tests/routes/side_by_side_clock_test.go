//go:build testhooks

package routes_test

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
		if read, marked := apitest.DriveTimes.Load(text); marked && !seen[text] {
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
	to, through := apitest.DriveClock(time.Minute, time.RFC3339), apitest.DriveClock(-time.Second, time.RFC3339Nano)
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
