package mergebotgithub

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const MainRecordWorkflow = ".github/workflows/ci-main-record.yaml"

// RecordPublication binds one main-record artifact to its producer's GitHub
// facts. The caller lists every page and supplies the producer's head repository,
// not the repository containing the workflow run (which can run fork code).
type RecordPublication struct {
	ID                                           int64
	CreatedAt                                    time.Time
	Workflow, Branch, HeadRepository, Conclusion string
	Expired                                      bool
}

// SelectMainRecord selects afresh on every call. A nonzero asOf excludes later
// uploads, for historical goal readings. load reads exactly main-record.json;
// callers may cache immutable decoded bytes by artifact id, never eligibility.
func SelectMainRecord(ctx context.Context, repo string, publications []RecordPublication, asOf time.Time, load func(context.Context, RecordPublication) ([]byte, error)) (MainRecord, error) {
	candidates := make([]RecordPublication, 0, len(publications))
	for _, p := range publications {
		if p.Workflow != MainRecordWorkflow || p.Branch != "main" || p.HeadRepository != repo {
			continue
		}
		if !asOf.IsZero() && p.CreatedAt.After(asOf) {
			continue
		}
		if p.ID <= 0 || p.CreatedAt.IsZero() {
			return MainRecord{}, errors.New("main record publication has no id or upload time")
		}
		candidates = append(candidates, p)
	}
	slices.SortFunc(candidates, func(a, b RecordPublication) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		if a.ID > b.ID {
			return -1
		}
		if a.ID < b.ID {
			return 1
		}
		return 0
	})
	var selected MainRecord
	var highest RecordPublication
	for _, p := range candidates {
		if highest.ID != 0 && p.CreatedAt.Before(selected.ReadThrough) {
			break
		}
		if p.Expired {
			return MainRecord{}, fmt.Errorf("main record artifact %d is expired", p.ID)
		}
		data, err := load(ctx, p)
		if err != nil {
			return MainRecord{}, fmt.Errorf("read main record artifact %d: %w", p.ID, err)
		}
		r, err := DecodeMainRecord(data)
		if err != nil {
			return MainRecord{}, err
		}
		if r.ReadThrough.After(p.CreatedAt) {
			return MainRecord{}, errors.New("main record cutoff is after its upload")
		}
		if highest.ID == 0 || r.ReadThrough.After(selected.ReadThrough) || (r.ReadThrough.Equal(selected.ReadThrough) && p.ID > highest.ID) {
			selected, highest = r, p
		}
	}
	if highest.ID == 0 {
		return MainRecord{}, errors.New("no main record publication")
	}
	if highest.Conclusion != "success" {
		return MainRecord{}, errors.New("main record producer did not succeed")
	}
	if err := selected.validate(repo); err != nil {
		return MainRecord{}, err
	}
	return selected, nil
}

var ErrRetryRecordOff = errors.New("retry record is off")

// NoRetryRecord is the default: it neither reads a publication nor admits a retry.
type NoRetryRecord struct{}

func (NoRetryRecord) Confirmed(context.Context, string, string, string, int64, time.Time) (bool, error) {
	return false, ErrRetryRecordOff
}

type recordArtifactKey struct {
	repo string
	id   int64
}
type FlakyRecord struct {
	reads Reads
	mu    sync.Mutex
	bytes map[recordArtifactKey][]byte
}

var _ mergebot.FlakyRecord = (*FlakyRecord)(nil)

func NewFlakyRecord(client *githubapp.Client) *FlakyRecord {
	return &FlakyRecord{reads: New(client), bytes: map[recordArtifactKey][]byte{}}
}

// FlakyRecordFor keeps the live reader inactive unless explicitly enabled.
func FlakyRecordFor(mode string, client *githubapp.Client) mergebot.FlakyRecord {
	if mode == "on" {
		return NewFlakyRecord(client)
	}
	return NoRetryRecord{}
}

func (f *FlakyRecord) Confirmed(ctx context.Context, repo, target, key string, failureRun int64, failedAt time.Time) (bool, error) {
	if failureRun <= 0 || failedAt.IsZero() || !lowerHex(key, 64) {
		return false, errors.New("retry has no original run, start or complete key")
	}
	r, err := f.Read(ctx, repo, time.Time{})
	if err != nil {
		return false, err
	}
	return r.Confirmed(repo, target, key, failureRun, failedAt)
}

// Read lists and binds every publication afresh. Only immutable artifact bytes,
// never selection or retry eligibility, survive the call.
func (f *FlakyRecord) Read(ctx context.Context, repo string, asOf time.Time) (MainRecord, error) {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return MainRecord{}, err
	}
	ctx = githubrate.WithCaller(ctx, mergebot.GitHubCaller)
	artifacts, err := delivery.ListMainRecordArtifacts(ctx, f.reads.clock, f.reads.client, owner, name)
	if err != nil {
		return MainRecord{}, err
	}
	var publications []RecordPublication
	byID := map[int64]delivery.FetchedArtifact{}
	for _, a := range artifacts {
		if a.Name != "main-record" || (!asOf.IsZero() && a.CreatedAt.After(asOf)) {
			continue
		}
		producer, err := delivery.FetchRecordProducer(ctx, f.reads.clock, f.reads.client, owner, name, a.RunID)
		if err != nil {
			return MainRecord{}, err
		}
		publications = append(publications, RecordPublication{ID: a.ID, CreatedAt: a.CreatedAt, Workflow: producer.Workflow, Branch: producer.Branch, HeadRepository: producer.HeadRepository, Conclusion: producer.Conclusion, Expired: a.Expired})
		byID[a.ID] = a.FetchedArtifact
	}
	return SelectMainRecord(ctx, repo, publications, asOf, func(ctx context.Context, p RecordPublication) ([]byte, error) {
		key := recordArtifactKey{repo, p.ID}
		f.mu.Lock()
		data, held := f.bytes[key]
		f.mu.Unlock()
		if held {
			return data, nil
		}
		data, err := delivery.ReadArtifactFile(ctx, f.reads.clock, f.reads.client, owner, name, byID[p.ID], "main-record.json", FailedTargetsLimit)
		if err != nil {
			return nil, err
		}
		f.mu.Lock()
		f.bytes[key] = data
		f.mu.Unlock()
		return data, nil
	})
}
