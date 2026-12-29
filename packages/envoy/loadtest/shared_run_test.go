package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestSharedRunBurstUsesCommittedTransactions(t *testing.T) {
	t.Parallel()
	fixture := func() attributionPassesRecord {
		r := attributionPassesRecord{Window: reportWindow{From: winStart, To: winStart.Add(time.Minute)},
			Passes: []attributionPass{{Events: 230}}}
		for id := int64(1); id <= 230; id++ {
			r.Passes[0].EventIDs = append(r.Passes[0].EventIDs, id)
			r.Commits = append(r.Commits, attributionCommit{EventID: id, At: winStart.Add(time.Second), Transaction: "701", Owner: "PRH-22"})
		}
		return r
	}
	for _, c := range []struct {
		name                     string
		change                   func(*attributionPassesRecord)
		spike, owner, transaction measureState
	}{
		{name: "one committed transaction", spike: measurePass, owner: measurePass, transaction: measurePass},
		{name: "arrivals alone", change: func(r *attributionPassesRecord) { r.Commits = nil }, spike: measureUnmeasured, owner: measureUnmeasured, transaction: measureUnmeasured},
		{name: "incomplete capture", change: func(r *attributionPassesRecord) { r.Commits = r.Commits[:229] }, spike: measureUnmeasured, owner: measureUnmeasured, transaction: measureUnmeasured},
		{name: "one second is exclusive", change: func(r *attributionPassesRecord) {
			r.Commits[229].At, r.Commits[229].Transaction = winStart.Add(2*time.Second), "702"
		}, spike: measureFail, owner: measurePass, transaction: measurePass},
		{name: "adjacent commits are separate transactions", change: func(r *attributionPassesRecord) {
			for i := 115; i < len(r.Commits); i++ {
				r.Commits[i].Transaction = "702"
			}
		}, spike: measurePass, owner: measurePass, transaction: measureFail},
		{name: "different owners", change: func(r *attributionPassesRecord) {
			for i := range r.Commits {
				if i >= 80 {
					r.Commits[i].Owner = "PRH-23"
				}
				if i >= 160 {
					r.Commits[i].Owner = "PRH-24"
				}
			}
		}, spike: measurePass, owner: measureFail, transaction: measureFail},
		{name: "disabled commit timestamps", change: func(r *attributionPassesRecord) { r.CommitUnmeasured = "track_commit_timestamp is off" }, spike: measureUnmeasured, owner: measureUnmeasured, transaction: measureUnmeasured},
		{name: "duplicate captured event", change: func(r *attributionPassesRecord) { r.Commits[229] = r.Commits[0] }, spike: measureUnmeasured, owner: measureUnmeasured, transaction: measureUnmeasured},
		{name: "outside window", change: func(r *attributionPassesRecord) { r.Commits[229].At = r.Window.To }, spike: measureFail, owner: measurePass, transaction: measurePass},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := fixture()
			if c.change != nil {
				c.change(&r)
			}
			ms := attributionBurstMeasures(&r)
			for id, state := range map[string]measureState{measureAchievedSpike: c.spike, measureAchievedOwner: c.owner, measureAchievedTransaction: c.transaction} {
				m := measureByID(t, ms, id)
				if m.State != state || m.Gated {
					t.Errorf("%s = %+v, want reported %s", id, m, state)
				}
				if state == measureUnmeasured && m.Value != nil {
					t.Errorf("%s invents value %v", id, m.Value)
				}
				if state != measureUnmeasured && !strings.Contains(m.Reason, "701") {
					t.Errorf("%s omits transaction evidence: %s", id, m.Reason)
				}
			}
		})
	}
}

func TestSharedRunBurstKeepsSchemaOneMeasureContract(t *testing.T) {
	t.Parallel()
	body, err := json.Marshal(report{Schema: reportSchema, Measures: attributionBurstMeasures(nil)})
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Schema   int               `json:"schema"`
		Measures []map[string]any `json:"measures"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Schema != 1 || len(decoded.Measures) != 3 {
		t.Fatalf("report = %s", body)
	}
	for _, m := range decoded.Measures {
		if m["state"] != "unmeasured" || m["value"] != nil || m["gated"] != false {
			t.Errorf("missing evidence = %v", m)
		}
		for _, field := range []string{"id", "value", "unit", "limit", "comparison", "gated", "state", "reason"} {
			if _, ok := m[field]; !ok {
				t.Errorf("measure lacks %s: %v", field, m)
			}
		}
	}
}
