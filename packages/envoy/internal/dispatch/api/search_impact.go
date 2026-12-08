package api

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const impactGINCutover = 5000
const impactBatchSize = 128

// impactSearchEnabledMessage is the one INFO line a server whose searches run the O5
// prototype writes, once, at construction (register): the positive marker a measurement
// requires before it labels a run O5. A server without it runs O2's statements. With the mode
// on, a database without the prototype's functions fails each search (SQLSTATE 42883); no
// search falls back to O2.
const (
	impactSearchEnabledMessage = "dispatch: O5 impact prototype enabled"
	impactSearchBuildTag       = "seedspeedimpact"
)

// impactRead binds the real tsquery once. Every subsequent statement uses the
// request's transaction, visibility predicates, live joins and original filters.
type impactRead struct {
	parameters searchParameters
	tsq        string
	words      []string
	prefix     string
	args       []any
	// changes are the O5b changes this read runs (search_impact_o5b.go); none, the zero value,
	// runs O5's statements exactly.
	changes o5bChanges
}

type impactCandidate struct {
	kind, id string
	score    float64
	updated  time.Time
}

type impactSelection struct {
	candidates []impactCandidate
	total      int
	path       string
	rarest     int
}

func newImpactRead(ctx context.Context, tx pgx.Tx, p searchParameters) (impactRead, error) {
	var tsq string
	var words []string
	if err := tx.QueryRow(ctx, impactPrepareSQL, impactPrepareArguments(p)...).Scan(&tsq, &words); err != nil {
		return impactRead{}, err
	}
	return impactReadForQuery(p, tsq, words), nil
}

func searchImpactRank(column string) string {
	alias := strings.TrimSuffix(column, ".search")
	return `public.o5_score(` + alias + `.kind, ` + alias + `.id, ` + column + `, ` + alias + `.node_kind, ` + alias + `.node_id, ` + alias + `.project_key, public.o5_lexemes((select tsq from q)))`
}

// kinds uses the existing live joins and policy, not a second interpretation of
// visibility, author/status/date filters, explicit keys or project membership.
func (r impactRead) kinds(source string, score bool) string {
	rank := func(string) string { return "0::float8" }
	if score {
		rank = searchImpactRank
	}
	matches := `with search_matches as not materialized (
	  select s.kind, s.id, s.written_at, ` + rank("s.search") + ` as r
	  from ` + source + `, q where s.search @@ q.tsq and ` + r.parameters.projectScope().of("s.project_key") + `
	)`
	legs := buildSearchKeywordLegsFrom(rank, r.parameters.projectScope(), searchUntil, r.parameters.kinds.candidateKinds(), matches)
	return r.prefix + searchKindsCTE(legs, r.parameters.kinds.exclusion(), 8)
}

func (r impactRead) q() string {
	return strings.TrimSuffix(r.prefix, ", ") + "\n"
}

func (r impactRead) count(ctx context.Context, tx pgx.Tx) (int, error) {
	var total int
	err := tx.QueryRow(ctx, r.countStatement(), r.args...).Scan(&total)
	return total, err
}

// bestStatement reads at most depth rows per kind into the process, opened by
// mark (impactMark*). PostgreSQL applies its own complete live order, including
// its text collation, before that cut.
func (r impactRead) bestStatement(mark, source string) string {
	return mark + r.kinds(source, true) + `chosen as (
	  select kind, id, r, updated_at,
	    row_number() over(partition by kind order by own desc, r desc, updated_at desc, id) as pos
	  from kinds)
	select kind, id, r, updated_at from chosen where pos <= ` + fmt.Sprint(contracts.SearchKindDepth) + `
	order by kind, pos`
}

func (r impactRead) queryBest(ctx context.Context, tx pgx.Tx, statement string, extra ...any) ([]impactCandidate, error) {
	args := r.bestArguments(extra...)
	rows, err := tx.Query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []impactCandidate
	for rows.Next() {
		var c impactCandidate
		if err := rows.Scan(&c.kind, &c.id, &c.score, &c.updated); err != nil {
			return nil, err
		}
		result = append(result, c)
	}
	return result, rows.Err()
}

