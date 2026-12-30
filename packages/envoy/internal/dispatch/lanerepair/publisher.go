//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package lanerepair

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

// Publisher reads named objects from GitHub with the App client GitHub, each kind by its reader in
// Readers, and publishes the answers on the CI lane through Bus. It is the one Dispatch file that
// reaches the hub for a repair, under its file-local bus allowance.
type Publisher struct {
	GitHub  *githubapp.Client
	Bus     *bus.Client
	Readers map[string]Reader
	Now     func() time.Time
	// RawStream selects the read boundary, not the transport for published answers.
	// Receipt recovery defaults to the dedicated copy stream.
	RawStream string
}

func (p *Publisher) now() time.Time {
	if p.Now != nil {
		return p.Now().UTC()
	}
	return time.Now().UTC()
}

// CopyStream names the stream whose positions receipt recovery uses.
func (p *Publisher) CopyStream() string {
	if p.RawStream != "" {
		return p.RawStream
	}
	return cievidence.CopiesStream
}

// Pending is how many messages Dispatch's CI durable (bus.DispatchCIDurable) holds that it has not
// delivered yet, its num_pending, and whether the hub holds the durable: what the repair's cutoff
// reads before a pass (plan D7).
func (p *Publisher) Pending(ctx context.Context) (pending uint64, exists bool, err error) {
	state, err := p.Bus.CIConsumerInfoOn(ctx, p.CopyStream(), bus.DispatchCIDurable)
	if err != nil {
		return 0, false, fmt.Errorf("lanerepair: read %s: %w", bus.DispatchCIDurable, err)
	}
	return state.NumPending, state.Exists, nil
}

var publishWaits = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}

// Read reads o once, its calls to GitHub counted under callerKind (githubrate.WithCaller): it
// mints o's repository's installation token, reads the selected stream's last sequence and epoch
// as the read's boundary (the notification stream if RawStream is unset), and reads o with
// Readers[o.Kind]. It publishes nothing and keeps each answer as GitHub gave it: Publish removes a
// check run's output.text when it publishes it. A
// token GitHub refused to mint answers one Answer of phase contracts.RepairPhaseToken with
// GitHub's status and no body. An error is a read with no answer to publish: no reader for o's
// kind, the stream's info unread, or no answer from GitHub.
func (p *Publisher) Read(ctx context.Context, o Object, callerKind string) (Read, error) {
	stream := p.RawStream
	if stream == "" {
		stream = bus.Stream
	}
	r, _, err := p.readInStream(ctx, o, callerKind, stream, 0, nil, nil)
	return r, err
}

// ReadInEpoch snapshots the copy stream and lets the caller claim a recovery after credentials
// are ready and before its object request. It reports whether that request may have reached GitHub,
// independent of token requests.
func (p *Publisher) ReadInEpoch(ctx context.Context, o Object, callerKind string, epoch int64,
	claim func(uint64) (bool, error)) (Read, bool, error) {
	var until func(uint64) (time.Time, bool, error)
	if claim != nil {
		until = func(boundary uint64) (time.Time, bool, error) {
			claimed, err := claim(boundary)
			return time.Time{}, claimed, err
		}
	}
	return p.readInStream(ctx, o, callerKind, p.CopyStream(), epoch, until, nil)
}

// ReadInEpochWith is ReadInEpoch that reads o with reader rather than Readers[o.Kind], and whose
// claim also answers the moment the claim ends: the object request's deadline, none where it is
// zero. A request the deadline ends before it is sent never reaches GitHub.
func (p *Publisher) ReadInEpochWith(ctx context.Context, o Object, callerKind string, epoch int64,
	claim func(uint64) (time.Time, bool, error), reader Reader) (Read, bool, error) {
	return p.readInStream(ctx, o, callerKind, p.CopyStream(), epoch, claim, reader)
}

