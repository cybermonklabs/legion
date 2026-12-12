package envoyload

// judge_counters.go registers side B's checks with side A's judge registry (judge.go): the
// clauses of each check, as COUNTERS.md's "The checks of side B" lists them, each read from the
// record's comparison (compare.go's ComparisonRecord). A clause a series row serves reads the rows
// of the series it names (the inventory's ComparatorRow.Clauses); an alert clause reads its alert
// rows; a clause a section of the record decides reads the reader its section's file registers
// (RegisterCountersClauseReader). A clause with no verdict from any of them is incomplete, never a
// pass. It also registers the copy kinds of h-v-events' never-relayed control, whose changes of
// the bind records binding.go reads, and, once clauses.go's manifest lists it, the judge of this
// branch's production check hb-v-production, which reads the record's builds, cluster, evaluator
// and comparison.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// countersCheck is one check of side B with its required clause ids.
type countersCheck struct {
	check   string
	clauses []string
}

// countersChecks is each check of side B with its required clause ids, as COUNTERS.md's "The
// checks of side B" lists them.
var countersChecks = []countersCheck{
	{"h-v-events", prefixed("events", "receipts", "handover", "open", "machine-moves", "binding-rule", "bind-records", "records", "excess",
		"unrelayed-population")},
	{"h-v-counters", prefixed("counters", "no-move", "sent", "delivered", "handover", "completed", "nak", "refused", "expired", "deadletter",
		"gap", "minute-stored", "minute-delivered", "minute-refused", "minute-again", "minute-deadletter", "owed-age", "awaiting",
		"refusal-causes", "missing-consumer", "restart", "lifecycle", "forget-case", "open", "alert-refusal", "alert-missing",
		"alert-restart", "series", "lost-window", "repair-window", "api-source-proof")},
	{"h-v-recipients", prefixed("recipients", "scripted", "maximum", "families", "webhook", "outbox", "other", "eligibility", "completion",
		"committed-uncounted", "record-loss", "full-erasure", "baseline-clock", "api-source-proof")},
	{"h-v-api-accounting", prefixed("api-accounting", "head", "cases", "native-exact", "completeness", "controls", "artifacts")},
	{"h-v-traffic", prefixed("traffic", "served", "logical", "records", "retries", "role-caller-log", "versions", "hooks", "actions", "sizes",
		"cardinality", "registrations", "resume", "role-sends", "live-sessions", "session-starts", "session-ends", "roles",
		"relay-replies", "webhooks", "check-observations", "api-coherent", "api-cumulative", "api-interval", "api-attribution",
		"operation-outcomes", "api-source-proof", "next-excluded", "binding-gauges", "binding-freshness", "series")},
	{"h-v-probe", prefixed("probe", "intervals", "delivery-each-15s", "late-no-alert", "role-stop-alert", "both-stop-alert",
		"send-stop-alert", "process-stop-alert", "normal-no-alert", "last-send", "oldest", "overdue", "histogram", "series",
		"receipts", "handover", "open", "moves", "api-source-proof")},
}

// CountersCheckClauses is the required clause ids of side B's check, in COUNTERS.md's order, and
// whether side B has the check.
func CountersCheckClauses(check string) ([]string, bool) {
	i := slices.IndexFunc(countersChecks, func(c countersCheck) bool { return c.check == check })
	if i < 0 {
		return nil, false
	}
	return slices.Clone(countersChecks[i].clauses), true
}

// alertClauses are the clauses comparison.alerts decides, each from its rows.
var alertClauses = []string{
	"counters.alert-refusal", "counters.alert-missing", "counters.alert-restart",
	"probe.late-no-alert", "probe.role-stop-alert", "probe.both-stop-alert", "probe.send-stop-alert", "probe.process-stop-alert",
	"probe.normal-no-alert",
}

