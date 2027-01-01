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
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/credentialform"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/verify"
)

func githubEvent(event string) bool {
	switch event {
	case "issue_comment", "pull_request_review_comment", "pull_request_review":
		return true
	}
	return false
}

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
		return fmt.Sprintf("<non-string %s: %T>", field, v)
	}
	return s
}

type CIRecorder interface {
	Record(context.Context, contracts.CIObservation) (cistore.Decision, error)
	RecordSuite(context.Context, contracts.CIObservation) (cistore.Decision, error)
	RecordSuiteEvent(context.Context, contracts.SuiteEventObservation) (cistore.Decision, error)
	RecordSuiteEventHeld(context.Context, contracts.SuiteEventObservation) ([]cistore.HeldRecord, error)
	RecordHeld(context.Context, contracts.CIObservation) ([]cistore.HeldRecord, error)
	RecordStatusHeld(context.Context, contracts.StatusObservation) ([]cistore.HeldRecord, error)
}

type ciSuiteNotes interface {
	NoteDroppedRun(context.Context, contracts.CIObservation) (cistore.Decision, error)
	NoteJobAttempt(context.Context, contracts.JobAttempt) (cistore.Decision, error)
}

type MergeStateObserver interface {
	Observe(ctx context.Context, event string, body map[string]any) error
}

func WithMergeState(observer MergeStateObserver) GitHubOption {
	return func(o *githubOptions) { o.mergeState = observer }
}

// WithRepositoryCache publishes a repository's moved branch or changed identity once more, on
// listenerwire.GitHubRepositoryCacheSubject.
func WithRepositoryCache(on bool) GitHubOption {
	return func(o *githubOptions) { o.repositoryCache = on }
}

const githubMaxBody = 25 << 20

const githubPublishAction = "github publish"

var githubRoomWait = 5 * time.Second

var (
	githubBodyDeadline   = 60 * time.Second
	githubHandleDeadline = 15 * time.Second
)

const (
	githubResponseWriteReserve = 500 * time.Millisecond
	githubRecordReserve        = 5 * time.Second
)

