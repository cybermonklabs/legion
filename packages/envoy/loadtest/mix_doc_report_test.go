package main

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type docShareJSON struct {
	Class    string  `json:"class"`
	Source   string  `json:"source"`
	Weight   float64 `json:"weight"`
	Feasible float64 `json:"feasible"`
	Offered  int64   `json:"offered"`
	Sent     int64   `json:"sent"`
}

type docReportJSON struct {
	Entry    string         `json:"entry"`
	Basis    string         `json:"basis"`
	Feasible float64        `json:"feasible_mass"`
	Deficit  float64        `json:"deficit"`
	Offered  int64          `json:"offered"`
	Sent     int64          `json:"sent"`
	Owners   []docShareJSON `json:"owners"`
	Slugs    []docShareJSON `json:"slugs"`
}

func infeasibleDocCoupling(t *testing.T, perDay float64) (*mixSetup, http.Handler, []string) {
	t.Helper()
	handler, keys, plan := docCouplingCopy(t, []string{"a.md", "b.md"}, []string{"a.md"})
	s := plan(readRoute(http.MethodGet, docReadRoute, perDay, spreadOf("key", keys),
		weighted("slug", 2, 0, mixKeyWeight{Key: "b-md", Weight: 0.8}, mixKeyWeight{Key: "a-md", Weight: 0.2})))
	return s, handler, keys
}

func docReportsOf(t *testing.T, v any) []docReportJSON {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Documents []docReportJSON `json:"documents"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out.Documents
}

func checkInfeasibleDocReport(t *testing.T, reports []docReportJSON, keys []string) docReportJSON {
	t.Helper()
	if len(reports) != 1 {
		t.Fatalf("the record reports %d document couplings, want the one of GET %s: %+v", len(reports), docReadRoute, reports)
	}
	r := reports[0]
	if r.Entry != "GET "+docReadRoute || r.Basis == "" {
		t.Errorf("the coupling's report names entry %q with basis %q, want the entry and the basis of its chosen reconstruction", r.Entry, r.Basis)
	}
	if math.Abs(r.Feasible-0.7) > 1e-6 || math.Abs(r.Deficit-0.3) > 1e-6 {
		t.Errorf("the coupling reports feasible mass %.9f and deficit %.9f, want 0.7 and 0.3", r.Feasible, r.Deficit)
	}
	for _, side := range []struct {
		name string
		rows []docShareJSON
		want map[string][2]float64
	}{
		{"owners", r.Owners, map[string][2]float64{keys[0]: {0.5, 0.5}, keys[1]: {0.5, 0.2}}},
		{"slugs", r.Slugs, map[string][2]float64{"b-md": {0.8, 0.5}, "a-md": {0.2, 0.2}}},
	} {
		if len(side.rows) != len(side.want) {
			t.Errorf("the report's %s rows are %+v, want one top row for each of %v", side.name, side.rows, side.want)
		}
		var offered, sent int64
		for _, row := range side.rows {
			want, ok := side.want[row.Source]
			if !ok || row.Class != "top" || math.Abs(row.Weight-want[0]) > 1e-6 || math.Abs(row.Feasible-want[1]) > 1e-6 {
				t.Errorf("the report's %s row %+v, want the top %s of weight %.1f and feasible mass %.1f", side.name, row, row.Source, want[0], want[1])
			}
			offered += row.Offered
			sent += row.Sent
		}
		if offered != r.Offered || sent != r.Sent {
			t.Errorf("the report's %s rows offered %d and sent %d, want the coupling's %d and %d", side.name, offered, sent, r.Offered, r.Sent)
		}
	}
	if r.Offered == 0 || r.Sent > r.Offered {
		t.Errorf("the coupling offered %d and sent %d", r.Offered, r.Sent)
	}
	return r
}

func TestTheReplayPlanReportsEachDocumentCouplingsDeficitAndSentSpread(t *testing.T) {
	t.Parallel()
	s, _, keys := infeasibleDocCoupling(t, 10*mixDay.Seconds())
	p := planMix(s, 10*time.Minute, requestStream)
	r := checkInfeasibleDocReport(t, docReportsOf(t, p), keys)
	if offered := int64(p.Entries[0].Offered); r.Offered != offered {
		t.Errorf("the coupling's report offered %d, want the plan entry's %d", r.Offered, offered)
	}
	if share := float64(r.Sent) / float64(r.Offered); share < 0.67 || share > 0.73 {
		t.Errorf("the plan sent %.3f of the coupling's offered reads, want its feasible 0.7", share)
	}
}

func TestTheReplaysSummaryReportsEachDocumentCouplingsDeficitAndSentSpread(t *testing.T) {
	t.Parallel()
	s, handler, keys := infeasibleDocCoupling(t, 400*mixDay.Seconds())
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	st := &step{cfg: runConfig{rngSeed: 1}, lg: newLogger("test", io.Discard), ids: s.sessionIDs()}
	st.mix = newMixRun(s, st.lg)
	st.mix.ids = st.ids
	st.start = time.Now()
	st.winStart, st.winEnd = st.start, st.start.Add(500*time.Millisecond)
	load, done := st.runMix(context.Background(), newAPI(srv.URL, mixAgentToken, 8), &population{requestStream: requestStream})
	<-done
	rec := st.mix.record(load.recs.snapshot(), nil, nil, mixSocketCounts{})
	r := checkInfeasibleDocReport(t, docReportsOf(t, rec), keys)
	e := rec.Entries[0]
	if r.Offered != e.Offered || r.Sent != e.Sent {
		t.Errorf("the coupling's report offered %d and sent %d, want the entry's %d and %d", r.Offered, r.Sent, e.Offered, e.Sent)
	}
	if !rec.Unmeasured || !e.Unmeasured {
		t.Errorf("a run that left the support's 0.3 deficit unsent is measured (entry: offered %d, sent %d)", e.Offered, e.Sent)
	}
}
