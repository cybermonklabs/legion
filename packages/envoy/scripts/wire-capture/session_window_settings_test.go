package wirecapture

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// Both builds run with session windows far longer than the capture, so whether a restart sees the
// fixture's sessions live does not depend on how long the sweep alignment waited.
const (
	sessionLiveWindow  = "1h"
	sessionGoneHorizon = "2h"
)

var sessionWindowSettings = []string{
	"ENVOY_SESSION_LIVE_WINDOW=" + sessionLiveWindow,
	"ENVOY_SESSION_GONE_HORIZON=" + sessionGoneHorizon,
}

// sessionWindows is what one stack shows of the session windows its programs run with.
type sessionWindows struct {
	ListenerLiveWindow  string   `json:"listener_live_window"`
	ListenerGoneHorizon string   `json:"listener_gone_horizon"`
	DispatchEnvironment []string `json:"dispatch_environment"`
	Invalid             []string `json:"invalid,omitempty"`
}

// readSessionWindows reads the windows from the listener's own start line and from Dispatch's
// process environment (/proc/<pid>/environ), since Dispatch logs neither window. A WARN or refusal
// naming either variable in Dispatch's output means the value it read is not the one given.
func readSessionWindows(listenerOutput string, dispatchEnviron []byte, dispatchOutput string) sessionWindows {
	var windows sessionWindows
	for line := range strings.SplitSeq(listenerOutput, "\n") {
		var record struct {
			LiveWindow  string `json:"live_window"`
			GoneHorizon string `json:"gone_horizon"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.LiveWindow != "" {
			windows.ListenerLiveWindow, windows.ListenerGoneHorizon = record.LiveWindow, record.GoneHorizon
		}
	}
	if windows.ListenerLiveWindow != "1h0m0s" || windows.ListenerGoneHorizon != "2h0m0s" {
		windows.Invalid = append(windows.Invalid, fmt.Sprintf("the listener runs with live_window %q and gone_horizon %q, want 1h0m0s and 2h0m0s",
			windows.ListenerLiveWindow, windows.ListenerGoneHorizon))
	}
	for variable := range bytes.SplitSeq(dispatchEnviron, []byte{0}) {
		if strings.HasPrefix(string(variable), "ENVOY_SESSION_") {
			windows.DispatchEnvironment = append(windows.DispatchEnvironment, string(variable))
		}
	}
	for _, want := range sessionWindowSettings {
		if !strings.Contains("\x00"+strings.Join(windows.DispatchEnvironment, "\x00")+"\x00", "\x00"+want+"\x00") {
			windows.Invalid = append(windows.Invalid, fmt.Sprintf("envoy-dispatch's environment lacks %s", want))
		}
	}
	for line := range strings.SplitSeq(dispatchOutput, "\n") {
		if strings.Contains(line, "ENVOY_SESSION_LIVE_WINDOW") || strings.Contains(line, "ENVOY_SESSION_GONE_HORIZON") {
			windows.Invalid = append(windows.Invalid, "envoy-dispatch logged a session window setting: "+line)
		}
	}
	return windows
}

func TestASessionWindowMissingFromEitherProgramInvalidatesTheRun(t *testing.T) {
	t.Parallel()
	listener := `{"msg":"session reaper started","live_window":"1h0m0s","gone_horizon":"2h0m0s","reap_interval":"1h0m0s"}`
	environ := []byte("PATH=/bin\x00ENVOY_SESSION_LIVE_WINDOW=1h\x00ENVOY_SESSION_GONE_HORIZON=2h\x00")
	if windows := readSessionWindows(listener, environ, "dispatch: listening"); len(windows.Invalid) != 0 {
		t.Fatalf("both windows in force read as invalid: %+v", windows)
	}
	for _, row := range []struct {
		name, listener, dispatchLog string
		environ                     []byte
	}{
		{"the listener at its compiled live window", strings.Replace(listener, `"1h0m0s","gone`, `"5m0s","gone`, 1), "", environ},
		{"the listener logs no windows", `{"msg":"envoy-listener listening"}`, "", environ},
		{"Dispatch lacks the gone horizon", listener, "", []byte("ENVOY_SESSION_LIVE_WINDOW=1h\x00")},
		{"Dispatch runs another live window", listener, "", []byte("ENVOY_SESSION_LIVE_WINDOW=1h0\x00ENVOY_SESSION_GONE_HORIZON=2h\x00")},
		{"Dispatch warns it could not read a window", listener, `level=WARN msg="unreadable duration" name=ENVOY_SESSION_GONE_HORIZON`, environ},
	} {
		if windows := readSessionWindows(row.listener, row.environ, row.dispatchLog); len(windows.Invalid) == 0 {
			t.Errorf("%s was not refused: %+v", row.name, windows)
		}
	}
}