func GitHubHandler(secret, mentionTrigger, verdictAppID string, publisher Publisher, ci CIRecorder, bodies *bodybudget.BodyBudget, opts ...GitHubOption) http.HandlerFunc {
	failures := newFailedDeliveries(githubFailuresKept, githubFailureAge)
	options := githubHandlerOptions(opts)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusOK)
			return
		}
		start := time.Now()
		readBy := start.Add(githubBodyDeadline)
		writeBy := readBy.Add(githubHandleDeadline)
		extendDeadlines(w, readBy, writeBy)
		counted := &countingReader{r: r.Body}
		ctx, cancel := context.WithDeadline(r.Context(), readBy)
		defer cancel()
		// arch: receives id=github-listener at="Envoy listener" from="GitHub" via="HTTP or HTTPS" crosses="signed GitHub deliveries and HTTP acknowledgements" direction="two-way" when="ENVOY_WEBHOOKS includes github"
		body, release, err := bodies.ReadBody(ctx, w, r, counted, githubMaxBody, githubRoomWait)
		defer release()
		if err != nil {
			log.Printf("github body read failed delivery=%s event=%s content_length=%d read=%d elapsed=%s: %v",
				githubLogBodyField(r.Header.Get("X-GitHub-Delivery")), githubLogBodyField(r.Header.Get("X-GitHub-Event")), r.ContentLength,
				counted.n, time.Since(start).Round(time.Millisecond), err)
			return
		}
		workBy := time.Now().Add(githubHandleDeadline)
		if latest := writeBy.Add(-githubResponseWriteReserve); latest.Before(workBy) {
			workBy = latest
		}
		delivery := r.Header.Get("X-GitHub-Delivery")
		event := r.Header.Get("X-GitHub-Event")
		signature := r.Header.Get("X-Hub-Signature-256")
		signed := verify.Github(secret, body, signature)
		line := &webhookLine{ResponseWriter: w, route: eventline.RouteGitHub, event: event, hook: r.Header.Get("X-GitHub-Hook-ID"), bodyBytes: len(body)}
		var payload map[string]any
		var malformed error
		if signed {
			w = line
			defer line.write()
			malformed = json.Unmarshal(body, &payload)
			if malformed == nil && event == "pull_request" {
				preserveGithubPullIDs(body, payload)
			}
			line.action, _ = payload["action"].(string)
		}
		if delivery == "" || event == "" {
			http.Error(w, "missing github headers", http.StatusBadRequest)
			return
		}
		if !signed {
			http.Error(w, "invalid signature", http.StatusUnauthorized)
			return
		}
		if malformed != nil || (options.repeatGuard != nil && payload == nil) {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		targetType := r.Header.Get("X-GitHub-Hook-Installation-Target-Type")
		targetID := r.Header.Get("X-GitHub-Hook-Installation-Target-ID")
		targetedApp := githubAppWebhook(targetType, targetID, options.statusApp)
		objectID, changeKey, digest, members := githubDeliveryIdentity(event, payload, body)
		repository, _ := githubIdentityValue(payload, "repository", "full_name")
		action := line.action
		headSHA, parent := githubDeliveryContext(event, payload)
		log.Printf("github delivery identity delivery=%q event=%q action=%q repository=%q object_id=%q change_key=%q target_id=%q payload_digest=%q member_digests=%q head_sha=%q parent=%q",
			delivery, event, githubLogBodyField(action), githubLogBodyField(repository),
			githubLogBodyField(objectID), githubLogBodyField(changeKey), targetID, digest, members,
			githubLogBodyField(headSHA), githubLogBodyField(parent))
		if githubEvent(event) {
			log.Printf("github sender login=%s type=%s target_type=%q target_id=%q delivery=%q event=%s",
				githubSenderField(payload, "login"),
				githubSenderField(payload, "type"),
				targetType, targetID,
				delivery, event)
		}
		answer, cancelAnswer := context.WithDeadline(bus.ShareLeaderAsks(r.Context()), workBy)
		defer cancelAnswer()
		laneStored := contracts.IsCILaneEvent(event) && options.ciLane != nil
		guard := options.repeatGuard
		noProgress := event == "ping" || (event == "status" || event == "repository_ruleset") && !targetedApp
		if noProgress {
			guard = nil
		}
		if guard != nil && laneStored {
			if err := ciLaneValidation(delivery, event, payload); err != nil {
				options.refuseCILane(failures, delivery, event, action, "", err).write(w)
				return
			}
		}
		carriesCopy := options.carriesCopy(event, targetType, targetID)
		var ciIDs ciPublishIDs
		if guard != nil && carriesCopy {
			ciIDs = privateCIIDs(secret, delivery)
		}
		claim, proceed := guard.begin(answer, line, "github", delivery, ciIDs)
		if !proceed {
			return
		}
		if claim != nil {
			ciIDs = claim.ciIDs
		}
		defer claim.release(answer)
		readiness := (event == "repository_ruleset" || carriesCopy && (event == "status" || event == "check_run")) && targetedApp
		input := contracts.GithubEnvelopeInput{Event: event, Delivery: delivery, Body: payload}
		carried := deliveryBody{input: input, size: len(body)}
		if line.duplicate && (!readiness || event != "check_run") {
			webhookUncountedOK(line)
			return
		}
		publishedLine := func(key, fields string) func(topic string, duplicate, resent bool) {
			return func(topic string, duplicate, resent bool) {
				line.published(duplicate, resent)
				log.Printf("github published delivery=%q event=%s action=%s topic=%s key=%q target_id=%q result=%s resent=%t%s",
					delivery, event, action, topic, key, targetID, publishResult(duplicate, resent), resent, fields)
			}
		}
		publish := func(item contracts.Envelope, hold bool) (contracts.Envelope, bool) {
			if err := item.Validate(); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return contracts.Envelope{}, false
			}
			fields := ""
			if event == "merge_group" {
				fields = mergeGroupFields(item.Payload)
			}
			item = carried.prepare(answer, publisher, item)
			// arch: sends id=listener-dispatch-github-events in="Envoy listener" to="Dispatch server" via="NATS (JetStream)" crosses="GitHub activity, including pull request and workflow events" when="ENVOY_WEBHOOKS includes github"
			// arch: sends id=listener-copier-webhooks in="Envoy listener" to="Event copier (Redpanda Connect)" via="NATS JetStream" crosses="GitHub events and continuous integration event envelopes" when="ENVOY_WEBHOOKS includes github"
			held, err := publishOne(answer, publisher, item, hold, publishedLine(item.DedupeKey, fields+carried.fields(item)))
			if errors.Is(err, bus.ErrTooLarge) && item.GithubBody != "" {
				item = carried.omit(item, err.Error())
				held, err = publishOne(answer, publisher, item, hold, publishedLine(item.DedupeKey, fields+carried.fields(item)))
			}
			if err != nil {
				failures.deliveryFailed(w, githubPublishAction, err, failedOn{delivery, event, item.Topic})
				return contracts.Envelope{}, false
			}
			return held, true
		}
		publishReadiness := func() (bool, bool) {
			item, ok := contracts.GithubReadinessEnvelope(input)
			if !ok {
				return false, true
			}
			if guard == nil || event != "check_run" {
				_, published := publish(item, false)
				return published, published
			}
			readyClaim, proceed := guard.begin(answer, line, "github.readiness", delivery, ciPublishIDs{})
			if !proceed || readyClaim == nil {
				return false, proceed
			}
			defer readyClaim.release(answer)
			_, published := publish(item, false)
			return published, published && readyClaim.finish(answer, line)
		}
		if line.duplicate {
			input.EventID, input.TraceID = id.New(), id.New()
			if published, proceed := publishReadiness(); proceed {
				if published {
					webhookOK(line)
				} else {
					webhookUncountedOK(line)
				}
			}
			return
		}
		store, cancelStore := context.WithDeadline(answer, workBy.Add(-githubRecordReserve))
		defer cancelStore()
		stored, refused := options.storeCICopy(store, failures, publisher, contracts.GithubEnvelopeInput{Event: event, Delivery: delivery, Body: payload},
			body, targetType, targetID, secret, ciIDs, func(key string) func(topic string, duplicate, resent bool) {
				return publishedLine(key, fmt.Sprintf(" object_id=%q change_key=%q", githubLogBodyField(objectID), githubLogBodyField(changeKey)))
			}, line.published)
		if laneStored {
			if laneRefused := options.storeCILane(store, failures, delivery, targetID, event, action, payload, body, line.published); refused == nil {
				refused = laneRefused
			}
		}
		logRecorded := func(o contracts.CIObservation, held bool) {
			text := fmt.Sprintf("github recorded delivery=%q target_id=%q kind=%q repository=%q object_id=%q head_sha=%q status=%q conclusion=%q",
				delivery, targetID, event, githubLogBodyField(repository), githubLogBodyField(objectID),
				githubLogBodyField(o.SHA), githubLogBodyField(o.Status), githubLogBodyField(o.Conclusion))
			if held {
				text += fmt.Sprintf(" number=%q held=%q", o.Number, "true")
			}
			log.Print(text)
		}
		notes, _ := ci.(ciSuiteNotes)
		refusedBeside := func(action string, err error) {
			if beside, ok := errors.AsType[*cistore.UnreadBesideRefusal](err); ok {
				failures.logFailure(action, beside.Refused, failedOn{delivery: delivery, event: event})
			}
		}
		recordFailed := func(action string, err error) bool {
			on := failedOn{delivery: delivery, event: event}
			refusedBeside(action, err)
			if errors.Is(err, contracts.ErrCIRecordBound) {
				failures.logFailure(action, err, on)
				return false
			}
			if err != nil {
				failures.deliveryFailed(w, action, err, on)
				return true
			}
			return false
		}
		obs := contracts.GithubCIObservations(event, payload, verdictAppID)
		recorded := 0
		var unread error
		unreadAction := ""
		namedRecordFailed := func(action string, err error) bool {
			if errors.Is(err, bus.ErrUnreadableSubject) {
				refusedBeside(action, err)
				if unread == nil {
					unread, unreadAction = err, action
				}
				return false
			}
			return recordFailed(action, err)
		}
		if len(obs) > 0 {
			for _, o := range obs {
				if o.CheckName == "" {
					decision, err := ci.RecordSuite(answer, o)
					if namedRecordFailed("github ci suite record", err) {
						return
					}
					if err == nil {
						line.recorded(decision, false)
						logRecorded(o, false)
						recorded++
					}
					continue
				}
				if !githubVerdictKept(o, verdictAppID) {
					if notes != nil {
						decision, err := notes.NoteDroppedRun(answer, o)
						line.recorded(decision, false)
						if (errors.Is(err, bus.ErrTooLarge) || !errors.Is(err, bus.ErrRefused)) &&
							namedRecordFailed("github dropped CI run note", err) {
							return
						}
					}
					continue
				}
				decision, err := ci.Record(answer, o)
				if namedRecordFailed("github ci record", err) {
					return
				}
				if err == nil {
					line.recorded(decision, true)
					logRecorded(o, false)
					recorded++
				}
			}
		}
		recordedEvents := 0
		logSuiteEvent := func(o contracts.SuiteEventObservation, number string, held bool) {
			line := fmt.Sprintf("github recorded delivery=%q target_id=%q kind=%q repository=%q object_id=%q head_sha=%q pr=%q suite_id=%q workflow_event=%q attempt=%d",
				delivery, targetID, event, githubLogBodyField(repository), githubLogBodyField(objectID),
				githubLogBodyField(o.SHA), githubLogBodyField(number), githubLogBodyField(o.SuiteID), githubLogBodyField(o.Event), o.Attempt)
			if held {
				line += fmt.Sprintf(" held=%q", "true")
			}
			log.Print(line)
			recordedEvents++
		}
		for _, o := range contracts.GithubSuiteEventObservations(event, payload) {
			var err error
			if o.Number == "" {
				var records []cistore.HeldRecord
				records, err = ci.RecordSuiteEventHeld(answer, o)
				for _, record := range records {
					line.recorded(record.Decision, false)
					if record.Changed {
						logSuiteEvent(o, record.Number, true)
					}
				}
			} else {
				var decision cistore.Decision
				decision, err = ci.RecordSuiteEvent(answer, o)
				if err == nil {
					line.recorded(decision, false)
				}
			}
			if errors.Is(err, bus.ErrRefused) && !errors.Is(err, bus.ErrTooLarge) {
				log.Print(failureLine("github ci suite event record", "refused", err, failedOn{delivery: delivery, event: event}))
				continue
			} else if err != nil {
				if namedRecordFailed("github ci suite event record", err) {
					return
				}
				continue
			}
			if o.Number != "" {
				logSuiteEvent(o, o.Number, false)
			}
		}
		if unread != nil {
			failures.deliveryFailed(w, unreadAction, unread, failedOn{delivery: delivery, event: event})
			return
		}
		if notes != nil {
			if job, ok := contracts.GithubJobAttempt(event, payload); ok {
				decision, err := notes.NoteJobAttempt(answer, job)
				line.recorded(decision, false)
				if recordFailed("github CI job attempt", err) {
					return
				}
			}
			if o, ok := contracts.GithubCIUnattributed(event, payload, verdictAppID); ok && o.CheckName != "" &&
				!githubVerdictKept(o, verdictAppID) {
				decision, err := notes.NoteDroppedRun(answer, o)
				line.recorded(decision, false)
				if recordFailed("github dropped CI run note", err) {
					return
				}
			}
		}
		heldRecords := 0
		if o, ok := contracts.GithubCIUnattributed(event, payload, verdictAppID); len(obs) == 0 && ok && (o.CheckName == "" || githubVerdictKept(o, verdictAppID)) {
			records, err := ci.RecordHeld(answer, o)
			for _, record := range records {
				if !record.Changed {
					continue
				}
				heldRecords++
				recorded := o
				recorded.Number = record.Number
				logRecorded(recorded, true)
			}
			if decision, ok := heldDecision(records); ok {
				line.recorded(decision, o.CheckName != "")
			}
			recordAction := "github ci record"
			if o.CheckName == "" {
				recordAction = "github ci suite record"
			}
			if recordFailed(recordAction, err) {
				return
			}
		}
		statusObserved := false
		if event == "status" && targetedApp {
			if o, ok := contracts.GithubStatusEventObservation(payload); ok {
				records, err := ci.RecordStatusHeld(answer, o)
				changed := 0
				for _, record := range records {
					line.recorded(record.Decision, false)
					if record.Changed {
						changed++
					}
				}
				if changed > 0 {
					logRecorded(contracts.CIObservation{SHA: o.SHA, Status: o.State}, false)
				}
				if recordFailed("github ci status record", err) {
					return
				}
				statusObserved = true
				heldRecords = changed
			}
		}
		trigger := mentionTrigger
		if trigger == "" {
			trigger = "@legion"
		}
		// A repository_ruleset delivery from the readiness App only starts the merge window's decisions
		// (contracts.GithubReadinessEnvelope): Dispatch reads a branch's rules from GitHub where it
		// decides on them, so no envelope carries the ruleset or GitHub's body of it.
		ruleset := event == "repository_ruleset"
		ordinary := len(obs) == 0 && event != "status" && !ruleset
		if ordinary || readiness {
			input.EventID, input.TraceID = id.New(), id.New()
			if options.bodies && !ruleset {
				projection, err := githubbody.Project(event, body)
				var slim string
				if err == nil {
					slim, err = githubbody.ProjectSlim(event, body)
				}
				// A body that lacks a field ctx-memory needs goes as the marker, whose readers read the
				// delivery's object from GitHub, rather than as a body they would take for whole.
				if errors.Is(err, githubbody.ErrIncomplete) {
					input.BodyOmitted, input.BodyBytes, err = err.Error(), len(body), nil
					projection, slim = "", ""
				}
				if err != nil {
					failures.deliveryFailed(w, githubPublishAction, fmt.Errorf("project GitHub body: %w", err), failedOn{delivery: delivery, event: event})
					return
				}
				input.BodyProjection, input.SlimBody = projection, slim
			}
		}
		var items []contracts.Envelope
		if ordinary {
			items = contracts.GithubEnvelopes(input, trigger)
		}
		bodyCopy, items := splitBodyCopy(items)
		carried.input = input
		// original is the envelope the stream holds for the delivery's own envelope, the last of items
		// (GithubEnvelopes puts the body copy right after it). It is read only where a body copy must
		// carry it: a retry of a delivery the stream already holds answers the envelope of the attempt
		// that stored it. Every other duplicate completes on the stream's verdict alone.
		var original contracts.Envelope
		for i, item := range items {
			var ok bool
			// arch: sends id=listener-agent-webhook-events in="Envoy listener" to="Agents (their plugins and worker shim)" via="NATS (JetStream and Core) or the listener WebSocket relay" crosses="Followed GitHub and Slack updates and pull request merge status" when="ENVOY_WEBHOOKS"
			if original, ok = publish(item, bodyCopy != nil && i == len(items)-1); !ok {
				return
			}
		}
		cachePublished := false
		if ordinary && options.repositoryCache {
			if item, ok := contracts.GithubRepositoryCacheEnvelope(input); ok {
				item.EventID = id.New()
				// arch: sends id=listener-daemon-repository-cache in="Envoy listener" to="Legion daemon" via="NATS (JetStream publish, Core subscription)" crosses="Repository and branch identities for cached data that needs refreshing" when="ENVOY_GITHUB_REPOSITORY_CACHE=on"
				if _, ok := publish(item, false); !ok {
					return
				}
				cachePublished = true
			}
		}
		readinessPublished := false
		if readiness {
			var proceed bool
			readinessPublished, proceed = publishReadiness()
			if !proceed {
				return
			}
		}
		if !options.tellCIFollowers(answer, w, failures, stored, event, delivery, line.published) {
			return
		}
		if refused != nil {
			refused.write(w)
			return
		}
		if len(obs) > 0 {
			effect := "ignored"
			if recorded > 0 {
				effect = "ci-recorded"
			}
			log.Printf("github delivery outcome delivery=%q target_id=%q effect=%q records=%d", delivery, targetID, effect, recorded)
			claim.answer(answer, line)
			return
		}
		// The body copy is the delivery's last record, after the CI copy's and the CI lane's, so a
		// reader that takes it has every other record of the delivery before it. It is the envelope
		// the stream holds for the delivery on the body subject, under its identity, so a retry's copy
		// repeats the attempt that stored the delivery and not its own: where that envelope carries
		// the cut body, the copy carries the whole one (a marker where it is past the hub's limit);
		// where it carries the marker, the copy repeats it; an original stored with no body has no
		// copy. Its write is required work: a write that fails for any cause but its size fails the
		// delivery, and GitHub's redelivery can store the copy, which is its readers' one source of
		// the whole body. A copy the hub refuses for its size even as the marker (the limit fell since
		// the attempt that stored the delivery) no redelivery can store: it is left out, and the
		// delivery goes. What its refusal leads to (leftOut) is the delivery's optional step, which
		// runs after the required work.
		var leftOut error
		var leftCopy contracts.Envelope
		if bodyCopy != nil && (original.GithubBody != "" || original.GithubBodyOmitted != nil) {
			held := original
			held.Topic = bodyCopy.Topic
			if held.GithubBody != "" {
				held.GithubBody = bodyCopy.GithubBody
				held = carried.prepare(answer, publisher, held)
			}
			stored := false
			send := func(copied contracts.Envelope) error {
				line := publishedLine(copied.DedupeKey, carried.fields(copied))
				return publisher.PublishEachWithin(answer, copied, func(topic string, duplicate, resent bool) {
					stored = stored || topic == copied.Topic && !duplicate
					line(topic, duplicate, resent)
				})
			}
			err := send(held)
			if errors.Is(err, bus.ErrTooLarge) && held.GithubBody != "" {
				held = carried.omit(held, err.Error())
				err = send(held)
			}
			switch {
			case errors.Is(err, bus.ErrTooLarge):
				leftOut, leftCopy = err, held
			case err != nil:
				failures.deliveryFailed(w, githubPublishAction, err, failedOn{delivery, event, held.Topic})
				return
			case stored:
				// A copy the stream already held logged its omission when it was stored.
				carried.copyOmitted(held, nil)
			}
		}
		effect := "ignored"
		switch {
		case len(items) > 0 || cachePublished || laneStored || (stored != nil && copyIsThePublish(event)):
			effect = "published"
		case recordedEvents > 0 || heldRecords > 0:
			effect = "ci-recorded"
		case readinessPublished:
			effect = "published"
		}
		if effect == "ci-recorded" && heldRecords > 0 {
			log.Printf("github delivery outcome delivery=%q target_id=%q effect=%q records=%d", delivery, targetID, effect, heldRecords)
		} else {
			log.Printf("github delivery outcome delivery=%q target_id=%q effect=%q", delivery, targetID, effect)
		}
		if githubEvent(event) && slices.ContainsFunc(items, func(item contracts.Envelope) bool { return contracts.IsGithubMentionSubject(item.Topic) }) {
			log.Printf("github mention detected delivery=%q trigger=%s", delivery, strings.TrimSpace(trigger))
		}
		if options.mergeState != nil {
			if err := options.mergeState.Observe(answer, event, payload); err != nil {
				failures.deliveryFailed(w, "github merge state record", err, failedOn{delivery: delivery, event: event})
				return
			}
		}
		// The optional step: a body copy left out for its size logs its omission once, unless the
		// stream already holds it (copyHeld). It runs after the required work, the merge-state
		// observer included, with only the time that work left, and nothing in it changes the answer
		// the required work earned.
		if leftOut != nil && !copyHeld(answer, publisher, leftCopy, func(err error) {
			failures.logFailure("github body copy read", err, failedOn{delivery, event, leftCopy.Topic})
		}) {
			carried.copyOmitted(leftCopy, leftOut)
		}
		mergeStateWork := options.mergeState != nil && (event == "push" || event == "pull_request")
		if noProgress || effect == "ignored" && !mergeStateWork && !statusObserved {
			webhookUncountedOK(line)
			return
		}
		claim.answer(answer, line)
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

