package delivery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CIWindow is what the CI intake records the merge window's view of a head by, after the batches
// that changed it committed (RecordHead): the window's repositories (DISPATCH_MERGE_WINDOW_REPOS), each as the
// setting spells it, empty for none; and the verdict App's id (DISPATCH_VERDICT_APP_ID).
// Projections times the check states each batch marks owed, nil for none.
type CIWindow struct {
	Repos        []string
	VerdictAppID string
	Projections  *ProjectionTimer
	ciWindowHooks
}

// RecordHead records the window's view of sha, a head of repo, a repository of w.Repos as w spells
// it, for each open pull request whose current head sha is (pull_request_heads): the view of the
// record reader holds of the head (readWindowView's), and the journal's rows of its check runs, in
// one transaction from pool (writeRound). A head the record holds no row of records nothing.
func (w CIWindow) RecordHead(ctx context.Context, pool *store.Pool, reader cievents.Reader, repo, sha string) error {
	_, errs := w.recordHeads(ctx, pool, reader, []cievents.HeadRef{{Repo: repo, SHA: sha}})
	return errs[0]
}

func (w CIWindow) recordHeads(ctx context.Context, pool *store.Pool, reader cievents.Reader, heads []cievents.HeadRef) (moved []bool, errs []error) {
	moved, errs = make([]bool, len(heads)), make([]error, len(heads))
	pulls, err := openPullsAt(ctx, pool, heads)
	if err != nil {
		return moved, failEach(errs, err)
	}
	var at []int
	var refs []cievents.HeadRef
	for i, ref := range heads {
		if len(pulls[i]) > 0 {
			at, refs = append(at, i), append(refs, ref)
		}
	}
	if len(refs) == 0 {
		return moved, errs
	}
	records, err := readWindowRecords(ctx, pool, reader, refs, w.VerdictAppID)
	switch {
	case err != nil && len(heads) > 1:
		for i, ref := range heads {
			one, oneErrs := w.recordHeads(ctx, pool, reader, []cievents.HeadRef{ref})
			moved[i], errs[i] = one[0], oneErrs[0]
		}
		return moved, errs
	case err != nil:
		return moved, failEach(errs, err)
	}
	var writes []viewWrite
	for n, i := range at {
		if !records[n].head.Known {
			continue
		}
		for _, number := range pulls[i] {
			writes = append(writes, viewWrite{head: i, ref: refs[n], number: number, read: records[n]})
		}
	}
	w.runAfterViewsRead()
	w.writeViews(withWindowReadAt(ctx, windowObservedAt(ctx)), pool, writes)
	refused := map[int]viewWrite{}
	for _, write := range writes {
		errs[write.head] = errors.Join(errs[write.head], write.err)
		if write.refused {
			refused[write.head] = write
		}
	}
	maps.DeleteFunc(refused, func(i int, _ viewWrite) bool { return errs[i] != nil })
	if len(refused) == 0 {
		return moved, errs
	}
	at, refs = slices.Sorted(maps.Keys(refused)), nil
	for _, i := range at {
		refs = append(refs, refused[i].ref)
	}
	evidence, err := readWindowEvidences(ctx, pool, refs)
	for n, i := range at {
		errs[i] = err
		moved[i] = err == nil && !bytes.Equal(evidence[n], refused[i].read.view.Evidence)
	}
	return moved, errs
}

func failEach(errs []error, err error) []error {
	for i := range errs {
		errs[i] = err
	}
	return errs
}

func openPullsAt(ctx context.Context, pool *store.Pool, heads []cievents.HeadRef) ([][]int, error) {
	repos, shas := make([]string, len(heads)), make([]string, len(heads))
	for i, ref := range heads {
		repos[i], shas[i] = ref.Repo, ref.SHA
	}
	rows, err := pool.Query(ctx, `
		select h.n, p.number from unnest($1::text[], $2::text[]) with ordinality as h (repo, sha, n)
		join pull_request_heads p on lower(p.repo) = lower(h.repo) and p.head_sha = h.sha and p.state = 'open'
		order by h.n, p.number`, repos, shas)
	if err != nil {
		return nil, fmt.Errorf("read the open pull requests of %d heads: %w", len(heads), err)
	}
	pulls := make([][]int, len(heads))
	var n, number int
	if _, err := pgx.ForEachRow(rows, []any{&n, &number}, func() error {
		pulls[n-1] = append(pulls[n-1], number)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the open pull requests of %d heads: %w", len(heads), err)
	}
	return pulls, nil
}
