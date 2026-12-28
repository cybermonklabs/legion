package envoyload

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const noJSRequestsEvent = "nojs_requests"

var auditStepDrop = regexp.MustCompile(`^the audit connection to (\S+) dropped (\d+) messages between \S+ and \S+?(: nats: .+)?$`)

// auditRecordIssues holds each value of the audit's record to the other places of the run that show
// it again. The audit's own clauses hold what the run had to do.
func (in *JudgeInput) auditRecordIssues(ctx context.Context, v *judgeView) []string {
	if v.audit == nil || v.run.Run.Audit == nil {
		return nil
	}
	return slices.Concat(v.auditServerIssues(), v.auditTotalIssues(), v.auditDropIssues(), v.auditHoldIssues(), v.auditClientIssues(), in.auditSubjectIssues(ctx, v.audit), v.noJSRequestIssues())
}

func (v *judgeView) auditServerIssues() []string {
	var issues issueList
	audit := v.audit
	limits, err := auditPendingLimits(&v.run.Run)
	if err != nil {
		issues.addf("the run file's pending limits of the audit do not read: %v", err)
	}
	var readiness, accounts, quiet, drained []string
	quietAt := map[string]AuditVarzPoint{}
	for _, server := range jobServers {
		for _, account := range clusterAccounts(v.run) {
			accounts = append(accounts, server+"/"+account)
		}
	}
	for _, r := range audit.Readiness {
		readiness = append(readiness, r.Server+"/"+r.Account)
		issues = append(issues, auditReadTimeIssues("the readiness read of "+r.Server+"/"+r.Account, r.Read)...)
	}
	point := func(what, server string, p AuditVarzPoint) {
		if p.Read != nil {
			issues = append(issues, auditReadTimeIssues(what+" of server "+server, *p.Read)...)
		}
	}
	for _, q := range audit.QuietPoint {
		quiet, quietAt[q.Server] = append(quiet, q.Server), q.AuditVarzPoint
		point("the quiet-point read", q.Server, q.AuditVarzPoint)
	}
	for _, s := range audit.Steps {
		for _, sv := range s.Servers {
			point("the first read of step "+stepKey(s.Phase, s.Index), sv.Server, sv.First)
			point("the second read of step "+stepKey(s.Phase, s.Index), sv.Server, sv.Second)
		}
	}
	for _, d := range audit.Drain {
		drained = append(drained, d.Server)
		if len(d.EqualReads) > 2 {
			issues.addf("server %s's drain holds %d equal reads, and its maker writes two", d.Server, len(d.EqualReads))
		}
		for i, p := range d.EqualReads {
			point(fmt.Sprintf("the drain read %d", i), d.Server, p)
		}
		if received := d.Marker.ReceivedAt; received != nil && received.After(v.rec.Attempt.EndedAt) {
			issues.addf("server %s's marker arrived at %s, after the attempt had ended at %s", d.Server, received.Format(time.RFC3339Nano), v.rec.Attempt.EndedAt.Format(time.RFC3339Nano))
		}
	}
	for _, list := range []struct {
		what      string
		got, want []string
	}{{"readiness reads", readiness, accounts}, {"quiet-point reads", quiet, jobServers}, {"drains", drained, jobServers}} {
		if got, want := slices.Sorted(slices.Values(list.got)), slices.Sorted(slices.Values(list.want)); len(got) > len(want) || len(slices.Compact(slices.Clone(got))) != len(got) {
			issues.addf("the audit holds the %s of %q, and one is of each of %q", list.what, got, want)
		}
	}
	for _, c := range audit.Connections {
		if err == nil && c.PendingLimits != limits {
			issues.addf("the audit connection to %s has the pending limits %+v, and its run file asks for %+v", c.Server, c.PendingLimits, limits)
		}
		if first := quietAt[c.Server].startedAt(); c.ConnectedAt.Before(v.rec.Attempt.StartedAt) || c.ConnectedAt.After(first) {
			issues.addf("the audit connected to %s at %s, not between the attempt's start at %s and its first /varz read at %s", c.Server,
				c.ConnectedAt.Format(time.RFC3339Nano), v.rec.Attempt.StartedAt.Format(time.RFC3339Nano), first.Format(time.RFC3339Nano))
		}
	}
	for _, p := range v.programs {
		if at := audit.StreamConsumerStartedAt; at != nil && at.After(p.StartedAt) {
			issues.addf("the harness's own stream consumer started at %s, after %s %s", at.Format(time.RFC3339Nano), p.Program, p.InstanceID)
			break
		}
	}
	return issues
}