func publishResult(duplicate, resent bool) string {
	if duplicate && !resent {
		return "duplicate"
	}
	return "stored"
}

func (l *webhookLine) recorded(decision cistore.Decision, checkRun bool) {
	if decision == "" {
		return
	}
	if decision == cistore.DecisionRepeat {
		l.duplicate = true
	} else {
		l.stored = true
	}
	if !checkRun || l.observation == eventline.ObservationNew {
		return
	}
	switch decision {
	case cistore.DecisionNew:
		l.observation = eventline.ObservationNew
	case cistore.DecisionTransition:
		l.observation = eventline.ObservationChange
	case cistore.DecisionRepeat:
		if l.observation == "" {
			l.observation = eventline.ObservationRedelivery
		}
	}
}

func heldDecision(records []cistore.HeldRecord) (cistore.Decision, bool) {
	decision := cistore.Decision("")
	for _, record := range records {
		switch {
		case record.Decision == cistore.DecisionNew:
			return cistore.DecisionNew, true
		case record.Decision == cistore.DecisionTransition, decision == "":
			decision = record.Decision
		}
	}
	return decision, decision != ""
}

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

func extendDeadlines(w http.ResponseWriter, readBy, writeBy time.Time) {
	rc := http.NewResponseController(w)
	for _, set := range []struct {
		name string
		fn   func(time.Time) error
		at   time.Time
	}{
		{"read", rc.SetReadDeadline, readBy},
		{"write", rc.SetWriteDeadline, writeBy},
	} {
		if err := set.fn(set.at); err != nil && !errors.Is(err, http.ErrNotSupported) {
			log.Printf("WARN github %s deadline not extended: %v", set.name, err)
		}
	}
}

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
	value, _ = credentialform.MaskCut(value, 256)
	return value
}

