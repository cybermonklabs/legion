package boardrank

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	sequenceCount  = 200
	sequenceStream = 0x9E3779B97F4A7C15
	sequenceMost   = 5
	projectMost    = 5
	numberMost     = 9
)

var (
	sequenceProjects = []string{"AA", "BB", "CC"}
	sequenceRows     = []int{1, 2, 3, 9, 10, 11, 99, 100, 101, 200, 999, 1000}
	sequenceShapes   = []int{
		shapeBoth, shapeBoth, shapeBoth, shapeFar, shapeFar,
		shapeAfter, shapeAfter, shapeAfter, shapeBefore, shapeBefore, shapeBefore,
		shapeEnd, shapeInvalid,
	}
)

const (
	shapeBoth = iota
	shapeFar
	shapeAfter
	shapeBefore
	shapeEnd
	shapeInvalid
)

type request struct {
	move, invalid bool
	self          string
	after, before *string
	project       string
	parent        string
	key           string
}

func (r request) String() string {
	if r.move {
		return fmt.Sprintf("move %s after %s before %s", r.self, named(neighbourKey(r.after)), named(neighbourKey(r.before)))
	}
	return fmt.Sprintf("create %s under %s", r.key, named(r.parent))
}

type board struct {
	projects []string
	order    []string
	numbers  map[string]int
	parentOf map[string]string
	at       int
}

type tally struct {
	requests, moves, creates, renumbers, shared, refusals, invalid, refusedValid int
}

type sequence struct {
	seed  uint64
	cards [][3]any
	done  []request
}

type outcome struct {
	crash     string
	err       error
	renumber  bool
	sharedOne bool
}

// TestRequestSequencesNeverPanicAndKeepTheOrderTheyName runs sequences of board moves and issue
// creates over boards whose ranks are the zero-padded row numbers migration 0015 wrote, the keys
// rank.Between makes from them, the prefixes of a row number that a run of zeros separates from it,
// and ranks that repeat. Every request takes the path of its caller: PlanMove, Allocate, WriteRun
// and the moved issue's rank in one transaction for a move, and NewIssueRank with the insert of the
// issue for a create. After each request the board order must hold the moved issue after the issue
// the request named to go after and before the one it named to go before, a new issue after its
// parent, and every issue the request did not move in the order it already had. A panic of
// rank.Between, which no caller may reach, and a refused request that changed the board, fail the
// test with the seed of the sequence and its requests.
func TestRequestSequencesNeverPanicAndKeepTheOrderTheyName(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `insert into projects (key, name, default_assignee)
		select key, key, 'alice' from unnest($1::text[]) as key`, sequenceProjects); err != nil {
		t.Fatalf("seed the projects %v: %v", sequenceProjects, err)
	}
	counts := tally{}
	for seed := range uint64(sequenceCount) {
		runSequence(t, database, seed, &counts)
	}
	t.Logf("%d sequences, %d requests: %d moves, %d creates, %d moves that renumbered a run, %d creates that took the rank they go after, %d refusals (%d invalid requests, %d valid requests refused)",
		sequenceCount, counts.requests, counts.moves, counts.creates, counts.renumbers, counts.shared, counts.refusals, counts.invalid, counts.refusedValid)
	switch {
	case counts.moves == 0 || counts.creates == 0:
		t.Fatalf("the sequences made %d moves and %d creates; the test reads nothing of a kind it never ran", counts.moves, counts.creates)
	case counts.renumbers == 0:
		t.Fatal("no move gave the issues of a run new ranks; the boards leave no place where too few keys fit")
	case counts.shared == 0:
		t.Fatal("no create took the rank it goes after; the boards leave no parent with no key above it")
	case counts.refusedValid > 0:
		t.Fatalf("%d valid requests were refused", counts.refusedValid)
	case counts.refusals*3 > counts.requests:
		t.Fatalf("%d of %d requests were refused; a refusal must not be the common case", counts.refusals, counts.requests)
	}
}

