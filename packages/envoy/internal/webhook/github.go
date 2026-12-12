package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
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

// CIRecorder folds check-run and check-suite observations into CI state, each within ctx, and
// answers what the record's rules decided of each (cistore.Decision), which the handler counts
// (envoy_ci_observations_total), or the error of a write that failed.
type CIRecorder interface {
	Record(context.Context, contracts.CIObservation) (cistore.Decision, error)
	RecordSuite(context.Context, contracts.CIObservation) (cistore.Decision, error)
}

// githubMaxBody is the largest webhook body the handler reads: GitHub's documented payload cap,
// 25 MB ("Payloads are capped at 25 MB", docs.github.com/en/webhooks/webhook-events-and-payloads,
// "Payload cap"), read as MiB so no delivery GitHub sends is refused. A push of a thousand commits
// is several megabytes, and a refused delivery is lost for good, since a redelivery is the same
// body. A body past the NATS max payload is served too: no envelope carries the body whole, and
// each text an envelope copies from it is capped (contracts' maxEnvelopeTextRunes).
const githubMaxBody = 25 << 20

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
// or a repository's, so the webhook that delivered it cannot say whose suite it is. Each handler
// remembers the failed deliveries it has logged (failedDeliveries).
//
// The handler counts in the series its options give it (WithSeries): each delivery whose
// signature verifies once, as it returns, the CI branch's included (envoy_webhook_deliveries_total
// and its body size), each delivery refused at its header or signature check by its reason alone
// (envoy_webhook_refused_total), and each check observation the CI record folds by what the record
// decided (envoy_ci_observations_total).
func GitHubHandler(secret, mentionTrigger, verdictAppID string, publisher Publisher, ci CIRecorder, bodies *bodybudget.BodyBudget, opts ...HandlerOption) http.HandlerFunc {
	failures := newFailedDeliveries(githubFailuresKept, githubFailureAge)
	options := webhookOptions(opts)
	series := options.series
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
			series.refusal(routeGitHub, reasonMissingHeaders)
			http.Error(w, "missing github headers", http.StatusBadRequest)
			return
		}
		if !verify.Github(secret, body, signature) {
			series.refusal(routeGitHub, reasonInvalidSignature)
			http.Error(w, "invalid signature", http.StatusUnauthorized)
			return
		}
		// A delivery whose signature verified counts once, as the handler returns, under what it
		// came to: result is set before each answer below, and the action once the body parses.
		// Its event and its hook (X-GitHub-Hook-ID, the webhook that delivered it) are kept whole.
		hook := r.Header.Get("X-GitHub-Hook-ID")
		result, actionLabel := "", labelNone
		defer func() { series.delivery(routeGitHub, event, actionLabel, hook, result, len(body)) }()
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			result = resultRefused
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		actionLabel = actionOf(event, payload)
		// The hook target is the resource whose webhook sent the delivery: for an App's webhook,
		// integration and the App's id, so a line that names it says which App delivered.
		targetType := r.Header.Get("X-GitHub-Hook-Installation-Target-Type")
		targetID := r.Header.Get("X-GitHub-Hook-Installation-Target-ID")
		// The body's signature covers neither these two headers nor X-GitHub-Delivery, so a signed
		// body replayed with forged headers chooses them. Each line logs what it holds of them
		// quoted (%q): the github sender line target_type, target_id and delivery, the github
		// published line target_id, delivery and the key built from the delivery, and the github
		// mention detected line delivery. A value holding a space or an `=` adds no field.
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
		if event == "workflow_run" {
			owner, repo, sha, suiteID, workflowEvent, _, ok := contracts.GithubWorkflowRunSuiteEvent(payload)
			if ok {
				if _, err := ci.RecordSuite(answer, contracts.CIObservation{
					Owner: owner, Repo: repo, SHA: sha, SuiteID: suiteID, WorkflowEvent: workflowEvent,
				}); err != nil {
					failures.deliveryFailed(w, delivery, "github workflow suite event record", err)
					return
				}
			}
		}
		// A pull request's CI events only update durable state. The summary loop publishes one
		// settled checks envelope for each commit whose suites and check runs are done. A finished
		// Actions job on the default branch, of a run with no pull request, records nothing and is
		// published below.
		if obs := contracts.GithubCIObservations(event, payload, verdictAppID); len(obs) > 0 {
			result = resultIgnored
			for _, o := range obs {
				if o.CheckName == "" {
					decision, err := ci.RecordSuite(answer, o)
					if err != nil {
						result = failedResult(err)
						failures.deliveryFailed(w, delivery, "github ci suite record", err)
						return
					}
					series.ciObservation(decision)
					result = resultCIRecorded
					continue
				}
				switch contracts.ReviewerVerdictDecision(o.CheckName, o.AppID, verdictAppID) {
				case contracts.VerdictNoVerdictApp:
					log.Printf("WARN github ci verdict dropped: ENVOY_VERDICT_APP_ID is not configured check=%q app_id=%q pr=%s", o.CheckName, o.AppID, o.Number)
					continue
				case contracts.VerdictUntrusted:
					log.Printf("WARN github ci verdict ignored: untrusted publisher check=%q app_id=%q expected_app_id=%q pr=%s", o.CheckName, o.AppID, verdictAppID, o.Number)
					continue
				case contracts.VerdictAppsOwnRun:
					log.Printf("ci: left out the verdict App's own legion-verdict run check_run=%d app_id=%s repo=%s/%s sha=%s pr=%s", o.CheckRunID, o.AppID, o.Owner, o.Repo, o.SHA, o.Number)
					continue
				}
				decision, err := ci.Record(answer, o)
				if err != nil {
					result = failedResult(err)
					failures.deliveryFailed(w, delivery, "github ci record", err)
					return
				}
				series.ciObservation(decision)
				result = resultCIRecorded
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
			return
		}
		trigger := mentionTrigger
		if trigger == "" {
			trigger = "@legion"
		}
		items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
			Event:    event,
			Delivery: delivery,
			Body:     payload,
			EventID:  id.New(),
			TraceID:  id.New(),
		}, trigger)
		action, _ := payload["action"].(string)
		result = resultIgnored
		// The delivery's envelopes are one logical publish, begun before the first of them and
		// counted once one reached the publisher: a delivery refused before any publish, as an
		// envelope that fails validation is, publishes nothing and counts none, as in Slack.
		publishing := false
		if len(items) > 0 {
			publication := options.publishes.Begin(bus.ProducerWebhook)
			defer func() {
				if publishing {
					publication.Finish()
				}
			}()
			answer = bus.WithPublishObserver(answer, publication.Observer())
		}
		for _, item := range items {
			if err := item.Validate(); err != nil {
				result = resultRefused
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			// One line for each topic the publisher put the envelope on, its copy under a renamed
			// repository's former name included: which App's webhook delivered which event under
			// which key, and whether the stream stored it or already held that key, read from the
			// stream's acknowledgement with whether it answers a resend, so the copies two Apps
			// deliver of one event can be told apart and counted. A topic published before a later
			// one failed is logged too.
			group := ""
			if event == "merge_group" {
				group = mergeGroupFields(item.Payload)
			}
			publishing = true
			err := publisher.PublishEachWithin(answer, item, func(topic string, duplicate, resent bool) {
				log.Printf("github published delivery=%q event=%s action=%s topic=%s key=%q target_id=%q result=%s resent=%t%s",
					delivery, event, action, topic, item.DedupeKey, targetID, publishResult(duplicate, resent), resent, group)
			})
			if err != nil {
				result = failedResult(err)
				failures.deliveryFailed(w, delivery, "github publish", err)
				return
			}
		}
		if len(items) > 0 {
			result = resultPublished
		}
		// Only a comment or a review that mentions the trigger is published more than once for
		// its mention (contracts.GithubEnvelopes); a workflow run of the default branch is
		// published twice too, for its default-branch copy, and mentions nobody.
		if len(items) > 1 && githubEvent(event) {
			log.Printf("github mention detected delivery=%q trigger=%s", delivery, strings.TrimSpace(trigger))
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}
}

// publishResult is how a `github published` line names the stream's answer to one publish:
// duplicate when the stream already held the message from an earlier publish, and stored
// otherwise. A duplicate that answers the bus's resend after the connection closed under its first
// send (bus.StoredAck.Resent) may name the copy that first send stored, so it is this publish's
// own copy and stored, as the listener's sender limit reads it (cmd/listener's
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
