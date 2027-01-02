// Package checkwait holds a request open until the checks of a pull request's head have settled. Each
// wait holds a consumer on the notification stream, which a hub has few of, so a caller and a listener
// may each hold only so many.
package checkwait

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/listener/answer"
	"github.com/sjawhar/envoy/internal/listener/callers"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	checkWaitCleanupTimeout = time.Second
	checkWaitInactive       = time.Minute
)

var (
	errCheckWaitCredential = errors.New("Envoy credentials expired while waiting")
	errCheckWaitLost       = errors.New("check subscription lost")
)

type checkWaitCurrent func(context.Context, listenerwire.CheckWait, string, *checkWaitResult) (bool, error)

// Config is what a check wait needs.
type Config struct {
	Client *bus.Client
	Logger *logging.Logger
	// Stopping ends each wait with a 503 when it ends, so that no wait holds up the listener's stop. Where
	// it is nil, nothing but its request ends a wait.
	Stopping context.Context

	limits  *checkWaitLimits
	current checkWaitCurrent
}

// New serves listenerwire.CheckWaitPath. One handler serves all of a listener's waits, since it is the
// handler that counts them. It reads who waits from callers.AdmissionOf, and asks again before the
// answer whether that caller may still have it.
func New(config Config) http.HandlerFunc {
	client, logger, stopping, limits, current := config.Client, config.Logger, config.Stopping, config.limits, config.current
	if limits == nil {
		limits = newCheckWaitLimits(checkWaitMaxPerCaller, checkWaitMaxPerListener)
	}
	if current == nil {
		current = currentCheckWait(client)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		wait := listenerwire.CheckWaitQuery(r.URL.Query())
		if !wait.Valid() {
			answer.Error(w, http.StatusBadRequest, "wait needs a repository, pull request number, full head SHA and timeout up to 24h")
			return
		}
		owner, repo, _ := strings.Cut(wait.Repo, "/")
		subject := contracts.GithubSubject(owner, repo, "pr."+wait.PR+".checks")
		now := time.Now()
		waitUntil := now.Add(wait.Timeout)
		if !wait.Deadline.IsZero() && wait.Deadline.Before(waitUntil) {
			waitUntil = wait.Deadline
		}
		if !waitUntil.After(now) {
			answer.Error(w, http.StatusRequestTimeout, "no matching settlement before the deadline")
			return
		}
		if r.ContentLength != 0 {
			answer.Error(w, http.StatusBadRequest, "a check wait takes no request body")
			return
		}
		release, status, refusal := limits.admit(checkWaitCaller(r))
		if release == nil {
			refuseCheckWait(w, status, refusal)
			return
		}
		keptConsumer, keptSettles := "", time.Time{}
		defer func() {
			if keptConsumer != "" {
				releaseOnceGone(client, keptConsumer, keptSettles, release)
				return
			}
			release()
		}()
		ctx, cancel := context.WithDeadline(r.Context(), waitUntil)
		defer cancel()
		if stopping != nil {
			var cancelShutdown context.CancelCauseFunc
			ctx, cancelShutdown = context.WithCancelCause(ctx)
			defer cancelShutdown(nil)
			stop := context.AfterFunc(stopping, func() { cancelShutdown(errCheckWaitLost) })
			defer stop()
			if stopping.Err() != nil {
				cancelShutdown(errCheckWaitLost)
			}
		}
		admission := callers.AdmissionOf(r)
		if expires := admission.Expires; !expires.IsZero() {
			var cancelCredential context.CancelFunc
			ctx, cancelCredential = context.WithDeadlineCause(ctx, expires, errCheckWaitCredential)
			defer cancelCredential()
		}
		deadline, _ := ctx.Deadline()
		if err := http.NewResponseController(w).SetWriteDeadline(deadline.Add(checkWaitCleanupTimeout + time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			answer.Outage(w, listenerwire.CodeCheckWaitUnavailable, "check subscription could not set its write deadline")
			return
		}
		payload, cleanup, err := waitForCheckSettlement(ctx, client, subject, wait, current, func() error {
			return admission.StillAuthorized(ctx)
		}, func(name string, settles time.Time) { keptConsumer, keptSettles = name, settles })
		if cleanup != nil {
			defer func() {
				if r.Context().Err() == nil {
					_ = http.NewResponseController(w).Flush()
				}
				cleanup()
			}()
		}
		switch {
		case r.Context().Err() != nil:
			return
		case errors.Is(context.Cause(ctx), errCheckWaitCredential):
			answer.JSON(w, http.StatusUnauthorized, listenerwire.APIError{
				Code:  listenerwire.CheckWaitCredentialExpired,
				Error: errCheckWaitCredential.Error(),
			})
		case errors.Is(err, callers.ErrNoLongerAuthorized):
			answer.Error(w, http.StatusUnauthorized, "Envoy credential no longer authorizes this wait")
		case errors.Is(context.Cause(ctx), errCheckWaitLost):
			answer.Outage(w, listenerwire.CodeListenerStopping, "check subscription unavailable")
		case (errors.Is(ctx.Err(), context.DeadlineExceeded) || !time.Now().Before(waitUntil)) && !errors.Is(err, errCheckWaitLost):
			answer.Error(w, http.StatusRequestTimeout, "no matching settlement before the deadline")
		case err != nil:
			logger.Warn("check wait could not read a settlement", slog.String("error", err.Error()))
			answer.Outage(w, listenerwire.CodeCheckWaitUnavailable, "check subscription unavailable")
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write([]byte(payload))
		}
	}
}

func currentCheckWait(client *bus.Client) checkWaitCurrent {
	return func(ctx context.Context, wait listenerwire.CheckWait, subject string, result *checkWaitResult) (bool, error) {
		owner, repo, _ := strings.Cut(wait.Repo, "/")
		state, pending, err := cistore.ReadCheckWaitHead(ctx, client, owner, repo, wait.PR, wait.SHA)
		if err != nil || pending {
			return false, err
		}
		return result.selectBase(ctx, client, subject, wait, checkWaitVersion(state))
	}
}

func (latest *checkWaitResult) baseVersion() checkWaitRecordVersion {
	return checkWaitVersion(latest.summary)
}

func waitForCheckSettlement(ctx context.Context, client *bus.Client, subject string, wait listenerwire.CheckWait, current checkWaitCurrent, authorize func() error, kept func(string, time.Time)) (_ string, cleanup func(), err error) {
	if ctx.Err() != nil {
		return "", nil, context.Cause(ctx)
	}
	deadline, _ := ctx.Deadline()
	if client == nil {
		return "", nil, errCheckWaitLost
	}
	setup, stopSetup := context.WithTimeout(ctx, bus.RequestTimeout)
	defer stopSetup()
	name := "ci-wait-" + id.New()
	made, unanswered := false, time.Time{}
	cleanup = func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), checkWaitCleanupTimeout)
		defer cancel()
		deleted := client.DeleteNotificationConsumer(cleanup, name) == nil
		switch {
		case !unanswered.IsZero():
			kept(name, unanswered.Add(bus.UnansweredCreateSettles))
		case made && !deleted:
			kept(name, time.Time{})
		}
	}
	refused := false
	defer func() {
		switch {
		case err == nil:
			cleanup()
			cleanup = nil
		case !refused && !errors.Is(err, ctx.Err()):
			err = fmt.Errorf("%w: %w", errCheckWaitLost, err)
		}
	}()
	sent := time.Now()
	pull, err := client.CreateNotificationPull(setup, jetstream.ConsumerConfig{
		Name:              name,
		FilterSubject:     subject,
		DeliverPolicy:     jetstream.DeliverAllPolicy,
		AckPolicy:         jetstream.AckNonePolicy,
		MemoryStorage:     true,
		InactiveThreshold: checkWaitInactive,
	})
	if err != nil {
		switch {
		case checkWaitCreateUnanswered(err):
			unanswered = sent
		case !checkWaitCreateMadeNothing(err):
			made = true
		}
		return "", cleanup, err
	}
	made = true
	err = pull.CheckInfo(setup)
	stopSetup()
	if err != nil {
		return "", cleanup, err
	}
	var latest checkWaitResult
	for ctx.Err() == nil {
		msg, err := pull.Next(ctx, time.Until(deadline)+time.Second)
		if err != nil {
			return "", cleanup, err
		}
		meta, err := msg.Metadata()
		if err != nil {
			return "", cleanup, err
		}
		latest.observe(msg, subject, wait, meta.Sequence.Stream)
		if meta.NumPending == 0 && latest.payload != "" {
			if err := authorize(); err != nil {
				refused = true
				return "", cleanup, err
			}
			confirmed, err := current(ctx, wait, subject, &latest)
			if err != nil {
				return "", cleanup, err
			}
			if !confirmed {
				continue
			}
			if latest.merged {
				summary := latest.summary
				summary.CheckRunDetails, summary.RunCounts, summary.SupersededRunIDs = nil, nil, nil
				encoded, err := json.Marshal(mergedCheckWaitReply{
					Summary:        summary,
					Merged:         true,
					BaseSettlement: latest.baseVersion(),
				})
				if err != nil {
					return "", cleanup, err
				}
				if len(encoded) > listenerwire.CheckWaitMaxPayload {
					return "", cleanup, errors.New("merged check settlement exceeds the response limit")
				}
				return string(encoded), cleanup, nil
			}
			return latest.payload, cleanup, nil
		}
	}
	return "", cleanup, ctx.Err()
}

