package delivery

import (
	"context"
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

// eventParts is the order in which settle keeps the parts that failed. The merge window comes after
// each part that delivery_owed_envelopes keeps: a repair row written before a save that fails would
// stay behind when the event goes back.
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

// fateOf decides what becomes of one failed part of an event. spent says that this delivery is the
// last that the limit allows.
//
// Two failures go back without a limit. An authority event is never kept: an old answer about who
// may read a repository must not stay in force. A settlement whose older completion times were not
// read waits for that read, and only its next delivery makes it. A merge group event is not kept
// past the limit, because the group is over by then.
func fateOf(f partFailure, spent bool) fate {
	switch _, limited := githubapp.AsRateLimit(f.err); {
	case errors.Is(f.err, errMalformedPayload), errors.Is(f.err, errWorkflowRunID), errors.Is(f.err, errMergedHeadRecordGone),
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

// settle decides what becomes of the parts of one event that failed, and answers how its delivery
// ends. It writes on handling and not on the message's own context, since a part can have failed
// because that one ended. A parked event of the merge window ends as given up, because no later pass
// applies it: a repair reads from GitHub what it names. arrived says that the event still counts as
// one that arrived: it names too little for the merge window, is parked, and no other part failed.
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
		}
	}
	if len(givenUp) == 0 {
		return end, len(failed) == 1 && errors.Is(failed[0].err, errWindowMalformed)
	}
	if handling.Err() != nil {
		return deliverHandBack, false
	}
	for _, f := range givenUp {
		log.Error(eventGivenUpLine, "part", f.part, "delivery", delivered, "error", githubapp.ShownErr(f.err))
		in.outcomes.count(f.part, outcomeGaveUp)
	}
	return deliverGiveUp, false
}

// failedParts joins the failures of each part, with the fate of the part: one failure that can pass
// takes the whole part back, and one that is to be kept keeps the whole part.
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

// keepPart records what the work of a failed part needs to be done later, and reports whether it
// was not recorded already.
func (in *Intake) keepPart(ctx context.Context, subject string, envelope *contracts.Envelope, f partFailure) (bool, error) {
	var window *windowDeliveryError
	if errors.As(f.err, &window) {
		return in.parkPastCap(ctx, subject, window)
	}
	return saveOwedEnvelope(ctx, in.pool, envelope.SourceEventID, subject, envelope.Payload,
		githubapp.ShownErr(f.err).Error(), envelopeReceivedAt(envelope))
}
