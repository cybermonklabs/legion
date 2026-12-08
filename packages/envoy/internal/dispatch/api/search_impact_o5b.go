package api

import (
	"context"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

// O5b is O5 (search_impact.go) with four changes that a measurement run turns on one at a time
// (DISPATCH_O5B_CHANGES), each of which keeps O5's answer: the ids, their order, total,
// reachable and total_capped. With no change on, a server runs O5's statements exactly
// (impactRead.selectCandidates). The README of cmd/seedspeed-impact says what each change reads.
const (
	o5bChangesVariable        = "DISPATCH_O5B_CHANGES"
	o5bReferenceBoundVariable = "DISPATCH_O5B_REFERENCE_BOUND"
	o5bReferenceBoundMax      = 86400
	o5bReferenceUnbounded     = "unbounded"
)

// o5bChanges is the set of O5b's changes a server runs, a bit each.
type o5bChanges uint8

const (
	// o5bCount walks the postings of one word the query requires, in o5_impact_ordered's order,
	// and stops at the 10,001st visible match (impactRead.o5bWalkCount).
	o5bCount o5bChanges = 1 << iota
	// o5bAuthor reads the author-only leg from the rows with no project and the rows that are
	// author-only now (o5bAuthorSource) instead of every GIN match.
	o5bAuthor
	// o5bBatch runs every walk of a request one round at a time, each round's posting reads in
	// one statement and its scoring in another (impactRead.o5bWalks).
	o5bBatch
	// o5bFilter reads the rows a status or time filter passes first, and ranks them all, where
	// they are few (impactRead.o5bSelectFiltered).
	o5bFilter
	o5bAll = o5bCount | o5bAuthor | o5bBatch | o5bFilter
)

// o5bChangeNames is every change's token in sorted order, the order the INFO line names them.
var o5bChangeNames = []struct {
	name   string
	change o5bChanges
}{{"author", o5bAuthor}, {"batch", o5bBatch}, {"count", o5bCount}, {"filter", o5bFilter}}

func (c o5bChanges) has(change o5bChanges) bool { return c&change != 0 }

// String is the set as the INFO line names it: its tokens sorted and comma-joined, or none.
func (c o5bChanges) String() string {
	var names []string
	for _, named := range o5bChangeNames {
		if c.has(named.change) {
			names = append(names, named.name)
		}
	}
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ",")
}

// parseO5bChanges reads DISPATCH_O5B_CHANGES: empty is no change, and otherwise a comma list of
// count, author, batch, filter or all. Any other token, an empty one included, is refused.
func parseO5bChanges(value string) (o5bChanges, error) {
	if strings.TrimSpace(value) == "" {
		return 0, nil
	}
	var changes o5bChanges
	for _, token := range strings.Split(value, ",") {
		token = strings.TrimSpace(token)
		if token == "all" {
			changes |= o5bAll
			continue
		}
		known := false
		for _, named := range o5bChangeNames {
			if named.name == token {
				changes, known = changes|named.change, true
			}
		}
		if !known {
			return 0, fmt.Errorf("%s: unknown change %q: want a comma list of count, author, batch, filter or all", o5bChangesVariable, token)
		}
	}
	return changes, nil
}

// o5bSettings is what a server reads from DISPATCH_O5B_CHANGES and DISPATCH_O5B_REFERENCE_BOUND
// once, when it is built (NewDeps), and keeps for its life. With an unbounded reference bound it
// also reads DISPATCH_O5C_CHANGES, only to refuse an O5c change beside it.
type o5bSettings struct {
	changes o5bChanges
	// referenceBound, where it is not zero, is the statement bound and the request deadline of
	// every search of the present (runImpactSearch), for the untimed reference pass that answers
	// the requests O5 does not answer within its own bound. It requires that no change is on.
	referenceBound time.Duration
	// referenceUnbounded disables the statement timeout and adds no request deadline.
	// Only the zero-change O5 reference may use it; the caller still owns cancellation.
	referenceUnbounded bool
}

