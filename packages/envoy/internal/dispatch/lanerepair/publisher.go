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
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

// AnswersStream is the stream that keeps the answers a Publisher publishes, and AnswersDurable the
// consumer through which Dispatch's CI intake takes them.
const (
	AnswersStream  = bus.Stream
	AnswersDurable = cievidence.NotificationsDurable
)

// StreamFill is how many bytes a stream holds and the most it may hold, 0 or less where it has no
// limit.
type StreamFill struct{ Bytes, Limit int64 }

// Reached reports whether the stream holds percent of its limit or more. A stream with no limit
// reaches no share of it.
func (f StreamFill) Reached(percent int64) bool {
	return f.Limit > 0 && f.Bytes*100 >= f.Limit*percent
}

// Publisher reads named objects from GitHub with the App client GitHub, each kind by its reader in
// Readers, and publishes the answers on the CI lane through Bus. It is the one Dispatch file that
// reaches the hub for a repair, under its file-local bus allowance.
type Publisher struct {
	GitHub    *githubapp.Client
	Bus       *bus.Client
	Readers   map[string]Reader
	Now       func() time.Time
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

// AnswersPending is how many published answers the intake has not fetched yet: the num_pending of its
// durable (AnswersDurable), 0 where the hub holds none. applied reports that the intake has applied them
// all. It acknowledges an answer after the commit that applies it, so one that the durable has delivered
// and holds unacknowledged can still be open. The row of the answers' position cannot tell: it names the
// last answer as open until the next one is fetched.
func (p *Publisher) AnswersPending(ctx context.Context) (pending uint64, applied bool, err error) {
	state, err := p.Bus.CIConsumerInfoOn(ctx, AnswersStream, AnswersDurable)
	if err != nil {
		return 0, false, fmt.Errorf("lanerepair: read %s: %w", AnswersDurable, err)
	}
	return state.NumPending, state.Exists && state.NumPending == 0 && state.NumAckPending == 0, nil
}

// AnswersFill is how full the stream of the answers is (AnswersStream). At its limit that stream
// refuses every new message, webhooks included.
func (p *Publisher) AnswersFill(ctx context.Context) (StreamFill, error) {
	stream, err := p.Bus.CIStreamInfo(ctx, AnswersStream)
	if err != nil {
		return StreamFill{}, fmt.Errorf("lanerepair: read how full %s is: %w", AnswersStream, err)
	}
	return StreamFill{Bytes: stream.Bytes, Limit: stream.MaxBytes}, nil
}

var publishWaits = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}

// Read reads o once, its calls to GitHub counted under callerKind (githubrate.WithCaller): it
// mints o's repository's installation token, reads the selected stream's last sequence and epoch
// as the read's boundary (the notification stream if RawStream is unset), and reads o with
// Readers[o.Kind]. It publishes nothing and keeps each answer as GitHub gave it: Publish shortens
// it when it publishes it. A complete refusal to mint an installation
// token answers one Answer of phase contracts.RepairPhaseToken with GitHub's status and no
// body. An error is a read with no answer to publish, including a cut-off token refusal.
func (p *Publisher) Read(ctx context.Context, o Object, callerKind string) (Read, error) {
	stream := p.RawStream
	if stream == "" {
		stream = bus.Stream
	}
	r, _, err := p.readInStream(ctx, o, callerKind, stream, 0, nil)
	return r, err
}

// ReadInEpoch snapshots the copy stream and lets the caller claim a recovery after credentials
// are ready and before its object request. It reports whether that request may have reached GitHub,
// independent of token requests: not where the client refused the read's last request before it
// went out (githubreads.Attempt.LastRefused), as a redirect's follow-up it refused, since GitHub then
// answered only a redirect.
func (p *Publisher) ReadInEpoch(ctx context.Context, o Object, callerKind string, epoch int64,
	claim func(boundary uint64, readAt time.Time) (bool, error)) (Read, bool, error) {
	return p.readInStream(ctx, o, callerKind, p.CopyStream(), epoch, claim)
}

func (p *Publisher) readInStream(ctx context.Context, o Object, callerKind, streamName string, epoch int64,
	claim func(boundary uint64, readAt time.Time) (bool, error)) (Read, bool, error) {
	reader := p.Readers[o.Kind]
	if reader == nil {
		return Read{}, false, fmt.Errorf("lanerepair: no reader of %s", o.Kind)
	}
	ctx = githubrate.WithCaller(ctx, callerKind)
	r, token, mintErr, err := p.beginRead(ctx, o, streamName, epoch)
	if err != nil {
		return Read{}, false, err
	}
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
		claimed, err := claim(r.Boundary, r.ReadAt)
		if err != nil || !claimed {
			return Read{}, false, err
		}
		ctx, attempt = githubreads.Begin(ctx, githubreads.Read(callerKind))
	}
	answers, err := reader(ctx, p.GitHub, token, o)
	sent := reachedGitHub(attempt)
	if err != nil {
		return Read{}, sent, err
	}
	r.Answers = answers
	return r, sent, nil
}

// BeginRead begins a read of o that takes several requests: it answers a Read of o with the copy stream's
// boundary and the time, to be filled by the caller, and the token of o's repository.
func (p *Publisher) BeginRead(ctx context.Context, o Object) (Read, string, error) {
	r, token, mintErr, err := p.beginRead(ctx, o, p.CopyStream(), 0)
	if err == nil && mintErr != nil {
		err = fmt.Errorf("lanerepair: mint the token of %s: %w", o.Repo, mintErr)
	}
	return r, token, err
}

