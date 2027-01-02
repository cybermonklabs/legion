package lanerepair

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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
	publisherHooks

	GitHub  *githubapp.Client
	Bus     *bus.Client
	Readers map[string]Reader
	// Room, where it is given, is asked before each attempt to publish one message, a repeat included,
	// and ended takes how that attempt ended. Room's own error ends the publishing.
	Room func(context.Context) (ended func(error), err error)
}

func (p *Publisher) now() time.Time { return p.aroundNow(time.Now()).UTC() }

// CopyStream names the stream whose positions receipt recovery uses.
func (p *Publisher) CopyStream() string {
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

// LeaderStreamInfo is the state of stream as its leader names it. A server that sees no leader answers from
// its own copy, which can lack the newest messages or belong to a stream that was deleted and made again
// since. A lost range that ended on such an answer would never start again, and a read of a whole commit
// would count although its answers have an old position. So the answer is refused with bus.ErrNotFromLeader.
func (p *Publisher) LeaderStreamInfo(ctx context.Context, stream string) (bus.NotificationStreamState, error) {
	state, err := p.Bus.CIStreamInfo(ctx, stream)
	if err == nil && !state.FromLeader {
		err = bus.ErrNotFromLeader
	}
	if err != nil {
		return bus.NotificationStreamState{}, fmt.Errorf("read stream %s: %w", stream, err)
	}
	return state, nil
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

// Read reads o once, its calls to GitHub counted under callerKind (githubrate.WithCaller), with the
// copy stream's position just before the object request as the read's boundary, whatever that stream's
// epoch. It publishes nothing. An error is a read with no answer to publish, a refused installation
// token included.
func (p *Publisher) Read(ctx context.Context, o Object, callerKind string) (Read, error) {
	reader, err := p.reader(o.Kind)
	if err != nil {
		return Read{}, err
	}
	ctx = githubrate.WithCaller(ctx, callerKind)
	r, token, err := p.beginRead(ctx, o)
	if err != nil {
		return Read{}, err
	}
	if r.Answers, err = reader(ctx, p.GitHub, token, o); err != nil {
		return Read{}, err
	}
	return r, nil
}

// ReadInEpoch snapshots the copy stream and lets the caller claim a recovery after credentials
// are ready and before its object request. It reports whether that request may have reached GitHub,
// independent of token requests: not where the client refused the read's last request before it
// went out (githubreads.Attempt.LastRefused), as a redirect's follow-up it refused, since GitHub then
// answered only a redirect.
func (p *Publisher) ReadInEpoch(ctx context.Context, o Object, callerKind string, epoch int64,
	claim func(uint64) (bool, error)) (Read, bool, error) {
	reader, err := p.reader(o.Kind)
	if err != nil {
		return Read{}, false, err
	}
	ctx = githubrate.WithCaller(ctx, callerKind)
	r, token, err := p.beginReadInEpoch(ctx, o, epoch)
	if err != nil {
		return Read{}, false, err
	}
	claimed, err := claim(r.Boundary)
	if err != nil || !claimed {
		return Read{}, false, err
	}
	ctx, attempt := githubreads.Begin(ctx, githubreads.Read(callerKind))
	answers, err := reader(ctx, p.GitHub, token, o)
	sent := reachedGitHub(attempt)
	if err != nil {
		return Read{}, sent, err
	}
	r.Answers = answers
	return r, sent, nil
}

func (p *Publisher) reader(kind string) (Reader, error) {
	reader, ok := p.Readers[kind]
	if !ok {
		return nil, fmt.Errorf("lanerepair: no reader of %s", kind)
	}
	return reader, nil
}

// BeginRead begins a read of o that takes several requests: it answers a Read of o with the copy stream's
// boundary and the time, to be filled by the caller, and the token of o's repository.
func (p *Publisher) BeginRead(ctx context.Context, o Object) (Read, string, error) {
	return p.beginRead(ctx, o)
}

func (p *Publisher) beginRead(ctx context.Context, o Object) (r Read, token string, err error) {
	owner, repo, err := o.OwnerRepo()
	if err != nil {
		return Read{}, "", err
	}
	token, mintErr := p.GitHub.RepositoryToken(ctx, owner, repo)
	stream, err := p.LeaderStreamInfo(ctx, p.CopyStream())
	if err != nil {
		return Read{}, "", fmt.Errorf("lanerepair: read the boundary of %s %d of %s: %w", o.Kind, o.ID, o.Repo, err)
	}
	if mintErr != nil {
		return Read{}, "", fmt.Errorf("lanerepair: mint the token of %s: %w", o.Repo, mintErr)
	}
	return Read{Object: o, Boundary: stream.LastSeq, BoundaryEpoch: stream.Epoch, ReadAt: p.now()}, token, nil
}

func (p *Publisher) beginReadInEpoch(ctx context.Context, o Object, epoch int64) (r Read, token string, err error) {
	r, token, err = p.beginRead(ctx, o)
	if err == nil && r.BoundaryEpoch != epoch {
		err = fmt.Errorf("lanerepair: %s changed before the object read", p.CopyStream())
	}
	return r, token, err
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
	claim func(uint64) ([]Object, error)) ([]Read, bool, error) {
	ctx = githubrate.WithCaller(ctx, callerKind)
	r, token, err := p.beginReadInEpoch(ctx, objects[0], epoch)
	if err != nil {
		return nil, false, err
	}
	claimed, err := claim(r.Boundary)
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

// PublishRead publishes each answer of r on r's repository's repair subject, each under its own
// message id (contracts.RepairMessageID), with f's reason and need on every message, listing_last
// true on a SuiteRuns read's last message alone and f's listing result on that message, and
// answers each message's acknowledgement in r's order. An answer past the hub's payload is
// published with no body and too_large true, and logged at ERROR. Where the publish of an answer
// fails, that answer is published again before the next one, under the same id, which the stream's
// duplicate window keeps to one copy, up to three more times for each answer, 1, 2 and 4 s apart
// (publishWaits); the error after the last is returned with the acknowledgements of the answers
// that were stored.
func (p *Publisher) PublishRead(ctx context.Context, r Read, f Fields) ([]bus.StoredAck, error) {
	owner, repo, _ := strings.Cut(r.Object.Repo, "/")
	return p.Publish(ctx, contracts.GithubCIRepairSubject(owner, repo), r, f)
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
// where the publish of an answer fails, that answer is published again before the next one, up to three
// more times for each answer, 1, 2 and 4 s apart (publishWaits). inputs itself is left as it was.
func (p *Publisher) PublishInputs(ctx context.Context, subject string, inputs []contracts.RepairInput) ([]bus.StoredAck, []string, error) {
	inputs = slices.Clone(inputs)
	acks := make([]bus.StoredAck, len(inputs))
	ids := make([]string, len(inputs))
	for next, again := 0, 0; next < len(inputs); {
		var err error
		ended := func(error) {}
		if p.Room != nil {
			if ended, err = p.Room(ctx); err != nil {
				return acks[:next], ids[:next], err
			}
		}
		acks[next], err = p.publishOne(ctx, subject, &inputs[next])
		ended(err)
		in := inputs[next]
		if err == nil {
			ids[next] = contracts.RepairMessageID(in)
			next, again = next+1, 0
			continue
		}
		if again == len(publishWaits) {
			return acks[:next], ids[:next], fmt.Errorf("lanerepair: publish %d of the %d answers of %s %d of %s: %w",
				len(inputs)-next, len(inputs), in.Kind, in.ObjectID, in.Repo, err)
		}
		if ended := clock.Real().Sleep(ctx, publishWaits[again]); ended != nil {
			return acks[:next], ids[:next], fmt.Errorf("lanerepair: publish the answers of %s %d of %s: %w", in.Kind, in.ObjectID, in.Repo, errors.Join(err, ended))
		}
		again++
	}
	return acks, ids, nil
}

// StoredBytes is what the message of in on subject adds to the stream's size, its subject and headers
// included.
func (p *Publisher) StoredBytes(subject string, in contracts.RepairInput) (int, error) {
	item := contracts.GithubCIRepairEnvelope(in)
	item.Topic = subject
	return p.Bus.StoredEnvelopeBytes(subject, item, item.SourceEventID)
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

// PublishBuildTargetReports stores every segment on the CI repair subject before accepting the run.
func (p *Publisher) PublishBuildTargetReports(ctx context.Context, repo, run, commit string, body []byte) error {
	const size = contracts.BuildTargetReportChunkBytes
	count := (len(body) + size - 1) / size
	if count == 0 || count > contracts.MaxBuildTargetReportChunks {
		return fmt.Errorf("target reports for build run %s have %d bytes, outside the CI batch bound", run, len(body))
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(body))
	for index := range count {
		data := body[index*size : min((index+1)*size, len(body))]
		chunk := contracts.BuildTargetReportChunk{Run: run, Digest: digest, Index: index, Count: count, Data: data}
		raw, err := json.Marshal(chunk)
		if err != nil {
			return err
		}
		item := contracts.GithubCIRepairEnvelope(contracts.RepairInput{
			Kind: contracts.BuildTargetReportsKind, Repo: repo, HeadSHA: commit,
			Reason: contracts.RepairColdStart, Body: raw, EventID: newID(),
		})
		item.SourceEventID = chunk.MessageID(repo)
		item.DedupeKey = item.SourceEventID
		if _, err := p.Bus.PublishStoredAck(ctx, item.Topic, item, item.SourceEventID); err != nil {
			return fmt.Errorf("store target reports for build run %s, segment %d of %d: %w", run, index+1, count, err)
		}
	}
	return nil
}