func preserveGithubPullIDs(body []byte, payload map[string]any) {
	pull, _ := payload["pull_request"].(map[string]any)
	if pull == nil {
		return
	}
	base, _ := pull["base"].(map[string]any)
	repo, _ := base["repo"].(map[string]any)
	object := func(raw []byte) map[string]json.RawMessage {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil {
			return nil
		}
		return fields
	}
	rawPull := object(object(body)["pull_request"])
	rawRepo := object(object(rawPull["base"])["repo"])
	for _, id := range []struct {
		fields map[string]any
		raw    json.RawMessage
	}{{pull, rawPull["id"]}, {repo, rawRepo["id"]}} {
		if _, numeric := id.fields["id"].(float64); numeric {
			id.fields["id"] = json.Number(id.raw)
		}
	}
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
	case json.Number:
		id, err := value.Int64()
		if err != nil || id < 0 {
			return "", false
		}
		return strconv.FormatInt(id, 10), true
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

// splitBodyCopy takes the body copy, the last of a delivery's envelopes where a pull request, a
// review or a push carries GitHub's body (contracts.GithubEnvelopes), from the others.
func splitBodyCopy(items []contracts.Envelope) (*contracts.Envelope, []contracts.Envelope) {
	n := len(items)
	if n < 2 || !contracts.IsGithubBodySubject(items[n-1].Topic) {
		return nil, items
	}
	copied := items[n-1]
	return &copied, items[:n-1]
}

// heldPublisher is a Publisher that answers the envelope the stream holds for each publish
// (ghrename.Publisher over bus.Client).
type heldPublisher interface {
	PublishHeldWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) (contracts.Envelope, error)
}

