package webhook

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/verify"
)

// githubEvent returns true for event types where sender logging and bot filtering apply.
func githubEvent(event string) bool {
	switch event {
	case "issue_comment", "pull_request_review_comment", "pull_request_review":
		return true
	}
	return false
}

// githubSenderField extracts a string field from the sender map.
func githubSenderField(payload map[string]any, field string) string {
	sender, ok := payload["sender"].(map[string]any)
	if !ok {
		return fmt.Sprintf("<no sender map: %T>", payload["sender"])
	}
	v, ok := sender[field]
	if !ok {
		return fmt.Sprintf("<missing %s>", field)
	}
	s, ok := v.(string)
	if !ok {
		return fmt.Sprintf("<non-string %s: %T=%v>", field, v, v)
	}
	return s
}

// CIRecorder folds check-run, check-suite and commit status observations, and what a workflow_run
// delivery says of its check suite, into CI state, each within ctx. Record and RecordSuite take a
// delivery that names the record's pull request; RecordHeld takes one that names no pull request
// and folds it into every record the store already holds of its commit, answering those records'
// heads (cistore.Store.RecordHeld); RecordStatusHeld does the same with a commit status, answering
// how many records it changed (cistore.Store.RecordStatusHeld).
type CIRecorder interface {
	Record(context.Context, contracts.CIObservation) error
	RecordSuite(context.Context, contracts.CIObservation) error
	RecordSuiteEvent(context.Context, contracts.SuiteEventObservation) error
	RecordSuiteEventHeld(context.Context, contracts.SuiteEventObservation) ([]contracts.CIHead, error)
	RecordHeld(context.Context, contracts.CIObservation) ([]contracts.CIHead, error)
	RecordStatusHeld(context.Context, contracts.StatusObservation) (int, error)
}

type ciSuiteNotes interface {
	NoteDroppedRun(context.Context, contracts.CIObservation) error
	NoteJobAttempt(context.Context, contracts.JobAttempt) error
}

// MergeStateObserver is told of each delivery the GitHub route published, as GitHub sent it
// (mergestate.Listener.Observe). Its error fails the delivery, so GitHub's redelivery records the
// read that a push owed again.
type MergeStateObserver interface {
	Observe(ctx context.Context, event string, body map[string]any) error
}

// WithMergeState tells observer of each delivery the route published; a nil observer is none.
func WithMergeState(observer MergeStateObserver) GitHubOption {
	return func(o *githubOptions) { o.mergeState = observer }
}

// githubMaxBody is the largest webhook body the handler reads: GitHub's documented payload cap,
// 25 MB ("Payloads are capped at 25 MB", docs.github.com/en/webhooks/webhook-events-and-payloads,
// "Payload cap"), read as MiB so no delivery GitHub sends is refused. A push of a thousand commits
// is several megabytes, and a refused delivery is lost for good, since a redelivery is the same
// body. A body past the NATS max payload is served too: an envelope carries the body whole only
// with ENVOY_GITHUB_BODIES on (WithBodies) or as a CI delivery's copy (WithCICopies), each going as
// a marker in place of a body that does not fit, and each text an envelope copies from it is
// capped (contracts' maxEnvelopeTextRunes).
const githubMaxBody = 25 << 20

// githubPublishAction names a GitHub delivery's publish in its failure line (failureLine): the
// listener's `publish-failure` and `webhook-refused` alarms take `github publish` as the source and
// verb of the lines they count, the CI lane's publish included.
const githubPublishAction = "github publish"

// githubRoomWait is the most a GitHub delivery waits, in all, for room in the listener's body
// budget (bodybudget.BodyBudget) before it is answered 503: half the 10 s GitHub waits for an answer, so a
// delivery that gets room late still has the other half to be read and answered. A delivery that
// would have got room between 5 s and GitHub's 10 s was served before the budget had a room wait
// and is a 503 now. GitHub does not redeliver a failed delivery itself; the redelivery sweep
// (packages/envoy/internal/dispatch/redeliver) asks again only for the App webhook's failed
// deliveries, so a delivery from any other GitHub webhook is lost. It is a variable so a test can
// shorten it.
var githubRoomWait = 5 * time.Second

