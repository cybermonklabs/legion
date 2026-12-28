package envoyload

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/alertrules"
	"github.com/sjawhar/envoy/alerts"
)

const (
	owedCountSlack   = 1.5
	offeredTolerance = 0.20
)

func nearOwed(got, want float64) bool {
	return math.Abs(got-want) <= max(loadShortfall*want, owedCountSlack)
}

func offeredSlack(axis string, steady time.Duration) float64 {
	if axis != "stored_per_s_by_family" {
		return 0
	}
	return owedCountSlack / steady.Seconds()
}

func (s owedStep) plannedAxes(stored float64) map[string]float64 {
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
	profiled := 0.0
	for _, family := range slices.Sorted(maps.Keys(parts["stored_per_s_by_family"])) {
		profiled += parts["stored_per_s_by_family"][family] * seconds
	}
	stored = min(stored, profiled)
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

func (s owedStep) statedIssues(p jvPhase) []string {
	var issues issueList
	var events []string
	for _, e := range s.phase.Events {
		events = append(events, e.Event)
	}
	fault := ""
	if s.phase.Fault != nil {
		fault = s.phase.Fault.Fault
		events = append(events, fault)
	}
	if !slices.Equal(slices.Sorted(slices.Values(p.Events)), slices.Sorted(slices.Values(events))) || deref(p.Fault) != fault {
		issues.addf("phase %s names the events %v and the fault %q, and its run file %v and %q", s.name(), p.Events, deref(p.Fault), events, fault)
	}
	if !reflect.DeepEqual(p.ReplayRatePerS, s.phase.ReplayRatePerS) {
		issues.addf("phase %s names another replay rate than its run file", s.name())
	}
	return issues
}

// scheduledFamilies builds the step's schedule again where the run leaves some of its profile out:
// what a replay's webhooks would have stored, and what a build marked before_counters may not. It is
// nil for a profile that has no schedule, which no run can have offered.
func (s owedStep) scheduledFamilies(seed int64, excusing bool) map[string]FamilyStores {
	replayed := s.phase.ReplayRatePerS != nil
	if !replayed && !excusing {
		return nil
	}
	schedule, err := buildRampedSchedule(s.profile, seed, s.ramp, s.duration)
	if err != nil {
		return nil
	}
	return familyStores(s.profile.Axes, schedule, s.ramp, replayed, excusing, nil)
}

// actions builds the step's load again from its run file and seed, as the driver did. It holds the
// fetches of each service durable, also of one that a program under test reads.
func (s owedStep) actions(seed int64) ([]loadAction, error) {
	schedule, err := buildRampedSchedule(s.profile, seed, s.ramp, s.duration)
	if err != nil {
		return nil, err
	}
	if s.phase.ReplayRatePerS != nil {
		schedule = withoutProfileWebhooks(schedule)
	}
	return loadActions(&EventContext{}, schedule, ScheduleRunOptions{profileReads: func(int) bool { return true }}), nil
}

// planned sums each axis of the actions over the steady window, and the burst over each minute of it.
func (s owedStep) planned(actions []loadAction) (axes map[string]float64, burst map[time.Duration]float64) {
	axes, burst = map[string]float64{}, map[time.Duration]float64{}
	for _, action := range actions {
		minute := steadyMinute(s.ramp, s.ramp+s.duration, action.at)
		if minute < 0 {
			continue
		}
		for _, axis := range action.axes {
			if axis.axis == "burst" {
				burst[minute] += axis.n
				axes["burst"] = max(axes["burst"], burst[minute])
				continue
			}
			axes[axis.axis] += axis.n
		}
	}
	return axes, burst
}

// replayedIssues holds a replay's phase to its schedule without the profile's webhooks, and the
// webhooks, the recipients and the burst that it offered to what it sent and stored.
func (s owedStep) replayedIssues(p jvPhase, planned map[string]float64, sent []sentRequest) []string {
	var issues issueList
	for axis, want := range planned {
		if _, held := p.Load.Steady[axis]; !held && !strings.HasPrefix(axis, fetchKind("")) {
			issues.addf("phase %s holds nothing of %s, and its schedule %g", s.name(), axis, want)
		}
	}
	for _, axis := range slices.Sorted(maps.Keys(p.Load.Steady)) {
		if c := p.Load.Steady[axis]; axis != "live_sessions" && axis != "roles_held" && c.Planned != planned[axis] {
			issues.addf("phase %s planned %g of %s, and its schedule %g", s.name(), c.Planned, axis, planned[axis])
		}
	}
	offered := offeredOf(p)
	if offered.err != nil {
		return issues
	}
	seconds := p.EndedAt.Sub(p.RampEndAt).Seconds()
	in := func(at time.Time) bool { return !at.Before(p.RampEndAt) && at.Before(p.EndedAt) }
	busiest, minutes, github := 0.0, map[time.Duration]float64{}, map[time.Duration]float64{}
	rates := map[string]float64{githubBusiestMinuteComponent: 0}
	for _, r := range sent {
		if r.kind != actionWebhook || r.target == "" || !in(r.started) {
			continue
		}
		rates[r.target] += 1 / seconds
		minute := r.started.Sub(p.RampEndAt) / time.Minute
		minutes[minute]++
		busiest = max(busiest, minutes[minute])
		if strings.HasPrefix(r.target, "github ") {
			github[minute]++
			rates[githubBusiestMinuteComponent] = max(rates[githubBusiestMinuteComponent], github[minute])
		}
	}
	stored, service := 0.0, 0
	for _, family := range p.Load.StoredByFamily {
		stored += family.Stored
	}
	for _, consumer := range p.ServiceConsumers.Consumers {
		service += consumer.Eligible
	}
	recipients := map[string]float64{"session": planned["recipients_per_message_by_kind/session"] / stored}
	if service > 0 {
		recipients["service_durable"] = float64(service) / stored
	}
	if roles := countOf(p.StoredMessages, func(m StoredMessage) bool { return !m.Control && m.RecipientKind == "role" && in(m.StoredAt) }); roles > 0 {
		recipients["role"] = float64(roles) / stored
	}
	const webhooks, perMessage = "webhook_deliveries_per_s", "recipients_per_message_by_kind"
	measured, shown := offeredComponents(offered.measures), map[string]map[string]float64{webhooks: rates, perMessage: recipients}
	for _, d := range slices.Concat(axisDiffers(measured, shown, webhooks, 1, 1e-6, 0), axisDiffers(measured, shown, perMessage, 1, 1e-6, 0)) {
		issues.addf("phase %s offered %s, which its deliveries, messages and consumers show", s.name(), d)
	}
	// Most of what a replay stores is followed by no session, so the record holds no time of it.
	if least, most := stored/math.Ceil(s.duration.Minutes()), planned["burst"]+busiest; offered.measures.Burst < least || offered.measures.Burst > most {
		issues.addf("phase %s offered a burst of %g, and its messages and deliveries make one of %.0f to %.0f", s.name(), offered.measures.Burst, least, most)
	}
	return issues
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
	if short := p.Load.shortAxes(); p.Load.LoadPoint != (len(short) == 0) || !slices.Equal(p.Load.Short, short) || p.Load.NotStarted != 0 {
		issues.addf("phase %s says %v that it is a load point, short of %v, with %d actions not started, and its counts are short of %v", s.name(), p.Load.LoadPoint, p.Load.Short, p.Load.NotStarted, short)
	}
	for _, axis := range slices.Sorted(maps.Keys(p.Load.NotServed)) {
		issues.addf("phase %s left out %g of %s, whose route a build under test lacks", s.name(), p.Load.NotServed[axis], axis)
	}
	stored := 0.0
	for _, stores := range p.Load.StoredByFamily {
		stored += stores.Stored
	}
	control, held := 0, map[string]float64{}
	for subject, n := range p.UnfollowedStored {
		held[physicalSubjectFamily(subject)] += float64(n)
	}
	for _, message := range p.StoredMessages {
		if message.Control {
			control++
			continue
		}
		held[message.Family]++
	}
	if n := countOf(p.StoredMessages, func(m StoredMessage) bool {
		return m.Bytes <= 0 || m.RecipientKind != "" && m.RecipientKind != RecipientRole || m.Role != "" && m.RecipientKind != RecipientRole
	}); n > 0 {
		issues.addf("phase %s holds %d stored messages of no size, or that name a role and are not sent to one", s.name(), n)
	}
	if n := countOf(p.StoredMessages, StoredMessage.controlWake); n != p.Load.ControlWakes {
		issues.addf("phase %s holds %d wakes of the harness's own messages, and leaves out %d", s.name(), n, p.Load.ControlWakes)
	}
	for family := range p.Load.StoredByFamily {
		held[family] += 0
	}
	for _, family := range slices.Sorted(maps.Keys(held)) {
		if n := held[family]; n != p.Load.StoredByFamily[family].Stored {
			issues.addf("phase %s holds %g stored messages of the family %q, and counts %g", s.name(), n, family, p.Load.StoredByFamily[family].Stored)
		}
	}
	if p.Counts != nil && float64(p.Counts.Stored-control) != stored {
		issues.addf("phase %s counts %d stored messages, %d of them sent for control, and its families %g", s.name(), p.Counts.Stored, control, stored)
	}
	planned := s.plannedAxes(stored)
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
	}
	return append(issues, s.offeredIssues(p)...)
}

