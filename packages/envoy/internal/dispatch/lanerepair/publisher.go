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

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

// Publisher reads named objects from GitHub with the App client GitHub, each kind by its reader in
// Readers, and publishes the answers on the CI lane through Bus. It is the one Dispatch file that
// reaches the hub for a repair (the bus exclusion of .golangci-boundaries.yml names it). Now is the
// clock a read's time is taken from; nil is the system's.
type Publisher struct {
	GitHub  *githubapp.Client
	Bus     *bus.Client
	Readers map[string]Reader
	Now     func() time.Time
}

// now is the read time of a read begun at this moment, in UTC.
func (p *Publisher) now() time.Time {
	if p.Now != nil {
		return p.Now().UTC()
	}
	return time.Now().UTC()
}

// Pending is how many messages Dispatch's CI durable (bus.DispatchCIDurable) holds that it has not
// delivered yet, its num_pending, and whether the hub holds the durable: what the repair's cutoff
// reads before a pass (plan D7).
func (p *Publisher) Pending(ctx context.Context) (pending uint64, exists bool, err error) {
	state, err := p.Bus.CIConsumerInfo(ctx, bus.DispatchCIDurable)
	if err != nil {
		return 0, false, fmt.Errorf("lanerepair: read %s: %w", bus.DispatchCIDurable, err)
	}
	return state.NumPending, state.Exists, nil
}

// MissingCopies checks exact sequence numbers only in the receipt's stream incarnation.
func (p *Publisher) MissingCopies(ctx context.Context, epoch int64, seqs []uint64) (map[uint64]bool, uint64, error) {
	start, err := p.Bus.NotificationStreamInfo(ctx)
	if err != nil || start.Epoch != epoch {
		return nil, 0, err
	}
	missing := make(map[uint64]bool)
	for _, seq := range seqs {
		if seq > start.LastSeq {
			continue
		}
		_, err := p.Bus.JS().GetMsg(bus.Stream, seq, nats.Context(ctx))
		switch {
		case errors.Is(err, nats.ErrMsgNotFound):
			missing[seq] = true
		case err != nil:
			return nil, 0, err
		}
	}
	end, err := p.Bus.NotificationStreamInfo(ctx)
	if err != nil || end.Epoch != epoch {
		return nil, 0, err
	}
	return missing, end.LastSeq, nil
}

// publishWaits are the waits before each publish of PublishRead after its first: the answers not
// yet acknowledged go again, under their own ids, up to three more times, 1, 2 and 4 s apart.
var publishWaits = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}

// Read reads o once, its calls to GitHub counted under callerKind (githubrate.WithCaller): it
// mints o's repository's installation token, reads the notification stream's last sequence and epoch
// as the read's boundary, and reads o with Readers[o.Kind]. It publishes nothing, and keeps each
// answer as GitHub gave it: Publish removes a check run's output.text when it publishes it. A
// token GitHub refused to mint answers one Answer of phase contracts.RepairPhaseToken with
// GitHub's status and no body. An error is a read with no answer to publish: no reader for o's
// kind, the stream's info unread, or no answer from GitHub.
func (p *Publisher) Read(ctx context.Context, o Object, callerKind string) (Read, error) {
	r, _, err := p.ReadInEpoch(ctx, o, callerKind, 0, nil)
	return r, err
}

// ReadInEpoch lets the caller claim a recovery after credentials are ready and before its object
// request. It reports whether that request may have reached GitHub, independent of token requests.
func (p *Publisher) ReadInEpoch(ctx context.Context, o Object, callerKind string, epoch int64,
	claim func(uint64) (bool, error)) (Read, bool, error) {
	reader, ok := p.Readers[o.Kind]
	if !ok {
		return Read{}, false, fmt.Errorf("lanerepair: no reader of %s", o.Kind)
	}
	owner, repo, ok := strings.Cut(o.Repo, "/")
	if !ok {
		return Read{}, false, fmt.Errorf("lanerepair: the repository %q is no owner/repo", o.Repo)
	}
	ctx = githubrate.WithCaller(ctx, callerKind)
	token, mintErr := p.GitHub.RepositoryToken(ctx, owner, repo)
	stream, err := p.Bus.NotificationStreamInfo(ctx)
	if err != nil {
		return Read{}, false, fmt.Errorf("lanerepair: read the boundary of %s %d of %s: %w", o.Kind, o.ID, o.Repo, err)
	}
	if epoch != 0 && stream.Epoch != epoch {
		return Read{}, false, fmt.Errorf("lanerepair: notification stream changed before the object read")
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
		claimed, err := claim(stream.LastSeq)
		if err != nil || !claimed {
			return Read{}, false, err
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

// withoutCheckRunText removes output.text from each check run of answers that carries a body
// (withoutOutputText), in place: no reader of the record keeps it (plan D8), and without it an
// answer fits the hub's payload. An answer that is no JSON object is an error, which names repo.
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

// mintStatus is the HTTP status GitHub answered a token mint it refused with, and false where the
// mint got no answer from GitHub (a transport failure, or a rate limit the client holds), which
// is no read to record.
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
	r.Answers = slices.Clone(r.Answers)
	if err := withoutCheckRunText(r.Answers, r.Object.Repo); err != nil {
		return nil, nil, err
	}
	inputs := r.inputs(f, newID())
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
		if again == len(publishWaits) {
			return acks[:next], ids[:next], fmt.Errorf("lanerepair: publish %d of the %d answers of %s %d of %s: %w",
				len(inputs)-next, len(inputs), r.Object.Kind, r.Object.ID, r.Object.Repo, err)
		}
		timer := time.NewTimer(publishWaits[again])
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return acks[:next], ids[:next], fmt.Errorf("lanerepair: publish the answers of %s %d of %s: %w", r.Object.Kind, r.Object.ID, r.Object.Repo, errors.Join(err, ctx.Err()))
		}
	}
}

// publishOne publishes in on subject once, and where its envelope is past the hub's payload
// (bus.ErrTooLarge), logs it at ERROR, marks in too large with no body, so a publish again sends
// that, and publishes it so.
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