// githubBodyDeadline bounds how long, from the handler's start, the route reads a delivery's body,
// and githubHandleDeadline how long after that the handler has to verify, record, publish and
// answer. The listener's server gives every route 10 s from the request's start to read it, and
// 10 s from the end of its header to answer it, which a body of several megabytes sent through a
// proxy can need more than: the read fails, its refusal cannot be written, and the delivery is
// lost. At these bounds a body read in 60 s is kept: 10 MB at about 170 KB/s, the whole 25 MB cap
// at about 440 KB/s.
//
// The bounds are absolute, so they also cap what a sender that stalls can hold: its one connection
// for up to about 70 s (the server's 10 s for the header, then githubBodyDeadline), at most twice
// the bytes it has sent (bodybudget.BodyBudget) for githubBodyDeadline, and, when it holds the budget's right
// to go past the limit, the other deliveries waiting for room for up to their room wait. A
// delivery waiting for room reads its body under the same deadline, so its wait ends at
// githubRoomWait with a 503, or at this deadline with a 400 when that comes first.
// They are variables so a test can shorten them.
//
// The records and publishes run under the request's own context, with the write deadline as its
// deadline, so they end when GitHub drops the delivery (it waits 10 s for an answer) and never run
// past the moment their answer could still be written. Each record is also held to the CI store's
// own wait (cistore.RecordWait, 4 s: two 2 s write budgets), and each publish to the bus's 5 s.
var (
	githubBodyDeadline   = 60 * time.Second
	githubHandleDeadline = 15 * time.Second
)