// auditReadTimeIssues bounds a read by its request's limit and as long again to store the answer.
func auditReadTimeIssues(what string, read TimedRead) []string {
	if read.CompletedAt == nil || !read.CompletedAt.Before(read.StartedAt) && read.CompletedAt.Sub(read.StartedAt) <= 2*monitorReadLimit {
		return nil
	}
	return []string{fmt.Sprintf("%s ran from %s to %s, and its request ends after %v", what, read.StartedAt.Format(time.RFC3339Nano), read.CompletedAt.Format(time.RFC3339Nano), monitorReadLimit)}
}

func (v *judgeView) auditTotalIssues() []string {
	var issues issueList
	derived := func(failures []FailureRecord) []FailureRecord {
		return slices.DeleteFunc(slices.Clone(failures), func(f FailureRecord) bool { return f.Kind != auditFailVolume && f.Kind != auditFailTotal })
	}
	for _, s := range v.audit.Steps {
		at, again := "step "+stepKey(s.Phase, s.Index), s
		again.Failures = []FailureRecord{}
		again.checkTotals()
		if !sameJSON(s.DifferenceRatio, again.DifferenceRatio) || s.MinimumMet != again.MinimumMet || s.WithinTolerance != again.WithinTolerance {
			issues.addf("%s says that its %d advisories and %d calls differ by the ratio %s, that they are enough: %v, and close enough: %v, and they are %s, %v and %v", at, s.Advisories, s.APITotalDelta,
				workloadRaw(s.DifferenceRatio), s.MinimumMet, s.WithinTolerance, workloadRaw(again.DifferenceRatio), again.MinimumMet, again.WithinTolerance)
		}
		if !slices.Equal(derived(s.Failures), again.Failures) {
			issues.addf("%s fails its totals by %v, and they show %v", at, derived(s.Failures), again.Failures)
		}
		issues = append(issues, repeatedFailures(at, s.Failures)...)
	}
	w := v.audit.WholeRun
	within := w.DifferenceRatio != nil && *w.DifferenceRatio <= auditWholeRunTolerance && !slices.ContainsFunc(v.audit.Failures, func(f FailureRecord) bool { return f.Kind == auditFailWholeRun && f != w.failure() })
	if !sameJSON(w.DifferenceRatio, auditRatio(w.Advisories, w.APITotalDelta)) || w.WithinTolerance != within || within == slices.Contains(v.audit.Failures, w.failure()) {
		issues.addf("the audit says that the whole run's %d advisories and %d calls differ by the ratio %s, close enough: %v, with the failures %v", w.Advisories, w.APITotalDelta, workloadRaw(w.DifferenceRatio), w.WithinTolerance, v.audit.Failures)
	}
	return append(issues, repeatedFailures("the audit", v.audit.Failures)...)
}

// auditDropIssues holds what a connection says it dropped to the failures of the run, which name it
// in the maker's words, and to those of the steps, which hold each rise of that count.
func (v *judgeView) auditDropIssues() []string {
	var issues issueList
	dropped, slow, seen := map[string]int64{}, map[string]int64{}, map[FailureRecord]bool{}
	for _, s := range v.audit.Steps {
		for _, f := range s.Failures {
			if f.Kind != auditFailDropped || seen[f] {
				continue
			}
			seen[f] = true
			m := auditStepDrop.FindStringSubmatch(f.Detail)
			if m == nil {
				issues.addf("step %s holds a failure %s of another form: %s", stepKey(s.Phase, s.Index), f.Kind, f.Detail)
				continue
			}
			n, err := strconv.ParseInt(m[2], 10, 64)
			if err != nil {
				issues.addf("step %s says that server %s's connection dropped %s messages: %v", stepKey(s.Phase, s.Index), m[1], m[2], err)
			}
			if dropped[m[1]] += n; m[3] != "" {
				slow[m[1]]++
			}
		}
	}
	var said []FailureRecord
	for _, c := range v.audit.Connections {
		if c.Dropped > 0 || c.SlowConsumerEvents > 0 {
			said = append(said, c.dropFailure())
		}
		if dropped[c.Server] != c.Dropped || slow[c.Server] != c.SlowConsumerEvents {
			issues.addf("the audit connection to %s says that it dropped %d messages with %d slow-consumer errors, and its steps say %d and %d", c.Server, c.Dropped, c.SlowConsumerEvents, dropped[c.Server], slow[c.Server])
		}
	}
	listed := slices.DeleteFunc(slices.Clone(v.audit.Failures), func(f FailureRecord) bool { return f.Kind != auditFailDropped })
	if !slices.Equal(listed, said) {
		issues.addf("the audit's failures say that %v, and its connections %v", listed, said)
	}
	return issues
}

