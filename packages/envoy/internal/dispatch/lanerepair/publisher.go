//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package lanerepair

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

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
	inputs, err := p.Prepare(r, f)
	if err != nil {
		return nil, nil, err
	}
	return p.publishPrepared(ctx, subject, inputs)
}

// Prepare answers the messages PublishIDs publishes for r with f, without publishing them: each
// check run without output.text (withoutCheckRunText), and each answer's message id fixed by r's
// read time (contracts.RepairMessageID), so a later PublishInputsBodiless of the same inputs stores
// no second copy of an answer the stream still remembers. r itself is left as it was.
func (p *Publisher) Prepare(r Read, f Fields) ([]contracts.RepairInput, error) {
	r.Answers = slices.Clone(r.Answers)
	if err := withoutCheckRunText(r.Answers, r.Object.Repo); err != nil {
		return nil, err
	}
	return r.inputs(f, newID()), nil
}

// PublishInputsBodiless publishes inputs, as Prepare answered them, on subject in their order, as
// PublishIDs does, and answers, for each answer it stored in inputs' order, whether the hub holds it
// without its body, as past its payload. Where the stream already held the message id, as when an
// earlier publish of the same inputs stored it, the answer is what the stream holds (storedTooLarge):
// that copy may hold the body where this publish had none, or the reverse. inputs itself is left as
// it was.
func (p *Publisher) PublishInputsBodiless(ctx context.Context, subject string, inputs []contracts.RepairInput) ([]bool, error) {
	published := slices.Clone(inputs)
	acks, _, err := p.publishPrepared(ctx, subject, published)
	bodiless := make([]bool, len(acks))
	for i, ack := range acks {
		tooLarge := published[i].TooLarge
		if ack.Duplicate {
			kept, readErr := p.storedTooLarge(ctx, subject, ack.Sequence, tooLarge)
			if readErr != nil {
				return bodiless[:i], errors.Join(err, readErr)
			}
			tooLarge = kept
		}
		bodiless[i] = tooLarge && !inputs[i].TooLarge
	}
	return bodiless, err
}

// storedTooLarge answers whether the repair answer the stream holds at seq on subject was stored
// without its body. Where the stream no longer holds it, it answers published, what the publish that
// got the duplicate acknowledgement sent, and logs that it could not read the copy.
func (p *Publisher) storedTooLarge(ctx context.Context, subject string, seq uint64, published bool) (bool, error) {
	msg, err := p.Bus.NextStoredMessage(ctx, subject, seq)
	if errors.Is(err, nats.ErrMsgNotFound) || err == nil && msg.Sequence != seq {
		slog.Warn("dispatch ci repair: the stream no longer holds the copy a duplicate publish names; its body is taken as published",
			"subject", subject, "seq", seq, "too_large", published)
		return published, nil
	}
	if err != nil {
		return false, fmt.Errorf("lanerepair: read the stored copy %d on %s: %w", seq, subject, err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(msg.Data, &item); err != nil {
		return false, fmt.Errorf("lanerepair: decode the stored copy %d on %s: %w", seq, subject, err)
	}
	answer, err := contracts.DecodeCIRepair([]byte(item.Payload))
	if err != nil {
		return false, fmt.Errorf("lanerepair: decode the repair of the stored copy %d on %s: %w", seq, subject, err)
	}
	return answer.TooLarge, nil
}

// publishPrepared publishes inputs on subject in their order and marks each one the hub stored
// without its body (publishOne) in inputs itself.
func (p *Publisher) publishPrepared(ctx context.Context, subject string, inputs []contracts.RepairInput) ([]bus.StoredAck, []string, error) {
	acks := make([]bus.StoredAck, len(inputs))
	ids := make([]string, len(inputs))
	next := 0
	for again := 0; ; again++ {
		var err error
		for ; next < len(inputs); next++ {
			if acks[next], err = p.publishOne(ctx, subject, &inputs[next]); err != nil {
				break
			}
			ids[next] = contracts.RepairMessageID(inputs[next])
		}
		if err == nil {
			return acks, ids, nil
		}
		in := inputs[next]
		// Under a lease (bus.WithLockHeld) a call that lost the connection ends the caller's pass at
		// once: a retry would hold the lease for the waits.
		if again == len(publishWaits) || errors.Is(err, bus.ErrRequestLostWithConnection) && bus.LockHeld(ctx) {
			return acks[:next], ids[:next], fmt.Errorf("lanerepair: publish %d of the %d answers of %s %d of %s: %w",
				len(inputs)-next, len(inputs), in.Kind, in.ObjectID, in.Repo, err)
		}
		timer := time.NewTimer(publishWaits[again])
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return acks[:next], ids[:next], fmt.Errorf("lanerepair: publish the answers of %s %d of %s: %w", in.Kind, in.ObjectID, in.Repo, errors.Join(err, ctx.Err()))
		}
	}
}

func (p *Publisher) publishOne(ctx context.Context, subject string, in *contracts.RepairInput) (bus.StoredAck, error) {
	item := contracts.GithubCIRepairEnvelope(*in)
	item.Topic = subject
	ack, err := p.Bus.PublishStoredAck(ctx, item.Topic, item, item.SourceEventID)
	if !errors.Is(err, bus.ErrTooLarge) {
		return ack, err
	}
	slog.Error("dispatch ci repair: an answer past the hub's payload is published with no body",
		"kind", in.Kind, "repo", in.Repo, "object_id", in.ObjectID, "object_name", in.ObjectName,
		"reason", in.Reason, "body_bytes", len(in.Body), "error", err)
	in.TooLarge, in.Body = true, nil
	item = contracts.GithubCIRepairEnvelope(*in)
	item.Topic = subject
	return p.Bus.PublishStoredAck(ctx, item.Topic, item, item.SourceEventID)
}