// o5bSettingsFrom reads DISPATCH_O5B_CHANGES and DISPATCH_O5B_REFERENCE_BOUND through lookup, and
// DISPATCH_O5C_CHANGES too where the reference bound is "unbounded". A reference bound is a whole
// number of seconds from 1 to 86400, which requires no O5b change (o5cChangesFrom refuses it with an
// O5c change), or "unbounded", which requires no O5b and no O5c change.
func o5bSettingsFrom(lookup func(string) (string, bool)) (o5bSettings, error) {
	value, _ := lookup(o5bChangesVariable)
	changes, err := parseO5bChanges(value)
	if err != nil {
		return o5bSettings{}, err
	}
	settings := o5bSettings{changes: changes}
	raw, _ := lookup(o5bReferenceBoundVariable)
	if raw = strings.TrimSpace(raw); raw == "" {
		return settings, nil
	}
	if raw == o5bReferenceUnbounded {
		c, _ := lookup(o5cChangesVariable)
		if changes != 0 || strings.TrimSpace(c) != "" {
			return o5bSettings{}, fmt.Errorf("%s=%s requires both %s and %s unset: the reference runs O5's own statements",
				o5bReferenceBoundVariable, raw, o5bChangesVariable, o5cChangesVariable)
		}
		settings.referenceUnbounded = true
		return settings, nil
	}
	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds < 1 || seconds > o5bReferenceBoundMax {
		return o5bSettings{}, fmt.Errorf("%s: %q is not %q or a whole number of seconds from 1 to %d", o5bReferenceBoundVariable, raw, o5bReferenceUnbounded, o5bReferenceBoundMax)
	}
	if changes != 0 {
		return o5bSettings{}, fmt.Errorf("%s is set, so %s must name no change, but it names %s: the reference pass runs O5's own statements",
			o5bReferenceBoundVariable, o5bChangesVariable, changes)
	}
	settings.referenceBound = time.Duration(seconds) * time.Second
	return settings, nil
}

// o5bSettingsFromEnvironment is o5bSettingsFrom over the process's environment.
func o5bSettingsFromEnvironment() (o5bSettings, error) {
	return o5bSettingsFrom(os.LookupEnv)
}

// logAttributes distinguish an unbounded reference from a finite reference and from an unset
// reference setting. An unbounded reference reports no numeric deadline.
func (o o5bSettings) logAttributes() []any {
	attributes := []any{"o5b_changes", o.changes.String()}
	if o.referenceUnbounded {
		attributes = append(attributes, "o5b_reference_bound", o5bReferenceUnbounded)
	} else if o.referenceBound > 0 {
		attributes = append(attributes, "o5b_reference_bound_s", int(o.referenceBound/time.Second))
	}
	return attributes
}

// selectImpactCandidates is the selection runImpactSearch runs: O5's own (selectCandidates)
// where no change is on, and O5b's otherwise.
func (r impactRead) selectImpactCandidates(ctx context.Context, tx pgx.Tx) (impactSelection, error) {
	if r.changes == 0 {
		return r.selectCandidates(ctx, tx)
	}
	return r.selectCandidatesO5b(ctx, tx)
}

