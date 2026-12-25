package main

import (
	"testing"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

func TestT13EarlierDropsDoNotUnmeasureACompleteCaptureSpan(t *testing.T) {
	const from = int64(100_000)
	comparison := githubfake.RequestRecord{Seq: from + 1, Repository: "acme/widgets", Class: historyCompareClass,
		Dependency: githubfake.DependencyFixedComparison, Commits: []string{histF1, histMerge}}
	ci := githubfake.RequestRecord{Seq: from + 1, Repository: "acme/widgets", Class: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs",
		Dependency: githubfake.DependencyCI, Commits: []string{histWhole}}
	for _, c := range []struct {
		name string
		through int64
		rows []githubfake.RequestRecord
		want measureState
	}{
		{"complete-empty-brackets", from, nil, measurePass},
		{"complete-comparison-only-brackets", from + 1, []githubfake.RequestRecord{comparison}, measurePass},
		{"one-sequence-missing-inside-brackets", from + 1, nil, measureUnmeasured},
		{"complete-with-forbidden-ci-send", from + 1, []githubfake.RequestRecord{ci}, measureFail},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := goodHistory()
			a := h.Answers[historyCaptureHead]
			a.RequestsFrom, a.RequestsDropped, a.Requests = from, 50_000, c.rows
			a.Reads = []historyRead{{ID: 1, Class: historyReadCapture, Route: historyRouteV1, Issue: "FED-1", At: histAt, Status: 200,
				Serial: &historySerial{BeforeFrom: from, From: from, To: c.through, AfterTo: c.through}}}
			h.Answers[historyCaptureHead] = a
			wantHistoryState(t, h.getSendMeasures(), "results.get.sends.ci", c.want, c.name)
		})
	}
}