// GitHubHandler returns the HTTP handler for GitHub webhook events, which reads its bodies against
// bodies, the listener's one body budget. verdictAppID is the verdict App's id: a `tester` or
// `architect` run is recorded only from that App, no `legion-verdict` run is recorded from any App
// (contracts.ReviewerVerdictDecision), and that App's own check suites are left out
// (contracts.VerdictAppsOwnSuite); with it empty, no verdict run is recorded and no suite is left
// out by that setting. Whatever verdictAppID holds, the CI record takes only a check suite whose
// App can hold a head, GitHub Actions' or one naming no App (contracts.GithubSuiteCanHold). That
// App is the signed body's check_suite.app.id, never the delivery's target headers: the signature
// does not cover them, and one signed suite can reach the listener through several Apps' webhooks
// or a repository's, so the webhook that delivered it cannot say whose suite it is. A `status`
// delivery is recorded only where the webhook of the App WithStatusApp names delivered it
// (GitHubAppWebhook), the same gate its copy on GitHub's lane passes; any other, and every one
// without that option, is answered 200 as ignored and recorded nowhere. Each handler remembers the
// failed deliveries it has logged (failedDeliveries).
func GitHubHandler(secret, mentionTrigger, verdictAppID string, publisher Publisher, ci CIRecorder, bodies *bodybudget.BodyBudget, opts ...GitHubOption) http.HandlerFunc {
	failures := newFailedDeliveries(githubFailuresKept, githubFailureAge)
	options := githubHandlerOptions(opts)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusOK)
			return
		}
		start := time.Now()
		extendDeadlines(w, start)
		counted := &countingReader{r: r.Body}
		// The connection's read deadline ends a read that is waiting on the sender, and this one a
		// wait for room in the budget, which reads nothing from the connection.
		ctx, cancel := context.WithDeadline(r.Context(), start.Add(githubBodyDeadline))
		defer cancel()
		body, release, err := bodies.ReadBody(ctx, w, r, counted, githubMaxBody, githubRoomWait)
		defer release()
		if err != nil {
			log.Printf("github body read failed delivery=%s event=%s content_length=%d read=%d elapsed=%s: %v",
				r.Header.Get("X-GitHub-Delivery"), r.Header.Get("X-GitHub-Event"), r.ContentLength,
				counted.n, time.Since(start).Round(time.Millisecond), err)
			return
		}
		delivery := r.Header.Get("X-GitHub-Delivery")
		event := r.Header.Get("X-GitHub-Event")
		signature := r.Header.Get("X-Hub-Signature-256")
		if delivery == "" || event == "" {
			http.Error(w, "missing github headers", http.StatusBadRequest)
			return
		}
		if !verify.Github(secret, body, signature) {
			http.Error(w, "invalid signature", http.StatusUnauthorized)
			return
		}
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		// The hook target is the resource whose webhook sent the delivery: for an App's webhook,
		// integration and the App's id, so a line that names it says which App delivered.
		targetType := r.Header.Get("X-GitHub-Hook-Installation-Target-Type")
		targetID := r.Header.Get("X-GitHub-Hook-Installation-Target-ID")
		objectID, changeKey, digest, members := githubDeliveryIdentity(event, payload, body)
		repository, _ := githubIdentityValue(payload, "repository", "full_name")
		action, _ := payload["action"].(string)
		headSHA, parent := githubDeliveryContext(event, payload)
		log.Printf("github delivery identity delivery=%q event=%q action=%q repository=%q object_id=%q change_key=%q target_id=%q payload_digest=%q member_digests=%q head_sha=%q parent=%q",
			delivery, event, githubLogBodyField(action), githubLogBodyField(repository),
			githubLogBodyField(objectID), githubLogBodyField(changeKey), targetID, digest, members,
			githubLogBodyField(headSHA), githubLogBodyField(parent))
		// The body's signature covers neither these two headers nor X-GitHub-Delivery, so a signed
		// body replayed with forged headers chooses them. Each line logs what it holds of them
		// quoted (%q): the github sender line target_type, target_id and delivery, the github
		// published line target_id, delivery and the key built from the delivery, the github ci
		// lane line delivery and target_id, and the github mention detected line delivery. A value
		// holding a space or an `=` adds no field.
		if githubEvent(event) {
			log.Printf("github sender login=%s type=%s target_type=%q target_id=%q delivery=%q event=%s",
				githubSenderField(payload, "login"),
				githubSenderField(payload, "type"),
				targetType, targetID,
				delivery, event)
		}
		// Records and publishes end with the request and at its write deadline (extendDeadlines).
		answer, cancelAnswer := context.WithDeadline(r.Context(), start.Add(githubBodyDeadline+githubHandleDeadline))
		defer cancelAnswer()
		// One line for each topic the publisher put an envelope on, its copy under a renamed
		// repository's former name included: which App's webhook delivered which event under which
		// key, and whether the stream stored it or already held that key, read from the stream's
		// acknowledgement with whether it answers a resend, so the copies two Apps deliver of one
		// event can be told apart and counted. A topic published before a later one failed is
		// logged too. fields is appended after resent: a merge group's head and base
		// (mergeGroupFields), or a copy's object_id and change_key.
		publishedLine := func(key, fields string) func(topic string, duplicate, resent bool) {
			return func(topic string, duplicate, resent bool) {
				log.Printf("github published delivery=%q event=%s action=%s topic=%s key=%q target_id=%q result=%s resent=%t%s",
					delivery, event, action, topic, key, targetID, publishResult(duplicate, resent), resent, fields)
			}
		}
		// The delivery's copy (githubOptions.publishCICopy), whose github published line names the
		// delivery's object and change, as the github delivery identity line does, beside the App it
		// already names (target_id).
		publishCopy := func() (copied, ok bool) {
			input := contracts.GithubEnvelopeInput{Event: event, Delivery: delivery, Body: payload}
			return options.publishCICopy(answer, w, failures, publisher, input, body, targetType, targetID, func(key string) func(topic string, duplicate, resent bool) {
				return publishedLine(key, fmt.Sprintf(" object_id=%q change_key=%q", githubLogBodyField(objectID), githubLogBodyField(changeKey)))
			})
		}
		// A pull request's CI events update durable state, and are published on GitHub's lane only
		// as their copy, when the copies are on (githubOptions.publishCICopy), after the records,
		// so a delivery is answered 2xx only once both are done. The summary loop publishes one
		// settled checks envelope for each commit whose suites and check runs are done. A finished
		// Actions job on the default branch, of a run with no pull request, goes onto the records
		// held of its commit below, and is published after that.
		logRecorded := func(o contracts.CIObservation, held bool) {
			line := fmt.Sprintf("github recorded delivery=%q target_id=%q kind=%q repository=%q object_id=%q head_sha=%q status=%q conclusion=%q",
				delivery, targetID, event, githubLogBodyField(repository), githubLogBodyField(objectID),
				githubLogBodyField(o.SHA), githubLogBodyField(o.Status), githubLogBodyField(o.Conclusion))
			if held {
				line += fmt.Sprintf(" number=%q held=%q", o.Number, "true")
			}
			log.Print(line)
		}
		notes, _ := ci.(ciSuiteNotes)
		if obs := contracts.GithubCIObservations(event, payload, verdictAppID); len(obs) > 0 {
			recorded := 0
			for _, o := range obs {
				if o.CheckName == "" {
					if err := ci.RecordSuite(answer, o); err != nil {
						failures.deliveryFailed(w, "github ci suite record", err, failedOn{delivery: delivery, event: event})
						return
					}
					logRecorded(o, false)
					recorded++
					continue
				}
				if !githubVerdictKept(o, verdictAppID) {
					if notes != nil {
						if err := notes.NoteDroppedRun(answer, o); err != nil && !errors.Is(err, bus.ErrRefused) {
							failures.deliveryFailed(w, "github dropped CI run note", err, failedOn{delivery: delivery, event: event})
							return
						}
					}
					continue
				}
				if err := ci.Record(answer, o); err != nil {
					failures.deliveryFailed(w, "github ci record", err, failedOn{delivery: delivery, event: event})
					return
				}
				logRecorded(o, false)
				recorded++
			}
			// A copy's own github published line logs it; the outcome stays what the records make
			// it, as for every CI kind but workflow_job and workflow_run (below).
			if _, ok := publishCopy(); !ok {
				return
			}
			effect := "ignored"
			if recorded > 0 {
				effect = "ci-recorded"
			}
			log.Printf("github delivery outcome delivery=%q target_id=%q effect=%q records=%d", delivery, targetID, effect, recorded)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
			return
		}
		// A workflow_run names its check suite's event, workflow file and attempt. Dispatch reads
		// those facts from the CI record. Fold them before publishing the run, into either the
		// pull requests it lists or the records already held for its commit. A permanent refusal
		// is logged but does not stop publication: redelivery cannot resolve it.
		recordedEvents := 0
		logSuiteEvent := func(o contracts.SuiteEventObservation, number string) {
			log.Printf("github recorded delivery=%q target_id=%q kind=%q repository=%q object_id=%q head_sha=%q pr=%q suite_id=%q workflow_event=%q attempt=%d",
				delivery, targetID, event, githubLogBodyField(repository), githubLogBodyField(objectID),
				githubLogBodyField(o.SHA), githubLogBodyField(number), githubLogBodyField(o.SuiteID), githubLogBodyField(o.Event), o.Attempt)
			recordedEvents++
		}
		for _, o := range contracts.GithubSuiteEventObservations(event, payload) {
			var err error
			if o.Number == "" {
				var heads []contracts.CIHead
				heads, err = ci.RecordSuiteEventHeld(answer, o)
				for _, head := range heads {
					logSuiteEvent(o, head.Number)
				}
			} else {
				err = ci.RecordSuiteEvent(answer, o)
			}
			if errors.Is(err, bus.ErrRefused) {
				log.Print(failureLine("github ci suite event record", "refused", err, failedOn{delivery: delivery, event: event}))
				continue
			} else if err != nil {
				failures.deliveryFailed(w, "github ci suite event record", err, failedOn{delivery: delivery, event: event})
				return
			}
			if o.Number != "" {
				logSuiteEvent(o, o.Number)
			}
		}
		// A held write that a record past its bounds refuses meets the same refusal on every
		// redelivery, as every write of that record does: the refusal is logged on the line the
		// webhook-refused alarm counts, and the delivery goes on. Any other failed held write
		// answers the delivery as a failed attributed write does, and nothing is published.
		heldFailed := func(action string, err error) bool {
			on := failedOn{delivery: delivery, event: event}
			if errors.Is(err, bus.ErrTooLarge) {
				failures.logFailure(action, err, on)
				return false
			}
			if err != nil {
				failures.deliveryFailed(w, action, err, on)
				return true
			}
			return false
		}
		if notes != nil {
			if job, ok := contracts.GithubJobAttempt(event, payload); ok && heldFailed("github CI job attempt", notes.NoteJobAttempt(answer, job)) {
				return
			}
			if o, ok := contracts.GithubCIUnattributed(event, payload, verdictAppID); ok && o.CheckName != "" &&
				!githubVerdictKept(o, verdictAppID) && heldFailed("github dropped CI run note", notes.NoteDroppedRun(answer, o)) {
				return
			}
		}
		// A CI delivery that names no pull request goes onto every record the store already holds
		// of its commit (contracts.GithubCIUnattributed): GitHub lists only open pull requests on
		// a check run, so a run that ends, or is rerun, after its pull request merges names none.
		// It makes no record, and a finished default-branch Actions job is published below all the
		// same.
		heldRecords := 0
		if o, ok := contracts.GithubCIUnattributed(event, payload, verdictAppID); ok && (o.CheckName == "" || githubVerdictKept(o, verdictAppID)) {
			heads, err := ci.RecordHeld(answer, o)
			for _, head := range heads {
				recorded := o
				recorded.Number = head.Number
				logRecorded(recorded, true)
			}
			recordAction := "github ci record"
			if o.CheckName == "" {
				recordAction = "github ci suite record"
			}
			if heldFailed(recordAction, err) {
				return
			}
			heldRecords = len(heads)
		}
		// A commit status names a commit and no pull request either. One the webhook of the
		// listener's App delivered goes onto every record the store already holds of its commit,
		// where the record keeps its state (cistore.Store.RecordStatusHeld); any other is recorded
		// nowhere.
		if event == "status" && GitHubAppWebhook(targetType, targetID, options.statusApp) {
			if o, ok := contracts.GithubStatusEventObservation(payload); ok {
				records, err := ci.RecordStatusHeld(answer, o)
				if records > 0 {
					// A commit status has one state and no conclusion.
					logRecorded(contracts.CIObservation{SHA: o.SHA, Status: o.State}, false)
				}
				if heldFailed("github ci status record", err) {
					return
				}
				heldRecords = records
			}
		}
		trigger := mentionTrigger
		if trigger == "" {
			trigger = "@legion"
		}
		input := contracts.GithubEnvelopeInput{
			Event:    event,
			Delivery: delivery,
			Body:     payload,
			EventID:  id.New(),
			TraceID:  id.New(),
		}
		if options.bodies {
			input.Raw = body
		}
		items := contracts.GithubEnvelopes(input, trigger)
		carried := &deliveryBody{input: input, size: len(body)}
		for _, item := range items {
			if err := item.Validate(); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			fields := ""
			if event == "merge_group" {
				fields = mergeGroupFields(item.Payload)
			}
			// An envelope the hub refuses as too large whole goes as its marker, answered 2xx, since
			// the same body would be refused on every redelivery (deliveryBody.omit).
			item = carried.prepare(answer, publisher, item)
			err := publisher.PublishEachWithin(answer, item, publishedLine(item.DedupeKey, fields+carried.fields(item)))
			if errors.Is(err, bus.ErrTooLarge) && item.GithubBody != "" {
				item = carried.omit(item, err.Error())
				err = publisher.PublishEachWithin(answer, item, publishedLine(item.DedupeKey, fields+carried.fields(item)))
			}
			if err != nil {
				failures.deliveryFailed(w, githubPublishAction, err, failedOn{delivery, event, item.Topic})
				return
			}
		}
		copied, ok := publishCopy()
		if !ok {
			return
		}
		// GitHub's lane goes first, the delivery's copy among it, so a CI-lane failure never holds
		// back an envelope the GitHub lane's readers take: GitHub's redelivery keeps the delivery's
		// GUID, so its republish there is a duplicate the stream drops, and the CI lane then stores
		// the delivery. The CI-record branch above never takes a CI-lane event:
		// contracts.GithubCIObservations reads check_run and check_suite alone.
		laneStored := contracts.IsCILaneEvent(event) && options.ciLane != nil
		if laneStored && !options.publishCILane(answer, w, failures, delivery, targetID, event, action, payload, body) {
			return
		}
		// A stored copy makes the outcome published only where the copy is the delivery's publish
		// (copyIsThePublish); for every other CI kind the outcome is what it is without the copy,
		// whose own github published line still logs it.
		effect := "ignored"
		switch {
		case len(items) > 0 || laneStored || (copied && copyIsThePublish(event)):
			effect = "published"
		case recordedEvents > 0 || heldRecords > 0:
			effect = "ci-recorded"
		}
		if effect == "ci-recorded" && heldRecords > 0 {
			log.Printf("github delivery outcome delivery=%q target_id=%q effect=%q records=%d", delivery, targetID, effect, heldRecords)
		} else {
			log.Printf("github delivery outcome delivery=%q target_id=%q effect=%q", delivery, targetID, effect)
		}
		// Only a comment or a review that mentions the trigger is published more than once for
		// its mention (contracts.GithubEnvelopes); a workflow run of the default branch is
		// published twice too, for its default-branch copy, and mentions nobody.
		if len(items) > 1 && githubEvent(event) {
			log.Printf("github mention detected delivery=%q trigger=%s", delivery, strings.TrimSpace(trigger))
		}
		if options.mergeState != nil {
			if err := options.mergeState.Observe(answer, event, payload); err != nil {
				failures.deliveryFailed(w, "github merge state record", err, failedOn{delivery: delivery, event: event})
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}
}