func impactCandidateArrays(candidates []impactCandidate) (kinds, ids []string, scores []float64) {
	kinds, ids, scores = make([]string, len(candidates)), make([]string, len(candidates)), make([]float64, len(candidates))
	for i, c := range candidates {
		kinds[i], ids[i], scores[i] = c.kind, c.id, c.score
	}
	return
}

// rarest counts a GIN scan only as far as 5001. It deliberately does not read
// visibility: the result chooses a cost path and is never an answer count.
func (r impactRead) rarest(ctx context.Context, tx pgx.Tx) (int, error) {
	minimum := impactGINCutover + 1
	for _, word := range r.words {
		var count int
		err := tx.QueryRow(ctx, r.rarestStatement(), append(r.args, word)...).Scan(&count)
		if err != nil {
			return 0, err
		}
		if count < minimum {
			minimum = count
		}
	}
	return minimum, nil
}

func impactExcludedKinds(k searchKinds) string {
	if k == 0 {
		return "false"
	}
	return k.exclusionOn("s.kind")
}

func (r impactRead) selectCandidates(ctx context.Context, tx pgx.Tx) (selection impactSelection, err error) {
	selection.total, err = r.count(ctx, tx)
	if err != nil || selection.total == 0 {
		return selection, err
	}
	selection.rarest = impactGINCutover + 1
	if len(r.words) > 1 {
		selection.rarest, err = r.rarest(ctx, tx)
		if err != nil {
			return selection, err
		}
	}
	if len(r.words) == 0 || len(r.words) > 1 && selection.rarest <= impactGINCutover {
		selection.path = "gin"
		selection.candidates, err = r.queryBest(ctx, tx, r.bestStatement(impactMarkGIN, "search_items s"))
		return selection, err
	}
	selection.path = "postings"
	// Author-only rows never enter the static table. Their live GIN arm uses the
	// same impact function and summation as public random-access lookups.
	selection.candidates, err = r.queryBest(ctx, tx, r.bestStatement(impactMarkAuthorGIN, impactAuthorSource))
	if err != nil {
		return selection, err
	}
	rows, err := tx.Query(ctx, r.projectsStatement(), r.args...)
	if err != nil {
		return selection, err
	}
	var projects []string
	for rows.Next() {
		var project string
		if err = rows.Scan(&project); err != nil {
			rows.Close()
			return selection, err
		}
		projects = append(projects, project)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return selection, err
	}
	for _, project := range projects {
		for _, kind := range searchIndexedKinds {
			if !r.parameters.kinds.ranks(kind) {
				continue
			}
			best, err := r.walk(ctx, tx, project, kind)
			if err != nil {
				return selection, err
			}
			selection.candidates = append(selection.candidates, best...)
		}
	}
	return selection, nil
}

type impactPosting struct {
	id    string
	score float64
}
type impactList struct {
	word               string
	buffer             []impactPosting
	at                 int
	last               impactPosting
	started, exhausted bool
}

func (l *impactList) next(ctx context.Context, tx pgx.Tx, project, kind string) (impactPosting, bool, error) {
	if l.at == len(l.buffer) {
		if l.exhausted {
			return impactPosting{}, false, nil
		}
		rows, err := tx.Query(ctx, impactPostingsSQL, l.postingArguments(project, kind)...)
		if err != nil {
			return impactPosting{}, false, err
		}
		l.buffer = l.buffer[:0]
		for rows.Next() {
			var p impactPosting
			if err = rows.Scan(&p.id, &p.score); err != nil {
				rows.Close()
				return impactPosting{}, false, err
			}
			l.buffer = append(l.buffer, p)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return impactPosting{}, false, err
		}
		l.at = 0
		l.exhausted = len(l.buffer) < impactBatchSize
		if len(l.buffer) == 0 {
			return impactPosting{}, false, nil
		}
	}
	p := l.buffer[l.at]
	l.at++
	l.started, l.last = true, p
	return p, true, nil
}

// impactThreshold adds list frontiers in precisely the score's lexeme order.
// Strict inequality is necessary: an unseen row tying the boundary can win on
// live recency or id, neither of which is in the ordered postings index.
func impactThreshold(frontiers []float64) float64 {
	var sum float64
	for _, frontier := range frontiers {
		sum += frontier
	}
	return sum
}