// selectCandidatesO5b is selectCandidates with each change that is on in place of the O5 step it
// changes. Every step a change leaves alone runs O5's statement with O5's arguments.
func (r impactRead) selectCandidatesO5b(ctx context.Context, tx pgx.Tx) (selection impactSelection, err error) {
	if r.changes.has(o5bFilter) {
		filtered, taken, err := r.o5bSelectFiltered(ctx, tx)
		if err != nil || taken {
			return filtered, err
		}
	}
	rarestRead := false
	if r.changes.has(o5bCount) {
		selection.total, selection.rarest, rarestRead, err = r.o5bCountMatches(ctx, tx)
	} else {
		selection.total, err = r.count(ctx, tx)
	}
	if err != nil || selection.total == 0 {
		return selection, err
	}
	if !rarestRead {
		selection.rarest = impactGINCutover + 1
		if len(r.words) > 1 {
			if selection.rarest, err = r.rarest(ctx, tx); err != nil {
				return selection, err
			}
		}
	}
	if len(r.words) == 0 || len(r.words) > 1 && selection.rarest <= impactGINCutover {
		selection.path = "gin"
		selection.candidates, err = r.queryBest(ctx, tx, r.bestStatement(impactMarkGIN, "search_items s"))
		return selection, err
	}
	selection.path = "postings"
	author := r.bestStatement(impactMarkAuthorGIN, impactAuthorSource)
	if r.changes.has(o5bAuthor) {
		author = r.o5bAuthorStatement()
	}
	if selection.candidates, err = r.queryBest(ctx, tx, author); err != nil {
		return selection, err
	}
	projects, err := r.o5bReadableProjects(ctx, tx)
	if err != nil {
		return selection, err
	}
	if r.changes.has(o5bBatch) {
		best, err := r.o5bWalks(ctx, tx, projects)
		if err != nil {
			return selection, err
		}
		selection.candidates = append(selection.candidates, best...)
		return selection, nil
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

// o5bReadableProjects runs O5's projects statement (impactRead.projectsStatement).
func (r impactRead) o5bReadableProjects(ctx context.Context, tx pgx.Tx) ([]string, error) {
	rows, err := tx.Query(ctx, r.projectsStatement(), r.args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// o5bEveryWordRequired reports whether every match of the tsquery whose text is tsq holds every
// one of its positive lexemes (impactRead.words): its text joins them with & and the phrase
// operators alone, and every lexeme under ! is one o5_lexemes leaves out. An OR, or any operator
// or modifier past those (a prefix's :*, a weight), answers false, and the count change then
// keeps O5's count. Lexemes are read past as tsquery writes them: in single quotes, a quote
// doubled and a backslash escaped.
func o5bEveryWordRequired(tsq string) bool {
	quoted := false
	for i := 0; i < len(tsq); i++ {
		c := tsq[i]
		if quoted {
			switch {
			case c == '\\':
				i++
			case c == '\'' && i+1 < len(tsq) && tsq[i+1] == '\'':
				i++
			case c == '\'':
				quoted = false
			}
			continue
		}
		switch {
		case c == '\'':
			quoted = true
		case c == ' ', c == '&', c == '!', c == '(', c == ')', c == '<', c == '>', c == '-', c >= '0' && c <= '9':
		default:
			return false
		}
	}
	return !quoted
}

// o5bCountMatches is the count change's count: O5's count where it cannot walk one word's
// postings (an OR, no positive word, or a query of several words whose rarest word has at most
// impactGINCutover GIN matches, which O5's GIN count reads at once), and o5bWalkCount
// otherwise. A query of several words reads O5's rarest counts first (impactRead.rarest, the same
// statements O5 runs after its count), so it answers them too, and whether it read them.
func (r impactRead) o5bCountMatches(ctx context.Context, tx pgx.Tx) (total, rarest int, rarestRead bool, err error) {
	if len(r.words) == 0 || !o5bEveryWordRequired(r.tsq) {
		total, err = r.count(ctx, tx)
		return total, 0, false, err
	}
	if len(r.words) > 1 {
		if rarest, err = r.rarest(ctx, tx); err != nil {
			return 0, 0, true, err
		}
		if rarest <= impactGINCutover {
			total, err = r.count(ctx, tx)
			return total, rarest, true, err
		}
		total, err = r.o5bWalkCount(ctx, tx, r.words[0])
		return total, rarest, true, err
	}
	total, err = r.o5bWalkCount(ctx, tx, r.words[0])
	return total, 0, false, err
}

// o5bCountList is one posting list the count walks, (word, project, kind), and its cursor: the
// impact and item of the last posting read, positive infinity and "" before the first.
type o5bCountList struct {
	project, kind string
	frontier      float64
	last          string
}

// o5bWalkCount counts the visible matches up to o5bCountLimit, as O5's count does, by walking the
// postings of word, which every match with postings holds, list after list in
// o5_impact_ordered's order. The first statement reads as many postings as the count needs, and
// each later one as many as it still needs or twice what the one before read, whichever is more,
// so the walk ends in the statement that reads the o5bCountLimit-th visible match, or where the
// lists end, after at most a logarithmic number of statements. The first statement also reads
// every row no list reaches, and counts the issues the query names by key, once.
func (r impactRead) o5bWalkCount(ctx context.Context, tx pgx.Tx, word string) (int, error) {
	projects, err := r.o5bCountProjects(ctx, tx, word)
	if err != nil {
		return 0, err
	}
	var lists []*o5bCountList
	for _, project := range projects {
		for _, kind := range searchIndexedKinds {
			if r.parameters.kinds.ranks(kind) {
				lists = append(lists, &o5bCountList{project: project, kind: kind, frontier: math.Inf(1)})
			}
		}
	}
	listProjects, kinds := make([]string, len(lists)), make([]string, len(lists))
	for i, list := range lists {
		listProjects[i], kinds[i] = list.project, list.kind
	}
	total, take := 0, 0
	for first := true; total < o5bCountLimit; first = false {
		take = max(o5bCountLimit-total, 2*take)
		frontiers, lasts := make([]float64, len(lists)), make([]string, len(lists))
		for i, list := range lists {
			frontiers[i], lasts[i] = list.frontier, list.last
		}
		args := append(append([]any(nil), r.args...), word, listProjects, kinds, frontiers, lasts, take)
		var visible, own int64
		var slots, walked []int64
		var walkedFrontiers []float64
		var walkedLasts []string
		if err := tx.QueryRow(ctx, r.o5bCountStatement(first), args...).
			Scan(&visible, &own, &slots, &walked, &walkedFrontiers, &walkedLasts); err != nil {
			return 0, err
		}
		total += int(visible)
		if first {
			total += int(own)
		}
		var read int64
		for i, slot := range slots {
			list := lists[slot-1]
			list.frontier, list.last = walkedFrontiers[i], walkedLasts[i]
			read += walked[i]
		}
		// A statement that read fewer rows than it could read every list to its end.
		if read < int64(take) {
			break
		}
	}
	return min(total, o5bCountLimit), nil
}

// o5bCountProjects is the projects whose lists the count walks: the project or projects the
// request names, or every project whose postings hold word.
func (r impactRead) o5bCountProjects(ctx context.Context, tx pgx.Tx, word string) ([]string, error) {
	switch {
	case r.parameters.projectScope() == searchSeveralProjects:
		var projects []string
		for _, project := range r.parameters.projects {
			if !slices.Contains(projects, project) {
				projects = append(projects, project)
			}
		}
		return projects, nil
	case r.parameters.project != "":
		return []string{r.parameters.project}, nil
	}
	rows, err := tx.Query(ctx, o5bCountProjectsSQL, word)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// o5bWalk is O5's walk of one project and kind (impactRead.walk), held as state so that the batch
// change can run every walk of a request one round at a time. Its lists, frontiers, round ids and
// best change exactly as walk's do; only the statements that read the postings and score the ids
// are shared with the other walks of the round.
type o5bWalk struct {
	project, kind string
	lists         []impactList
	frontiers     []float64
	seen          map[string]struct{}
	ids           []string
	best          []impactCandidate
	// at is the list the round's pass under way reads next, passing whether a pass is under way,
	// advanced whether it has read a posting, and filled whether the round's ids are complete.
	at                        int
	passing, advanced, filled bool
	done                      bool
}

// o5bNeedsPostings reports whether the list's next posting needs a posting read first, as
// impactList.next would make one.
func (l *impactList) o5bNeedsPostings() bool {
	return l.at == len(l.buffer) && !l.exhausted
}

// o5bFill takes a posting read's rows into the list, as impactList.next does.
func (l *impactList) o5bFill(rows []impactPosting) {
	l.buffer = append(l.buffer[:0], rows...)
	l.at = 0
	l.exhausted = len(rows) < impactBatchSize
}

// o5bTake is impactList.next for a list that needs no posting read.
func (l *impactList) o5bTake() (impactPosting, bool) {
	if l.at == len(l.buffer) {
		return impactPosting{}, false
	}
	p := l.buffer[l.at]
	l.at++
	l.started, l.last = true, p
	return p, true
}

// fill runs walk's round-robin passes until the round's ids are complete, answering true, or
// until the list the pass reads next needs a posting read, answering false. Each pass reads every
// list once, as walk's does, and a new pass starts only while the round holds fewer than
// impactBatchSize ids and the pass before read a posting.
func (w *o5bWalk) fill() bool {
	for {
		if !w.passing {
			if len(w.ids) >= impactBatchSize {
				return true
			}
			w.passing, w.advanced, w.at = true, false, 0
		}
		for ; w.at < len(w.lists); w.at++ {
			list := &w.lists[w.at]
			if list.o5bNeedsPostings() {
				return false
			}
			p, ok := list.o5bTake()
			if !ok {
				w.frontiers[w.at] = 0
				continue
			}
			w.advanced, w.frontiers[w.at] = true, p.score
			if _, exists := w.seen[p.id]; !exists {
				w.seen[p.id] = struct{}{}
				w.ids = append(w.ids, p.id)
			}
		}
		w.passing = false
		if !w.advanced {
			return true
		}
	}
}

// o5bPostingRead is one list's posting read in a round's shared statement.
type o5bPostingRead struct {
	walk *o5bWalk
	list int
}

// o5bWalks runs O5's walks of every readable project and ranked kind, in O5's order, as walk runs
// each, and answers their best rows in that order. Each round reads every list that the passes of
// every walk reach without a posting in hand in one statement (o5bPostingBatchSQL), as many times
// as the passes need, and then scores every walk's ids in one statement
// (o5bQueryBestBatchStatement); each walk stops by its own threshold, as walk stops.
func (r impactRead) o5bWalks(ctx context.Context, tx pgx.Tx, projects []string) ([]impactCandidate, error) {
	var walks []*o5bWalk
	for _, project := range projects {
		for _, kind := range searchIndexedKinds {
			if !r.parameters.kinds.ranks(kind) {
				continue
			}
			w := &o5bWalk{project: project, kind: kind, lists: make([]impactList, len(r.words)),
				frontiers: make([]float64, len(r.words)), seen: make(map[string]struct{}, impactBatchSize)}
			for i, word := range r.words {
				w.lists[i].word = word
			}
			walks = append(walks, w)
		}
	}
	statement := r.o5bQueryBestBatchStatement()
	for {
		var active []int
		for index, w := range walks {
			if !w.done {
				active = append(active, index)
			}
		}
		if len(active) == 0 {
			break
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for _, index := range active {
			w := walks[index]
			w.ids = w.ids[:0]
			clear(w.seen)
			w.passing, w.filled = false, false
		}
		for {
			var reads []o5bPostingRead
			for _, index := range active {
				w := walks[index]
				if w.filled {
					continue
				}
				if w.fill() {
					w.filled = true
					continue
				}
				// Every list from here to the pass's end is read in this pass, so each that
				// needs a posting read takes it now, with the arguments walk would send it.
				for list := w.at; list < len(w.lists); list++ {
					if w.lists[list].o5bNeedsPostings() {
						reads = append(reads, o5bPostingRead{walk: w, list: list})
					}
				}
			}
			if len(reads) == 0 {
				break
			}
			if err := r.o5bReadPostings(ctx, tx, reads); err != nil {
				return nil, err
			}
		}
		var kinds, ids []string
		var owners []int64
		scored := 0
		for _, index := range active {
			w := walks[index]
			if len(w.ids) == 0 {
				w.done = true
				continue
			}
			scored++
			sent := make(map[string]struct{}, len(w.ids)+len(w.best))
			for _, id := range w.ids {
				sent[id] = struct{}{}
				kinds, ids, owners = append(kinds, w.kind), append(ids, id), append(owners, int64(index))
			}
			for _, c := range w.best {
				if _, exists := sent[c.id]; !exists {
					sent[c.id] = struct{}{}
					kinds, ids, owners = append(kinds, w.kind), append(ids, c.id), append(owners, int64(index))
				}
			}
		}
		if scored == 0 {
			break
		}
		best, err := r.o5bQueryBestBatch(ctx, tx, statement, kinds, ids, owners)
		if err != nil {
			return nil, err
		}
		for _, index := range active {
			w := walks[index]
			if w.done {
				continue
			}
			w.best = best[int64(index)]
			if len(w.best) >= contracts.SearchKindDepth && impactThreshold(w.frontiers) < w.best[len(w.best)-1].score {
				w.done = true
			}
		}
	}
	var candidates []impactCandidate
	for _, w := range walks {
		candidates = append(candidates, w.best...)
	}
	return candidates, nil
}

// o5bReadPostings sends reads as one statement, each list with the arguments
// impactList.postingArguments gives it, and fills each list with its rows.
func (r impactRead) o5bReadPostings(ctx context.Context, tx pgx.Tx, reads []o5bPostingRead) error {
	words, projects, kinds := make([]string, len(reads)), make([]string, len(reads)), make([]string, len(reads))
	frontiers, lasts := make([]float64, len(reads)), make([]string, len(reads))
	for i, read := range reads {
		arguments := read.walk.lists[read.list].postingArguments(read.walk.project, read.walk.kind)
		words[i], projects[i], kinds[i] = arguments[0].(string), arguments[1].(string), arguments[2].(string)
		frontiers[i], lasts[i] = arguments[3].(float64), arguments[4].(string)
	}
	rows, err := tx.Query(ctx, o5bPostingBatchSQL, words, projects, kinds, frontiers, lasts)
	if err != nil {
		return err
	}
	defer rows.Close()
	buffers := make([][]impactPosting, len(reads))
	for rows.Next() {
		var slot int64
		var p impactPosting
		if err := rows.Scan(&slot, &p.id, &p.score); err != nil {
			return err
		}
		buffers[slot-1] = append(buffers[slot-1], p)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i, read := range reads {
		read.walk.lists[read.list].o5bFill(buffers[i])
	}
	return nil
}

// o5bQueryBestBatch runs the round's scoring statement and answers each walk's best rows, in the
// order queryBest answers one walk's.
func (r impactRead) o5bQueryBestBatch(ctx context.Context, tx pgx.Tx, statement string, kinds, ids []string, owners []int64) (map[int64][]impactCandidate, error) {
	rows, err := tx.Query(ctx, statement, r.bestArguments(kinds, ids, owners)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	best := make(map[int64][]impactCandidate)
	for rows.Next() {
		var owner int64
		var c impactCandidate
		if err := rows.Scan(&owner, &c.kind, &c.id, &c.score, &c.updated); err != nil {
			return nil, err
		}
		best[owner] = append(best[owner], c)
	}
	return best, rows.Err()
}

// o5bSelectFiltered is the filter change: where the request sets a time or status filter and at
// most impactGINCutover rows of its ranked kinds pass one of them, it counts and ranks those rows
// alone, and answers taken. Every visible match the filter passes is one of those rows, so the
// count is O5's. The ranking reads every one of them that O5's branch for this query can rank:
// all of them on the GIN branch, and on the posting branch those that author-gin or a walk reads
// (o5bFilterSource); the best of each kind are then O5's best. Past the cutover it answers
// nothing taken, and the request runs the other changes' path.
func (r impactRead) o5bSelectFiltered(ctx context.Context, tx pgx.Tx) (selection impactSelection, taken bool, err error) {
	var driver o5bFilterDriver
	chosen := false
	for _, candidate := range r.o5bFilterDrivers() {
		var rows int
		if err := tx.QueryRow(ctx, r.o5bFilterCandidatesStatement(candidate), r.args...).Scan(&rows); err != nil {
			return selection, false, err
		}
		if rows <= impactGINCutover {
			driver, chosen = candidate, true
			break
		}
	}
	if !chosen {
		return selection, false, nil
	}
	selection.path = "filter"
	if err := tx.QueryRow(ctx, r.o5bFilterCountStatement(driver), r.args...).Scan(&selection.total); err != nil {
		return selection, true, err
	}
	if selection.total == 0 {
		return selection, true, nil
	}
	selection.rarest = impactGINCutover + 1
	if len(r.words) > 1 {
		if selection.rarest, err = r.rarest(ctx, tx); err != nil {
			return selection, true, err
		}
	}
	if len(r.words) == 0 || len(r.words) > 1 && selection.rarest <= impactGINCutover {
		selection.candidates, err = r.queryBest(ctx, tx, r.o5bFilterBestStatement(driver, false))
		return selection, true, err
	}
	projects, err := r.o5bReadableProjects(ctx, tx)
	if err != nil {
		return selection, true, err
	}
	selection.candidates, err = r.queryBest(ctx, tx, r.o5bFilterBestStatement(driver, true), r.words, projects)
	return selection, true, err
}
