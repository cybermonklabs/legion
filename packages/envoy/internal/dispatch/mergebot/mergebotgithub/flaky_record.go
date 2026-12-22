package mergebotgithub

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/cievidence"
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

type FlakyRecord struct {
	reads Reads
}

var _ mergebot.FlakyRecord = (*FlakyRecord)(nil)

func NewFlakyRecord(client *githubapp.Client) *FlakyRecord {
	return &FlakyRecord{reads: New(client)}
}

// FlakyRecordFor keeps the live reader inactive unless explicitly enabled.
func FlakyRecordFor(mode string, client *githubapp.Client) mergebot.FlakyRecord {
	if mode == "on" {
		return NewFlakyRecord(client)
	}
	return NoRetryRecord{}
}

func (f *FlakyRecord) Confirmed(ctx context.Context, repo, _ string, key string, failureRun int64, failedAt time.Time) (bool, error) {
	if failureRun <= 0 || failedAt.IsZero() || !lowerHex(key, 64) {
		return false, errors.New("retry has no original run, start or complete key")
	}
	// The old publication could bind verdicts at identical inputs. The CI artifact does not
	// carry those keys, so even an observed failure on main is no permission to retry.
	_, err := f.MainTargetsAt(ctx, repo, failedAt)
	return false, err
}
