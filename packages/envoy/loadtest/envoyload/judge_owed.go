package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/alertrules"
	"github.com/sjawhar/envoy/alerts"
)

const owedCountSlack = 1.5

func nearOwed(got, want float64) bool {
	return math.Abs(got-want) <= max(loadShortfall*want, owedCountSlack)
}

func (s owedStep) plannedAxes() map[string]float64 {
	parts, seconds := profileComponents(s.profile.Axes), s.duration.Seconds()
	registrations := parts["registrations_per_s"][""] * seconds
	planned := map[string]float64{
		"live_sessions":                   parts["live_sessions"][""],
		"roles_held":                      parts["roles_held"][""],
		"session_starts_and_ends_per_min": parts["session_starts_and_ends_per_min"]["starts"] * s.duration.Minutes(),
		"registrations_per_s":             registrations,
		"topics_per_session":              registrations * parts["topics_per_session"][""],
		"role_sends_per_s":                parts["role_sends_per_s"][""] * seconds,
		"question_map_per_s":              parts["question_map_per_s"][""] * seconds,
	}
	if s.phase.ReplayRatePerS != nil {
		return planned
	}
	planned["burst"] = parts["burst"][""]
	stored := 0.0
	for _, rate := range parts["stored_per_s_by_family"] {
		stored += rate * seconds
	}
	for kind, mean := range parts["recipients_per_message_by_kind"] {
		planned["recipients_per_message_by_kind/"+kind] = stored * mean
	}
	for route, events := range s.profile.Axes.WebhookDeliveriesPerS.Value {
		for event, rate := range events {
			planned["webhook_deliveries_per_s/"+route+"/"+event] = rate * seconds
		}
	}
	return planned
}

func (s owedStep) loadIssues(p jvPhase) []string {
	if p.Load == nil {
		return nil
	}
	var issues issueList
	replayed := s.phase.ReplayRatePerS != nil
	profile := s.profile.Axes.StoredPerSByFamily.Value
	for _, family := range slices.Sorted(maps.Keys(profile)) {
		want := profile[family] * s.duration.Seconds()
		stores, held := p.Load.StoredByFamily[family]
		if !held || relDiff(stores.Profile, want) > 1e-9 && !(replayed && stores.Profile < want) {
			issues.addf("phase %s sets the family %s beside %g messages, and its profile stores %g", s.name(), family, stores.Profile, want)
		}
	}
	stored := 0.0
	for _, stores := range p.Load.StoredByFamily {
		stored += stores.Stored
	}
	if p.Counts != nil && float64(p.Counts.Stored) != stored {
		issues.addf("phase %s counts %d stored messages, and its families %g", s.name(), p.Counts.Stored, stored)
	}
	planned := s.plannedAxes()
	for _, axis := range slices.Sorted(maps.Keys(planned)) {
		if counts := p.Load.Steady[axis]; !nearOwed(counts.Planned, planned[axis]) {
			issues.addf("phase %s planned %g of %s, and its profile asks for %g", s.name(), counts.Planned, axis, planned[axis])
		}
	}
	for _, axis := range slices.Sorted(maps.Keys(p.Load.Steady)) {
		counts := p.Load.Steady[axis]
		if answered := counts.Accepted + counts.ExpectedRefusals; answered > counts.Sent*(1+1e-9) {
			issues.addf("phase %s sent %g of %s, and the system answered %g of it", s.name(), counts.Sent, axis, answered)
		}
		if axis != "burst" && counts.Sent > counts.Planned && !nearOwed(counts.Sent, counts.Planned) {
			issues.addf("phase %s sent %g of %s, and planned %g", s.name(), counts.Sent, axis, counts.Planned)
		}
	}
	return append(issues, s.offeredIssues(p)...)
}