func runSequence(t *testing.T, database *store.Store, seed uint64, counts *tally) {
	t.Helper()
	random := rand.New(rand.NewPCG(seed, sequenceStream))
	cards, projects := seedCards(random)
	seedSequenceBoard(t, database, cards)
	state := &board{projects: projects, numbers: map[string]int{}, parentOf: map[string]string{}}
	for _, card := range cards {
		key := card[0].(string)
		if next := numberOf(key) + 1; next > state.numbers[projectOf(key)] {
			state.numbers[projectOf(key)] = next
		}
	}
	state.order = oneOrder(t, database)
	linkParents(t, database, random, state)
	run := &sequence{seed: seed, cards: cards}
	for range 2 + random.IntN(sequenceMost) {
		req := pickRequest(random, state)
		run.done = append(run.done, req)
		before := state.order
		result := applyRequest(t, database, req, state)
		state.order = oneOrder(t, database)
		counts.requests++
		if req.invalid {
			counts.invalid++
		}
		if req.move {
			counts.moves++
		} else {
			counts.creates++
		}
		switch {
		case result.crash != "":
			failSequence(t, run, "the request reached a panic: %s", result.crash)
		case result.err != nil && !refused(result.err):
			failSequence(t, run, "the request failed: %v", result.err)
		case result.err != nil:
			counts.refusals++
			if !req.invalid {
				counts.refusedValid++
			}
			if !slices.Equal(state.order, before) {
				failSequence(t, run, "the refused request (%v) changed the board order from %v to %v", result.err, before, state.order)
			}
			continue
		}
		if result.renumber {
			counts.renumbers++
		}
		if result.sharedOne {
			counts.shared++
		}
		checkRequest(t, run, req, before, state.order)
	}
}

func applyRequest(t *testing.T, database *store.Store, req request, state *board) (result outcome) {
	t.Helper()
	defer func() {
		if value := recover(); value != nil {
			result.crash = fmt.Sprintf("%v\n%s", value, debug.Stack())
		}
	}()
	if req.move {
		return applyMoveRequest(t, database, req)
	}
	return applyCreateRequest(t, database, req, state)
}

func applyMoveRequest(t *testing.T, database *store.Store, req request) outcome {
	t.Helper()
	ctx := context.Background()
	plan, err := PlanMove(ctx, database.Pool, everyProject, req.self, req.after, req.before)
	if err != nil {
		return outcome{err: err}
	}
	tx := begin(t, database)
	placed, err := Allocate(ctx, tx, everyProject, plan)
	if err != nil {
		_ = tx.Rollback(ctx)
		return outcome{err: err}
	}
	if err := WriteRun(ctx, tx, placed.Rewritten); err != nil {
		_ = tx.Rollback(ctx)
		return outcome{err: err}
	}
	if _, err := tx.Exec(ctx, `update issues set rank = $2 where key = $1`, req.self, placed.Rank); err != nil {
		_ = tx.Rollback(ctx)
		return outcome{err: err}
	}
	return outcome{err: tx.Commit(ctx), renumber: len(placed.Rewritten) > 0}
}

func applyCreateRequest(t *testing.T, database *store.Store, req request, state *board) outcome {
	t.Helper()
	ctx := context.Background()
	tx := begin(t, database)
	issueRank, err := NewIssueRank(ctx, tx, req.project, req.parent)
	if err != nil {
		_ = tx.Rollback(ctx)
		return outcome{err: err}
	}
	var shared bool
	if err := tx.QueryRow(ctx, `select exists (select from issues where project_key = $1 and rank = $2)`,
		req.project, issueRank).Scan(&shared); err != nil {
		_ = tx.Rollback(ctx)
		return outcome{err: err}
	}
	state.at++
	if _, err := tx.Exec(ctx, `insert into issues (key, project_key, number, title, created_by, rank, parent_key, created_at)
		values ($1, $2, $3, $1, '{"kind":"user","id":"alice"}', $4, nullif($5, ''), $6)`,
		req.key, req.project, numberOf(req.key), issueRank, req.parent,
		time.Date(2026, 6, 1, 0, 0, state.at, 0, time.UTC)); err != nil {
		_ = tx.Rollback(ctx)
		return outcome{err: err}
	}
	if err := tx.Commit(ctx); err != nil {
		return outcome{err: err}
	}
	state.numbers[req.project] = numberOf(req.key) + 1
	return outcome{sharedOne: shared}
}

func checkRequest(t *testing.T, run *sequence, req request, before, after []string) {
	t.Helper()
	moved := req.key
	if req.move {
		moved = req.self
	}
	at := slices.Index(after, moved)
	if at < 0 {
		failSequence(t, run, "%s is not on the board after its own request: %v", moved, after)
	}
	for _, side := range []struct {
		key   string
		below bool
	}{{neighbourKey(req.after), true}, {neighbourKey(req.before), false}, {req.parent, true}} {
		if side.key == "" {
			continue
		}
		place := slices.Index(after, side.key)
		if place < 0 || (side.below && place > at) || (!side.below && place < at) {
			failSequence(t, run, "%s stands at %d and the issue it names, %s, at %d, in %v",
				moved, at, side.key, place, after)
		}
	}
	if req.move {
		checkNextTo(t, run, req, before, after, at)
	}
	if req.move && req.after == nil && req.before == nil || !req.move && req.parent == "" {
		for _, key := range after[at+1:] {
			if projectOf(key) == projectOf(moved) {
				failSequence(t, run, "%s names no issue, so it goes last in project %s, but %s stands after it in %v",
					moved, projectOf(moved), key, after)
			}
		}
	}
	kept := slices.Delete(slices.Clone(after), at, at+1)
	want := before
	if req.move {
		want = slices.Delete(slices.Clone(before), slices.Index(before, moved), slices.Index(before, moved)+1)
	}
	if !slices.Equal(kept, want) {
		failSequence(t, run, "the issues the request did not move stand %v, and stood %v", kept, want)
	}
}