type checkWaitResult struct {
	payload    string
	summary    cistore.Summary
	source     *checkWaitEvidenceSource
	attemptIDs map[string]int64
	evidence   checkWaitEvidence
	observed   map[[sha256.Size]byte]struct{}
	versions   map[checkWaitRecordVersion]checkWaitStoredSettlement
	merged     bool
}

type checkWaitRecordVersion struct {
	Generation uint64 `json:"generation"`
	Snapshot   string `json:"snapshot"`
}

func checkWaitVersion(summary cistore.Summary) checkWaitRecordVersion {
	return checkWaitRecordVersion{Generation: summary.Generation, Snapshot: summary.Snapshot}
}

type checkWaitStoredSettlement struct {
	sequence uint64
	digest   [sha256.Size]byte
}

type mergedCheckWaitReply struct {
	cistore.Summary
	Generation     *uint64                `json:"generation,omitempty"`
	Snapshot       *string                `json:"snapshot,omitempty"`
	Merged         bool                   `json:"merged"`
	BaseSettlement checkWaitRecordVersion `json:"base_settlement"`
}

func checkWaitPayload(subject, messageSubject string, data []byte) string {
	var envelope contracts.Envelope
	if messageSubject != subject || json.Unmarshal(data, &envelope) != nil || envelope.Source != "github" || envelope.Topic != subject {
		return ""
	}
	return envelope.Payload
}

