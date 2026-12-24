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

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

type Publisher struct {
	GitHub  *githubapp.Client
	Bus     *bus.Client
	Readers map[string]Reader
	Now     func() time.Time
}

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
		gone, err := p.Bus.NotificationSequenceMissing(ctx, seq)
		if err != nil {
			return nil, 0, err
		}
		if gone {
			missing[seq] = true
		}
	}
	end, err := p.Bus.NotificationStreamInfo(ctx)
	if err != nil || end.Epoch != epoch {
		return nil, 0, err
	}
	return missing, end.LastSeq, nil
}

var publishWaits = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}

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

func (p *Publisher) PublishRead(ctx context.Context, r Read, f Fields) ([]bus.StoredAck, error) {
	owner, repo, _ := strings.Cut(r.Object.Repo, "/")
	return p.Publish(ctx, contracts.GithubCIRepairSubject(owner, repo), r, f)
}

func (p *Publisher) Repair(ctx context.Context, o Object, f Fields, callerKind string) ([]bus.StoredAck, error) {
	r, err := p.Read(ctx, o, callerKind)
	if err != nil {
		return nil, err
	}
	return p.PublishRead(ctx, r, f)
}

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
