package main

import (
	"strings"
	"testing"
	"time"
)

func TestBrokerReportLabelsIntrospectionTimingAsAProxy(t *testing.T) {
	t.Parallel()
	path := writeStubSample(t, "2026-11-30", "Dispatch request lines",
		brokerRequestLine("2026-11-30T10:00:00Z", "GET", "/api/v1/credential-requests", 200, 200, 0, 0, 0))
	opts, err := stubBrokerArgs([]string{"-describe", "-sample", path})
	if err != nil {
		t.Fatal(err)
	}
	if got := opts.draws.draw(stubBrokerIntrospect); got != 200*time.Millisecond {
		t.Errorf("introspection delay %s, want the available request sample's 200ms", got)
	}
	render := func(in standIn) string {
		standIns := stepStandIns{stubBrokerKey: &in}
		text := renderReportMarkdown(report{StandIns: &standIns})
		for line := range strings.Lines(text) {
			if strings.HasPrefix(line, "| secrets_broker |") {
				return line
			}
		}
		t.Fatal("report has no secrets_broker row")
		return ""
	}
	row := render(opts.answerTime)
	for _, want := range []string{"Dispatch request lines", "introspection", "proxy", "not measured"} {
		if !strings.Contains(row, want) {
			t.Errorf("broker row omits %q: %s", want, row)
		}
	}
	without := opts.answerTime
	without.Why = ""
	if strings.Contains(render(without), "not measured") {
		t.Error("the report claims a recorded caveat when its input holds none")
	}
}
