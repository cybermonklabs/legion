package envoyload

import (
	"context"
	"encoding/json"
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
// not_available from the record, and never passes; each control's expected failures expand,
// through the manifest's aggregates, to COUNTERS.md's expanded expect_fail, the committed control
// run files' expect_fail among them; and the never-relayed population passes only where it was
// admitted after the final drain, never at the setup or before the drain, with its planted ids,
// arm acknowledgements and engaged reports.
func TestTheJudgeReadsEachCountersCheckFromItsRecord(t *testing.T) {
	t.Parallel()
	t.Run("each check judges the clause ids COUNTERS.md lists", func(t *testing.T) {
		t.Parallel()
		doc := map[string][]string{}
		for _, row := range countersDocTable(t, "| Check | Side B's required clause ids |") {
			doc[strings.Trim(row[0], "`")] = clauseIDsIn(row[1])
		}
		// The production check has a judge of its own (judgeHbProduction), beside the counters
		// checks' judge, and its row lists its clauses, which are side B's of the manifest.
		if len(doc) != len(countersChecks)+1 {
			t.Errorf("COUNTERS.md lists %d checks, the judge registers %d and the production check", len(doc), len(countersChecks))
		}
		production, _ := CheckClauseManifest(productionCheck)
		var productionManifest []string
		for _, mc := range production.Clauses {
			if mc.Side == SideB {
				productionManifest = append(productionManifest, mc.ID)
			}
		}
		if !slices.Equal(productionClauses, doc[productionCheck]) || !slices.Equal(productionClauses, productionManifest) {
			t.Errorf("%s's judge gives %v, COUNTERS.md lists %v and the manifest's side B clauses are %v", productionCheck, productionClauses, doc[productionCheck], productionManifest)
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
				// A must_pass control's run file expects no failure.
				if file := backticked.FindStringSubmatch(name); file != nil && strings.HasPrefix(file[1], "runs/") {
					expanded[file[1]] = append(expanded[file[1]], []string{})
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
			if _, err := transform(&EndRecord{}); err == nil || !strings.Contains(err.Error(), "never-relayed population") {
				t.Errorf("the copy %s makes a copy of a record with no never-relayed population: %v", kind, err)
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

	t.Run("the never-relayed population is admitted only after the final drain, with its planted ids, arm acknowledgements and engaged reports", func(t *testing.T) {
		t.Parallel()
		valid := validNeverRelayed("p1", "p2")
		if err := comparisonSchemaError(t, "#/$defs/never_relayed", valid); err != nil {
			t.Errorf("the population violates comparison-v1: %v", err)
		}
		for _, row := range []struct {
			name   string
			change func(nr *NeverRelayed)
			want   ClauseStatus
			detail string
		}{
			{"a population admitted after the final drain from complete evidence", func(*NeverRelayed) {}, ClausePass, ""},
			{"setup-only evidence", func(nr *NeverRelayed) { nr.AdmissionStage = AdmissionSetup }, ClauseFail, "final drain"},
			{"pre-drain evidence", func(nr *NeverRelayed) { nr.AdmissionStage = AdmissionPreDrain }, ClauseFail, "final drain"},
			{"no planted_ids", func(nr *NeverRelayed) { nr.PlantedIDs = []string{} }, ClauseFail, "no planted id"},
			{"no arm acknowledgements", func(nr *NeverRelayed) { nr.Arm = []NeverRelayedArm{} }, ClauseFail, "no arm acknowledgement"},
			{"no engaged reports", func(nr *NeverRelayed) { nr.Engaged = []NeverRelayedEngaged{} }, ClauseFail, "no engaged report"},
		} {
			nr := validNeverRelayed("p1", "p2")
			row.change(&nr)
			rec := NewComparisonRecord([]string{"h-v-events"}, []string{"core", "counters"}, false)
			data, err := json.Marshal(nr)
			if err != nil {
				t.Fatal(err)
			}
			rec.NeverRelayed = data
			_, verdicts := countersReport(t, "h-v-events", countersRecord(t, "h-v-events", rec, func(m jobj) { m["run"].(jobj)["variant"] = VariantUnrelayedPlant }))
			if v := verdicts["events.unrelayed-population"]; v.Status != row.want || !strings.Contains(v.Detail, row.detail) {
				t.Errorf("%s: events.unrelayed-population reads %s (%s), want %s naming %q", row.name, v.Status, v.Detail, row.want, row.detail)
			}
		}
	})
}

// fieldVerdicts judges check from a record whose comparison is rec changed by change.
func fieldVerdicts(t *testing.T, check string, change func(rec *ComparisonRecord)) map[string]ClauseVerdict {
	t.Helper()
	rec := NewComparisonRecord([]string{check}, []string{"core", "counters"}, false)
	change(rec)
	_, verdicts := countersReport(t, check, countersRecord(t, check, rec, nil))
	return verdicts
}

// requireStatuses fails each clause of want whose verdict is not its status, and whose detail does
// not name what want's detail gives.
func requireStatuses(t *testing.T, name string, verdicts map[string]ClauseVerdict, want map[string]ClauseStatus, detail string) {
	t.Helper()
	for id, status := range want {
		v := verdicts[id]
		if v.Status != status || detail != "" && v.Status == status && status != ClausePass && !strings.Contains(v.Detail, detail) {
			t.Errorf("%s: %s reads %s (%s), want %s naming %q", name, id, v.Status, v.Detail, status, detail)
		}
	}
}

// The judge decides each per-minute clause of h-v-counters from the record's minute windows of its
// reading: a pass where each window's served increase is within 1% of the harness's count, a fail
// on a window beyond it, whatever verdict the record wrote, and incomplete where the record holds
// no minute windows, none of the reading, or a window with no value.
func TestTheJudgeReadsEachMinuteReadingFromItsWindows(t *testing.T) {
	t.Parallel()
	minute := func(reading string, i int, labels map[string]string, program, harness *float64) MinuteReading {
		from := recordFieldsT0.Add(time.Duration(i) * time.Minute)
		return NewMinuteReading(reading, from, from.Add(time.Minute), labels, program, harness)
	}
	every := func() []MinuteReading {
		var out []MinuteReading
		for i := range 2 {
			out = append(out, minute("stored", i, map[string]string{"family": "agent"}, f64(100), f64(100)), minute("delivered", i, nil, f64(200), f64(199)),
				minute("refused", i, nil, f64(1), f64(1)), minute("again", i, nil, f64(3), f64(3)), minute("deadletter", i, nil, f64(0), f64(0)))
		}
		return out
	}
	ids := prefixed("counters", "minute-stored", "minute-delivered", "minute-refused", "minute-again", "minute-deadletter")
	all := func(status ClauseStatus) map[string]ClauseStatus {
		out := map[string]ClauseStatus{}
		for _, id := range ids {
			out[id] = status
		}
		return out
	}
	requireStatuses(t, "every window within 1%", fieldVerdicts(t, "h-v-counters", func(rec *ComparisonRecord) { rec.Minutes = every() }), all(ClausePass), "")

	plusTen := all(ClausePass)
	plusTen["counters.minute-stored"] = ClauseFail
	requireStatuses(t, "a stored minute 10% high", fieldVerdicts(t, "h-v-counters", func(rec *ComparisonRecord) {
		rec.Minutes = append(every(), minute("stored", 2, map[string]string{"family": "agent"}, f64(110), f64(100)))
	}), plusTen, "110")
	requireStatuses(t, "a window whose written verdict hides its values", fieldVerdicts(t, "h-v-counters", func(rec *ComparisonRecord) {
		hidden := minute("stored", 2, map[string]string{"family": "agent"}, f64(110), f64(100))
		hidden.Verdict = RowPass
		rec.Minutes = append(every(), hidden)
	}), plusTen, "110")

	requireStatuses(t, "no minute windows", fieldVerdicts(t, "h-v-counters", func(*ComparisonRecord) {}), all(ClauseIncomplete), "per-minute")
	noHarness := all(ClausePass)
	noHarness["counters.minute-again"] = ClauseIncomplete
	requireStatuses(t, "a window with no harness count", fieldVerdicts(t, "h-v-counters", func(rec *ComparisonRecord) {
		rec.Minutes = append(every(), minute("again", 2, nil, f64(3), nil))
	}), noHarness, "no value")
	noReading := all(ClausePass)
	noReading["counters.minute-deadletter"] = ClauseIncomplete
	requireStatuses(t, "no window of the dead-letter reading", fieldVerdicts(t, "h-v-counters", func(rec *ComparisonRecord) {
		rec.Minutes = slices.DeleteFunc(every(), func(m MinuteReading) bool { return m.Reading == "deadletter" })
	}), noReading, "deadletter")
}

// The judge decides traffic.role-caller-log from the record's role-send log comparison: a pass where
// each role send the harness made has its matched line and no line is without a send; a fail on a
// send with no line, a line with no send, or a matched line of another caller, whatever verdict the
// record wrote; and incomplete where the record holds no comparison, no send, a send that names no
// caller class, or the listeners' output the lines came from is incomplete.
func TestTheJudgeReadsTheRoleSendLogFromItsMatchedLines(t *testing.T) {
	t.Parallel()
	const id = "traffic.role-caller-log"
	sends := []RoleSend{
		{At: recordFieldsT0, Instance: "m0a", Path: "publish", CallerClass: "shared_token", Caller: "cap-role-sender"},
		{At: recordFieldsT0, Instance: "m0a", Path: "send_mark", CallerClass: "session", Caller: "cap-session"},
	}
	lines := []RoleSendLine{roleSendTestLine(10, "publish", "shared_token", "cap-role-sender"), roleSendTestLine(20, "send_mark", "session", "cap-session")}
	stray := roleSendTestLine(30, "publish", "shared_token", "cap-stray")
	read := func(name string, log *RoleSendLog, want ClauseStatus, detail string) {
		t.Helper()
		verdicts := fieldVerdicts(t, "h-v-traffic", func(rec *ComparisonRecord) { rec.RoleSends = log })
		requireStatuses(t, name, verdicts, map[string]ClauseStatus{id: want}, detail)
	}
	record := func(sends []RoleSend, lines []RoleSendLine, complete bool) *RoleSendLog {
		log := RoleSendLogRecord(sends, lines, complete)
		return &log
	}
	read("each send with its line", record(sends, lines, true), ClausePass, "")
	read("a send with no line", record(sends, lines[:1], true), ClauseFail, "cap-session")
	read("a line with no send", record(sends, append(slices.Clone(lines), stray), true), ClauseFail, "cap-stray")
	swapped := record(sends, lines, true)
	swapped.Sends[1].Line = &stray
	swapped.Sends[1].Verdict, swapped.Verdict = RowPass, RowPass
	read("a matched line of another caller", swapped, ClauseFail, "cap-stray")

	read("no role-send log comparison", nil, ClauseIncomplete, "role-send")
	read("no role send", record(nil, nil, true), ClauseIncomplete, "no role send")
	read("output read incomplete", record(sends, lines[:1], false), ClauseIncomplete, "incomplete")
	unnamed := record(sends, lines, true)
	unnamed.Sends[0].CallerClass = ""
	read("a send with no caller class", unnamed, ClauseIncomplete, "caller class")
}

// The judge decides traffic.cardinality from the series the phase with ten times the sessions
// added, label by label: a series added only from a metric's declared values passes, as does a
// value of a label kept whole that the harness offered in both phases; a value no rule passes (a
// series labelled by session), a label value of a metric that declares none, a kept-whole value
// offered in one phase alone, and growth beyond the added series the record lists each fail, naming
// the added series and the value, whatever verdict the record wrote; and the record is incomplete
// where it holds no counts, the second phase ran no more sessions, or a phase's count is missing.
func TestTheJudgeReadsTheSeriesCountsAtTwoCardinalities(t *testing.T) {
	t.Parallel()
	const id = "traffic.cardinality"
	low, high := CardinalityRun{Phase: "one-times", LiveSessions: f64(400)}, CardinalityRun{Phase: "ten-times", LiveSessions: f64(4000)}
	read := func(name string, c *Cardinality, want ClauseStatus, details ...string) {
		t.Helper()
		verdicts := fieldVerdicts(t, "h-v-traffic", func(rec *ComparisonRecord) { rec.Cardinality = c })
		if len(details) == 0 {
			details = []string{""}
		}
		for _, detail := range details {
			requireStatuses(t, name, verdicts, map[string]ClauseStatus{id: want}, detail)
		}
	}
	record := func(low CardinalityRun, lowSamples []ServedSample, high CardinalityRun, highSamples []ServedSample) *Cardinality {
		c := CardinalityRecord(low, lowSamples, high, highSamples)
		if err := comparisonSchemaError(t, "#/$defs/cardinality", c); err != nil {
			t.Errorf("the series counts violate comparison-v1: %v", err)
		}
		return &c
	}
	sample := func(series string, labels ...string) ServedSample {
		s := ServedSample{Program: cmdListener, InstanceID: "m0a", Series: series, Type: "counter", Labels: map[string]string{}, Value: 1}
		for i := 0; i+1 < len(labels); i += 2 {
			s.Labels[labels[i]] = labels[i+1]
		}
		return s
	}
	read("no metric grows", record(low, cardinalitySamples(0), high, cardinalitySamples(0)), ClausePass)

	outcomes := "envoy_session_delivery_outcomes_total"
	fixed := record(low, []ServedSample{sample(outcomes, "outcome", "sent")},
		high, []ServedSample{sample(outcomes, "outcome", "sent"), sample(outcomes, "outcome", "received"), sample(outcomes, "outcome", "other")})
	read("a series added only from fixed values", fixed, ClausePass)
	if added := fixed.Metrics[0].Added; len(added) != 2 || added[0].Rules["outcome"] != RuleDeclared || added[0].Verdict != RowPass ||
		added[0].Labels["outcome"] != "other" || added[1].Labels["outcome"] != "received" {
		t.Errorf("the added series read %+v, want other and received, each passed as declared", added)
	}

	session := record(low, cardinalitySamples(2), high, cardinalitySamples(20))
	read("a series labelled by session", session, ClauseFail, `envoy_relay_replies_total{session="10",word="received"}`, `the value "10" of label session`)
	if added := session.Metrics[0].Added; len(added) != 18 || added[0].Rules["session"] != RuleNone || added[0].Rules["word"] != RuleDeclared {
		t.Errorf("the session-labelled series read %+v, want 18 added, session passed by no rule and word declared", added)
	}
	hidden := record(low, cardinalitySamples(2), high, cardinalitySamples(20))
	for i := range hidden.Metrics {
		hidden.Metrics[i].Verdict = RowPass
		for j := range hidden.Metrics[i].Added {
			hidden.Metrics[i].Added[j].Verdict = RowPass
		}
	}
	hidden.Verdict = RowPass
	read("a written verdict that hides the session label", hidden, ClauseFail, `the value "10" of label session`)
	unlisted := record(low, cardinalitySamples(2), high, cardinalitySamples(20))
	unlisted.Metrics[0].Added = nil
	read("growth the record does not list", unlisted, ClauseFail, "more than the 0 added series the record lists")

	registrations := "envoy_registrations_total"
	offered := func(phase string, versions ...string) CardinalityRun {
		return CardinalityRun{Phase: phase, LiveSessions: f64(400), Offered: []CardinalityOffered{
			{Metric: registrations, Label: "plugin", Values: []string{"pi-envoy"}}, {Metric: registrations, Label: "plugin_version", Values: versions}}}
	}
	both, highOnly := offered("one-times", "1.4.0", "1.5.0"), offered("ten-times", "1.4.0", "1.5.0")
	highOnly.LiveSessions = f64(4000)
	lowRegistration := []ServedSample{sample(registrations, "plugin", "pi-envoy", "plugin_version", "1.4.0", "resume", "no")}
	highRegistration := append(slices.Clone(lowRegistration), sample(registrations, "plugin", "pi-envoy", "plugin_version", "1.5.0", "resume", "no"))
	read("a kept-whole value offered in both phases", record(both, lowRegistration, highOnly, highRegistration), ClausePass)
	read("a kept-whole value offered in one phase alone", record(offered("one-times", "1.4.0"), lowRegistration, highOnly, highRegistration),
		ClauseFail, `the value "1.5.0" of label plugin_version`)
	read("a metric that declares no label values", record(low, cardinalitySamples(0), high,
		append(cardinalitySamples(0), sample("envoy_made_up_total", "route", "/v1/sessions"))), ClauseFail, "envoy_made_up_total declares no label values")
	requests := "envoy_listener_requests_total"
	routes := func(phase string, sessions float64) CardinalityRun {
		return CardinalityRun{Phase: phase, LiveSessions: f64(sessions), Offered: []CardinalityOffered{{Metric: requests, Label: "path", Values: []string{"POST /v1/interests/subscribe"}}}}
	}
	request := func(credential string) ServedSample {
		return sample(requests, "credential", credential, "path", "POST /v1/interests/subscribe")
	}
	read("a plain counter's credential of its callers' list", record(routes("one-times", 400), []ServedSample{request("shared_token")}, routes("ten-times", 4000),
		[]ServedSample{request("shared_token"), request("oidc")}), ClausePass)
	read("a plain counter takes no other", record(routes("one-times", 400), []ServedSample{request("shared_token")}, routes("ten-times", 4000),
		[]ServedSample{request("shared_token"), request("other")}), ClauseFail, `the value "other" of label credential`)
	webhooks := "envoy_webhook_deliveries_total"
	whole := func(phase string, sessions float64) CardinalityRun {
		return CardinalityRun{Phase: phase, LiveSessions: f64(sessions), Offered: []CardinalityOffered{
			{Metric: webhooks, Label: "route", Values: []string{"github"}}, {Metric: webhooks, Label: "event", Values: []string{"issues"}},
			{Metric: webhooks, Label: "hook", Values: []string{"1"}}}}
	}
	delivery := func(action string) ServedSample {
		return sample(webhooks, "route", "github", "event", "issues", "hook", "1", "action", action, "result", "published")
	}
	read("a webhook action other", record(whole("one-times", 400), []ServedSample{delivery("none")}, whole("ten-times", 4000),
		[]ServedSample{delivery("none"), delivery("other")}), ClausePass)
	read("a webhook action of the action list", record(whole("one-times", 400), []ServedSample{delivery("none")}, whole("ten-times", 4000),
		[]ServedSample{delivery("none"), delivery("opened")}), ClausePass)
	read("a webhook action outside the action list", record(whole("one-times", 400), []ServedSample{delivery("none")}, whole("ten-times", 4000),
		[]ServedSample{delivery("none"), delivery("made_up")}), ClauseFail, `the value "made_up" of label action`)

	read("no series counts", nil, ClauseIncomplete, "cardinalit")
	read("the second run with no more sessions", record(low, cardinalitySamples(0), CardinalityRun{Phase: "ten-times", LiveSessions: f64(400)}, cardinalitySamples(0)), ClauseIncomplete, "sessions")
	read("a run with no session count", record(low, cardinalitySamples(0), CardinalityRun{Phase: "ten-times"}, cardinalitySamples(0)), ClauseIncomplete, "sessions")
	read("a phase whose scrape was not read", record(low, cardinalitySamples(0), high, nil), ClauseIncomplete, "no value")
}

// productionProbeRows are the probe's rows of a production comparison: one row of each series the
// probe serves, each equal to the harness's own value.
func productionProbeRows(t *testing.T) []SeriesRow {
	t.Helper()
	direct := map[string]string{"path": "direct"}
	type sample struct {
		series, typ string
		value       float64
	}
	var served []ServedSample
	var values []HarnessValue
	for _, s := range []sample{
		{"envoy_probe_last_send_timestamp_seconds", "gauge", 1765411200},
		{"envoy_probe_oldest_unreceived_send_timestamp_seconds", "gauge", 1765411190},
		{"envoy_probe_overdue_messages_total", "counter", 0},
		{"envoy_probe_overdue_messages", "gauge", 0},
		{"envoy_probe_send_to_receipt_seconds_count", "histogram", 80},
		{"envoy_probe_send_to_receipt_seconds_sum", "histogram", 24},
		{"envoy_probe_sends_total", "counter", 80},
		{"envoy_probe_duplicate_receipts_total", "counter", 0},
	} {
		served = append(served, ServedSample{Program: cmdProbe, InstanceID: "probe-a", Series: s.series, Type: s.typ, Labels: direct, Value: s.value, Baseline: f64(0), AboveZero: s.value > 0})
		values = append(values, HarnessValue{Program: cmdProbe, Series: s.series, Labels: direct, Value: f64(s.value)})
	}
	observed := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	values = append(values, HarnessValue{Program: cmdProbe, Series: "envoy_probe_send_to_receipt_seconds_max", Labels: direct, Value: f64(0.9),
		ProgramValue: f64(0.9), Maximum: &ScriptedMaximumRead{Value: f64(0.9), ObservedAt: observed, ReadAt: observed.Add(10 * time.Second), ProfileStartAt: observed.Add(time.Minute)}})
	rows, err := CompareSeries(served, nil, values)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// productionRecord is a complete record of hb-v-production: side A's load record of the merge
// build with the probe's build beside the listener's and Dispatch's, the evaluator's rules each
// evaluated and inactive, and a comparison of the listener's and the probe's series, each equal to
// the harness's count, as change leaves it.
func productionRecord(t *testing.T, change func(rec *ComparisonRecord, m jobj)) *EndRecord {
	t.Helper()
	rec := NewComparisonRecord([]string{productionCheck}, []string{"core", "counters"}, false)
	rec.Series = append(outcomeRows(t, map[string]float64{"sent": 500, "received": 480}, map[string]float64{"sent": 500, "received": 480}), productionProbeRows(t)...)
	m := judgeLoad(productionCheck)
	builds := m["builds"].([]any)
	probe := jobj{}
	for k, v := range builds[0].(jobj) {
		probe[k] = v
	}
	probe["program"] = "probe"
	m["builds"] = append(builds, probe)
	rule := func(alert string, series ...string) jobj {
		return jobj{"group": "envoy_delivery", "alert": alert, "expr": "vector(0)", "series": jlist(series...), "status": "served", "missing_series": []any{},
			"health": "ok", "last_error": "", "transitions": []any{jobj{"state": "inactive", "at": jt(2 * time.Minute), "read_at": jt(2*time.Minute + time.Second)}}}
	}
	m["evaluator"] = jobj{"prometheus_version": "v3.16.0", "rules_source": "alerts/delivery.rules.yaml", "rules_rendered": "delivery.rules.rendered.yaml",
		"intervals":      jobj{"probe_scrape_s": 10, "listener_scrape_s": 60, "dispatch_scrape_s": 60, "evaluation_s": 30, "alert_read_s": 5},
		"rule_overrides": []any{}, "alerts": []any{},
		"rules": []any{rule("envoy_session_consumer_restart", "envoy_session_consumer_restarts_total"), rule("envoy_probe_stopped", "envoy_probe_last_send_timestamp_seconds")}}
	if change != nil {
		change(rec, m)
	}
	ext, err := rec.Extension()
	if err != nil {
		t.Fatal(err)
	}
	m["comparison"] = ext
	return judgeRecordOf(t, m)
}

// productionVerdicts is the verdict of each clause of hb-v-production that side B's judge gives
// for record.
func productionVerdicts(t *testing.T, record *EndRecord) map[string]ClauseVerdict {
	t.Helper()
	out, err := judgeHbProduction(context.Background(), &JudgeInput{Check: productionCheck, Variant: VariantNormal, Required: slices.Clone(productionClauses), Record: record})
	if err != nil {
		t.Fatal(err)
	}
	verdicts := map[string]ClauseVerdict{}
	for _, v := range out {
		verdicts[v.ID] = v
	}
	for _, id := range productionClauses {
		if _, ok := verdicts[id]; !ok {
			t.Errorf("the judge gives no verdict for %s", id)
		}
	}
	return verdicts
}

// tooHighRow raises the program's value of the record's first listener outcome row 4% above the
// harness's count, outside its 1%.
func tooHighRow(rec *ComparisonRecord, _ jobj) {
	for i, row := range rec.Series {
		if row.Program == cmdListener && row.HarnessValue != nil {
			rec.Series[i].ProgramValue = f64(*row.HarnessValue * 1.04)
			return
		}
	}
}

// hb-v-production's judge reads its seven clauses from the record: the merge build, the run's own
// three servers, the probe's series, each rule's state from the evaluator, no rule firing with no
// planted cause, and every counter comparison complete and within its tolerance with its own count
// beside it. A complete comparison with one counter outside its tolerance fails
// hb-production.counters-tolerance and no other clause, and the check.
func TestTheProductionJudgeFailsACounterOutsideItsTolerance(t *testing.T) {
	t.Parallel()
	t.Run("a complete record passes every clause", func(t *testing.T) {
		t.Parallel()
		for id, v := range productionVerdicts(t, productionRecord(t, nil)) {
			if v.Status != ClausePass {
				t.Errorf("%s reads %s: %s", id, v.Status, v.Detail)
			}
		}
	})
	t.Run("one counter outside its tolerance fails counters-tolerance alone", func(t *testing.T) {
		t.Parallel()
		for id, v := range productionVerdicts(t, productionRecord(t, tooHighRow)) {
			want := ClausePass
			if id == "hb-production.counters-tolerance" {
				want = ClauseFail
			}
			if v.Status != want {
				t.Errorf("%s reads %s (%s), want %s", id, v.Status, v.Detail, want)
			}
		}
	})
	for _, row := range []struct {
		name   string
		change func(rec *ComparisonRecord, m jobj)
		clause string
		status ClauseStatus
	}{
		{"a build of another commit than the merge", func(_ *ComparisonRecord, m jobj) {
			m["builds"].([]any)[1].(jobj)["commit"] = strings.Repeat("c", 40)
		}, "hb-production.merge-build", ClauseFail},
		{"two servers", func(_ *ComparisonRecord, m jobj) {
			c := m["cluster"].(jobj)
			c["servers"] = c["servers"].([]any)[:2]
		}, "hb-production.cluster", ClauseFail},
		{"no probe series", func(rec *ComparisonRecord, _ jobj) {
			rec.Series = slices.DeleteFunc(rec.Series, func(r SeriesRow) bool { return r.Program == cmdProbe })
		}, "hb-production.probe-series", ClauseFail},
		{"a rule the evaluator never evaluated", func(_ *ComparisonRecord, m jobj) {
			m["evaluator"].(jobj)["rules"].([]any)[1].(jobj)["transitions"] = []any{}
		}, "hb-production.rule-states", ClauseFail},
		{"no evaluator", func(_ *ComparisonRecord, m jobj) { delete(m, "evaluator") }, "hb-production.rule-states", ClauseIncomplete},
		{"a rule firing with no planted cause", func(_ *ComparisonRecord, m jobj) {
			r := m["evaluator"].(jobj)["rules"].([]any)[0].(jobj)
			r["transitions"] = append(r["transitions"].([]any), jobj{"state": "firing", "at": jt(5 * time.Minute), "read_at": jt(5*time.Minute + time.Second)})
		}, "hb-production.no-unplanted-fire", ClauseFail},
		{"a counter comparison with no harness count", func(rec *ComparisonRecord, _ jobj) {
			rec.Series[0].HarnessValue, rec.Series[0].Verdict = nil, RowIncomplete
		}, "hb-production.counters-complete", ClauseFail},
	} {
		t.Run(row.name+" reads "+row.clause+" "+string(row.status), func(t *testing.T) {
			t.Parallel()
			if v := productionVerdicts(t, productionRecord(t, row.change))[row.clause]; v.Status != row.status {
				t.Errorf("%s reads %s (%s), want %s", row.clause, v.Status, v.Detail, row.status)
			}
		})
	}
	t.Run("a record with no comparison leaves the counter clauses incomplete", func(t *testing.T) {
		t.Parallel()
		record := productionRecord(t, nil)
		record.Comparison = nil
		verdicts := productionVerdicts(t, record)
		for _, id := range []string{"hb-production.probe-series", "hb-production.counters-complete", "hb-production.counters-tolerance"} {
			if v := verdicts[id]; v.Status != ClauseIncomplete {
				t.Errorf("%s reads %s (%s) with no comparison", id, v.Status, v.Detail)
			}
		}
	})
	t.Run("a production comparison validates against comparison-v1, and one of an unknown check does not", func(t *testing.T) {
		t.Parallel()
		for check, valid := range map[string]bool{productionCheck: true, "hb-v-unknown": false} {
			ext, err := NewComparisonRecord([]string{check}, []string{"core", "counters"}, false).Extension()
			if err != nil {
				t.Fatal(err)
			}
			if err := comparisonSchemaError(t, "", ext); (err == nil) != valid {
				t.Errorf("a comparison of %s validates %v against comparison-v1: %v", check, err == nil, err)
			}
		}
	})
	t.Run("the registered judge of the check", func(t *testing.T) {
		t.Parallel()
		m, ok := CheckClauseManifest(productionCheck)
		if !ok {
			t.Fatalf("clauses.go's manifest has no row of %s", productionCheck)
		}
		var sideB []string
		for _, c := range m.Clauses {
			if c.Side == SideB {
				sideB = append(sideB, c.ID)
			}
		}
		if !slices.Equal(sideB, productionClauses) {
			t.Fatalf("the manifest's side B clauses of %s are %v, the judge's %v", productionCheck, sideB, productionClauses)
		}
		if report, _ := countersReport(t, productionCheck, productionRecord(t, nil)); !report.Passed {
			t.Errorf("a complete record reads %s: %s", report.Status, report.Error)
		}
		report, verdicts := countersReport(t, productionCheck, productionRecord(t, tooHighRow))
		if report.Passed || verdicts["hb-production.counters-tolerance"].Status != ClauseFail {
			t.Errorf("a counter outside its tolerance reads %s, counters-tolerance %s", report.Status, verdicts["hb-production.counters-tolerance"].Status)
		}
	})
}
