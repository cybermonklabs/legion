package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

type eventPart string

const (
	partEnvelope    eventPart = "envelope"
	partPullRequest eventPart = "pull_request"
	partPush        eventPart = "push"
	partChecks      eventPart = "checks"
	partDeployRun   eventPart = "deploy_run"
	partMergeWindow eventPart = "merge_window"
	partMergeGroup  eventPart = "merge_group"
	partAuthority   eventPart = "authority"
)

var eventParts = []eventPart{partEnvelope, partPullRequest, partPush, partChecks, partDeployRun, partMergeWindow, partMergeGroup, partAuthority}

type partFailure struct {
	part eventPart
	err  error
}

type fate int

const (
	handBack fate = iota
	keep
	giveUp
)

func (f fate) String() string {
	return [...]string{handBack: "hand back", keep: "keep", giveUp: "give up"}[f]
}

func fateOf(f partFailure, spent bool) fate {
	switch _, limited := githubapp.AsRateLimit(f.err); {
	case errors.Is(f.err, errMalformedPayload), errors.Is(f.err, errMergedHeadCILost),
		store.ReadSQLState(f.err).DataException(),
		errors.Is(f.err, githubapp.ErrNoInstallation) && !errors.Is(f.err, errDeployNotInstalled):
		return giveUp
	case f.part == partAuthority, errors.Is(f.err, errWindowLegacyUnread):
		return handBack
	case limited, errors.Is(f.err, githubapp.ErrRepositoryUnreadable), errors.Is(f.err, ErrRunRefused),
		errors.Is(f.err, ErrPullRequestNotFound), errors.Is(f.err, ErrRunNotFound),
		errors.Is(f.err, errDeployNotInstalled), errors.Is(f.err, errUnclassifiedPullRequest), errors.Is(f.err, errWindowMalformed):
		return keep
	case !spent:
		return handBack
	case f.part == partMergeGroup:
		return giveUp
	}
	return keep
}

const (
	outcomeKept   = "kept"
	outcomeGaveUp = "gave_up"
	outcomeTooOld = "too_old"
)

// EventOutcomes counts the parts of GitHub's events that were not applied. A nil one counts nothing.
type EventOutcomes struct {
	unapplied *metrics.Counter
}

func NewEventOutcomes(registry *metrics.Registry) *EventOutcomes {
	unapplied := registry.NewCounter("envoy_dispatch_delivery_unapplied_total",
		"Parts of GitHub's events that Dispatch did not apply as they came, by part and outcome: kept (the database holds what the repeated work needs), gave_up (never applied) or too_old (kept until it was too old, and never applied)")
	for _, part := range eventParts {
		for _, outcome := range []string{outcomeKept, outcomeGaveUp, outcomeTooOld} {
			unapplied.Declare(outcomeLabels(part, outcome)...)
		}
	}
	return &EventOutcomes{unapplied: unapplied}
}

func outcomeLabels(part eventPart, outcome string) [][2]string {
	return [][2]string{{"part", string(part)}, {"outcome", outcome}}
}

func (o *EventOutcomes) count(part eventPart, outcome string) {
	if o != nil {
		o.unapplied.Inc(outcomeLabels(part, outcome)...)
	}
}

const (
	eventHandedBackLine = "dispatch delivery: a GitHub event was not applied; handing it back"
	eventSavedLine      = "dispatch delivery: saved an envelope for reconcile"
	windowParkedLine    = "dispatch delivery: parked a merge window event; the repair pass reads what it names"
	eventGivenUpLine    = "dispatch delivery: gave up a part of a GitHub event"
	eventTooOldLine     = "dispatch delivery: owed envelope expired with its work still owed"
)

