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

var publishWaits = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}

// ReadInEpoch snapshots the copy stream and lets the caller claim a recovery after credentials
// are ready and before its object request. It reports whether that request may have reached GitHub,
// independent of token requests.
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
	stream, err := p.Bus.CIStreamInfo(ctx, p.CopyStream())
	if err != nil {
		return Read{}, false, fmt.Errorf("lanerepair: read the boundary of %s %d of %s: %w", o.Kind, o.ID, o.Repo, err)
	}
	if stream.Epoch != epoch {
		return Read{}, false, fmt.Errorf("lanerepair: %s changed before the object read", p.CopyStream())
	}
	if mintErr != nil {
		return Read{}, false, fmt.Errorf("lanerepair: mint the token of %s: %w", o.Repo, mintErr)
	}
	r := Read{Object: o, Boundary: stream.LastSeq, BoundaryEpoch: stream.Epoch, ReadAt: p.now()}
	claimed, err := claim(stream.LastSeq)
	if err != nil || !claimed {
		return Read{}, false, err
	}
	ctx, attempt := githubreads.Begin(ctx, githubreads.Read(callerKind))
	answers, err := reader(ctx, p.GitHub, token, o)
	sent, _, _ := attempt.Outcome()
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
		if ended := clock.Real().Sleep(ctx, publishWaits[again]); ended != nil {
			return acks[:next], ids[:next], fmt.Errorf("lanerepair: publish the answers of %s %d of %s: %w", r.Object.Kind, r.Object.ID, r.Object.Repo, errors.Join(err, ended))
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
