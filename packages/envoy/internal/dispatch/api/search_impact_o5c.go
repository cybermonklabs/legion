package api

import (
	"context"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const o5cChangesVariable = "DISPATCH_O5C_CHANGES"

type o5cChanges uint8

const (
	o5cWalk o5cChanges = 1 << iota
	o5cDriver
	o5cCount
	o5cAll = o5cWalk | o5cDriver | o5cCount
)

func (c o5cChanges) has(change o5cChanges) bool { return c&change != 0 }

func (c o5cChanges) String() string {
	var names []string
	for _, entry := range []struct {
		name string
		bit  o5cChanges
	}{{"count", o5cCount}, {"driver", o5cDriver}, {"walk", o5cWalk}} {
		if c.has(entry.bit) {
			names = append(names, entry.name)
		}
	}
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ",")
}

func o5cChangesFrom(lookup func(string) (string, bool)) (o5cChanges, error) {
	raw, _ := lookup(o5cChangesVariable)
	if strings.TrimSpace(raw) == "" {
		return 0, nil
	}
	if b, _ := lookup(o5bChangesVariable); strings.TrimSpace(b) != "" {
		return 0, fmt.Errorf("%s and %s cannot be set together", o5cChangesVariable, o5bChangesVariable)
	}
	if bound, _ := lookup(o5bReferenceBoundVariable); strings.TrimSpace(bound) != "" {
		return 0, fmt.Errorf("%s requires both change variables unset", o5bReferenceBoundVariable)
	}
	var changes o5cChanges
	for _, token := range strings.Split(raw, ",") {
		switch strings.TrimSpace(token) {
		case "walk":
			changes |= o5cWalk
		case "driver":
			changes |= o5cDriver
		case "count":
			changes |= o5cCount
		case "all":
			changes |= o5cAll
		default:
			return 0, fmt.Errorf("%s: unknown change %q; want walk, driver, count or all", o5cChangesVariable, token)
		}
	}
	return changes, nil
}

func o5cChangesFromEnvironment() (o5cChanges, error) { return o5cChangesFrom(os.LookupEnv) }

// o5cWork belongs to one execution of present search, not to a server. Its counters include
// unsuccessful reads. A request that broadens adds both executions to its request line.
type o5cWork struct {
	postingsRead, lookups, rowsChecked, rounds, statements, tiedGroup int64
	countRowsChecked                                                  int64
	countFallback                                                     bool
	driverWord                                                        string
	termProjects                                                      []string
	terms                                                             []o5cTerm
}

func (w *o5cWork) note(ctx context.Context, changes o5cChanges) {
	accesslog.NoteImpactO5c(ctx, accesslog.ImpactO5cWork{
		Changes: changes.String(), PostingsRead: w.postingsRead, Lookups: w.lookups,
		RowsChecked: w.rowsChecked, Rounds: w.rounds, Statements: w.statements,
		TiedGroup: w.tiedGroup, CountRowsChecked: w.countRowsChecked, CountFallback: w.countFallback,
	})
}

// Initialize the request line before either search handler can return without a scan. The
// execution's deferred note later adds actual work; pre-handler middleware refusals are not
// O5c searches and keep their existing request lines.
func (s *server) noteImpactO5cStart(ctx context.Context) {
	if s.o5c != 0 {
		accesslog.NoteImpactO5c(ctx, accesslog.ImpactO5cWork{Changes: s.o5c.String()})
	}
}

// o5cTerm keeps exact driver-selection counts separate from the per-kind maxima used to bound
// a walk. A wider walk may extend a copy's maxima, never its counts or the selection cache.
type o5cTerm struct {
	word  string
	count int64
	max   [len(searchIndexedKinds)]float64
}