func (s owedStep) offeredIssues(p jvPhase) []string {
	var issues issueList
	offered := offeredOf(p)
	if offered.err != nil {
		issues.addf("phase %s holds no offered load: %v", s.name(), offered.err)
		return issues
	}
	for _, axis := range profileAxisNames {
		if !presentJSON(offered.keys[axis]) {
			issues.addf("phase %s's offered load holds no %s", s.name(), axis)
		}
	}
	return issues
}

// noJetStreamIssues holds what the steps of each phase tally apart, of the account without
// JetStream, to the requests that the phase's nojs_requests events sent from it, whose records name
// no step, and those to the share of the phase's calls that the run file asks for.
func noJetStreamIssues(in *JudgeInput, v *judgeView) []string {
	var issues issueList
	var events struct {
		Sent []struct {
			Phase    *string `json:"phase"`
			Requests int64   `json:"requests"`
		} `json:"nojs_requests"`
	}
	if raw := in.Record.LoadSections.Events; presentJSON(raw) {
		if err := json.Unmarshal(raw, &events); err != nil {
			issues.addf("the nojs_requests events do not read: %v", err)
			return issues
		}
	}
	for _, phase := range v.run.Phases {
		var apart, sent, calls int64
		for _, e := range events.Sent {
			if deref(e.Phase) == phase.Name {
				sent += e.Requests
			}
		}
		for _, s := range v.audit.Steps {
			if s.Phase != phase.Name {
				continue
			}
			calls += s.APITotalDelta
			for account, n := range s.Tally.NoJetStreamAccounts {
				if account == AccountNOJS {
					apart += n
				} else {
					issues.addf("step %s tallies %d advisories of the account %s as one without JetStream", stepKey(s.Phase, s.Index), n, account)
				}
			}
		}
		if relDiff(float64(apart), float64(sent)) > auditStepTolerance {
			issues.addf("the steps of phase %s tally %d advisories of the account %s apart, which sent %d", phase.Name, apart, AccountNOJS, sent)
		}
		params := v.eventParams(phase.Name, "nojs_requests")
		if params == nil {
			continue
		}
		share, err := eventNumber(params, "share", 0)
		if err != nil || relDiff(float64(sent), share*float64(calls)) > auditStepTolerance {
			issues.addf("phase %s sent %d requests from the account %s, and its run file asks for %g of its %d calls", phase.Name, sent, AccountNOJS, share, calls)
		}
	}
	return issues
}

func (v *judgeView) streamBytesIssues() []string {
	var issues issueList
	for _, p := range v.phases {
		delivered := 0
		if p.Counts != nil {
			delivered = p.Counts.Delivered
		}
		switch {
		case p.StreamBytesRead == nil || p.StreamBytesPerDelivered == nil:
			issues.addf("phase %s holds no stream bytes per delivered message", p.Name)
		case programStreamBytes(p.StreamReads) != *p.StreamBytesRead:
			issues.addf("phase %s reads %d stream bytes, and its kinds of consumer read %d", p.Name, *p.StreamBytesRead, programStreamBytes(p.StreamReads))
		case p.StreamReadsThroughAt == nil || p.StreamReadsThroughAt.Before(p.EndedAt):
			issues.addf("phase %s counts its stream bytes from consumer reads that end before it does", p.Name)
		default:
			if again := StreamBytesPerDeliveredMessage(*p.StreamBytesRead, delivered); again == nil || relDiff(*p.StreamBytesPerDelivered, *again) > 1e-9 {
				issues.addf("phase %s holds %g stream bytes for each delivered message, and its %d bytes and %d deliveries give another number", p.Name, *p.StreamBytesPerDelivered, *p.StreamBytesRead, delivered)
			}
		}
	}
	return issues
}

func (v *judgeView) bucketsOfTheRun() []string {
	var buckets []string
	for _, stream := range v.cluster.streamNames() {
		if bucket, ok := strings.CutPrefix(stream, authKVStream); ok {
			buckets = append(buckets, bucket)
		}
	}
	return buckets
}