func checkNextTo(t *testing.T, run *sequence, req request, before, after []string, at int) {
	t.Helper()
	prior := slices.Clone(before)
	prior = slices.Delete(prior, slices.Index(prior, req.self), slices.Index(prior, req.self)+1)
	if req.after == nil && req.before == nil {
		return
	}
	if req.after != nil && req.before != nil &&
		slices.Index(prior, *req.after)+1 != slices.Index(prior, *req.before) {
		return
	}
	if req.after != nil && slices.Index(after, *req.after) != at-1 {
		failSequence(t, run, "%s stands at %d, and %s, the issue it names to go after and whose neighbour it was to take, at %d, in %v",
			req.self, at, *req.after, slices.Index(after, *req.after), after)
	}
	if req.before != nil && slices.Index(after, *req.before) != at+1 {
		failSequence(t, run, "%s stands at %d, and %s, the issue it names to go before and whose neighbour it was to take, at %d, in %v",
			req.self, at, *req.before, slices.Index(after, *req.before), after)
	}
}

func failSequence(t *testing.T, run *sequence, format string, args ...any) {
	t.Helper()
	requests := make([]string, len(run.done))
	for i, req := range run.done {
		requests[i] = req.String()
	}
	t.Fatalf("seed %d, requests [%s]: %s\nthe board it began with, as key, rank and second of creation: %v",
		run.seed, strings.Join(requests, "; "), fmt.Sprintf(format, args...), run.cards)
}

func refused(err error) bool {
	return errors.Is(err, ErrPlanChanged) || errors.Is(err, ErrSelfNeighbour) ||
		errors.Is(err, ErrMissingNeighbour) || errors.Is(err, ErrUnordered)
}

func pickRequest(random *rand.Rand, state *board) request {
	if room := roomyProjects(state); len(room) > 0 && (len(state.order) < 2 || random.IntN(3) == 0) {
		return createRequest(random, state, room)
	}
	return moveRequest(random, state)
}

func createRequest(random *rand.Rand, state *board, room []string) request {
	project := room[random.IntN(len(room))]
	req := request{project: project, key: fmt.Sprintf("%s-%d", project, state.numbers[project])}
	if parents := parentCandidates(state, project); len(parents) > 0 && random.IntN(4) > 0 {
		req.parent = parents[random.IntN(len(parents))]
	}
	return req
}

func moveRequest(random *rand.Rand, state *board) request {
	req := request{move: true, self: state.order[random.IntN(len(state.order))]}
	others := slices.Clone(state.order)
	others = slices.Delete(others, slices.Index(others, req.self), slices.Index(others, req.self)+1)
	shape := sequenceShapes[random.IntN(len(sequenceShapes))]
	if len(others) < 2 && (shape == shapeBoth || shape == shapeFar || shape == shapeInvalid) {
		shape = shapeAfter
	}
	if len(others) == 0 {
		return req
	}
	switch shape {
	case shapeBoth:
		low := random.IntN(len(others) - 1)
		req.after, req.before = &others[low], &others[low+1]
	case shapeFar:
		low := random.IntN(len(others) - 1)
		req.after, req.before = &others[low], &others[low+1+random.IntN(len(others)-low-1)]
	case shapeAfter:
		req.after = &others[random.IntN(len(others))]
	case shapeBefore:
		req.before = &others[random.IntN(len(others))]
	case shapeEnd:
	case shapeInvalid:
		req.invalid = true
		switch random.IntN(3) {
		case 0:
			req.after = &req.self
		case 1:
			missing := "ZZ-9"
			req.before = &missing
		default:
			low := random.IntN(len(others) - 1)
			req.after, req.before = &others[low+1], &others[low]
		}
	}
	return req
}

func roomyProjects(state *board) []string {
	var room []string
	for _, project := range state.projects {
		if state.numbers[project] <= numberMost {
			room = append(room, project)
		}
	}
	return room
}

func parentCandidates(state *board, project string) []string {
	var found []string
	for _, key := range state.order {
		if projectOf(key) == project {
			found = append(found, key)
		}
	}
	return found
}

