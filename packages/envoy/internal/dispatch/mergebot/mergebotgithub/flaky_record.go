package mergebotgithub

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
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

// producedMainRecord is whether p came from the main-record workflow on main of repo itself.
func (p RecordPublication) producedMainRecord(repo string) bool {
	return p.Workflow == MainRecordWorkflow && p.Branch == "main" && p.HeadRepository == repo
}

// SelectMainRecord selects afresh on every call. A nonzero asOf excludes later
// uploads, for historical goal readings. load reads exactly main-record.json;
// callers may cache immutable decoded bytes by artifact id, never eligibility.
func SelectMainRecord(ctx context.Context, repo string, publications []RecordPublication, asOf time.Time, load func(context.Context, RecordPublication) ([]byte, error)) (MainRecord, error) {
	candidates := make([]RecordPublication, 0, len(publications))
	for _, p := range publications {
		if !p.producedMainRecord(repo) {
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
	return selectMainRecord(ctx, repo, candidates, nil, load)
}

func selectMainRecord(ctx context.Context, repo string, candidates []RecordPublication, bind func(context.Context, RecordPublication) (RecordPublication, error), load func(context.Context, RecordPublication) ([]byte, error)) (MainRecord, error) {
	slices.SortFunc(candidates, func(a, b RecordPublication) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return cmp.Compare(b.ID, a.ID)
	})
	var selected MainRecord
	var highest RecordPublication
	for _, p := range candidates {
		if highest.ID != 0 && p.CreatedAt.Before(selected.ReadThrough) {
			break
		}
		if bind != nil {
			bound, err := bind(ctx, p)
			if err != nil {
				return MainRecord{}, err
			}
			p = bound
			if !p.producedMainRecord(repo) {
				continue
			}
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
	if cievidence.Conclusion(highest.Conclusion).Class() != cievidence.ClassPass {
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

// mainRecordBytesCacheLimit bounds immutable record bytes retained across lookups.
const mainRecordBytesCacheLimit = 16 << 20

type FlakyRecord struct {
	reads    Reads
	mu       sync.Mutex
	bytes    map[recordArtifactKey][]byte
	byteSize int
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

// Read lists publications afresh and binds producer facts only within the cutoff walk.
// Only bounded immutable artifact bytes, never retry eligibility, survive the call.
func (f *FlakyRecord) Read(ctx context.Context, repo string, asOf time.Time) (MainRecord, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return MainRecord{}, err
	}
	artifacts, err := delivery.ListMainRecordArtifacts(ctx, f.reads.clock, f.reads.client, owner, name)
	if err != nil {
		return MainRecord{}, err
	}
	publications := make([]RecordPublication, 0, len(artifacts))
	byID := make(map[int64]delivery.FetchedArtifact, len(artifacts))
	for _, a := range artifacts {
		if a.Name != "main-record" || (!asOf.IsZero() && a.CreatedAt.After(asOf)) {
			continue
		}
		if a.ID <= 0 || a.CreatedAt.IsZero() {
			return MainRecord{}, errors.New("main record publication has no id or upload time")
		}
		publications = append(publications, RecordPublication{ID: a.ID, CreatedAt: a.CreatedAt, Expired: a.Expired})
		byID[a.ID] = a.FetchedArtifact
	}
	// A producer can publish several artifacts. Its conclusion is read again on the next
	// selection because a rerun can change it; only this walk shares those producer facts.
	producers := make(map[int64]delivery.RecordProducer)
	return selectMainRecord(ctx, repo, publications, func(ctx context.Context, p RecordPublication) (RecordPublication, error) {
		run := byID[p.ID].RunID
		producer, held := producers[run]
		if !held {
			var err error
			producer, err = delivery.FetchRecordProducer(ctx, f.reads.clock, f.reads.client, owner, name, run)
			if err != nil {
				return RecordPublication{}, err
			}
			producers[run] = producer
		}
		p.Workflow, p.Branch = producer.Workflow, producer.Branch
		p.HeadRepository, p.Conclusion = producer.HeadRepository, producer.Conclusion
		return p, nil
	}, func(ctx context.Context, p RecordPublication) ([]byte, error) {
		key := recordArtifactKey{repo, p.ID}
		f.mu.Lock()
		data, held := f.bytes[key]
		f.mu.Unlock()
		if held {
			return data, nil
		}
		data, err := delivery.ReadArtifactFile(ctx, f.reads.clock, f.reads.client, owner, name, byID[p.ID], "main-record.json", cievidence.FailedTargetsLimit)
		if err != nil {
			return nil, err
		}
		f.mu.Lock()
		if _, held := f.bytes[key]; !held && len(data) > 0 && len(data) <= mainRecordBytesCacheLimit {
			if f.byteSize+len(data) > mainRecordBytesCacheLimit {
				clear(f.bytes)
				f.byteSize = 0
			}
			f.bytes[key] = data
			f.byteSize += len(data)
		}
		f.mu.Unlock()
		return data, nil
	})
}