// countersClauseOwners names, for each clause no series row and no alert row decides, the file
// whose reader of a section of the record gives its verdict, or why comparison-v1 holds no field
// for it yet. Its detail is the incomplete verdict until that reader is registered.
var countersClauseOwners = map[string]string{
	"events.records":              "receipts.go, from comparison.receipts (missing records and relay ids)",
	"events.excess":               "receipts.go, from comparison.receipts.excess",
	"events.bind-records":         "binding.go, from comparison.binding",
	"events.unrelayed-population": "r7_evidence.go and binding.go, from comparison.never_relayed",
	"counters.forget-case":        "receipts.go, from comparison.receipts (the forget case's relay)",
	"counters.api-source-proof":   "api_proof.go, from comparison.api.proof",
	"recipients.eligibility":      "census_compare.go, from comparison.census",
	"recipients.full-erasure":     "census_compare.go, from comparison.census",
	"recipients.api-source-proof": "api_proof.go, from comparison.api.proof",
	"api-accounting.head":         "api_proof.go, from comparison.api.proof",
	"api-accounting.cases":        "api_proof.go, from comparison.api.proof",
	"api-accounting.native-exact": "api_proof.go, from comparison.api.proof",
	"api-accounting.completeness": "api_proof.go, from comparison.api.proof",
	"api-accounting.controls":     "api_proof.go, from comparison.api.proof",
	"api-accounting.artifacts":    "api_proof.go, from comparison.api.proof",
	"traffic.api-attribution":     "api_compare.go, from comparison.api (denial attributions)",
	"traffic.api-source-proof":    "api_proof.go, from comparison.api.proof",
	"traffic.next-excluded":       "api_compare.go, from comparison.api (the excluded NEXT and publishes)",
	"traffic.binding-freshness":   "binding_gauges.go, from comparison.binding_gauges",
	"probe.intervals":             "probe_control.go, from comparison.probe",
	"probe.delivery-each-15s":     "probe_control.go, from comparison.probe",
	"probe.api-source-proof":      "api_proof.go, from comparison.api.proof",
}

// CountersClauseReader gives one clause's verdict from a section of the record.
type CountersClauseReader func(*ComparisonRecord) ClauseVerdict

var (
	countersReadersMu sync.RWMutex
	countersReaders   = map[string]CountersClauseReader{}
)

// RegisterCountersClauseReader registers the reader of clause's verdict from the section of the
// record its file writes, as that file does at init. It panics on an id that is no side B clause,
// a nil reader, or a clause whose reader is already registered. A clause that series or alert rows
// also decide reads the worse of both.
func RegisterCountersClauseReader(clause string, read CountersClauseReader) {
	if !sideBClause(clause) || read == nil {
		panic(fmt.Sprintf("clause reader of %q: no side B clause, or a nil reader", clause))
	}
	countersReadersMu.Lock()
	defer countersReadersMu.Unlock()
	if _, taken := countersReaders[clause]; taken {
		panic(fmt.Sprintf("clause reader of %q is already registered", clause))
	}
	countersReaders[clause] = read
}

func countersReader(clause string) (CountersClauseReader, bool) {
	countersReadersMu.RLock()
	defer countersReadersMu.RUnlock()
	read, ok := countersReaders[clause]
	return read, ok
}

// The copy kinds of h-v-events' never-relayed control (COUNTERS.md, "The checks of side B"): the
// harness's own binding moves as the expected binding count, the restart's bind record changed to
// the branch none, a carried delivered count set to 0, and a same bind record added by a process
// that bound before, between two reads that show another process holding the binding.
const (
	CopyOwnMoves      = "own-moves"
	CopyBranchNone    = "branch-none"
	CopyZeroDelivered = "zero-delivered"
	CopyAddedSame     = "added-same"
)

// countersCopyKinds are side B's copy kinds.
var countersCopyKinds = []string{CopyOwnMoves, CopyBranchNone, CopyZeroDelivered, CopyAddedSame}