func (c AuditConnectionRecord) dropFailure() FailureRecord {
	return FailureRecord{Kind: auditFailDropped, Detail: fmt.Sprintf("the audit connection to %s dropped %d messages with %d slow-consumer errors", c.Server, c.Dropped, c.SlowConsumerEvents)}
}

func repeatedFailures(at string, failures []FailureRecord) []string {
	var issues issueList
	for i, f := range failures {
		if slices.Contains(failures[:i], f) {
			issues.addf("%s holds the failure %s twice: %s", at, f.Kind, f.Detail)
		}
	}
	return issues
}

// auditHoldIssues holds what a control's patch of the receive path held: each advisory of a server, or
// the last ones, which the server's drain counts too.
func (v *judgeView) auditHoldIssues() []string {
	var issues issueList
	calls, window, tails := map[string]int64{}, map[string]time.Duration{}, map[string]int64{}
	for _, d := range v.audit.Drain {
		tails[d.Server] = d.HeldAdvisories
		for _, q := range v.audit.QuietPoint {
			if d.Server == q.Server && d.SystemVarz.APITotal != nil && d.Marker.ReceivedAt != nil {
				calls[q.Server], window[q.Server] = *d.SystemVarz.APITotal-q.APITotal, d.Marker.ReceivedAt.Sub(q.Now)
			}
		}
	}
	if len(v.audit.Holds) > 0 && len(v.run.Run.Harness.Controls) == 0 {
		issues.addf("the audit says that its receive path held advisories, and its run file patches no harness")
	}
	if len(v.audit.Holds) > 0 && len(v.run.Run.ExpectFail) == 0 && v.run.Run.Variant != VariantHoldEachAdvisory && v.run.Run.Variant != VariantHoldLastAdvisories {
		issues.addf("the audit says that its receive path held advisories, and its run file names the variant %q and expects no failure", v.run.Run.Variant)
	}
	for _, h := range v.audit.Holds {
		tail, once := tails[h.Server]
		delete(tails, h.Server)
		whole, longest := h.Held == h.Advisories, auditHoldEach+callReadWithin
		if tail > 0 {
			whole, longest = h.Held == tail, window[h.Server]
		}
		if !once || !whole || h.Held <= 0 || h.Held > h.Advisories || h.ShortestS > h.LongestS || h.LongestS > longest.Seconds() || ratioOf(h.Advisories, calls[h.Server]) > auditWholeRunTolerance {
			issues.addf("the audit says that server %s's receive path held %d of %d advisories for %gs to %gs, and the server made %d calls and held %d past its last read", h.Server, h.Held, h.Advisories, h.ShortestS, h.LongestS, calls[h.Server], tail)
		}
	}
	for _, server := range slices.Sorted(maps.Keys(tails)) {
		if tails[server] > 0 {
			issues.addf("server %s's drain says that it held %d advisories, and the audit records no hold of it", server, tails[server])
		}
	}
	return issues
}

func isSessionConnection(name string) bool { return strings.HasPrefix(name, sessionConnectionName("")) }

// auditClientIssues works the tally's lists of programs, observers and unknown clients out again
// from its counts by client. Two programs can use one name, so only their sum is held.
func (v *judgeView) auditClientIssues() []string {
	var issues issueList
	known, own := harnessAuditClients(jobServers, v.run.watched()), map[string]bool{}
	for _, p := range v.programs {
		for _, name := range p.ConnectionNames {
			own[name] = p.Program != ProgramObserver
		}
	}
	for _, s := range v.audit.Steps {
		at, t := "step "+stepKey(s.Phase, s.Index), s.Tally
		programs, byClient, observers := map[string]int64{}, map[string]int64{}, map[string]int64{}
		var unknown []string
		for _, calls := range t.ByProgram {
			for name, n := range calls {
				programs[name] += n
			}
		}
		for name, n := range t.ByClient {
			switch {
			case own[name]:
				byClient[name] = n
			case known[name] == ProgramObserver:
				observers[name] = n
			case known[name] == "" && !isSessionConnection(name):
				unknown = append(unknown, name)
			}
		}
		for kind := range t.UnnamedOtherKinds {
			unknown = append(unknown, auditUnnamedClient(kind))
		}
		slices.Sort(unknown)
		if !maps.Equal(programs, byClient) || !maps.Equal(t.Observers, observers) || !slices.Equal(t.UnknownClients, unknown) {
			issues.addf("%s tallies the calls %v by program, %v of observers and of the unknown clients %q, and its calls by client are %v, %v and %q", at, programs, t.Observers, t.UnknownClients, byClient, observers, unknown)
		}
	}
	return issues
}