func linkParents(t *testing.T, database *store.Store, random *rand.Rand, state *board) {
	t.Helper()
	for range random.IntN(3) {
		var pairs [][2]string
		for at, parent := range state.order {
			for _, child := range state.order[at+1:] {
				if projectOf(child) == projectOf(parent) && state.parentOf[child] == "" {
					pairs = append(pairs, [2]string{parent, child})
				}
			}
		}
		if len(pairs) == 0 {
			return
		}
		pair := pairs[random.IntN(len(pairs))]
		if _, err := database.Pool.Exec(context.Background(), `update issues set parent_key = $2 where key = $1`, pair[1], pair[0]); err != nil {
			t.Fatalf("make %s the parent of %s: %v", pair[0], pair[1], err)
		}
		state.parentOf[pair[1]] = pair[0]
	}
}

func seedSequenceBoard(t *testing.T, database *store.Store, cards [][3]any) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `delete from issues`); err != nil {
		t.Fatalf("clear the board of the sequence before it: %v", err)
	}
	keys, ranks := make([]string, len(cards)), make([]string, len(cards))
	seconds := make([]int, len(cards))
	for at, card := range cards {
		keys[at], ranks[at], seconds[at] = card[0].(string), card[1].(string), card[2].(int)
	}
	if _, err := database.Pool.Exec(ctx, `insert into issues (key, project_key, number, title, created_by, rank, created_at)
		select card.key, left(card.key, length(card.key) - 2), right(card.key, 1)::int, card.key,
			'{"kind":"user","id":"alice"}', card.rank, timestamptz '2026-01-01 00:00:00Z' + card.second * interval '1 second'
		from unnest($1::text[], $2::text[], $3::int[]) as card(key, rank, second)`, keys, ranks, seconds); err != nil {
		t.Fatalf("seed the issues %v: %v", keys, err)
	}
}

func seedCards(random *rand.Rand) ([][3]any, []string) {
	groups := rankGroups(random)
	projects := sequenceProjects[:2+random.IntN(len(sequenceProjects)-1)]
	var cards [][3]any
	for _, project := range projects {
		for at, value := range projectRanks(random, groups) {
			cards = append(cards, [3]any{fmt.Sprintf("%s-%d", project, at+1), value, 0})
		}
	}
	seconds := make([]int, len(cards))
	for at := range seconds {
		seconds[at] = at + 1
	}
	random.Shuffle(len(seconds), func(i, j int) { seconds[i], seconds[j] = seconds[j], seconds[i] })
	for at := range cards {
		cards[at][2] = seconds[at]
	}
	return cards, projects
}

func projectRanks(random *rand.Rand, groups [][]string) []string {
	var ranks []string
	for range 1 + random.IntN(2) {
		ranks = append(ranks, groups[random.IntN(len(groups))]...)
	}
	if random.IntN(2) == 0 {
		ranks = append(ranks, ranks[random.IntN(len(ranks))])
	}
	slices.Sort(ranks)
	if key, ok := betweenRank(random, ranks); ok {
		ranks = append(ranks, key)
	}
	random.Shuffle(len(ranks), func(i, j int) { ranks[i], ranks[j] = ranks[j], ranks[i] })
	ranks = ranks[:min(len(ranks), projectMost)]
	slices.Sort(ranks)
	return ranks
}

func betweenRank(random *rand.Rand, ranks []string) (string, bool) {
	switch random.IntN(3) {
	case 0:
		return rank.Between(ranks[len(ranks)-1], ""), true
	case 1:
		if rank.Fits("", ranks[0]) {
			return rank.Between("", ranks[0]), true
		}
	default:
		if len(ranks) > 1 {
			at := random.IntN(len(ranks) - 1)
			if rank.Fits(ranks[at], ranks[at+1]) {
				return rank.Between(ranks[at], ranks[at+1]), true
			}
		}
	}
	return "", false
}

func rankGroups(random *rand.Rand) [][]string {
	rows := slices.Clone(sequenceRows)
	random.Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
	var groups [][]string
	for _, row := range rows[:4+random.IntN(4)] {
		value := fmt.Sprintf("%020d", row)
		group := []string{value}
		for zeros := 1; zeros <= 3; zeros++ {
			if cut, ok := trimmedRank(value, zeros); ok && random.IntN(3) > 0 {
				group = append(group, cut)
			}
		}
		slices.Sort(group)
		groups = append(groups, group)
	}
	return groups
}

func trimmedRank(value string, zeros int) (string, bool) {
	if zeros >= len(value) || !strings.HasSuffix(value, strings.Repeat("0", zeros)) {
		return "", false
	}
	cut := value[:len(value)-zeros]
	if strings.Trim(cut, "0") == "" {
		return "", false
	}
	return cut, true
}

func projectOf(key string) string { return key[:len(key)-2] }

func numberOf(key string) int { return int(key[len(key)-1] - '0') }

func neighbourKey(key *string) string {
	if key == nil {
		return ""
	}
	return *key
}

func named(key string) string {
	if key == "" {
		return "none"
	}
	return key
}