func (latest *checkWaitResult) observe(msg *nats.Msg, subject string, wait listenerwire.CheckWait, sequence uint64) {
	payload := []byte(checkWaitPayload(subject, msg.Subject, msg.Data))
	settlement, match := wait.Match(payload)
	if !match {
		return
	}
	var summary cistore.Summary
	if json.Unmarshal(payload, &summary) != nil {
		return
	}
	digest := sha256.Sum256(payload)
	if latest.versions == nil {
		latest.versions = make(map[checkWaitRecordVersion]checkWaitStoredSettlement)
	}
	latest.versions[checkWaitVersion(summary)] = checkWaitStoredSettlement{sequence: sequence, digest: digest}
	if _, seen := latest.observed[digest]; seen {
		return
	}
	if latest.observed == nil {
		latest.observed = make(map[[sha256.Size]byte]struct{})
	}
	latest.observed[digest] = struct{}{}
	latest.fold(string(payload), settlement, summary, false)
}

func (latest *checkWaitResult) selectBase(ctx context.Context, client *bus.Client, subject string, wait listenerwire.CheckWait, version checkWaitRecordVersion) (bool, error) {
	if latest.baseVersion() == version {
		return true, nil
	}
	observation, seen := latest.versions[version]
	if !seen {
		return false, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	message, err := client.StoredCopyAt(readCtx, observation.sequence)
	if err != nil {
		return false, err
	}
	payload := []byte(checkWaitPayload(subject, message.Subject, message.Data))
	settlement, match := wait.Match(payload)
	var summary cistore.Summary
	if !match || sha256.Sum256(payload) != observation.digest ||
		json.Unmarshal(payload, &summary) != nil || checkWaitVersion(summary) != version {
		return false, errors.New("the observed check settlement changed in the notification stream")
	}
	latest.fold(string(payload), settlement, summary, true)
	return true, nil
}

func (latest *checkWaitResult) fold(payload string, settlement listenerwire.CheckWaitSettlement, summary cistore.Summary, authoritative bool) {
	source := &checkWaitEvidenceSource{generation: settlement.Generation, attempts: make(map[string]int64, len(settlement.CheckRuns))}
	for _, run := range settlement.CheckRuns {
		source.attempts[run.Name] = run.ID
	}
	incoming := checkWaitEvidenceOf(summary, source)
	if latest.payload == "" {
		latest.evidence = incoming
	} else {
		held := latest.evidence
		order := cievidence.CompareAttemptIDs(latest.attemptIDs, settlement.CheckRuns, func(run listenerwire.CheckWaitRun) (string, int64) {
			return run.Name, run.ID
		})
		if !authoritative && (order == cievidence.AttemptSetOlder || (order == cievidence.AttemptSetEqual && settlement.Generation <= latest.source.generation)) {
			latest.merged = latest.mergeEvidence(&latest.summary, held, incoming, summary.Statuses, latest.source) || latest.merged
			return
		}
		primaryChanged := mergeCheckWaitSummary(latest.summary, &summary)
		latest.merged = latest.mergeEvidence(&summary, incoming, held, latest.summary.Statuses, source) || primaryChanged
	}
	latest.payload = payload
	latest.summary = summary
	latest.source = source
	if latest.attemptIDs == nil {
		latest.attemptIDs = make(map[string]int64, len(settlement.CheckRuns))
	}
	for _, run := range settlement.CheckRuns {
		latest.attemptIDs[run.Name] = max(latest.attemptIDs[run.Name], run.ID)
	}
}

func mergeCheckWaitSummary(held cistore.Summary, incoming *cistore.Summary) bool {
	reported := make(map[string]uint64, len(incoming.CheckRuns))
	for _, group := range []cistore.StatusGroup{incoming.Failed, incoming.Passed, incoming.Cancelled, incoming.Skipped} {
		for _, name := range group.Checks {
			reported[name] = 0
		}
	}
	for _, run := range incoming.CheckRuns {
		reported[run.Name] = run.ID
	}
	retain := make(map[string]bool)
	for _, group := range []cistore.StatusGroup{held.Failed, held.Passed, held.Cancelled, held.Skipped} {
		for _, name := range group.Checks {
			if _, exists := reported[name]; !exists {
				retain[name] = true
			}
		}
	}
	for _, run := range held.CheckRuns {
		if run.ID > reported[run.Name] {
			retain[run.Name] = true
		}
	}
	if len(retain) == 0 {
		return false
	}
	mergeGroup := func(previous, next cistore.StatusGroup) cistore.StatusGroup {
		checks := mergeCheckWaitEntries(previous.Checks, next.Checks, retain, func(name string) string { return name })
		return cistore.StatusGroup{Count: len(checks), Checks: checks}
	}
	incoming.CheckRuns = mergeCheckWaitEntries(held.CheckRuns, incoming.CheckRuns, retain, func(run cistore.CheckRunRef) string { return run.Name })
	incoming.FailingChecks = mergeCheckWaitEntries(held.FailingChecks, incoming.FailingChecks, retain, func(check cistore.FailingCheck) string { return check.Name })
	incoming.Failed = mergeGroup(held.Failed, incoming.Failed)
	incoming.Passed = mergeGroup(held.Passed, incoming.Passed)
	incoming.Cancelled = mergeGroup(held.Cancelled, incoming.Cancelled)
	incoming.Skipped = mergeGroup(held.Skipped, incoming.Skipped)
	return true
}

type checkWaitObservedRun struct {
	cistore.CheckRunRef
	group            string
	groupSource      *checkWaitEvidenceSource
	conclusionSource *checkWaitEvidenceSource
}

type checkWaitEvidenceSource struct {
	generation uint64
	attempts   map[string]int64
}

func preferCheckWaitVerdict(held, incoming, selected *checkWaitEvidenceSource) bool {
	if incoming == nil || held == incoming {
		return false
	}
	if held == nil || incoming == selected {
		return true
	}
	if held == selected || incoming.generation <= held.generation {
		return false
	}
	for name, id := range incoming.attempts {
		if id < held.attempts[name] {
			return false
		}
	}
	return true
}

type checkWaitEvidence struct {
	primary []checkWaitObservedRun
	apps    []checkWaitObservedRun
	prior   []checkWaitObservedRun
}

func checkWaitEvidenceOf(summary cistore.Summary, source *checkWaitEvidenceSource) checkWaitEvidence {
	groups := checkWaitReportedGroups(summary)
	observe := func(run cistore.CheckRunRef, group string) checkWaitObservedRun {
		if explicit := checkWaitConclusionGroup(cievidence.Conclusion(run.Conclusion)); explicit != "" {
			group = explicit
		}
		observed := checkWaitObservedRun{CheckRunRef: run, group: group}
		if group != "" {
			observed.groupSource = source
		}
		if run.Conclusion != "" {
			observed.conclusionSource = source
		}
		return observed
	}
	evidence := checkWaitEvidence{primary: make([]checkWaitObservedRun, 0, len(summary.CheckRuns))}
	for _, run := range summary.CheckRuns {
		evidence.primary = append(evidence.primary, observe(run, groups[run.Name]))
	}
	evidence.apps = evidence.primary
	if len(summary.CheckRunsByApp) != 0 {
		primaryGroups := make(map[uint64]string, len(evidence.primary))
		for _, run := range evidence.primary {
			primaryGroups[run.ID] = run.group
		}
		evidence.apps = make([]checkWaitObservedRun, 0, len(summary.CheckRunsByApp))
		for _, run := range summary.CheckRunsByApp {
			evidence.apps = append(evidence.apps, observe(run, primaryGroups[run.ID]))
		}
	}
	for _, run := range summary.ConcludedRuns {
		evidence.prior = append(evidence.prior, observe(cistore.CheckRunRef{Name: run.Name, ID: run.ID, Conclusion: run.Conclusion}, run.Group))
	}
	return evidence
}

func mergeCheckWaitRun(held, incoming checkWaitObservedRun, selected *checkWaitEvidenceSource) checkWaitObservedRun {
	if incoming.ID > held.ID {
		return incoming
	}
	if incoming.ID == 0 || incoming.ID < held.ID {
		return held
	}
	if held.AppID == 0 {
		held.AppID = incoming.AppID
	}
	if preferCheckWaitVerdict(held.groupSource, incoming.groupSource, selected) {
		held.group, held.groupSource = incoming.group, incoming.groupSource
	}
	compatible := func(conclusion string) bool {
		return held.group == "" || held.group == checkWaitConclusionGroup(cievidence.Conclusion(conclusion))
	}
	if !compatible(held.Conclusion) {
		held.Conclusion = ""
		held.conclusionSource = nil
	}
	if incoming.Conclusion != "" && compatible(incoming.Conclusion) &&
		preferCheckWaitVerdict(held.conclusionSource, incoming.conclusionSource, selected) {
		held.Conclusion, held.conclusionSource = incoming.Conclusion, incoming.conclusionSource
	}
	return held
}

func (latest *checkWaitResult) mergeEvidence(reply *cistore.Summary, preferred, other checkWaitEvidence, otherStatuses []cistore.StatusRef, selected *checkWaitEvidenceSource) bool {
	primary := make(map[string]checkWaitObservedRun, len(reply.CheckRuns))
	for _, runs := range [][]checkWaitObservedRun{preferred.primary, other.primary} {
		for _, run := range runs {
			primary[run.Name] = mergeCheckWaitRun(primary[run.Name], run, selected)
		}
	}
	next := checkWaitEvidence{primary: make([]checkWaitObservedRun, 0, len(reply.CheckRuns))}
	for _, run := range reply.CheckRuns {
		next.primary = append(next.primary, primary[run.Name])
	}

	next.apps = mergeCheckWaitAppRuns(primary, preferred.apps, other.apps, selected)
	apps := make([]cistore.CheckRunRef, 0, len(next.apps))
	for _, run := range next.apps {
		apps = append(apps, run.CheckRunRef)
	}
	if slices.Equal(apps, reply.CheckRuns) {
		apps = nil
	}

	prior := make(map[string]checkWaitObservedRun)
	for _, runs := range [][]checkWaitObservedRun{preferred.prior, preferred.primary, other.prior, other.primary} {
		for _, run := range runs {
			if run.ID >= primary[run.Name].ID || run.group == "" || cievidence.Conclusion(run.Conclusion).RanNothing() ||
				(run.Conclusion == "" && run.group == "skipped") {
				continue
			}
			prior[run.Name] = mergeCheckWaitRun(prior[run.Name], run, selected)
		}
	}
	var concluded []cistore.ConcludedRunRef
	groups := checkWaitReportedGroups(*reply)
	for _, run := range reply.CheckRuns {
		previous, found := prior[run.Name]
		if !found {
			continue
		}
		next.prior = append(next.prior, previous)
		conclusion := run.Conclusion
		if conclusion == "" && (groups[run.Name] == "" || groups[run.Name] == "skipped") {
			conclusion = primary[run.Name].Conclusion
		}
		if cievidence.Conclusion(conclusion).RanNothing() {
			concluded = append(concluded, cistore.ConcludedRunRef{Name: run.Name, ID: previous.ID, Conclusion: previous.Conclusion, Group: previous.group})
		}
	}
	slices.SortFunc(concluded, func(a, b cistore.ConcludedRunRef) int { return strings.Compare(a.Name, b.Name) })
	statusChanged := mergeCheckWaitStatuses(otherStatuses, &reply.Statuses)
	changed := statusChanged || !slices.Equal(reply.CheckRunsByApp, apps) || !slices.Equal(reply.ConcludedRuns, concluded)
	reply.CheckRunsByApp = apps
	reply.ConcludedRuns = concluded
	latest.evidence = next
	return changed
}

func mergeCheckWaitAppRuns(primary map[string]checkWaitObservedRun, preferred, other []checkWaitObservedRun, source *checkWaitEvidenceSource) []checkWaitObservedRun {
	sets := [][]checkWaitObservedRun{preferred, other}
	appOf := make(map[uint64]uint64)
	for _, runs := range sets {
		for _, run := range runs {
			if run.AppID != 0 && appOf[run.ID] == 0 {
				appOf[run.ID] = run.AppID
			}
		}
	}
	type key struct {
		name string
		app  uint64
	}
	latest := make(map[key]checkWaitObservedRun)
	for _, runs := range sets {
		for _, run := range runs {
			if run.AppID == 0 {
				run.AppID = appOf[run.ID]
			}
			selected := primary[run.Name]
			if selected.ID == run.ID {
				run = mergeCheckWaitRun(selected, run, source)
			}
			if run.AppID == 0 && selected.ID != run.ID {
				continue
			}
			k := key{run.Name, run.AppID}
			latest[k] = mergeCheckWaitRun(latest[k], run, source)
		}
	}
	return slices.SortedFunc(maps.Values(latest), func(a, b checkWaitObservedRun) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), cmp.Compare(a.AppID, b.AppID))
	})
}