func (v *judgeView) refusedKeptFrames() map[uint64]bool {
	refused := map[uint64]bool{}
	for _, d := range v.drives["unreadable_role_frame_kept"] {
		lines, err := driveReadAs[[]DriveLogLine](d, "kept_lane_error_line")
		if err != nil {
			continue
		}
		for _, line := range lines {
			if seq, err := strconv.ParseUint(line.Attrs["sequence"], 10, 64); err == nil && line.Msg == keptUndecodableLine {
				refused[seq] = true
			}
		}
	}
	return refused
}

func (s owedStep) offeredIssues(p jvPhase) []string {
	var issues issueList
	offered := offeredOf(p)
	if offered.err != nil {
		issues.addf("phase %s holds no offered load: %v", s.name(), offered.err)
		return issues
	}
	measured, owed := offeredComponents(offered.measures), profileComponents(s.profile.Axes)
	for _, axis := range profileAxisNames {
		switch {
		case !presentJSON(offered.keys[axis]):
			issues.addf("phase %s's offered load holds no %s", s.name(), axis)
		case axis == "stored_per_s_by_family":
			stored := map[string]map[string]float64{axis: {}}
			for family, stores := range p.Load.StoredByFamily {
				stored[axis][family] = stores.Stored / p.EndedAt.Sub(p.RampEndAt).Seconds()
			}
			for _, d := range axisDiffers(measured, stored, axis, 1, 1e-9, 0) {
				issues.addf("phase %s offered %s, which its stored messages show", s.name(), d)
			}
		case s.phase.ReplayRatePerS == nil || !slices.Contains([]string{"burst", "recipients_per_message_by_kind", "webhook_deliveries_per_s"}, axis):
			for _, d := range axisDiffers(measured, owed, axis, 1, offeredTolerance, 0) {
				issues.addf("phase %s offered %s, beyond %g%%", s.name(), d, 100*offeredTolerance)
			}
		}
	}
	return issues
}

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
		case p.StreamReadsThroughAt == nil || p.StreamReadsThroughAt.Before(p.EndedAt) || p.StreamReadsThroughAt.After(p.ComparisonCutAt):
			issues.addf("phase %s counts its stream bytes from consumer reads that do not end between its load and its cut", p.Name)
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
	owed, rendered, used, err := evaluatorRules(file, v.run.Run.RuleOverrides, started)
	if err != nil {
		issues.addf("the committed alert rules do not render: %v", err)
		return nil, issues
	}
	if rules := v.rec.Harness.Rules; rules == nil || rules.RenderedSHA256 != sha256Hex(rendered) {
		issues.addf("the evaluator did not load the render of this build's committed alert rules (SHA-256 %s)", sha256Hex(rendered))
	}
	if !slices.Equal(v.evaluator.RuleOverrides, used) {
		issues.addf("the evaluator states the rule overrides %+v, and the run file's are %+v", v.evaluator.RuleOverrides, used)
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
		case want.Status == ruleNotRun && (len(r.MissingSeries) > 0 || r.Health != "" || r.LastError != "" || len(r.Transitions) > 0):
			broken.addf("rule %s is reported %s, with the missing series %v, the health %q, the error %q and %d states", name, r.Status, r.MissingSeries, r.Health, r.LastError, len(r.Transitions))
			continue
		case want.Status == ruleNotRun:
			notRun = append(notRun, fmt.Sprintf("%s (%s)", name, r.Program))
			continue
		case r.Status == ruleNotRun:
			broken.addf("rule %s is reported %s, and the run file starts a program of %s, which serve its series %v", name, ruleNotRun, strings.Join(rulePrograms(want.Series), ","), want.Series)
			continue
		case r.Program != "":
			broken.addf("rule %s was run, and the record names the program %q that it lacked", name, r.Program)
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