func (r impactRead) walk(ctx context.Context, tx pgx.Tx, project, kind string) ([]impactCandidate, error) {
	lists := make([]impactList, len(r.words))
	frontiers := make([]float64, len(r.words))
	for i, word := range r.words {
		lists[i].word = word
	}
	seen := make(map[string]struct{}, impactBatchSize)
	ids := make([]string, 0, impactBatchSize+len(r.words)+contracts.SearchKindDepth)
	statement := r.bestStatement(impactMarkQueryBest, impactBatchSource)
	var best []impactCandidate
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ids = ids[:0]
		clear(seen)
		// Round-robin sorted access makes every frontier an upper bound for a
		// completely unseen item's corresponding impact. Exhausted lists add 0.
		for len(ids) < impactBatchSize {
			advanced := false
			for i := range lists {
				p, ok, err := lists[i].next(ctx, tx, project, kind)
				if err != nil {
					return nil, err
				}
				if !ok {
					frontiers[i] = 0
					continue
				}
				advanced, frontiers[i] = true, p.score
				if _, exists := seen[p.id]; !exists {
					seen[p.id] = struct{}{}
					ids = append(ids, p.id)
				}
			}
			if !advanced {
				break
			}
		}
		// Deduplicate within this batch only. Re-reading an item from another
		// list is harmless; keeping every visited id would grow with the corpus.
		if len(ids) == 0 {
			return best, nil
		}
		for _, c := range best {
			ids = append(ids, c.id)
		}
		// Random access goes through (kind,item,lexeme), not the score-order
		// index. The existing arms reject phrases, exclusions and hidden rows
		// before their depth is counted. Sorting only this batch plus best
		// keeps process and database sorting memory independent of corpus size.
		var err error
		best, err = r.queryBest(ctx, tx, statement, kind, ids)
		if err != nil {
			return nil, err
		}
		if len(best) >= contracts.SearchKindDepth && impactThreshold(frontiers) < best[len(best)-1].score {
			return best, nil
		}
	}
}

// runImpactSearch is the HTTP-visible present-search seam only. Search at a cut
// and the related-item check retain their original scorers and statements.
// A finite reference bound replaces bound. An explicitly unbounded zero-change reference
// instead keeps the caller's context and disables PostgreSQL's statement timeout.
func (s *server) runImpactSearch(ctx context.Context, p searchParameters, bound time.Duration, vector []float32) (model.SearchResponse, error) {
	if s.o5b.referenceUnbounded {
		return s.runImpactReference(ctx, p, vector)
	}
	if s.o5b.referenceBound > 0 {
		bound = s.o5b.referenceBound
	}
	started := time.Now()
	ctx, cancel := context.WithDeadlineCause(ctx, started.Add(bound), errSearchTimedOut)
	defer cancel()
	var work *o5cWork
	if s.o5c != 0 {
		work = &o5cWork{}
		defer work.note(ctx, s.o5c)
	}
	scan := searchKeywordScan
	if vector != nil {
		scan = searchMeaningScan
	}
	tx, err := s.beginSearchScan(ctx, scan, bound)
	if err != nil {
		return model.SearchResponse{}, impactSearchError(err, ctx, bound)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	response, err := s.readImpactSearch(ctx, tx, p, vector, work)
	if err != nil {
		return model.SearchResponse{}, impactSearchError(err, ctx, bound)
	}
	response.TookMS = time.Since(started).Milliseconds()
	return response, nil
}

// beginImpactReferenceScan is deliberately separate from beginSearchScan:
// store.StatementTimeoutSetting(0) clamps to 1 ms, rather than disabling the timeout.
// The same local scan settings preserve client-disconnect checks and meaning-scan policy.
func (s *server) beginImpactReferenceScan(ctx context.Context, scan []string) (pgx.Tx, error) {
	tx, err := s.deps.Store.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, "set local statement_timeout = 0; "+strings.Join(scan, "; ")); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return nil, err
	}
	return tx, nil
}