// auditSubjectIssues reads the count of each API subject that the audit stored beside its record.
func (in *JudgeInput) auditSubjectIssues(ctx context.Context, audit *AuditRecord) []string {
	var issues issueList
	raw, err := in.citedObject(ctx, &audit.Subjects)
	var subjects map[string]int64
	if err == nil {
		err = json.Unmarshal(raw, &subjects)
	}
	if err != nil {
		issues.addf("the audit's counts by API subject: %v", err)
		return issues
	}
	total, apart, stored, tallied := int64(0), int64(0), map[string]int64{}, map[string]int64{}
	for subject, n := range subjects {
		total += n
		if operation, excluded, err := ClassifyAPISubject(subject); err == nil && !excluded {
			stored[operation] += n
		}
	}
	for _, s := range audit.Steps {
		apart += s.Tally.NextPulls + tallySum(s.Tally.NoJetStreamAccounts)
		for operation, n := range s.Tally.ByOperation {
			tallied[operation] += n
		}
	}
	if total != audit.WholeRun.Advisories+apart {
		issues.addf("the audit stored %d advisories by API subject, and its record says %d for the whole run and %d apart", total, audit.WholeRun.Advisories, apart)
	}
	for _, operation := range slices.Sorted(maps.Keys(tallied)) {
		if tallied[operation] > stored[operation] {
			issues.addf("the steps tally %d advisories of %s, and the audit stored %d of the whole run by API subject", tallied[operation], operation, stored[operation])
		}
	}
	return issues
}

// noJSRequestIssues holds the event that calls JetStream from an account without it.
func (v *judgeView) noJSRequestIssues() []string {
	var events struct {
		Sent []jvDrive `json:"nojs_requests"`
	}
	if err := json.Unmarshal(v.rec.LoadSections.Events, &events); err != nil {
		return []string{fmt.Sprintf("the %s events do not read: %v", noJSRequestsEvent, err)}
	}
	var issues issueList
	for i, d := range events.Sent {
		s := &driveSources{v: v, name: noJSRequestsEvent, at: fmt.Sprintf("%s[%d]", noJSRequestsEvent, i), d: d}
		p := slices.IndexFunc(v.phases, func(p jvPhase) bool { return p.Name == deref(d.Phase) })
		if p < 0 {
			issues.addf("%s ran in the phase %q, which the record does not hold", s.at, deref(d.Phase))
			continue
		}
		s.phase = v.phases[p]
		s.scheduled(events.Sent[:i])
		var sent struct {
			Requests   int     `json:"requests"`
			Advisories int     `json:"advisories"`
			Rate       float64 `json:"rate_per_s"`
			Share      float64 `json:"share"`
		}
		var detail noJSDetail
		if err := json.Unmarshal(workloadRaw(d.fields), &sent); err != nil {
			s.addf("%s does not read: %v", s.at, err)
		}
		if err := s.evidence(); err != nil {
			s.addf("%v", err)
		}
		if err := s.evidenceOf(noJSRequestsEvent, &detail); err != nil {
			s.addf("%s: %v", s.at, err)
		}
		share, err := eventNumber(v.eventParams(s.phase.Name, noJSRequestsEvent), "share", 0)
		if err != nil {
			s.addf("%s: %v", s.at, err)
		}
		s.same("outcome", d.Outcome, "made")
		s.same("share", sent.Share, share)
		s.same("advisories", sent.Advisories, sent.Requests)
		s.same("evidence", detail, noJSDetailOf(sent.Requests, sent.Requests, detail.Calls))
		if due := int(math.Ceil(share * float64(detail.Calls))); sent.Requests != due {
			s.addf("%s sent %d requests, and its share %g of %d calls is %d", s.at, sent.Requests, share, detail.Calls, due)
		}
		took := s.ended().Sub(d.StartedAt).Seconds()
		if paced := float64(sent.Requests) / sent.Rate; paced > took || paced < took-(noJSConnectWait+nojsAdvisoryWait).Seconds() {
			s.addf("%s sent %d requests at %g a second, and ran for %gs", s.at, sent.Requests, sent.Rate, took)
		}
		issues = append(issues, s.issueList...)
	}
	return issues
}