func (r impactRead) o5cTerms(ctx context.Context, tx pgx.Tx, projects []string, work *o5cWork) ([]o5cTerm, error) {
	if work.terms != nil && slices.Equal(work.termProjects, projects) {
		return work.terms, nil
	}
	work.statements++
	rows, err := tx.Query(ctx, o5cTermsSQL, r.words, projects)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	terms := make([]o5cTerm, len(r.words))
	for i, word := range r.words {
		terms[i] = o5cTerm{word: word}
	}
	for rows.Next() {
		var index int64
		var kind string
		var count int64
		var greatest float64
		if err := rows.Scan(&index, &kind, &count, &greatest); err != nil {
			return nil, err
		}
		if r.parameters.kinds.ranks(kind) {
			terms[index-1].count += count
		}
		terms[index-1].max[slices.Index(searchIndexedKinds[:], kind)] = greatest
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	work.terms, work.termProjects = terms, slices.Clone(projects)
	return terms, nil
}

// Reuse the readable-project maxima and seek only the additional walked projects. Cached
// projects outside the walk can only raise the bound. Counts still describe driver selection.
func (r impactRead) o5cMaxima(ctx context.Context, tx pgx.Tx, projects []string, work *o5cWork) ([]o5cTerm, error) {
	var extra []string
	for _, project := range projects {
		if !slices.Contains(work.termProjects, project) {
			extra = append(extra, project)
		}
	}
	if len(extra) == 0 {
		return work.terms, nil
	}
	var kinds []string
	for _, kind := range searchIndexedKinds {
		if r.parameters.kinds.ranks(kind) {
			kinds = append(kinds, kind)
		}
	}
	work.statements++
	rows, err := tx.Query(ctx, o5cMaximaSQL, r.words, extra, kinds, work.driverWord)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	terms := slices.Clone(work.terms)
	for rows.Next() {
		var index int64
		var kind string
		var greatest float64
		if err := rows.Scan(&index, &kind, &greatest); err != nil {
			return nil, err
		}
		kindIndex := slices.Index(searchIndexedKinds[:], kind)
		terms[index-1].max[kindIndex] = max(terms[index-1].max[kindIndex], greatest)
	}
	return terms, rows.Err()
}

func o5cRarest(terms []o5cTerm) int {
	best := 0
	for i := range terms {
		if terms[i].count < terms[best].count {
			best = i
		}
	}
	return best
}

// o5cNegativeWords reads tsquery's quoted lexemes, including ones querytree leaves out. A full
// tsquery match remains mandatory: finding a word alone does not decide a negated phrase.
func o5cNegativeWords(tsq string, positive []string) []string {
	var words []string
	for i := 0; i < len(tsq); i++ {
		if tsq[i] != '\'' {
			continue
		}
		var word strings.Builder
		for i++; i < len(tsq); i++ {
			switch {
			case tsq[i] == '\\' && i+1 < len(tsq):
				i++
				word.WriteByte(tsq[i])
			case tsq[i] == '\'' && i+1 < len(tsq) && tsq[i+1] == '\'':
				i++
				word.WriteByte('\'')
			case tsq[i] == '\'':
				goto complete
			default:
				word.WriteByte(tsq[i])
			}
		}
	complete:
		value := word.String()
		if !slices.Contains(positive, value) && !slices.Contains(words, value) {
			words = append(words, value)
		}
	}
	slices.Sort(words)
	return words
}

// selectCandidatesO5c retains O5b's author and filter changes, independently of its three
// switches. The GIN/posting decision is still O5's, so a stale unposted public row keeps the
// same treatment as O5 even when the driver change also handles a rare conjunction.
func (r impactRead) selectCandidatesO5c(ctx context.Context, tx pgx.Tx, changes o5cChanges, work *o5cWork) (selection impactSelection, err error) {
	filtered, taken, err := r.o5bSelectFiltered(ctx, tx)
	if err != nil || taken {
		return filtered, err
	}
	if changes.has(o5cCount) && len(r.words) > 0 && o5bEveryWordRequired(r.tsq) {
		selection.total, err = r.o5cCountMatches(ctx, tx, work)
	} else {
		work.countFallback = true
		selection.total, err = r.count(ctx, tx)
	}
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
	gin := len(r.words) == 0 || len(r.words) > 1 && selection.rarest <= impactGINCutover
	driver := changes.has(o5cDriver) && len(r.words) > 0 && o5bEveryWordRequired(r.tsq)
	if gin && !driver {
		selection.path = "gin"
		selection.candidates, err = r.queryBest(ctx, tx, r.bestStatement(impactMarkGIN, "search_items s"))
		return selection, err
	}
	projects, err := r.o5bReadableProjects(ctx, tx)
	if err != nil {
		return selection, err
	}
	if driver && work.driverWord == "" {
		work.driverWord = r.words[0]
		if len(r.words) > 1 {
			terms, err := r.o5cTerms(ctx, tx, projects, work)
			if err != nil {
				return selection, err
			}
			work.driverWord = terms[o5cRarest(terms)].word
		}
	}
	authorSource := o5bAuthorSource
	if gin {
		// O5's GIN branch also ranks public rows left without postings by a visibility-only
		// change. Its walk does not. The union is disjoint from the author/no-project source.
		authorSource = o5cGINOutsideSource
		projects, err = r.o5bCountProjects(ctx, tx, r.words[0])
		if err != nil {
			return selection, err
		}
	}
	selection.candidates, err = r.queryBest(ctx, tx, r.bestStatement(o5cMarkOutside, authorSource))
	if err != nil {
		return selection, err
	}
	if !changes.has(o5cWalk) && !driver {
		selection.path = "postings"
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
	selection.path = "o5c"
	best, err := r.o5cRank(ctx, tx, projects, driver, work)
	selection.candidates = append(selection.candidates, best...)
	return selection, err
}

// o5cMergedList is one word's score-ordered list merged across readable projects for one kind.
// The shared cursor is valid because an item has postings in exactly one project.
type o5cMergedList struct {
	word, kind string
	frontier   float64
	last       string
	exhausted  bool
}

type o5cScored struct {
	impactCandidate
	checked, visible bool
}

type o5cKindWalk struct {
	kind  string
	lists []*o5cMergedList
	pool  map[string]*o5cScored
	cut   float64
	done  bool
}

func (r impactRead) o5cRank(ctx context.Context, tx pgx.Tx, projects []string, driver bool, work *o5cWork) ([]impactCandidate, error) {
	var terms []o5cTerm
	driverIndex := 0
	if driver {
		// One word has no driver choice and no other-word maxima. Do not scan its complete
		// posting range just to discover what the ordered walk already bounds.
		terms = []o5cTerm{{word: r.words[0]}}
		if len(r.words) > 1 {
			if work.driverWord == "" {
				readable, err := r.o5bReadableProjects(ctx, tx)
				if err != nil {
					return nil, err
				}
				selected, err := r.o5cTerms(ctx, tx, readable, work)
				if err != nil {
					return nil, err
				}
				work.driverWord = selected[o5cRarest(selected)].word
			}
			var err error
			terms, err = r.o5cMaxima(ctx, tx, projects, work)
			if err != nil {
				return nil, err
			}
		}
		if work.driverWord != "" {
			driverIndex = slices.Index(r.words, work.driverWord)
		} else {
			work.driverWord = r.words[driverIndex]
		}
	}
	var walks []*o5cKindWalk
	for _, kind := range searchIndexedKinds {
		if !r.parameters.kinds.ranks(kind) {
			continue
		}
		walk := &o5cKindWalk{kind: kind, pool: make(map[string]*o5cScored), cut: math.Inf(-1)}
		for i, word := range r.words {
			if !driver || i == driverIndex {
				walk.lists = append(walk.lists, &o5cMergedList{word: word, kind: kind, frontier: math.Inf(1)})
			}
		}
		walks = append(walks, walk)
	}
	for {
		var active []*o5cKindWalk
		var lists []*o5cMergedList
		for _, walk := range walks {
			if !walk.done {
				active = append(active, walk)
				for _, list := range walk.lists {
					if !list.exhausted {
						lists = append(lists, list)
					}
				}
			}
		}
		if len(active) == 0 {
			break
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		work.rounds++
		postings, err := o5cDrive(ctx, tx, projects, lists, work)
		if err != nil {
			return nil, err
		}
		var fresh []impactCandidate
		for _, walk := range active {
			for id, knownImpact := range postings[walk.kind] {
				if _, exists := walk.pool[id]; exists {
					continue
				}
				row := &o5cScored{impactCandidate: impactCandidate{kind: walk.kind, id: id, score: knownImpact}}
				walk.pool[id] = row
				fresh = append(fresh, row.impactCandidate)
			}
		}
		knownWord := ""
		if len(r.words) == 1 {
			knownWord = r.words[0]
		} else if driver {
			knownWord = work.driverWord
		}
		scores, err := r.o5cLookup(ctx, tx, fresh, knownWord, work)
		if err != nil {
			return nil, err
		}
		for _, walk := range active {
			for id, score := range scores[walk.kind] {
				walk.pool[id].score = score
			}
		}
		var check []impactCandidate
		for _, walk := range active {
			for _, row := range walk.pool {
				if !row.checked && row.score > walk.cut {
					check = append(check, row.impactCandidate)
					row.checked = true
				}
			}
		}
		visible, err := r.o5cCheck(ctx, tx, check, o5cMarkCheck, work)
		if err != nil {
			return nil, err
		}
		for _, c := range visible {
			for _, walk := range active {
				if walk.kind == c.kind {
					row := walk.pool[c.id]
					row.visible, row.updated = true, c.updated
					break
				}
			}
		}
		for _, walk := range active {
			var scores []float64
			for _, row := range walk.pool {
				if row.visible {
					scores = append(scores, row.score)
				}
			}
			slices.SortFunc(scores, func(a, b float64) int {
				if a > b {
					return -1
				}
				if a < b {
					return 1
				}
				return 0
			})
			if len(scores) >= contracts.SearchKindDepth {
				walk.cut = scores[contracts.SearchKindDepth-1]
			}
			exhausted := true
			var upper float64
			if driver {
				kindIndex := slices.Index(searchIndexedKinds[:], walk.kind)
				exhausted = walk.lists[0].exhausted
				for i, term := range terms {
					part := term.max[kindIndex]
					if i == driverIndex {
						part = walk.lists[0].frontier
					}
					upper += part
				}
			} else {
				for _, list := range walk.lists {
					upper += list.frontier
					exhausted = exhausted && list.exhausted
				}
			}
			walk.done = exhausted || len(scores) >= contracts.SearchKindDepth && upper < walk.cut
			// A kind's visible cutoff can only rise. A lower-scoring row can never reach its
			// page or join its eventual tied group; do not keep a corpus-sized visited set.
			for id, row := range walk.pool {
				if row.score < walk.cut {
					delete(walk.pool, id)
				}
			}
		}
	}
	// The complete score-tied group is checked together, including hidden rows, before SQL's
	// own recency/id order cuts it. Go never decides a text-collation tie.
	var tied, best []impactCandidate
	for _, walk := range walks {
		for _, row := range walk.pool {
			if row.score == walk.cut {
				tied = append(tied, row.impactCandidate)
			} else if row.visible && row.score > walk.cut {
				best = append(best, row.impactCandidate)
			}
		}
	}
	work.tiedGroup += int64(len(tied))
	visible, err := r.o5cCheck(ctx, tx, tied, o5cMarkTied, work)
	return append(best, visible...), err
}

func o5cDrive(ctx context.Context, tx pgx.Tx, projects []string, lists []*o5cMergedList, work *o5cWork) (map[string]map[string]float64, error) {
	result := make(map[string]map[string]float64)
	if len(lists) == 0 {
		return result, nil
	}
	words, kinds, last := make([]string, len(lists)), make([]string, len(lists)), make([]string, len(lists))
	frontiers := make([]float64, len(lists))
	for i, list := range lists {
		words[i], kinds[i], frontiers[i], last[i] = list.word, list.kind, list.frontier, list.last
	}
	work.statements++
	rows, err := tx.Query(ctx, o5cDriveSQL, words, kinds, frontiers, last, projects, impactBatchSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	read := make([]int, len(lists))
	for rows.Next() {
		var slot, fetched int64
		var id string
		var score float64
		if err := rows.Scan(&slot, &id, &score, &fetched); err != nil {
			return nil, err
		}
		index := slot - 1
		if read[index] == 0 {
			work.postingsRead += fetched
		}
		read[index]++
		list := lists[index]
		list.frontier, list.last = score, id
		if result[list.kind] == nil {
			result[list.kind] = make(map[string]float64)
		}
		result[list.kind][id] = score
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, list := range lists {
		list.exhausted = read[i] < impactBatchSize
		if list.exhausted {
			list.frontier = 0
		}
	}
	return result, nil
}

func (r impactRead) o5cLookup(ctx context.Context, tx pgx.Tx, candidates []impactCandidate, knownWord string, work *o5cWork) (map[string]map[string]float64, error) {
	result := make(map[string]map[string]float64)
	if len(candidates) == 0 {
		return result, nil
	}
	words := append(slices.Clone(r.words), o5cNegativeWords(r.tsq, r.words)...)
	if knownWord != "" && len(words) == 1 {
		for _, candidate := range candidates {
			if result[candidate.kind] == nil {
				result[candidate.kind] = make(map[string]float64)
			}
			result[candidate.kind][candidate.id] = candidate.score
		}
		return result, nil
	}
	kinds, ids, knownImpacts := impactCandidateArrays(candidates)
	work.statements++
	rows, err := tx.Query(ctx, o5cLookupSQL, kinds, ids, words, knownWord, knownImpacts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, id string
		var word int64
		var part float64
		if err := rows.Scan(&kind, &id, &word, &part); err != nil {
			return nil, err
		}
		if words[word-1] != knownWord {
			work.lookups++
		}
		if result[kind] == nil {
			result[kind] = make(map[string]float64)
		}
		if word <= int64(len(r.words)) {
			result[kind][id] += part
		}
	}
	return result, rows.Err()
}

func (r impactRead) o5cCheck(ctx context.Context, tx pgx.Tx, candidates []impactCandidate, marker string, work *o5cWork) ([]impactCandidate, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	kinds, ids, scores := impactCandidateArrays(candidates)
	work.rowsChecked += int64(len(candidates))
	work.statements++
	rows, err := tx.Query(ctx, r.o5cCheckStatement(marker), r.bestArguments(kinds, ids, scores)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var visible []impactCandidate
	for rows.Next() {
		var candidate impactCandidate
		if err := rows.Scan(&candidate.kind, &candidate.id, &candidate.score, &candidate.updated); err != nil {
			return nil, err
		}
		visible = append(visible, candidate)
	}
	return visible, rows.Err()
}

func (r impactRead) o5cCountMatches(ctx context.Context, tx pgx.Tx, work *o5cWork) (int, error) {
	driver := r.words[0]
	if len(r.words) > 1 {
		projects, err := r.o5bReadableProjects(ctx, tx)
		if err != nil {
			return 0, err
		}
		terms, err := r.o5cTerms(ctx, tx, projects, work)
		if err != nil {
			return 0, err
		}
		driver = terms[o5cRarest(terms)].word
	}
	work.driverWord = driver
	// All scope projects, including a stale stored project no longer readable, must be walked:
	// O5's count checks access through the item's live issue, not through its stored project.
	projects, err := r.o5bCountProjects(ctx, tx, driver)
	if err != nil {
		return 0, err
	}
	args := append(slices.Clone(r.args), driver, projects)
	work.statements++
	var total int
	var checked int64
	if err := tx.QueryRow(ctx, r.o5cCountStatement(), args...).Scan(&total, &checked); err != nil {
		return 0, err
	}
	work.countRowsChecked += checked
	return total, nil
}