func githubVerdictKept(o contracts.CIObservation, verdictAppID string) bool {
	switch contracts.ReviewerVerdictDecision(o.CheckName, o.AppID, verdictAppID) {
	case contracts.VerdictNoVerdictApp:
		log.Printf("WARN github ci verdict dropped: ENVOY_VERDICT_APP_ID is not configured check=%q app_id=%q pr=%s", o.CheckName, o.AppID, o.Number)
		return false
	case contracts.VerdictUntrusted:
		log.Printf("WARN github ci verdict ignored: untrusted publisher check=%q app_id=%q expected_app_id=%q pr=%s", o.CheckName, o.AppID, verdictAppID, o.Number)
		return false
	case contracts.VerdictAppsOwnRun:
		log.Printf("ci: left out the verdict App's own legion-verdict run check_run=%d app_id=%s repo=%s/%s sha=%s pr=%s", o.CheckRunID, o.AppID, o.Owner, o.Repo, o.SHA, o.Number)
		return false
	}
	return true
}

// publishResult is how a `github published` line names the stream's answer to one publish:
// duplicate when the stream already held the message from an earlier publish, and stored
// otherwise. A duplicate that answers the bus's resend after the connection's loss took its first
// send's answer (bus.StoredAck.Resent) may name the copy that first send stored, so it is this
// publish's own copy and stored, as the listener's sender limit reads it (cmd/listener's
// senderCharge.published).
func publishResult(duplicate, resent bool) string {
	if duplicate && !resent {
		return "duplicate"
	}
	return "stored"
}