// bindingCopy is the copy kind kind: each changes the bind records or the rule's view that
// binding.go reads from comparison.binding, so it refuses until that reader exists.
func bindingCopy(kind string) CopyTransformFunc {
	return func(*EndRecord) (*EndRecord, error) {
		return nil, fmt.Errorf("the copy %s changes the bind records and R1's rule view that binding.go reads from comparison.binding, and this head has no binding.go", kind)
	}
}

func init() {
	for _, c := range countersChecks {
		RegisterCheckClausesJudge(c.check, SideB, judgeCountersCheck(c.check))
	}
	for _, kind := range countersCopyKinds {
		RegisterCopyKind(kind, bindingCopy(kind))
	}
	for _, r := range minuteReadings {
		RegisterCountersClauseReader(r.clause, minuteReader(r.reading))
	}
	RegisterCountersClauseReader("traffic.role-caller-log", readRoleSendLog)
	RegisterCountersClauseReader("traffic.cardinality", readCardinality)
	if _, ok := CheckClauseManifest(productionCheck); ok {
		registerProductionJudge()
	}
}

// minuteReader reads the per-minute clause of reading from comparison.minutes: each window of the
// reading judged again from its values, the worst of them; incomplete where the record holds no
// minute windows or none of the reading.
func minuteReader(reading string) CountersClauseReader {
	return func(rec *ComparisonRecord) ClauseVerdict {
		if rec.Minutes == nil {
			return ClauseVerdict{Status: ClauseIncomplete, Detail: "the record holds no per-minute readings: comparison.minutes is null"}
		}
		var parts []ClauseVerdict
		for _, m := range rec.Minutes {
			if m.Reading != reading {
				continue
			}
			verdict, reason := m.judge()
			status, _ := rowStatus(verdict)
			parts = append(parts, ClauseVerdict{Status: status, Detail: m.name() + ": " + reason})
		}
		if len(parts) == 0 {
			return ClauseVerdict{Status: ClauseIncomplete, Detail: fmt.Sprintf("the record holds no per-minute window of the %s reading", reading)}
		}
		return worstVerdict("", parts)
	}
}

// readRoleSendLog reads traffic.role-caller-log from comparison.role_sends, judged again from its
// sends and lines.
func readRoleSendLog(rec *ComparisonRecord) ClauseVerdict {
	if rec.RoleSends == nil {
		return ClauseVerdict{Status: ClauseIncomplete, Detail: "the record holds no role-send log comparison: comparison.role_sends is null"}
	}
	verdict, problems := rec.RoleSends.judge()
	status, _ := rowStatus(verdict)
	if status == ClausePass {
		return ClauseVerdict{Status: status, Detail: fmt.Sprintf("each of the %d role sends has its log line, and no line is without a send", len(rec.RoleSends.Sends))}
	}
	return ClauseVerdict{Status: status, Detail: joinIssues(problems)}
}

// readCardinality reads traffic.cardinality from comparison.cardinality, judged again from its
// session and series counts.
func readCardinality(rec *ComparisonRecord) ClauseVerdict {
	c := rec.Cardinality
	if c == nil {
		return ClauseVerdict{Status: ClauseIncomplete, Detail: "the record holds no series counts at two session cardinalities: comparison.cardinality is null"}
	}
	verdict, problems := c.judge()
	status, _ := rowStatus(verdict)
	if status == ClausePass {
		return ClauseVerdict{Status: status, Detail: fmt.Sprintf("none of the %d metrics serves more series in %s than in %s", len(c.Metrics), c.High.Phase, c.Low.Phase)}
	}
	return ClauseVerdict{Status: status, Detail: joinIssues(problems)}
}

// judgeCountersCheck is the judge of side B's clauses of check. A record whose comparison is
// missing, refused or of other checks leaves every clause incomplete with why.
func judgeCountersCheck(check string) CheckJudgeFunc {
	return func(_ context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
		rec, err := ParseComparison(in.Record.Comparison)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(rec.Checks, check) {
			return nil, fmt.Errorf("the comparison serves the checks %v, not %s", rec.Checks, check)
		}
		m, _ := CheckClauseManifest(check)
		v := newCountersView(rec)
		var out []ClauseVerdict
		for _, id := range in.Required {
			if c, ok := m.Clause(id); ok && c.Side == SideB {
				out = append(out, v.verdict(c))
			}
		}
		return out, nil
	}
}