func checkWaitReportedGroups(summary cistore.Summary) map[string]string {
	groups := make(map[string]string)
	for _, group := range []struct {
		name   string
		checks []string
	}{
		{"passed", summary.Passed.Checks},
		{"skipped", summary.Skipped.Checks},
		{"cancelled", summary.Cancelled.Checks},
		{"failed", summary.Failed.Checks},
	} {
		for _, check := range group.checks {
			groups[check] = group.name
		}
	}
	return groups
}

func checkWaitConclusionGroup(conclusion cievidence.Conclusion) string {
	switch conclusion.Class() {
	case cievidence.ClassPass:
		return "passed"
	case cievidence.ClassCancelled:
		return "cancelled"
	case cievidence.ClassNoResult:
		return "skipped"
	case cievidence.ClassFail:
		return "failed"
	default:
		return ""
	}
}

func mergeCheckWaitEntries[T any](held, incoming []T, retain map[string]bool, name func(T) string) []T {
	merged := make([]T, 0, len(incoming))
	for _, entry := range incoming {
		if !retain[name(entry)] {
			merged = append(merged, entry)
		}
	}
	for _, entry := range held {
		if retain[name(entry)] {
			merged = append(merged, entry)
		}
	}
	slices.SortStableFunc(merged, func(a, b T) int { return strings.Compare(name(a), name(b)) })
	return merged
}

func mergeCheckWaitStatuses(held []cistore.StatusRef, incoming *[]cistore.StatusRef) bool {
	current := make(map[string]cistore.StatusRef, len(*incoming))
	for _, status := range *incoming {
		current[status.Context] = status
	}
	changed := false
	for _, status := range held {
		next, found := current[status.Context]
		heldAt, _ := time.Parse(time.RFC3339Nano, status.CreatedAt)
		nextAt, _ := time.Parse(time.RFC3339Nano, next.CreatedAt)
		if !found || heldAt.After(nextAt) {
			current[status.Context] = status
			changed = true
		}
	}
	if changed {
		merged := make([]cistore.StatusRef, 0, len(current))
		for _, status := range current {
			merged = append(merged, status)
		}
		slices.SortFunc(merged, func(a, b cistore.StatusRef) int { return strings.Compare(a.Context, b.Context) })
		*incoming = merged
	}
	return changed
}
