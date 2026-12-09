package mergebotgithub

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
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