// runImpactReference changes only timeout policy, never the search pipeline or its answer.
// No context is detached: caller cancellation and the enclosing process lifetime still apply.
func (s *server) runImpactReference(ctx context.Context, p searchParameters, vector []float32) (model.SearchResponse, error) {
	if s.o5b.changes != 0 || s.o5c != 0 || s.o5b.referenceBound != 0 {
		return model.SearchResponse{}, fmt.Errorf("unbounded O5 reference requires no O5b/O5c changes or finite reference bound")
	}
	started := time.Now()
	scan := searchKeywordScan
	if vector != nil {
		scan = searchMeaningScan
	}
	tx, err := s.beginImpactReferenceScan(ctx, scan)
	if err != nil {
		return model.SearchResponse{}, impactReferenceError(err, ctx)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	response, err := s.readImpactSearch(ctx, tx, p, vector, nil)
	if err != nil {
		return model.SearchResponse{}, impactReferenceError(err, ctx)
	}
	response.TookMS = time.Since(started).Milliseconds()
	return response, nil
}

func impactReferenceError(err error, ctx context.Context) error {
	if ctx.Err() == nil && searchStatementEnded(err) {
		// An operator can cancel an unbounded statement. Do not let searchAnswer
		// describe that as a timeout at its default 15-second bound.
		return errorf(apicode.SearchTimeout, "PostgreSQL canceled the unbounded O5 reference before a complete answer: %v", err)
	}
	return err
}

// readImpactSearch answers one present search in the caller's transaction and context:
// it takes the live snapshot, reads the meaning scope when given a vector, prepares the
// query, selects candidates under the server's O5, O5b or O5c settings, and reads the
// final page. The caller owns the transaction's scan settings and timeout policy,
// translates the errors this returns, and times the response.
func (s *server) readImpactSearch(ctx context.Context, tx pgx.Tx, p searchParameters, vector []float32, work *o5cWork) (model.SearchResponse, error) {
	// The walk and the final page must read one live snapshot, as the original
	// single SQL statement did, even while another transaction changes access.
	if _, err := tx.Exec(ctx, impactSnapshotSQL); err != nil {
		return model.SearchResponse{}, err
	}
	scope := meaningEveryProject
	if vector != nil {
		var shape string
		scope, shape = impactMeaningScope(ctx, tx, p)
		p.noteShape(ctx, shape)
	}
	read, err := newImpactRead(ctx, tx, p)
	if err != nil {
		return model.SearchResponse{}, err
	}
	read.changes = s.o5b.changes
	var selection impactSelection
	if s.o5c != 0 {
		selection, err = read.selectCandidatesO5c(ctx, tx, s.o5c, work)
	} else {
		selection, err = read.selectImpactCandidates(ctx, tx)
	}
	if err != nil {
		return model.SearchResponse{}, err
	}
	identity := ""
	if vector != nil {
		identity = s.deps.Embedder.Identity()
	}
	statement, args := impactPageStatement(p, selection, vector, identity, scope)
	rows, err := tx.Query(ctx, statement, args...)
	if err != nil {
		return model.SearchResponse{}, err
	}
	defer rows.Close()
	response, err := scanSearchRows(rows, p.text, p.limit, p.offset, p.trees)
	if err != nil {
		return model.SearchResponse{}, err
	}
	if err := ctx.Err(); err != nil {
		return model.SearchResponse{}, err
	}
	return response, nil
}

func impactPlacedTotals(matched string) string {
	return searchTotals(`least(10001::bigint, `+matched+` + (select count(*) from placed where unmatched))`, `(select count(*) from placed)`)
}

func impactSearchError(err error, ctx context.Context, bound time.Duration) error {
	if context.Cause(ctx) == errSearchTimedOut {
		return fmt.Errorf("%w: %w", errSearchTimedOut, &endedSearchStatement{bound: bound, err: err})
	}
	return searchEndedAt(err, bound)
}

func impactMeaningScope(ctx context.Context, tx pgx.Tx, p searchParameters) (meaningProjectScope, string) {
	filtered := p.filtered()
	several := p.projectScope() == searchSeveralProjects
	filled := !filtered && (p.project != "" || several) && embeddingProjectKeysFilled(ctx, tx)
	switch {
	case several && filled && !filtered:
		return meaningSeveralProjects, searchShapeMeaningScoped
	case several:
		return meaningSeveralProjectsJoined, searchShapeMeaningJoined
	case filtered:
		return meaningOneProjectJoined, searchShapeMeaningJoined
	case p.project == "":
		return meaningEveryProject, searchShapeMeaningEvery
	case filled:
		return meaningOneProject, searchShapeMeaningScoped
	default:
		return meaningOneProjectJoined, searchShapeMeaningJoined
	}
}