// countersView reads clause verdicts from one comparison record: rowClauses are the clauses each
// series row serves, by its comparator row, in the record's order.
type countersView struct {
	rec        *ComparisonRecord
	rowClauses [][]string
}

func newCountersView(rec *ComparisonRecord) countersView {
	v := countersView{rec: rec, rowClauses: make([][]string, len(rec.Series))}
	for i, row := range rec.Series {
		if inv, ok := LookupComparatorRow(row.Program, row.Series, row.Labels, row.window()); ok {
			v.rowClauses[i] = inv.Clauses
		}
	}
	return v
}

// verdict is clause c's verdict from the record.
func (v countersView) verdict(c ManifestClause) ClauseVerdict {
	if v.rec.BeforeCounters && c.BaselineNotAvailable {
		for _, row := range v.rec.NotAvailable {
			if row.Clause == c.ID {
				return ClauseVerdict{ID: c.ID, Status: ClauseNotAvailable, Detail: row.Comparison + ": " + row.Reason}
			}
		}
		return ClauseVerdict{ID: c.ID, Status: ClauseIncomplete, Detail: "a build before the delivery change names no not_available comparison of this clause"}
	}
	switch {
	case strings.HasSuffix(c.ID, ".series"):
		return v.rowsVerdict(c.ID, v.rec.Series, "the record holds no series row")
	case c.ID == "traffic.served":
		return v.servedVerdict(c.ID)
	}
	var parts []ClauseVerdict
	if rowClause(c.ID) {
		parts = append(parts, v.rowsVerdict(c.ID, v.rowsOf(c.ID), "the record holds no row of a series it reads"))
	}
	if slices.Contains(alertClauses, c.ID) {
		parts = append(parts, v.alertsVerdict(c.ID))
	}
	if read, ok := countersReader(c.ID); ok {
		got := read(v.rec)
		got.ID = c.ID
		parts = append(parts, got)
	}
	if len(parts) == 0 {
		return ClauseVerdict{ID: c.ID, Status: ClauseIncomplete, Detail: "no verdict in the record: " + cmp.Or(countersClauseOwners[c.ID], "no reader of it is registered")}
	}
	return worstVerdict(c.ID, parts)
}

// rowClause is whether some row of the inventory serves clause.
func rowClause(clause string) bool {
	return slices.ContainsFunc(seriesInventory, func(r ComparatorRow) bool { return slices.Contains(r.Clauses, clause) })
}

// rowsOf is each series row of the record whose comparator row serves clause.
func (v countersView) rowsOf(clause string) []SeriesRow {
	var out []SeriesRow
	for i, row := range v.rec.Series {
		if slices.Contains(v.rowClauses[i], clause) {
			out = append(out, row)
		}
	}
	return out
}

// rowStatus is the clause status a row's verdict gives, and whether the row counts at all: a row
// of no outside count decides nothing.
func rowStatus(verdict RowVerdict) (ClauseStatus, bool) {
	switch verdict {
	case RowPass:
		return ClausePass, true
	case RowFail, RowNotServed:
		return ClauseFail, true
	case RowNotAvailable:
		return ClauseNotAvailable, true
	case RowNoOutsideCount:
		return "", false
	}
	return ClauseIncomplete, true
}