// publishOne publishes item and answers item, or, where hold is set and the publisher can read what
// the stream holds, the envelope the stream holds for it.
func publishOne(ctx context.Context, publisher Publisher, item contracts.Envelope, hold bool, published func(topic string, duplicate, resent bool)) (contracts.Envelope, error) {
	if held, ok := publisher.(heldPublisher); ok && hold {
		return held.PublishHeldWithin(ctx, item, published)
	}
	return item, publisher.PublishEachWithin(ctx, item, published)
}

// heldCopies is a Publisher that can tell whether the stream holds an envelope stored within a span
// of time, without sending it (ghrename.Publisher over bus.Client).
type heldCopies interface {
	HoldsWithin(ctx context.Context, item contracts.Envelope, since, until time.Time) (bool, error)
}

const (
	// githubCopyClockSlack widens, on each side, the time in which the attempt that stored a
	// delivery's envelope stored its body copy, for the gap between the listener's clock (the
	// envelope's issue time) and the stream's (a message's stored time).
	githubCopyClockSlack = time.Minute
	// githubCopyReadBound is the longest copyHeld's read may take.
	githubCopyReadBound = 5 * time.Second
	// githubCopyAnswerReserve is the part of the delivery's work deadline that copyHeld's read
	// leaves for writing the answer.
	githubCopyAnswerReserve = 500 * time.Millisecond
)

