package envoyload

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// countersDocTable is the rows of the table of COUNTERS.md whose header line begins with header,
// each row's cells, up to the first line that is no row.
func countersDocTable(t *testing.T, header string) [][]string {
	t.Helper()
	data, err := os.ReadFile("COUNTERS.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(data), "\n"+header)
	if !ok {
		t.Fatalf("COUNTERS.md has no table %q", header)
	}
	var rows [][]string
	for i, line := range strings.Split(rest, "\n") {
		if i < 2 {
			continue
		}
		if !strings.HasPrefix(line, "| ") {
			break
		}
		cells := strings.Split(strings.TrimSuffix(strings.TrimPrefix(line, "| "), " |"), " | ")
		rows = append(rows, cells)
	}
	if len(rows) == 0 {
		t.Fatalf("COUNTERS.md's table %q has no row", header)
	}
	return rows
}

var backticked = regexp.MustCompile("`([^`]+)`")

// clauseIDsIn is each clause id written in backticks in text, in order.
func clauseIDsIn(text string) []string {
	var out []string
	for _, m := range backticked.FindAllStringSubmatch(text, -1) {
		if strings.Contains(m[1], ".") && !strings.Contains(m[1], "/") && !strings.Contains(m[1], " ") {
			out = append(out, m[1])
		}
	}
	return out
}

// checkOfClause is the side B check whose manifest holds clause.
func checkOfClause(t *testing.T, clause string) string {
	t.Helper()
	for _, m := range AllCheckManifests() {
		if c, ok := m.Clause(clause); ok && c.Side == SideB {
			return m.Check
		}
	}
	t.Fatalf("no check holds the side B clause %s", clause)
	return ""
}

// countersRecord is a complete load record of check whose comparison is rec.
func countersRecord(t *testing.T, check string, rec *ComparisonRecord, change func(m jobj)) *EndRecord {
	t.Helper()
	m := judgeBase(check)
	if rec != nil {
		ext, err := rec.Extension()
		if err != nil {
			t.Fatal(err)
		}
		m["comparison"] = ext
	}
	if change != nil {
		change(m)
	}
	return judgeRecordOf(t, m)
}

// countersReport judges check from record with the registered judges.
func countersReport(t *testing.T, check string, record *EndRecord) (JudgeReport, map[string]ClauseVerdict) {
	t.Helper()
	report, err := JudgeRecord(context.Background(), check, record, JudgeOptions{})
	if err != nil {
		t.Fatalf("judge %s: %v", check, err)
	}
	verdicts := map[string]ClauseVerdict{}
	for _, v := range report.Clauses {
		verdicts[v.ID] = v
	}
	return report, verdicts
}

// outcomeRows are the delivery outcome rows a scrape of two listeners gives against the harness's
// counts, each by outcome.
func outcomeRows(t *testing.T, served, harness map[string]float64) []SeriesRow {
	t.Helper()
	var samples []ServedSample
	var values []HarnessValue
	for outcome, v := range served {
		labels := map[string]string{"outcome": outcome}
		samples = append(samples, ServedSample{Program: cmdListener, InstanceID: "m0a", Series: "envoy_session_delivery_outcomes_total", Type: "counter", Labels: labels, Value: v, Baseline: f64(0)})
		values = append(values, HarnessValue{Program: cmdListener, Series: "envoy_session_delivery_outcomes_total", Labels: labels, Value: f64(harness[outcome])})
	}
	rows, err := CompareSeries(samples, nil, values)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// The judge reads each of side B's checks from its record's comparison: each check judges exactly
// the clause ids COUNTERS.md lists for it, which are side B's clauses of the manifest; a clause
// reads the rows of the series it names, compared again from their values, or its alert rows, and
// a clause with no verdict in the record is incomplete, naming the file that gives it; a must_pass
// control that fails a clause fails; an exercised series that is not exempt with no source or no
// comparator row is refused; a build before the delivery change reads its receipt clauses
// not_available from the record, and never passes; and each control's expected failures expand,
// through the manifest's aggregates, to COUNTERS.md's expanded expect_fail, the committed control
// run files' expect_fail among them.
func TestTheJudgeReadsEachCountersCheckFromItsRecord(t *testing.T) {
	t.Parallel()
	t.Run("each check judges the clause ids COUNTERS.md lists", func(t *testing.T) {
		t.Parallel()
		doc := map[string][]string{}
		for _, row := range countersDocTable(t, "| Check | Side B's required clause ids |") {
			doc[strings.Trim(row[0], "`")] = clauseIDsIn(row[1])
		}
		if len(doc) != len(countersChecks) {
			t.Errorf("COUNTERS.md lists %d checks, the judge registers %d", len(doc), len(countersChecks))
		}
		for _, c := range countersChecks {
			if !slices.Equal(c.clauses, doc[c.check]) {
				t.Errorf("%s judges %v, COUNTERS.md lists %v", c.check, c.clauses, doc[c.check])
			}
			m, _ := CheckClauseManifest(c.check)
			var manifest []string
			for _, mc := range m.Clauses {
				if mc.Side == SideB {
					manifest = append(manifest, mc.ID)
				}
			}
			if !slices.Equal(c.clauses, manifest) {
				t.Errorf("%s judges %v, the manifest's side B clauses are %v", c.check, c.clauses, manifest)
			}
			required, _ := m.RequiredClauses(VariantNormal)
			_, verdicts := countersReport(t, c.check, countersRecord(t, c.check, NewComparisonRecord([]string{c.check}, []string{"core", "counters"}, false), nil))
			for _, id := range required {
				clause, _ := m.Clause(id)
				v, judged := verdicts[id]
				switch {
				case !judged:
					t.Errorf("%s gives no verdict for %s", c.check, id)
				case clause.Side == SideB && v.Status != ClauseIncomplete:
					t.Errorf("%s reads %s %s from a record with no row: %s", c.check, id, v.Status, v.Detail)
				}
			}
		}
	})

	t.Run("a clause reads its rows, compared again from their values, and its alert rows", func(t *testing.T) {
		t.Parallel()
		fired := time.Date(2026, 12, 12, 8, 3, 0, 0, time.UTC)
		rec := NewComparisonRecord([]string{"h-v-counters"}, []string{"core", "counters"}, false)
		rec.Series = outcomeRows(t, map[string]float64{"sent": 500, "nak": 120}, map[string]float64{"sent": 500, "nak": 100})
		for i, r := range rec.Series {
			if r.Labels["outcome"] == "nak" {
				rec.Series[i].Verdict = RowPass
			}
		}
		rec.Alerts = []AlertRow{
			{Rule: "envoy_registration_refused", Expected: "fires", States: []AlertState{{State: "firing", At: fired}}, FiringAt: &fired, Clause: "counters.alert-refusal", Verdict: RowPass},
			{Rule: "envoy_session_without_consumer", Expected: "fires", States: []AlertState{}, Clause: "counters.alert-missing", Verdict: RowPass},
		}
		for _, row := range rec.Series {
			if err := comparisonSchemaError(t, "#/$defs/series_row", row); err != nil {
				t.Errorf("the row %s violates comparison-v1: %v", row.name(), err)
			}
		}
		for _, a := range rec.Alerts {
			if err := comparisonSchemaError(t, "#/$defs/alert_row", a); err != nil {
				t.Errorf("the alert row of %s violates comparison-v1: %v", a.Rule, err)
			}
		}
		report, verdicts := countersReport(t, "h-v-counters", countersRecord(t, "h-v-counters", rec, nil))
		want := map[string]ClauseStatus{
			"counters.sent": ClausePass, "counters.nak": ClauseFail, "counters.alert-refusal": ClausePass, "counters.alert-missing": ClauseFail,
			"counters.delivered": ClauseIncomplete, "counters.minute-stored": ClauseIncomplete, "counters.api-source-proof": ClauseIncomplete,
			"counters.forget-case": ClauseIncomplete, "counters.series": ClauseFail,
		}
		for id, status := range want {
			if v := verdicts[id]; v.Status != status {
				t.Errorf("%s reads %s (%s), want %s", id, v.Status, v.Detail, status)
			}
		}
		for id, owner := range map[string]string{"counters.minute-stored": "per-minute", "counters.api-source-proof": "api_proof.go", "counters.forget-case": "receipts.go"} {
			if !strings.Contains(verdicts[id].Detail, owner) {
				t.Errorf("%s's incomplete verdict %q does not name %s", id, verdicts[id].Detail, owner)
			}
		}
		if report.Passed {
			t.Error("a record with a failing clause passes")
		}
	})

	t.Run("a must_pass control that fails a clause fails", func(t *testing.T) {
		t.Parallel()
		rec := NewComparisonRecord([]string{"h-v-counters"}, []string{"core", "counters"}, false)
		rec.Series = outcomeRows(t, map[string]float64{"nak": 120}, map[string]float64{"nak": 100})
		record := countersRecord(t, "h-v-counters", rec, func(m jobj) { m["run"].(jobj)["must_pass"] = true })
		report, verdicts := countersReport(t, "h-v-counters", record)
		if report.Passed || !report.MustPass || verdicts["counters.nak"].Status != ClauseFail {
			t.Errorf("the must_pass control reads %s, passed %v, counters.nak %s", report.Status, report.Passed, verdicts["counters.nak"].Status)
		}
	})

	t.Run("an exercised series that is not exempt needs its source and its row", func(t *testing.T) {
		t.Parallel()
		base := outcomeRows(t, map[string]float64{"sent": 500}, map[string]float64{"sent": 500})[0]
		noSource := base
		noSource.Source = ""
		unlisted := base
		unlisted.Series, unlisted.Labels = "envoy_unlisted_total", map[string]string{}
		otherClass := base
		otherClass.Class = ClassCountGauge
		quiet := unlisted
		quiet.Exercised = false
		exempt := unlisted
		exempt.Series = "envoy_role_kept_sweep_passes_total"
		for _, row := range []struct {
			name    string
			row     SeriesRow
			refused string
		}{
			{"no source", noSource, "names no source"},
			{"no comparator row", unlisted, "has no comparator row"},
			{"another class than its row's", otherClass, "not its row's"},
			{"a series not exercised", quiet, ""},
			{"an exempt series", exempt, ""},
		} {
			rec := NewComparisonRecord([]string{"h-v-counters"}, []string{"core", "counters"}, false)
			rec.Series = []SeriesRow{row.row}
			report, verdicts := countersReport(t, "h-v-counters", countersRecord(t, "h-v-counters", rec, nil))
			sent := verdicts["counters.sent"]
			switch {
			case row.refused != "" && (sent.Status != ClauseIncomplete || !strings.Contains(sent.Detail, row.refused) || report.Status != ReportIncomplete):
				t.Errorf("%s: counters.sent reads %s (%s), report %s; want the record refused: %s", row.name, sent.Status, sent.Detail, report.Status, row.refused)
			case row.refused == "" && strings.Contains(sent.Detail, "refused"):
				t.Errorf("%s: the record is refused: %s", row.name, sent.Detail)
			}
		}
	})

	t.Run("a build before the delivery change reads its receipt clauses not_available", func(t *testing.T) {
		t.Parallel()
		rec := NewComparisonRecord([]string{"h-v-counters"}, []string{"core", "counters"}, true)
		rec.NotAvailable = []NotAvailableRow{
			{Clause: "counters.delivered", Comparison: "the split", Reason: "a build before the delivery change writes no relay record"},
			{Clause: "counters.handover", Comparison: "the split", Reason: "a build before the delivery change writes no relay record"},
		}
		record := countersRecord(t, "h-v-counters", rec, func(m jobj) { m["run"].(jobj)["variant"] = VariantPreCounterBaseline })
		report, verdicts := countersReport(t, "h-v-counters", record)
		for id, want := range map[string]ClauseStatus{"counters.delivered": ClauseNotAvailable, "counters.handover": ClauseNotAvailable, "counters.open": ClauseIncomplete} {
			if v := verdicts[id]; v.Status != want {
				t.Errorf("%s reads %s (%s), want %s", id, v.Status, v.Detail, want)
			}
		}
		if report.Passed {
			t.Error("a pre_counter_baseline record passes")
		}
		withReceipts := NewComparisonRecord([]string{"h-v-counters"}, []string{"core", "counters"}, false)
		withReceipts.NotAvailable = rec.NotAvailable
		if _, verdicts := countersReport(t, "h-v-counters", countersRecord(t, "h-v-counters", withReceipts, nil)); !strings.Contains(verdicts["counters.sent"].Detail, "not_available") {
			t.Errorf("a build with the delivery change that reports not_available reads %s", verdicts["counters.sent"].Detail)
		}
	})

	t.Run("a record with no comparison, or one of other checks, is incomplete", func(t *testing.T) {
		t.Parallel()
		_, verdicts := countersReport(t, "h-v-traffic", countersRecord(t, "h-v-traffic", nil, nil))
		if v := verdicts["traffic.served"]; v.Status != ClauseIncomplete || !strings.Contains(v.Detail, "no comparison") {
			t.Errorf("traffic.served with no comparison reads %s (%s)", v.Status, v.Detail)
		}
		other := NewComparisonRecord([]string{"h-v-probe"}, []string{"core", "counters"}, false)
		_, verdicts = countersReport(t, "h-v-traffic", countersRecord(t, "h-v-traffic", other, nil))
		if v := verdicts["traffic.served"]; v.Status != ClauseIncomplete || !strings.Contains(v.Detail, "h-v-probe") {
			t.Errorf("traffic.served with a comparison of h-v-probe reads %s (%s)", v.Status, v.Detail)
		}
	})

	t.Run("each control's expect_fail is COUNTERS.md's expanded set", func(t *testing.T) {
		t.Parallel()
		table := countersDocTable(t, "| Control run, copy or input |")
		expanded := map[string][][]string{}
		for _, row := range table {
			if len(row) != 3 {
				t.Fatalf("a control row has %d cells: %v", len(row), row)
			}
			name, leavesCell, expandedCell := row[0], row[1], row[2]
			required, optional, _ := strings.Cut(leavesCell, "; also")
			leaves := clauseIDsIn(required)
			var alternatives [][]string
			for alt := range strings.SplitSeq(expandedCell, ", or ") {
				alternatives = append(alternatives, clauseIDsIn(alt))
			}
			if strings.Contains(leavesCell, "must_pass") {
				if len(leaves) > 0 && !strings.Contains(leavesCell, "among its passing clauses") || expandedCell != "none" {
					t.Errorf("%s: a must_pass control expects %q", name, expandedCell)
				}
				continue
			}
			check := checkOfClause(t, leaves[0])
			got, err := ExpandExpectedFailures(check, leaves)
			if err != nil || !slices.Equal(got, alternatives[0]) {
				t.Errorf("%s: %v expand to %v (%v), COUNTERS.md says %v", name, leaves, got, err, alternatives[0])
			}
			if extra := clauseIDsIn(optional); len(extra) > 0 {
				got, err := ExpandExpectedFailures(check, append(slices.Clone(leaves), extra...))
				if len(alternatives) != 2 || err != nil || !slices.Equal(got, alternatives[1]) {
					t.Errorf("%s: with %v they expand to %v (%v), COUNTERS.md says %v", name, extra, got, err, alternatives)
				}
			}
			if file := backticked.FindStringSubmatch(name); file != nil && strings.HasPrefix(file[1], "runs/") {
				expanded[file[1]] = append(expanded[file[1]], alternatives[0])
			}
		}
		for _, kind := range countersCopyKinds {
			if !slices.ContainsFunc(table, func(row []string) bool { return strings.Contains(row[0], "copy `"+kind+"`") }) {
				t.Errorf("COUNTERS.md's control table has no row of the copy %s", kind)
			}
			transform, ok := LookupCopyKind(kind)
			if !ok {
				t.Errorf("the copy kind %s is not registered", kind)
				continue
			}
			if _, err := transform(&EndRecord{}); err == nil || !strings.Contains(err.Error(), "binding.go") {
				t.Errorf("the copy %s makes a copy before binding.go exists: %v", kind, err)
			}
		}
		files, err := filepath.Glob("runs/controls/*.yaml")
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range files {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			rf, err := ParseRunFile(data)
			if err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			if !slices.ContainsFunc(rf.Checks, func(check string) bool { _, ok := CountersCheckClauses(check); return ok }) {
				continue
			}
			sets, listed := expanded[path]
			switch {
			case !listed:
				t.Errorf("%s is a control of side B that COUNTERS.md's table does not list", path)
			case !slices.ContainsFunc(sets, func(set []string) bool { return slices.Equal(set, rf.ExpectFail) }):
				t.Errorf("%s expects %v, COUNTERS.md's table %v", path, rf.ExpectFail, sets)
			}
		}
	})
}