func (p *Publisher) beginRead(ctx context.Context, o Object, streamName string, epoch int64) (r Read, token string, mintErr, err error) {
	owner, repo, err := o.OwnerRepo()
	if err != nil {
		return Read{}, "", nil, err
	}
	token, mintErr = p.GitHub.RepositoryToken(ctx, owner, repo)
	stream, err := p.Bus.CIStreamInfo(ctx, streamName)
	if err != nil {
		return Read{}, "", nil, fmt.Errorf("lanerepair: read the boundary of %s %d of %s: %w", o.Kind, o.ID, o.Repo, err)
	}
	if epoch != 0 && stream.Epoch != epoch {
		return Read{}, "", nil, fmt.Errorf("lanerepair: %s changed before the object read", streamName)
	}
	return Read{Object: o, Boundary: stream.LastSeq, BoundaryEpoch: stream.Epoch, ReadAt: p.now()}, token, mintErr, nil
}

func reachedGitHub(attempt *githubreads.Attempt) bool {
	sent, _, _ := attempt.Outcome()
	return sent && !attempt.LastRefused()
}

// ReadGroupInEpoch is ReadInEpoch for several objects of one installation that read asks GitHub for
// together, with the first object's token and one boundary for all. claim answers the objects that it
// claimed, and GitHub is asked for those alone, or for nothing where there are none. Each of them gets
// a Read of its own, in claim's order, with no Answers where GitHub's answer holds nothing of it. An
// error is a request that answered none of them.
func (p *Publisher) ReadGroupInEpoch(ctx context.Context, objects []Object, read GroupReader, callerKind string, epoch int64,
	claim func(boundary uint64, readAt time.Time) ([]Object, error)) ([]Read, bool, error) {
	ctx = githubrate.WithCaller(ctx, callerKind)
	r, token, mintErr, err := p.beginRead(ctx, objects[0], p.CopyStream(), epoch)
	if err != nil {
		return nil, false, err
	}
	if mintErr != nil {
		return nil, false, fmt.Errorf("lanerepair: mint the token of %s: %w", objects[0].Repo, mintErr)
	}
	claimed, err := claim(r.Boundary, r.ReadAt)
	if err != nil || len(claimed) == 0 {
		return nil, false, err
	}
	ctx, attempt := githubreads.Begin(ctx, githubreads.Read(callerKind))
	answers, err := read(ctx, p.GitHub, token, claimed)
	sent := reachedGitHub(attempt)
	if err != nil {
		return nil, sent, err
	}
	if len(answers) != len(claimed) {
		return nil, sent, fmt.Errorf("lanerepair: a read of %d objects answers %d", len(claimed), len(answers))
	}
	reads := make([]Read, len(claimed))
	for i, o := range claimed {
		reads[i] = r
		reads[i].Object, reads[i].Answers = o, answers[i]
	}
	return reads, sent, nil
}

func mintStatus(err error) (int, bool) {
	var status *githubapp.StatusError
	if errors.As(err, &status) {
		return status.Status, true
	}
	if limited, ok := githubapp.AsRateLimit(err); ok && !limited.Held && !limited.Incomplete && limited.Status != 0 {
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
// contracts.RepairColdStart answers carry an ordinary read's members. Every answer it publishes is
// short (Prepare), whoever read it; r itself is left as it was.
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
	return p.PublishInputs(ctx, subject, inputs)
}

// Prepare answers the messages PublishIDs publishes for r with f, without publishing them. Each body
// holds only the members of GitHub's object that a reader of the answers takes, Dispatch's CI record
// or the listener, and a check run's title and summary at most cievidence.OutputRunes characters
// together. The body of a kind that is no object of GitHub's stays whole. Each answer's message id is
// fixed by r's read time (contracts.RepairMessageID), so a later PublishInputs of the same inputs stores no
// second copy of an answer the stream still remembers. r itself is left as it was.
func (p *Publisher) Prepare(r Read, f Fields) ([]contracts.RepairInput, error) {
	inputs := r.inputs(f, newID())
	for i := range inputs {
		short, err := shortBody(inputs[i].Kind, inputs[i].Body)
		if err != nil {
			return nil, fmt.Errorf("lanerepair: %s %d of %s: %w", inputs[i].Kind, inputs[i].ObjectID, inputs[i].Repo, err)
		}
		inputs[i].Body = short
	}
	return inputs, nil
}

// PublishInputs publishes inputs, as Prepare answered them, on subject in their order, each under
// its own message id, and answers each stored answer's acknowledgement and id, as PublishIDs does:
// where a publish fails, the answers not yet acknowledged are published again in order, up to three
// more times, 1, 2 and 4 s apart (publishWaits). inputs itself is left as it was.
func (p *Publisher) PublishInputs(ctx context.Context, subject string, inputs []contracts.RepairInput) ([]bus.StoredAck, []string, error) {
	inputs = slices.Clone(inputs)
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
		if again == len(publishWaits) {
			return acks[:next], ids[:next], fmt.Errorf("lanerepair: publish %d of the %d answers of %s %d of %s: %w",
				len(inputs)-next, len(inputs), in.Kind, in.ObjectID, in.Repo, err)
		}
		if ended := clock.Real().Sleep(ctx, publishWaits[again]); ended != nil {
			return acks[:next], ids[:next], fmt.Errorf("lanerepair: publish the answers of %s %d of %s: %w", in.Kind, in.ObjectID, in.Repo, errors.Join(err, ended))
		}
	}
}

// StoredBytes is what the message of in on subject adds to the stream's size, its subject and headers
// included.
func StoredBytes(subject string, in contracts.RepairInput) (int, error) {
	item := contracts.GithubCIRepairEnvelope(in)
	item.Topic = subject
	return bus.StoredEnvelopeBytes(subject, item, item.SourceEventID)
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