func (v *judgeView) kvRateIssues() []string {
	var issues issueList
	buckets := v.bucketsOfTheRun()
	if len(buckets) == 0 {
		issues.addf("no server's /jsz lists a key-value bucket, so nothing says which rates the run owes")
	}
	for _, p := range v.phases {
		for _, bucket := range buckets {
			if _, rated := p.KVWritesPerS[bucket]; !rated {
				issues.addf("phase %s holds no key-value write rate of bucket %s", p.Name, bucket)
			}
		}
	}
	return issues
}

func (in *JudgeInput) servedAtStart(ctx context.Context, v *judgeView) (map[string]bool, []string) {
	var issues issueList
	served, owed := map[string]bool{}, map[string]bool{}
	for _, p := range v.run.Run.Programs {
		if len(p.Generations) == 0 || p.Program == programDispatch && !v.run.Dispatch {
			continue
		}
		first := p.Generations[0]
		owed[first.InstanceID] = true
		var reads []MetricsAtStart
		for _, m := range v.evaluator.MetricsAtStart {
			if m.Program == p.Program && m.InstanceID == first.InstanceID && m.Address == first.Address {
				reads = append(reads, m)
			}
		}
		if len(reads) != 1 {
			issues.addf("the record holds %d /metrics answers of %s %s at %s from the run's start, not one", len(reads), p.Program, first.InstanceID, first.Address)
			continue
		}
		if reads[0].Status == http.StatusNotFound {
			continue
		}
		body, err := in.metricsAtStart(ctx, reads[0])
		if err == nil {
			err = addServedSeries(served, p.Program, body)
		}
		if err != nil {
			issues.addf("the stored /metrics answer of %s from the run's start: %v", first.InstanceID, err)
		}
	}
	for _, m := range v.evaluator.MetricsAtStart {
		if !owed[m.InstanceID] {
			issues.addf("the record holds a /metrics answer of %s, which the run file does not start first", m.InstanceID)
		}
	}
	return served, issues
}

func (in *JudgeInput) metricsAtStart(ctx context.Context, m MetricsAtStart) ([]byte, error) {
	if m.Status != http.StatusOK {
		return nil, fmt.Errorf("it is a status %d", m.Status)
	}
	return in.citedObject(ctx, &ObjectRef{Object: metricsAtStartObject(m.InstanceID), SHA256: m.SHA256, Bytes: uint64(max(m.Bytes, 0))})
}

func (v *judgeView) owedRules(started map[string]bool) ([]EvaluatorRule, []string) {
	var issues issueList
	file, err := alertrules.Parse(alerts.DeliveryRules)
	if err != nil {
		issues.addf("the committed alert rules do not read: %v", err)
		return nil, issues
	}
	owed, rendered, _, err := evaluatorRules(file, v.run.Run.RuleOverrides, started)
	if err != nil {
		issues.addf("the committed alert rules do not render: %v", err)
		return nil, issues
	}
	if rules := v.rec.Harness.Rules; rules == nil || rules.RenderedSHA256 != sha256Hex(rendered) {
		issues.addf("the evaluator did not load the render of this build's committed alert rules (SHA-256 %s)", sha256Hex(rendered))
	}
	for _, r := range v.evaluator.Rules {
		if !slices.ContainsFunc(owed, func(want EvaluatorRule) bool { return want.Group == r.Group && want.Alert == r.Alert }) {
			issues.addf("the record holds rule %s/%s, which the committed alert rules lack", r.Group, r.Alert)
		}
	}
	return owed, issues
}