// mergeGroupFields is what a merge_group envelope's `github published` line writes after the
// fields every line has: the group's head and base SHA and ref, and the reason GitHub gives for a
// destroyed group, so a reader of the listener's log can tie each stored acknowledgement to one
// group. They are read from the envelope's payload, so the line holds the values the stream
// stores. Each is quoted (%q), so a value holding a space or an `=` adds no field, and a value the
// payload leaves out (the reason of a group whose checks are requested, which GitHub does not
// send) is written empty rather than dropped. The payload is the JSON object of strings contracts
// encodes, so it always decodes.
func mergeGroupFields(payload string) string {
	var group struct {
		HeadSHA string `json:"head_sha"`
		HeadRef string `json:"head_ref"`
		BaseSHA string `json:"base_sha"`
		BaseRef string `json:"base_ref"`
		Reason  string `json:"reason"`
	}
	_ = json.Unmarshal([]byte(payload), &group)
	return fmt.Sprintf(" head_sha=%q head_ref=%q base_sha=%q base_ref=%q reason=%q",
		group.HeadSHA, group.HeadRef, group.BaseSHA, group.BaseRef, group.Reason)
}

// extendDeadlines moves this request's connection deadlines from the server's to the route's own,
// counted from start. A ResponseWriter that has no connection (a test's recorder) has none to move.
func extendDeadlines(w http.ResponseWriter, start time.Time) {
	rc := http.NewResponseController(w)
	for _, set := range []struct {
		name string
		fn   func(time.Time) error
		at   time.Time
	}{
		{"read", rc.SetReadDeadline, start.Add(githubBodyDeadline)},
		{"write", rc.SetWriteDeadline, start.Add(githubBodyDeadline + githubHandleDeadline)},
	} {
		if err := set.fn(set.at); err != nil && !errors.Is(err, http.ErrNotSupported) {
			log.Printf("WARN github %s deadline not extended: %v", set.name, err)
		}
	}
}