func (in *Intake) settle(handling context.Context, msg *natsgo.Msg, envelope *contracts.Envelope, failures []partFailure) (end deliverEnd, arrived bool) {
	log := in.tuning.log.With("delivery_guid", envelope.SourceEventID, "subject", msg.Subject)
	delivered, spent := headWriteDeliveriesSpent(in.tuning.log, msg, in.tuning.headWriteMaxDeliveries)
	goesBack := func(failed ...partFailure) deliverEnd {
		if handling.Err() != nil {
			return deliverHandBack
		}
		level := slog.LevelWarn
		if delivered > in.tuning.headWriteMaxDeliveries {
			level = slog.LevelError
		}
		var parts []eventPart
		var errs []error
		for _, f := range failed {
			parts, errs = append(parts, f.part), append(errs, f.err)
		}
		log.Log(handling, level, eventHandedBackLine, "parts", parts, "delivery", delivered,
			"deliveries_allowed", in.tuning.headWriteMaxDeliveries, "redeliver_after", in.tuning.headWriteRedeliverAfter,
			"error", githubapp.ShownErr(errors.Join(errs...)))
		return deliverHandBack
	}

	failed, fates := failedParts(failures, spent)
	if slices.Contains(fates, handBack) {
		return goesBack(failed...), false
	}
	keeping, cancel := context.WithTimeout(withDeliveryID(handling, envelope.SourceEventID), intakeMessageTimeout)
	defer cancel()
	if meta, err := msg.Metadata(); err == nil {
		keeping = withStreamSeq(keeping, meta.Sequence.Stream)
	}
	arrived = !slices.ContainsFunc(failures, func(f partFailure) bool {
		return !errors.Is(f.err, errWindowMalformed) && !errors.Is(f.err, errMergedHeadCILost)
	})
	var givenUp []partFailure
	for i, f := range failed {
		var kept bool
		var err error
		switch {
		case fates[i] == keep:
			kept, err = in.keepPart(keeping, msg.Subject, envelope, f)
		case f.part == partEnvelope:
			err = in.windowUndecodable(keeping, msg.Subject, f.err)
		}
		if err != nil {
			f.err = fmt.Errorf("%w; not kept: %w", f.err, err)
			if fateOf(partFailure{f.part, err}, true) != giveUp && !store.ReadSQLState(err).IntegrityConstraintViolation() {
				return goesBack(f), false
			}
		}
		malformed := errors.Is(f.err, errWindowMalformed)
		if malformed || kept && f.part == partMergeWindow {
			end = deliverGiveUp
		}
		switch {
		case kept:
			line, level := eventSavedLine, slog.LevelInfo
			if f.part == partMergeWindow {
				line = windowParkedLine
			}
			if malformed {
				level = slog.LevelError
			}
			log.Log(handling, level, line, "part", f.part, "error", githubapp.ShownErr(f.err))
			in.outcomes.count(f.part, outcomeKept)
		case fates[i] == giveUp || err != nil:
			givenUp = append(givenUp, f)
			arrived = arrived && !malformed
		}
	}
	if len(givenUp) == 0 {
		return end, arrived
	}
	if handling.Err() != nil {
		return deliverHandBack, false
	}
	if err := in.gapGivenUp(handling, msg.Subject, envelope, givenUp); err != nil {
		return goesBack(partFailure{partPush, err}), false
	}
	for _, f := range givenUp {
		log.Error(eventGivenUpLine, "part", f.part, "delivery", delivered, "error", githubapp.ShownErr(f.err))
		in.outcomes.count(f.part, outcomeGaveUp)
	}
	return deliverGiveUp, arrived
}

func failedParts(failures []partFailure, spent bool) (failed []partFailure, fates []fate) {
	for _, part := range eventParts {
		var errs []error
		decided := giveUp
		for _, f := range failures {
			if f.part == part {
				errs, decided = append(errs, f.err), min(decided, fateOf(f, spent))
			}
		}
		if len(errs) != 0 {
			failed, fates = append(failed, partFailure{part, errors.Join(errs...)}), append(fates, decided)
		}
	}
	return failed, fates
}

func (in *Intake) keepPart(ctx context.Context, subject string, envelope *contracts.Envelope, f partFailure) (bool, error) {
	var window *windowDeliveryError
	if errors.As(f.err, &window) {
		return in.parkPastCap(ctx, subject, window)
	}
	payload := envelope.Payload
	if f.part == partPush && envelope.Source != "github" {
		payload = withoutRepositoryIdentity(payload)
	}
	return saveOwedEnvelope(ctx, in.pool, envelope.SourceEventID, subject, payload,
		githubapp.ShownErr(f.err).Error(), envelopeReceivedAt(envelope))
}

// withoutRepositoryIdentity is payload without the repository identity a CodeGraph mark trusts,
// for a push whose envelope GitHub did not send: its replay then marks no chain, as its live
// apply did not (Intake.route). A payload that is no JSON object is kept as it came.
func withoutRepositoryIdentity(payload string) string {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &fields); err != nil || fields == nil {
		return payload
	}
	if _, ok := fields["repository_id"]; !ok {
		return payload
	}
	delete(fields, "repository_id")
	stripped, err := json.Marshal(fields)
	if err != nil {
		return payload
	}
	return string(stripped)
}
