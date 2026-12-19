package envoyload

import (
	"slices"
	"strings"
	"testing"
)

// roleSendCapture is the head capture's role-send lines: three role sends of the shared token by
// the publish path, by the caller cap-role-sender at listener-0, and one of a session's own
// credential by the publish path, by cap-broker-session at r0a, which takes broker tokens.
const roleSendCapture = headCapture + "/listener-role-send.txt"

// The role-send log of the head capture names each caller the harness's role ledger holds: each
// send has its line of its path, class and caller, a send with no line or a line with no send
// fails; and the served counter compares every path and caller class, a class the harness offered
// by its count and one it never offers (daemon, service, Dispatch, other) at zero.
func TestTheRoleSendLogNamesEachScriptedCaller(t *testing.T) {
	t.Parallel()
	lines, err := ParseRoleSendLog(capturedFixture(t, roleSendCapture))
	if err != nil {
		t.Fatal(err)
	}
	send := func(caller, class, path string) RoleSend {
		return RoleSend{Path: path, CallerClass: class, Caller: caller}
	}
	shared, broker := send("cap-role-sender", "shared_token", "publish"), send("cap-broker-session", "session", "publish")
	var got []RoleSend
	for _, l := range lines {
		if l.MachineID == "" || l.Instance == "" {
			t.Errorf("a captured line names no machine or instance: %+v", l)
		}
		got = append(got, send(l.Caller, l.CallerClass, l.Path))
	}
	if want := []RoleSend{shared, shared, shared, broker}; !slices.Equal(got, want) {
		t.Fatalf("the capture reads %+v, want %+v", got, want)
	}
	ledger := []RoleSend{shared, shared, shared, broker}
	if problems := CompareRoleSendLog(ledger, lines); len(problems) > 0 {
		t.Errorf("the capture against its ledger: %v", problems)
	}
	if problems := CompareRoleSendLog(ledger, lines[:2]); len(problems) != 2 || !strings.Contains(problems[0], "cap-role-sender") || !strings.Contains(problems[1], "cap-broker-session") {
		t.Errorf("sends whose lines are missing read %v", problems)
	}
	if problems := CompareRoleSendLog(append(slices.Clone(ledger), send("cap-session-sender", "session", "send_mark")), lines); len(problems) != 1 || !strings.Contains(problems[0], "cap-session-sender") {
		t.Errorf("a caller with no line reads %v", problems)
	}
	if problems := CompareRoleSendLog(ledger[:2], lines); len(problems) != 2 || !strings.Contains(problems[0], "no send") || !strings.Contains(problems[1], "no send") {
		t.Errorf("lines with no send read %v", problems)
	}
	if _, err := RoleSendValues([]RoleSend{send("dispatch-principal", "dispatch", "publish")}); err == nil {
		t.Error("the ledger takes a role send of the class dispatch, which no harness run makes")
	}
	values, err := RoleSendValues(append(slices.Clone(ledger), send("cap-session-sender", "session", "send_mark")))
	if err != nil {
		t.Fatal(err)
	}
	served := func(counts map[[2]string]float64) map[string]SeriesRow {
		t.Helper()
		var samples []ServedSample
		for _, path := range roleSendPaths {
			for _, class := range roleSendClasses {
				samples = append(samples, ServedSample{Program: cmdListener, InstanceID: "m0a", Series: "envoy_role_sends_total", Type: "counter",
					Labels: map[string]string{"path": path, "caller": class}, Value: counts[[2]string{path, class}], Baseline: f64(0)})
			}
		}
		rows, err := CompareSeries(samples, nil, values)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]SeriesRow{}
		for _, r := range rows {
			out[r.Labels["path"]+"/"+r.Labels["caller"]] = r
		}
		return out
	}
	offered := map[[2]string]float64{{"publish", "shared_token"}: 3, {"publish", "session"}: 1, {"send_mark", "session"}: 1}
	for key, r := range served(offered) {
		if r.Verdict != RowPass {
			t.Errorf("%s reads %s (%s)", key, r.Verdict, deref(r.Reason))
		}
	}
	short := map[[2]string]float64{{"publish", "shared_token"}: 2, {"publish", "session"}: 1, {"send_mark", "session"}: 1}
	if r := served(short)["publish/shared_token"]; r.Verdict != RowFail {
		t.Errorf("an offered class served short reads %s", r.Verdict)
	}
	for _, class := range []string{"daemon", "service", "dispatch", "other"} {
		counts := map[[2]string]float64{{"publish", "shared_token"}: 3, {"publish", "session"}: 1, {"send_mark", "session"}: 1, {"publish", class}: 1}
		if r := served(counts)["publish/"+class]; r.Verdict != RowFail {
			t.Errorf("a served count of the class %s, which no harness run offers, reads %s", class, r.Verdict)
		}
	}
}