// countingReader counts the bytes read through it, so a failed body read can say how far it got.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func githubLogBodyField(value string) string {
	if len(value) > 256 {
		return value[:256]
	}
	return value
}

func githubIdentityValue(body map[string]any, path ...string) (string, bool) {
	var value any = body
	for _, key := range path {
		m, ok := value.(map[string]any)
		if !ok {
			return "", false
		}
		value = m[key]
	}
	switch value := value.(type) {
	case string:
		return value, value != ""
	case float64:
		if value < 0 || value > 1<<53-1 || value != math.Trunc(value) {
			return "", false
		}
		return strconv.FormatFloat(value, 'f', -1, 64), true
	}
	return "", false
}

func githubDeliveryContext(event string, body map[string]any) (head, parent string) {
	get := func(path ...string) string {
		value, _ := githubIdentityValue(body, path...)
		return value
	}
	switch event {
	case "pull_request":
		head = get("pull_request", "head", "sha")
	case "pull_request_review":
		head, parent = get("review", "commit_id"), get("pull_request", "number")
	case "pull_request_review_comment":
		head, parent = get("comment", "commit_id"), get("pull_request", "number")
	case "issue_comment":
		parent = get("issue", "number")
	case "check_run", "check_suite", "merge_group", "workflow_run", "workflow_job":
		head = get(event, "head_sha")
	case "status":
		head = get("sha")
	case "push":
		head = get("after")
		if commitid.Zero(head) {
			head = ""
		}
	}
	return head, parent
}