func (p *Publisher) readInStream(ctx context.Context, o Object, callerKind, streamName string, epoch int64,
	claim func(uint64) (time.Time, bool, error), reader Reader) (Read, bool, error) {
	if reader == nil {
		reader = p.Readers[o.Kind]
	}
	if reader == nil {
		return Read{}, false, fmt.Errorf("lanerepair: no reader of %s", o.Kind)
	}
	owner, repo, ok := strings.Cut(o.Repo, "/")
	if !ok {
		return Read{}, false, fmt.Errorf("lanerepair: the repository %q is no owner/repo", o.Repo)
	}
	ctx = githubrate.WithCaller(ctx, callerKind)
	token, mintErr := p.GitHub.RepositoryToken(ctx, owner, repo)
	stream, err := p.Bus.CIStreamInfo(ctx, streamName)
	if err != nil {
		return Read{}, false, fmt.Errorf("lanerepair: read the boundary of %s %d of %s: %w", o.Kind, o.ID, o.Repo, err)
	}
	if epoch != 0 && stream.Epoch != epoch {
		return Read{}, false, fmt.Errorf("lanerepair: %s changed before the object read", streamName)
	}
	r := Read{Object: o, Boundary: stream.LastSeq, BoundaryEpoch: stream.Epoch, ReadAt: p.now()}
	if mintErr != nil {
		status, answered := mintStatus(mintErr)
		if claim != nil || !answered {
			return Read{}, false, fmt.Errorf("lanerepair: mint the token of %s: %w", o.Repo, mintErr)
		}
		r.Answers = []Answer{{Kind: o.answerKind(), ID: o.ID, Status: status, Phase: contracts.RepairPhaseToken}}
		return r, false, nil
	}
	var attempt *githubreads.Attempt
	if claim != nil {
		until, claimed, err := claim(stream.LastSeq)
		if err != nil || !claimed {
			return Read{}, false, err
		}
		if !until.IsZero() {
			var cancel context.CancelFunc
			ctx, cancel = context.WithDeadline(ctx, until)
			defer cancel()
		}
		ctx, attempt = githubreads.Begin(ctx, githubreads.Read(callerKind))
	}
	answers, err := reader(ctx, p.GitHub, token, o)
	var sent bool
	if attempt != nil {
		sent, _, _ = attempt.Outcome()
	}
	if err != nil {
		return Read{}, sent, err
	}
	r.Answers = answers
	return r, sent, nil
}

func withoutCheckRunText(answers []Answer, repo string) error {
	for i := range answers {
		if answers[i].Kind != contracts.GithubCheckRun || len(answers[i].Body) == 0 {
			continue
		}
		body, err := withoutOutputText(answers[i].Body)
		if err != nil {
			return fmt.Errorf("lanerepair: check run %d of %s: %w", answers[i].ID, repo, err)
		}
		answers[i].Body = body
	}
	return nil
}

func mintStatus(err error) (int, bool) {
	var status *githubapp.StatusError
	if errors.As(err, &status) {
		return status.Status, true
	}
	if limited, ok := githubapp.AsRateLimit(err); ok && !limited.Held && limited.Status != 0 {
		return limited.Status, true
	}
	if errors.Is(err, githubapp.ErrNoInstallation) {
		return http.StatusNotFound, true
	}
	return 0, false
}

// PublishRead publishes each answer of r on r's repository's repair subject, each under its own
// message id (contracts.RepairMessageID), with f's reason and need on every message, listing_last
// true on a SuiteRuns read's last message alone and f's listing result on that message, and
// answers each message's acknowledgement in r's order. An answer past the hub's payload is
// published with no body and too_large true, and logged at ERROR. Where a publish fails, the
// answers not yet acknowledged are published again in order, under the same ids, which the
// stream's duplicate window keeps to one copy each, up to three more times, 1, 2 and 4 s apart
// (publishWaits); the error after the last is returned with the acknowledgements of the answers
// that were stored.
func (p *Publisher) PublishRead(ctx context.Context, r Read, f Fields) ([]bus.StoredAck, error) {
	owner, repo, _ := strings.Cut(r.Object.Repo, "/")
	return p.Publish(ctx, contracts.GithubCIRepairSubject(owner, repo), r, f)
}

// Repair reads o (Read) and publishes its answers (PublishRead), for a caller that needs nothing
// between the two.
func (p *Publisher) Repair(ctx context.Context, o Object, f Fields, callerKind string) ([]bus.StoredAck, error) {
	r, err := p.Read(ctx, o, callerKind)
	if err != nil {
		return nil, err
	}
	return p.PublishRead(ctx, r, f)
}

// Publish is PublishRead's publish on subject, for a caller that fills r itself: the backfill,
// with the boundary and epoch it read when it started a head, its read time and its answers, so its
// contracts.RepairColdStart answers carry an ordinary read's members. Every check run it publishes
// is without output.text (withoutCheckRunText), whoever read it; r itself is left as it was.
func (p *Publisher) Publish(ctx context.Context, subject string, r Read, f Fields) ([]bus.StoredAck, error) {
	acks, _, err := p.PublishIDs(ctx, subject, r, f)
	return acks, err
}

// PublishIDs is Publish that also answers the message id (contracts.RepairMessageID) of each answer
// it stored, in r's order, as it was published: a too-large answer's id is that of the answer with
// no body. The backfill names them in a head's lane_start_cover answer.
func (p *Publisher) PublishIDs(ctx context.Context, subject string, r Read, f Fields) ([]bus.StoredAck, []string, error) {
	acks, ids, _, err := p.publishInputs(ctx, subject, r, f)
	return acks, ids, err
}