func notServedVerdict(ctx context.Context, in *JudgeInput, v *judgeView, id string) ClauseVerdict {
	if v.rec.Execution.Executor != ExecutorLoad {
		return ClauseVerdict{ID: id, Status: ClausePass, Detail: "the run is an external test's, which evaluates no rule"}
	}
	if why, absent := v.absent["evaluator"]; absent {
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: why}
	}
	before, started := map[string]bool{}, map[string]bool{}
	for _, b := range v.run.Builds {
		if b.Drive == "" {
			before[b.Program] = b.BeforeCounters
		}
	}
	_, programOf := startedGenerations(v.run)
	for _, program := range programOf {
		started[program] = true
	}
	owed, ruleIssues := v.owedRules(started)
	served, metricsIssues := in.servedAtStart(ctx, v)
	broken := issueList(append(ruleIssues, metricsIssues...))
	var missing issueList
	var notRun []string
	notServed := 0
	for _, want := range owed {
		name := want.Group + "/" + want.Alert
		held := slices.DeleteFunc(slices.Clone(v.evaluator.Rules), func(r EvaluatorRule) bool { return r.Group != want.Group || r.Alert != want.Alert })
		if len(held) != 1 {
			broken.addf("the record holds rule %s %d times, not once", name, len(held))
			continue
		}
		r := held[0]
		switch {
		case r.Expr != want.Expr || !slices.Equal(r.Series, want.Series):
			broken.addf("rule %s evaluates %q over %v, not the committed %q over %v", name, r.Expr, r.Series, want.Expr, want.Series)
			continue
		case want.Status == ruleNotRun && (r.Status != ruleNotRun || r.Program != want.Program):
			broken.addf("rule %s is reported %q for the program %q, not %s for %s: the run file starts none of the programs that serve its series %v", name, r.Status, r.Program, ruleNotRun, want.Program, want.Series)
			continue
		case want.Status == ruleNotRun:
			notRun = append(notRun, fmt.Sprintf("%s (%s)", name, r.Program))
			continue
		case r.Status == ruleNotRun:
			broken.addf("rule %s is reported %s, and the run file starts a program of %s, which serve its series %v", name, ruleNotRun, strings.Join(rulePrograms(want.Series), ","), want.Series)
			continue
		}
		if r.Health != "ok" || r.LastError != "" || !slices.ContainsFunc(r.Transitions, func(t RuleTransition) bool { return t.At != nil }) {
			broken.addf("Prometheus shows no evaluation of rule %s without an error (health %q, last error %q)", name, r.Health, r.LastError)
		}
		status, lacks := ruleStatus(want.Series, served)
		if r.Status != status || !slices.Equal(r.MissingSeries, lacks) {
			broken.addf("rule %s is reported %q with the missing series %v, and the stored /metrics answers make it %s with %v", name, r.Status, r.MissingSeries, status, lacks)
			continue
		}
		if status != ruleNotServed {
			continue
		}
		notServed++
		for _, s := range lacks {
			if owner := seriesProgram(s); !before[owner] {
				missing.addf("rule %s is not served: the build of %s, with before_counters: false, serves no %s", name, owner, s)
			}
		}
	}
	for _, n := range v.notRun {
		if !before[n.Build] {
			missing.addf("%s was not run for route %s, which the build of %s with before_counters: false does not serve", n.Name, n.Route, n.Build)
		}
	}
	switch {
	case len(broken) > 0:
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: joinIssues(slices.Concat(broken, missing))}
	case len(missing) > 0:
		return ClauseVerdict{ID: id, Status: ClauseFail, Detail: joinIssues(missing), issues: missing}
	}
	detail := fmt.Sprintf("%d of %d rules not served, each by a build with before_counters: true, and none fails the run", notServed, len(owed))
	if len(notRun) > 0 {
		detail += "; not run, each for a program the run file does not start: " + strings.Join(notRun, ", ")
	}
	return ClauseVerdict{ID: id, Status: ClausePass, Detail: detail}
}

type recordFolder string

func (d recordFolder) ReadObject(_ context.Context, object, _ string) ([]byte, error) {
	if !filepath.IsLocal(filepath.FromSlash(object)) {
		return nil, fmt.Errorf("object %q is not inside the record's folder", object)
	}
	return os.ReadFile(filepath.Join(string(d), filepath.FromSlash(object)))
}

func (recordFolder) ListObjects(context.Context, string) ([]ObjectInfo, error) {
	return nil, errors.ErrUnsupported
}