// rowsVerdict is clause's verdict from rows: each row's verdict compared again from its values where
// its class allows, the worst of them, and empty incomplete with why.
func (v countersView) rowsVerdict(clause string, rows []SeriesRow, empty string) ClauseVerdict {
	var parts []ClauseVerdict
	for _, row := range rows {
		verdict, reason := row.rejudge()
		status, counts := rowStatus(verdict)
		if !counts {
			continue
		}
		parts = append(parts, ClauseVerdict{ID: clause, Status: status, Detail: row.name() + ": " + reason})
	}
	if len(parts) == 0 {
		return ClauseVerdict{ID: clause, Status: ClauseIncomplete, Detail: empty}
	}
	return worstVerdict(clause, parts)
}

// servedVerdict is traffic.served: every row of the record served by its program, none not_served.
func (v countersView) servedVerdict(clause string) ClauseVerdict {
	if len(v.rec.Series) == 0 {
		return ClauseVerdict{ID: clause, Status: ClauseIncomplete, Detail: "the record holds no series row"}
	}
	var issues issueList
	for _, row := range v.rec.Series {
		if row.Verdict == RowNotServed {
			issues.addf("%s is not served", row.name())
		}
	}
	if len(issues) > 0 {
		return ClauseVerdict{ID: clause, Status: ClauseFail, Detail: joinIssues(issues)}
	}
	return ClauseVerdict{ID: clause, Status: ClausePass, Detail: fmt.Sprintf("each of the %d rows is served", len(v.rec.Series))}
}

// alertsVerdict is clause's verdict from its alert rows: an alert expected to fire that has no
// firing time, or one expected not to fire that has one, fails whatever verdict the row holds.
func (v countersView) alertsVerdict(clause string) ClauseVerdict {
	var parts []ClauseVerdict
	for _, a := range v.rec.Alerts {
		if a.Clause != clause {
			continue
		}
		name := a.Rule
		if a.Phase != nil {
			name += " in " + *a.Phase
		}
		status, _ := rowStatus(a.Verdict)
		detail := fmt.Sprintf("%s, expected %s, reads %s", name, a.Expected, a.Verdict)
		switch {
		case a.Expected == "fires" && a.FiringAt == nil:
			status, detail = ClauseFail, name+" was expected to fire and did not"
		case a.Expected == "does_not_fire" && a.FiringAt != nil:
			status, detail = ClauseFail, name+" fired where it was expected not to"
		}
		parts = append(parts, ClauseVerdict{ID: clause, Status: status, Detail: detail})
	}
	if len(parts) == 0 {
		return ClauseVerdict{ID: clause, Status: ClauseIncomplete, Detail: "the record holds no alert row of it"}
	}
	return worstVerdict(clause, parts)
}

// statusRank orders the statuses from the best to the worst.
var statusRank = map[ClauseStatus]int{ClausePass: 0, ClauseNotAvailable: 1, ClauseIncomplete: 2, ClauseFail: 3}

// worstVerdict is the worst status of parts, with the details of the parts of that status.
func worstVerdict(clause string, parts []ClauseVerdict) ClauseVerdict {
	worst := ClausePass
	for _, p := range parts {
		if statusRank[p.Status] > statusRank[worst] {
			worst = p.Status
		}
	}
	var details issueList
	for _, p := range parts {
		if p.Status == worst {
			details = append(details, p.Detail)
		}
	}
	return ClauseVerdict{ID: clause, Status: worst, Detail: joinIssues(details)}
}

// productionCheck is this branch's production check, which the tester runs from the merge commit
// on main with runs/hb-v-production.yaml.
const productionCheck = "hb-v-production"

// productionClauses are hb-v-production's clauses, each side B's.
var productionClauses = prefixed("hb-production", "merge-build", "cluster", "probe-series", "rule-states", "no-unplanted-fire",
	"counters-complete", "counters-tolerance")

// registerProductionJudge registers the judge of hb-v-production's clauses. Like every
// registration it panics where clauses.go's manifest lacks the check, so init calls it only once
// the manifest lists it.
func registerProductionJudge() {
	RegisterCheckClausesJudge(productionCheck, SideB, judgeHbProduction)
}