// PublishReadBodiless is PublishRead that also answers, for each answer it stored in r's order,
// whether the hub refused its body as past its payload, so the answer was stored without it.
func (p *Publisher) PublishReadBodiless(ctx context.Context, r Read, f Fields) ([]bool, error) {
	owner, repo, _ := strings.Cut(r.Object.Repo, "/")
	acks, _, inputs, err := p.publishInputs(ctx, contracts.GithubCIRepairSubject(owner, repo), r, f)
	bodiless := make([]bool, len(acks))
	for i := range acks {
		bodiless[i] = inputs[i].TooLarge && !r.Answers[i].TooLarge
	}
	return bodiless, err
}

func (p *Publisher) publishInputs(ctx context.Context, subject string, r Read, f Fields) ([]bus.StoredAck, []string, []contracts.RepairInput, error) {
	inputs, err := p.Prepare(r, f)
	if err != nil {
		return nil, nil, nil, err
	}
	return p.publishPrepared(ctx, subject, r.Object, inputs, nil)
}

// Prepare constructs the sanitized inputs used by the repair publisher, with their read and event identities.
func (p *Publisher) Prepare(r Read, f Fields) ([]contracts.RepairInput, error) {
	r.Answers = slices.Clone(r.Answers)
	if err := withoutCheckRunText(r.Answers, r.Object.Repo); err != nil {
		return nil, err
	}
	return r.inputs(f, newID()), nil
}

// PublishPreparedRead publishes a saved input on its repository's repair subject. If the broker
// refuses its size, storeBodiless commits the bodiless input before the publisher sends it.
func (p *Publisher) PublishPreparedRead(ctx context.Context, in contracts.RepairInput,
	storeBodiless func(contracts.RepairInput) error) (contracts.RepairInput, error) {
	owner, repo, _ := strings.Cut(in.Repo, "/")
	o := Object{Repo: in.Repo, Kind: in.Kind, ID: in.ObjectID}
	_, _, inputs, err := p.publishPrepared(ctx, contracts.GithubCIRepairSubject(owner, repo), o,
		[]contracts.RepairInput{in}, storeBodiless)
	return inputs[0], err
}

func (p *Publisher) publishPrepared(ctx context.Context, subject string, o Object, inputs []contracts.RepairInput,
	storeBodiless func(contracts.RepairInput) error) ([]bus.StoredAck, []string, []contracts.RepairInput, error) {
	acks := make([]bus.StoredAck, len(inputs))
	ids := make([]string, len(inputs))
	next := 0
	for again := 0; ; again++ {
		var err error
		for ; next < len(inputs); next++ {
			if acks[next], err = p.publishOne(ctx, subject, &inputs[next], storeBodiless); err != nil {
				break
			}
			ids[next] = contracts.RepairMessageID(inputs[next])
		}
		if err == nil {
			return acks, ids, inputs, nil
		}
		if again == len(publishWaits) {
			return acks[:next], ids[:next], inputs, fmt.Errorf("lanerepair: publish %d of the %d answers of %s %d of %s: %w",
				len(inputs)-next, len(inputs), o.Kind, o.ID, o.Repo, err)
		}
		timer := time.NewTimer(publishWaits[again])
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return acks[:next], ids[:next], inputs, fmt.Errorf("lanerepair: publish the answers of %s %d of %s: %w", o.Kind, o.ID, o.Repo, errors.Join(err, ctx.Err()))
		}
	}
}

func (p *Publisher) publishOne(ctx context.Context, subject string, in *contracts.RepairInput,
	storeBodiless func(contracts.RepairInput) error) (bus.StoredAck, error) {
	item := contracts.GithubCIRepairEnvelope(*in)
	item.Topic = subject
	ack, err := p.Bus.PublishStoredAck(ctx, item.Topic, item, item.SourceEventID)
	if !errors.Is(err, bus.ErrTooLarge) {
		return ack, err
	}
	slog.Error("dispatch ci repair: an answer past the hub's payload is published with no body",
		"kind", in.Kind, "repo", in.Repo, "object_id", in.ObjectID, "object_name", in.ObjectName,
		"reason", in.Reason, "body_bytes", len(in.Body), "error", err)
	bodiless := *in
	bodiless.TooLarge, bodiless.Body = true, nil
	if storeBodiless != nil {
		if err := storeBodiless(bodiless); err != nil {
			return bus.StoredAck{}, err
		}
	}
	*in = bodiless
	item = contracts.GithubCIRepairEnvelope(*in)
	item.Topic = subject
	return p.Bus.PublishStoredAck(ctx, item.Topic, item, item.SourceEventID)
}