var errCopyReadSkipped = fmt.Errorf("not read: the required work left less than %s before the answer is due", githubCopyAnswerReserve)

// copyHeld reports whether the stream holds copied, a body copy this attempt could not send for
// its size. It runs in the delivery's optional step, after the required work, with ctx the
// delivery's work deadline: its read takes at most the time left on ctx less
// githubCopyAnswerReserve, and never more than githubCopyReadBound; with no time left it reads
// nothing (failed is passed errCopyReadSkipped). It finds a copy by its message id among those the
// stream stored within the time of the attempt that stored the delivery's envelope, from the
// envelope's issue time to githubHandleDeadline after, which the read widens by
// githubCopyClockSlack on each side and reads the body subject over. A copy stored outside that
// window (a retry may store it there, when the attempt that stored the envelope failed before its
// copy), a publisher that cannot read the stream, a read skipped and a read that fails (passed to
// failed) all read as no copy.
func copyHeld(ctx context.Context, publisher Publisher, copied contracts.Envelope, failed func(error)) bool {
	reader, ok := publisher.(heldCopies)
	if !ok {
		return false
	}
	bound := githubCopyReadBound
	if deadline, ok := ctx.Deadline(); ok {
		bound = min(bound, time.Until(deadline)-githubCopyAnswerReserve)
	}
	if bound <= 0 {
		failed(errCopyReadSkipped)
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	issued := time.UnixMilli(copied.IssuedAt)
	held, err := reader.HoldsWithin(ctx, copied, issued.Add(-githubCopyClockSlack), issued.Add(githubHandleDeadline+githubCopyClockSlack))
	if err != nil {
		failed(err)
		return false
	}
	return held
}