// judgeHbProduction is the judge of hb-v-production, each clause read from the record: every build
// under test, the probe's among them, built from the merge commit; the run's own three NATS
// servers; a row of each series the probe serves; each rule served and evaluated, its state read
// from the evaluator; no rule firing, since the production run plants no cause; and every counter
// comparison holding the program's value with the harness's own count beside it, each within its
// tolerance.
func judgeHbProduction(_ context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
	rec := in.Record
	v := readJudgeView(rec)
	var out verdictList
	out.rule("hb-production.merge-build", productionBuildIssues(rec), "every build under test, the probe's among them, is of the merge commit "+rec.Harness.Commit+", with its binary")
	out.from(v, "hb-production.cluster", []string{"cluster"}, func() ([]string, string) {
		servers, replicas := clusterIssues(v.cluster)
		return append(servers, replicas...), "the run's own three NATS servers, each stream with 3 replicas"
	})
	if ev, why := productionEvaluator(rec); ev == nil {
		out.putAll(ClauseIncomplete, why, "hb-production.rule-states", "hb-production.no-unplanted-fire")
	} else {
		out.rule("hb-production.rule-states", ruleStateIssues(ev), fmt.Sprintf("each of the %d rules is served, and its state comes from the evaluator's evaluations", len(ev.Rules)))
		out.rule("hb-production.no-unplanted-fire", unplantedFireIssues(ev), "no rule fired, and the production run plants no cause")
	}
	comparisonClauses := []string{"hb-production.probe-series", "hb-production.counters-complete", "hb-production.counters-tolerance"}
	comparison, err := ParseComparison(rec.Comparison)
	switch {
	case err != nil:
		out.putAll(ClauseIncomplete, err.Error(), comparisonClauses...)
	case !slices.Contains(comparison.Checks, productionCheck):
		out.putAll(ClauseIncomplete, fmt.Sprintf("the comparison serves the checks %v, not %s", comparison.Checks, productionCheck), comparisonClauses...)
	default:
		out.rule("hb-production.probe-series", probeSeriesIssues(comparison), "the record holds a row of each series the probe serves")
		out = append(out, countersCompleteVerdict(comparison),
			newCountersView(comparison).rowsVerdict("hb-production.counters-tolerance", comparison.Series, "the record holds no series row"))
	}
	return out, nil
}

// productionBuildIssues is each way the record's builds are not the merge commit's: the harness
// commit, which the render's -harness-commit made the merge commit, and each build under test
// built from it with its binary, the probe's among them.
func productionBuildIssues(rec *EndRecord) []string {
	var issues issueList
	if !commitPattern.MatchString(rec.Harness.Commit) {
		issues.addf("the harness commit %q is not a full commit", rec.Harness.Commit)
	}
	for _, b := range rec.Builds {
		if b.Requested.Kind != "commit" || b.Commit == nil || *b.Commit != rec.Harness.Commit {
			issues.addf("build %s is not a build of the merge commit %s", b.Program, rec.Harness.Commit)
		}
		if b.BinarySHA256 == nil || !sha256Pattern.MatchString(*b.BinarySHA256) {
			issues.addf("build %s has no binary SHA-256", b.Program)
		}
		if deref(b.Error) != "" {
			issues.addf("build %s failed: %s", b.Program, *b.Error)
		}
	}
	if !slices.ContainsFunc(rec.Builds, func(b BuildResult) bool { return b.Program == scrapeProbe }) {
		issues.addf("the record holds no build of the probe")
	}
	return issues
}

// productionEvaluator is the record's evaluator section, or why it has none to read.
func productionEvaluator(rec *EndRecord) (*EvaluatorRecord, string) {
	if rec.LoadSections == nil || !presentJSON(rec.LoadSections.Evaluator) {
		return nil, "the record holds no evaluator"
	}
	var ev EvaluatorRecord
	if err := json.Unmarshal(rec.LoadSections.Evaluator, &ev); err != nil {
		return nil, fmt.Sprintf("the record's evaluator does not read: %v", err)
	}
	return &ev, ""
}