func githubDeliveryIdentity(event string, body map[string]any, raw []byte) (object, change, digest, members string) {
	get := func(path ...string) string {
		value, _ := githubIdentityValue(body, path...)
		return value
	}
	join := func(parts ...string) string {
		for _, part := range parts {
			if part == "" {
				return ""
			}
		}
		return strings.Join(parts, ":")
	}
	switch event {
	case "pull_request":
		object, change = get("pull_request", "number"), get("pull_request", "updated_at")
	case "issues":
		object, change = get("issue", "number"), get("issue", "updated_at")
	case "issue_comment", "pull_request_review_comment":
		object, change = get("comment", "id"), get("comment", "updated_at")
	case "pull_request_review":
		object = get("review", "id")
		change = join(get("review", "state"), get("review", "submitted_at"))
	case "check_run", "check_suite":
		object = get(event, "id")
		if status := get(event, "status"); status != "" {
			change = status + ":" + get(event, "conclusion")
		}
	case "workflow_job":
		// GitHub can deliver a job that targets an environment queued twice, before and after its
		// waiting delivery, with bodies that differ only in the deployment's updated_at.
		object = get("workflow_job", "id")
		if status := get("workflow_job", "status"); status != "" {
			change = status + ":" + get("workflow_job", "conclusion")
			if updated := get("deployment", "updated_at"); updated != "" {
				change += ":" + updated
			}
		}
	case "merge_group":
		object = get("merge_group", "head_sha")
		change = object
	case "push":
		object, change = get("ref"), get("after")
	case "workflow_run":
		object, change = get("workflow_run", "id"), get("workflow_run", "updated_at")
	case "sub_issues":
		object, change = get("parent_issue_id"), get("sub_issue_id")
	case "status":
		object = get("id")
		change = join(get("sha"), get("context"), get("state"))
	case "repository":
		object, change = get("repository", "id"), get("repository", "updated_at")
	case "installation":
		object, change = get("installation", "id"), get("installation", "updated_at")
	}
	digest, members = githubPayloadDigest(raw)
	return object, change, digest, members
}