// ruleStateIssues is each rule the run did not serve, or whose state no evaluation gave.
func ruleStateIssues(ev *EvaluatorRecord) []string {
	var issues issueList
	if len(ev.Rules) == 0 {
		issues.addf("the evaluator holds no rule")
	}
	for _, r := range ev.Rules {
		switch {
		case r.Status != ruleServed:
			issues.addf("%s/%s is %s, not served", r.Group, r.Alert, r.Status)
		case !slices.ContainsFunc(r.Transitions, func(t RuleTransition) bool { return t.At != nil }):
			issues.addf("%s/%s has no state from an evaluation", r.Group, r.Alert)
		}
	}
	return issues
}

// unplantedFireIssues is each rule that fired, and each alert the evaluator read firing: the
// production run plants no cause, so each fired with none.
func unplantedFireIssues(ev *EvaluatorRecord) []string {
	var issues issueList
	for _, r := range ev.Rules {
		if i := slices.IndexFunc(r.Transitions, func(t RuleTransition) bool { return t.State == ruleFiring }); i >= 0 {
			issues.addf("%s/%s fired, read at %s, with no planted cause", r.Group, r.Alert, r.Transitions[i].ReadAt.Format(time.RFC3339))
		}
	}
	for _, a := range ev.Alerts {
		if slices.ContainsFunc(a.States, func(s AlertStateRead) bool { return s.State == ruleFiring }) {
			issues.addf("the alert %s, active from %s, fired with no planted cause", a.Labels["alertname"], a.ActiveAt.Format(time.RFC3339))
		}
	}
	return issues
}

// probeSeriesIssues is each series the probe serves, by the inventory, that the record holds no
// row of, or a row the probe did not serve.
func probeSeriesIssues(rec *ComparisonRecord) []string {
	var issues issueList
	var seen []string
	for _, inv := range seriesInventory {
		if !slices.Contains(inv.Programs, cmdProbe) || slices.Contains(seen, inv.Series) {
			continue
		}
		seen = append(seen, inv.Series)
		held := false
		for _, row := range rec.Series {
			if row.Program != cmdProbe || histogramFamily(row.Series, row.Type) != inv.Series {
				continue
			}
			held = true
			if row.Verdict == RowNotServed {
				issues.addf("%s is not served", row.name())
			}
		}
		if !held {
			issues.addf("the record holds no row of the probe's %s", inv.Series)
		}
	}
	return issues
}

// countersCompleteVerdict is hb-production.counters-complete: each compared row of the record,
// every row but one of no outside count, holds a verdict of its comparison, the program's value
// and the harness's own count or range beside it. A row the program did not serve fails its
// tolerance, not its completeness.
func countersCompleteVerdict(rec *ComparisonRecord) ClauseVerdict {
	const id = "hb-production.counters-complete"
	if len(rec.Series) == 0 {
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: "the record holds no series row"}
	}
	var issues issueList
	compared := 0
	for _, row := range rec.Series {
		if row.Verdict == RowNoOutsideCount {
			continue
		}
		compared++
		switch {
		case row.Verdict == RowIncomplete || row.Verdict == RowInsufficientEvidence:
			issues.addf("%s is %s: %s", row.name(), row.Verdict, deref(row.Reason))
		case row.Verdict == RowNotServed:
		case row.ProgramValue == nil:
			issues.addf("%s holds no value of the program's", row.name())
		case row.HarnessValue == nil && (row.HarnessLower == nil || row.HarnessUpper == nil):
			issues.addf("%s holds no count of the harness's beside the program's %v", row.name(), *row.ProgramValue)
		}
	}
	if len(issues) > 0 {
		return ClauseVerdict{ID: id, Status: ClauseFail, Detail: joinIssues(issues)}
	}
	return ClauseVerdict{ID: id, Status: ClausePass, Detail: fmt.Sprintf("each of the %d compared rows holds the program's value and the harness's own count beside it", compared)}
}