// githubPayloadDigest omits only the App-specific installation member. The
// original byte spelling of everything else remains part of the comparison.
// members is empty where a member name repeats, since such members cannot be
// told apart by name.
func githubPayloadDigest(raw []byte) (digest, members string) {
	space := func(i int) int {
		for i < len(raw) && (raw[i] == ' ' || raw[i] == '\n' || raw[i] == '\r' || raw[i] == '\t') {
			i++
		}
		return i
	}
	stringEnd := func(i int) int {
		if i >= len(raw) || raw[i] != '"' {
			return -1
		}
		for i++; i < len(raw); i++ {
			switch raw[i] {
			case '\\':
				i++
			case '"':
				return i + 1
			}
		}
		return -1
	}
	valueEnd := func(i int) int {
		if i >= len(raw) {
			return -1
		}
		if raw[i] == '"' {
			return stringEnd(i)
		}
		if raw[i] == '{' || raw[i] == '[' {
			depth := 0
			for ; i < len(raw); i++ {
				switch raw[i] {
				case '"':
					next := stringEnd(i)
					if next < 0 {
						return -1
					}
					i = next - 1
				case '{', '[':
					depth++
				case '}', ']':
					depth--
					if depth == 0 {
						return i + 1
					}
				}
			}
			return -1
		}
		for i < len(raw) && !strings.ContainsRune(",}] \n\r\t", rune(raw[i])) {
			i++
		}
		return i
	}
	i := space(0)
	if i >= len(raw) || raw[i] != '{' {
		sum := sha256.Sum256(raw)
		return fmt.Sprintf("%x", sum), ""
	}
	hasher := sha256.New()
	var named strings.Builder
	seen := map[string]bool{}
	cursor, previousComma, found := 0, -1, false
	i = space(i + 1)
	for i < len(raw) && raw[i] != '}' {
		keyStart := i
		keyEnd := stringEnd(i)
		if keyEnd < 0 {
			return "", ""
		}
		i = space(keyEnd)
		if i >= len(raw) || raw[i] != ':' {
			return "", ""
		}
		valueStart := space(i + 1)
		end := valueEnd(valueStart)
		if end < 0 {
			return "", ""
		}
		next := space(end)
		var key string
		if err := json.Unmarshal(raw[keyStart:keyEnd], &key); err != nil {
			return "", ""
		}
		switch {
		case key == "installation":
			if found {
				return "", ""
			}
			found = true
			from, until := keyStart, end
			if previousComma >= 0 {
				from = previousComma
			} else if next < len(raw) && raw[next] == ',' {
				until = next + 1
			}
			_, _ = hasher.Write(raw[cursor:from])
			cursor = until
		case seen != nil && seen[key]:
			seen = nil
		case seen != nil:
			seen[key] = true
			sum := sha256.Sum256(raw[valueStart:end])
			if named.Len() > 0 {
				named.WriteByte(',')
			}
			var short [16]byte
			hex.Encode(short[:], sum[:8])
			named.WriteString(url.QueryEscape(key))
			named.WriteByte(':')
			named.Write(short[:])
		}
		if next >= len(raw) || raw[next] == '}' {
			break
		}
		if raw[next] != ',' {
			return "", ""
		}
		previousComma = next
		i = space(next + 1)
	}
	_, _ = hasher.Write(raw[cursor:])
	if seen == nil {
		return fmt.Sprintf("%x", hasher.Sum(nil)), ""
	}
	return fmt.Sprintf("%x", hasher.Sum(nil)), named.String()
}
