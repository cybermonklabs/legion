// Package enum walks every reuse request of a stated bound, so the comparison with the proved
// rule, the coverage counts and the mutation runner drive one instrument.
//
// Product is the declared size of the bound, computed from the declared size of each axis and not
// from the axes themselves: a walk that loses a value of an axis visits another number and fails.
// New holds each axis to more than its size, because a value replaced by a copy of its neighbour
// leaves the size alone: the values of an axis must all differ, and the freshness axis must hold
// two values one nanosecond apart that R12 puts on opposite sides of its limit. A decision is made
// one nanosecond past a whole hour, so a limit read in any coarser unit takes the two for one.
//
// Each record the bound names is built once and held to what was asked for it, so an axis cannot
// leave the bound by collapsing into another: a constructor that always completes, drops a read
// or keeps the caller's slices takes its axis out of the bound loudly. Each record set a request
// carries is held to the records and the unreadable names it was built from, in that order, so a
// set that hands back fewer records than it was given cannot quietly shrink the bound.
//
// One tier is read from the types and not named here: Fields holds the requests that differ from
// a few starting ones in one place, for every place the type of a request has.
//
// Each freshness value of the bound carries the verdict R12 gives it, written here from the
// requirement one value at a time, so the harness and the decision cannot agree by sharing a
// reading of it. A value marked stricter is one R12's words do not refuse and the decision does,
// which no stored pass may rest on: a full run that has not happened yet, and a decision with no
// clock to date one by.
//
// The harness reads a request by its own rules: it renders the line the proved rule is given,
// tells one answer from another and classes a case from the request alone, calling no function
// of the package under test, so the decision and the instrument that judges it cannot agree by
// sharing one reading.
package enum

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/reuse"
	"github.com/sjawhar/legion/tools/reuse/internal/fields"
)

// The declared size of each axis.
const (
	Kinds           = 4
	Questions       = 3
	Freshnesses     = 7
	TierFreshnesses = 2
	Stricter        = 2
	Answers         = 5
	Worlds          = Answers * Answers
	ReadLists       = 1 + 2*Answers + 2*Answers*Answers
	UnitShapes      = 4
	Results         = 4
	Classes         = 12
	Refusals        = 18
	Callers         = 7
	PairAnswers     = 3
	PairWorlds      = PairAnswers * PairAnswers
	PairReadLists   = 1 + 2*PairAnswers
	PairShapes      = UnitShapes * 2 * 2 * PairReadLists * 2 * 2
	RecordShapes    = UnitShapes * 2 * Results * ReadLists * 2 * 2
	ThreeWorlds     = Answers * Answers * Answers
	Separators      = 1 + 128 - 26 - 26 - 10
)

// The declared size of each tier of the bound, and of the whole.
const (
	// Refused holds the requests with a record that cannot be read: alone, before a record that
	// holds and after one, and a name the store could not read with and without such a record.
	Refused = Kinds * (Refusals*3 + 2)
	// Misbehaving holds every ordered pair of record classes under each caller that changes what
	// it handed over, answers one question twice differently, or hands over nothing.
	Misbehaving = Callers * Classes * Classes
	// Fields holds the starting requests of fields.go and each request that differs from one of
	// them in one place: a field, an element more or less of a list or a map, an element beside a
	// changed copy of itself, or two neighbours swapped. The places are read from the type of a
	// request, so the count moves with the types, and a type that gains a field moves it. A record
	// whose content was changed is sent under the identity it had, which it left and which makes
	// it unreadable, and under the identity of its new content.
	Fields = 31423
	// Joined holds, for no text at all and for each ASCII character that is no letter and no
	// digit, the requests whose names are one text once that is written between their parts: two
	// units, each asked about over a record of the other, and two questions that one decision
	// asks, so a unit or a question known by its joined name is taken for the other here.
	Joined = 8 * Separators
	// Triples holds every ordered triple of record classes, over three questions.
	Triples = 2 * Classes * Classes * Classes
	// Empty holds every request with no record at all, over every world of the three questions,
	// so the refusal for want of a record is answered as often as any other.
	Empty = Kinds * Freshnesses * ThreeWorlds
	// Singles holds every request with one record, over the whole space of one record.
	Singles = Kinds * Freshnesses * Worlds * RecordShapes
	// Pairs holds every request with two records, over a reduced space of one record.
	Pairs = 2 * PairWorlds * PairShapes * PairShapes

	Product = Refused + Misbehaving + Fields + Joined + Triples + Empty + Singles + Pairs
)

const (
	trustedWriter = "trusted-writer"
	otherWriter   = "other-writer"
	notUTF8       = "\xff"
	eightDays     = 8 * 24 * time.Hour
)

type freshness struct {
	value    reuse.Freshness
	inside   bool
	stricter bool
}

var (
	kinds = []reuse.UnitKind{reuse.UnitTest, reuse.UnitModuleBuild, reuse.UnitPipelineStage, reuse.UnitAnalysisStep}

	questions = []reuse.Question{{Kind: "decl", Name: "q0"}, {Kind: "file", Name: "q0"}, {Kind: "decl", Name: "q1"}}

	answers = []reuse.Answer{
		{Absent: true},
		{Hash: "h0"},
		{Hash: absentAnswer},
		{Hash: ""},
		{Hash: "h1" + delimiters},
	}
	pairAnswers = answers[:3]

	results = []reuse.Result{
		{Kind: reuse.ResultPass, Hash: "r0"},
		{Kind: reuse.ResultPass, Hash: "r1"},
		{Kind: reuse.ResultFailure, Hash: "r0"},
		{Kind: reuse.ResultValue, Hash: "r0"},
	}

	decided = time.Unix(1_800_000_000, 1).UTC()
	noTime  = time.Time{}

	oneRun = freshness{value: reuse.Freshness{Newest: decided, Complete: true, Now: decided}, inside: true}
	noRun  = freshness{value: reuse.Freshness{Newest: noTime, Complete: true, Now: decided}}

	freshnesses = []freshness{
		oneRun,
		{value: reuse.Freshness{Newest: decided.Add(-eightDays), Complete: true, Now: decided}, inside: true},
		{value: reuse.Freshness{Newest: decided.Add(-eightDays - time.Nanosecond), Complete: true, Now: decided}},
		{value: reuse.Freshness{Newest: decided.Add(time.Nanosecond), Complete: true, Now: decided}, stricter: true},
		{value: reuse.Freshness{Newest: decided, Complete: false, Now: decided}},
		{value: reuse.Freshness{Newest: decided, Complete: true, Now: noTime}, stricter: true},
		noRun,
	}
	tierFreshnesses = []freshness{oneRun, noRun}
)

type candidate struct {
	record    reuse.Record
	withdrawn bool
}

// Walker visits the requests of the bound. It holds each record of the bound, built once.
type Walker struct {
	singles     [][]candidate
	pairs       [2][]candidate
	classes     [3][]candidate
	refused     map[reuse.UnitKind][]reuse.Record
	refusedByID map[reuse.RecordID][]reuse.Record
	holding     map[reuse.UnitKind]reuse.Record
	fields      [][]reuse.Request
	joined      []reuse.Request
	content     map[reuse.RecordID]reuse.Record

	faults sync.Mutex
	fault  error
}

// New builds the records of the bound, holds each of them to what the bound asked for it and to
// the stored form of a record, holds every axis to its declared size and to values that all
// differ, and checks the freshness values against R12.
func New() (*Walker, error) {
	w := &Walker{
		refused:     map[reuse.UnitKind][]reuse.Record{},
		refusedByID: map[reuse.RecordID][]reuse.Record{},
		holding:     map[reuse.UnitKind]reuse.Record{},
		content:     map[reuse.RecordID]reuse.Record{},
	}
	for _, kind := range kinds {
		w.singles = append(w.singles, w.space(kind, "run-0", results, readLists(answers, 2)))
		w.refused[kind] = w.refusedRecords(kind)
		for _, bad := range w.refused[kind] {
			w.refuse(bad)
		}
		w.holding[kind] = w.build(asked(kind), results[0], "run-9", "commit", trustedWriter, nil, true)
	}
	for at := range w.pairs {
		w.pairs[at] = w.space(reuse.UnitTest, fmt.Sprintf("run-%d", at), results[:2], readLists(pairAnswers, 1))
	}
	for at := range w.classes {
		w.classes[at] = w.classRecords(fmt.Sprintf("run-%d", at))
	}
	w.fields = w.fieldRequests()
	w.joined = w.joinedRequests()
	return w, errors.Join(w.fault, checkFreshnesses(), w.checkAxes(axes{callers: callers, tierFreshnesses: tierFreshnesses}), w.checkStoredForm())
}

func (w *Walker) failed(err error) {
	w.faults.Lock()
	defer w.faults.Unlock()
	if w.fault == nil {
		w.fault = err
	}
}

func (w *Walker) failure() error {
	w.faults.Lock()
	defer w.faults.Unlock()
	return w.fault
}

func checkFreshnesses() error {
	if len(freshnesses) != Freshnesses {
		return fmt.Errorf("the bound names %d freshness values, declares %d", len(freshnesses), Freshnesses)
	}
	stricter := 0
	for _, f := range freshnesses {
		if !f.stricter {
			continue
		}
		stricter++
		if f.inside {
			return fmt.Errorf("the freshness %+v is marked stricter than R12 and allows a stored pass", f.value)
		}
	}
	if stricter != Stricter {
		return fmt.Errorf("%d freshness values refuse a stored pass that R12 allows, declares %d", stricter, Stricter)
	}
	if err := distinct("freshness values", values(freshnesses)); err != nil {
		return err
	}
	if !straddlesTheLimit() {
		return errors.New("no two freshness values of the bound lie one nanosecond apart on either side of the limit R12 sets, so a limit moved by a nanosecond is outside the bound")
	}
	return nil
}

func values(all []freshness) []reuse.Freshness {
	each := make([]reuse.Freshness, 0, len(all))
	for _, f := range all {
		each = append(each, f.value)
	}
	return each
}

func straddlesTheLimit() bool {
	for _, inside := range freshnesses {
		for _, outside := range freshnesses {
			if !inside.inside || outside.inside || outside.stricter {
				continue
			}
			if inside.value.Complete == outside.value.Complete && inside.value.Now == outside.value.Now &&
				outside.value.Newest == inside.value.Newest.Add(-time.Nanosecond) {
				return true
			}
		}
	}
	return false
}

type axes struct {
	callers         []func(*reuse.Request)
	tierFreshnesses []freshness
}

func (w *Walker) checkAxes(held axes) error {
	changed := 0
	for _, group := range w.fields {
		changed += len(group)
	}
	gaps := []error{
		distinct("unit kinds", kinds),
		sized("unit kinds", len(kinds), Kinds),
		distinct("questions", questions),
		sized("questions", len(questions), Questions),
		distinct("answers", answers),
		sized("answers", len(answers), Answers),
		distinct("answers of a pair", pairAnswers),
		sized("answers of a pair", len(pairAnswers), PairAnswers),
		distinct("results", results),
		sized("results", len(results), Results),
		distinct("tier freshness values", values(held.tierFreshnesses)),
		sized("tier freshness values", len(held.tierFreshnesses), TierFreshnesses),
		distinct("worlds", keys(worlds(answers), worldKey)),
		distinct("worlds of three questions", keys(worldsOfThree(answers), worldKey)),
		distinct("read lists", keys(readLists(answers, 2), readsLine)),
		distinct("read lists of a pair", keys(readLists(pairAnswers, 1), readsLine)),
		sized("worlds", len(worlds(answers)), Worlds),
		sized("worlds of three questions", len(worldsOfThree(answers)), ThreeWorlds),
		sized("read lists", len(readLists(answers, 2)), ReadLists),
		sized("read lists of a pair", len(readLists(pairAnswers, 1)), PairReadLists),
		distinct("misbehaving callers", w.callerKeys(held.callers)),
		sized("misbehaving callers", len(held.callers), Callers),
		distinct("requests whose names run together", keys(w.joined, fields.Text)),
		sized("requests whose names run together", len(w.joined), Joined),
		sized("requests that differ from a starting one in one place", changed, Fields),
	}
	for _, kind := range kinds {
		gaps = append(gaps, distinct("record units of a "+string(kind), keys(recordUnits(kind), unitKey)),
			sized("record units of a "+string(kind), len(recordUnits(kind)), UnitShapes),
			distinct("refused records of a "+string(kind), ids(candidatesOf(w.refused[kind]))),
			sized("refused records of a "+string(kind), len(w.refused[kind]), Refusals))
	}
	for at, pool := range w.singles {
		gaps = append(gaps, distinct(fmt.Sprintf("the records of a %s", kinds[at]), ids(pool)),
			sized(fmt.Sprintf("the records of a %s", kinds[at]), len(pool), RecordShapes))
	}
	for at, pool := range w.pairs {
		gaps = append(gaps, distinct(fmt.Sprintf("the records of place %d of a pair", at), ids(pool)),
			sized(fmt.Sprintf("the records of place %d of a pair", at), len(pool), PairShapes))
	}
	for at, pool := range w.classes {
		gaps = append(gaps, distinct(fmt.Sprintf("the record classes of place %d", at), ids(pool)),
			sized(fmt.Sprintf("the record classes of place %d", at), len(pool), Classes))
	}
	return errors.Join(gaps...)
}

func distinct[T comparable](what string, values []T) error {
	for i, value := range values {
		if at := slices.Index(values[:i], value); at >= 0 {
			return fmt.Errorf("the %s hold %v at both place %d and place %d, so the axis is one value short of its size", what, value, at, i)
		}
	}
	return nil
}

func sized(what string, got, declared int) error {
	if got != declared {
		return fmt.Errorf("the bound names %d %s, declares %d", got, what, declared)
	}
	return nil
}

func keys[T any](values []T, key func(T) string) []string {
	all := make([]string, 0, len(values))
	for _, value := range values {
		all = append(all, key(value))
	}
	return all
}

func ids(pool []candidate) []string {
	all := make([]string, 0, len(pool))
	for _, c := range pool {
		all = append(all, fmt.Sprintf("%s withdrawn=%t", c.record.ID, c.withdrawn))
	}
	return all
}

func candidatesOf(records []reuse.Record) []candidate {
	all := make([]candidate, 0, len(records))
	for _, rec := range records {
		all = append(all, candidate{record: rec})
	}
	return all
}

func worldKey(world reuse.AnswerMap) string {
	pairs := make([]string, 0, len(world))
	for q, a := range world {
		pairs = append(pairs, pair(q, a))
	}
	slices.Sort(pairs)
	return strings.Join(pairs, ",")
}

func unitKey(unit reuse.Unit) string { return unit.String() }

// Walk visits every request of the bound, the smallest tiers first, until visit returns false. A
// walk that was not stopped fails when it visited another number of requests than Product. A
// request may be changed by the decision it is given to, so a visitor reads it before that.
func (w *Walker) Walk(visit func(reuse.Request) bool) (int, error) {
	visited, stopped := 0, false
	send := func(req reuse.Request) bool {
		visited++
		stopped = !visit(req)
		return !stopped
	}
	_ = w.walkRefused(send) && w.walkMisbehaving(send) && w.walkFields(send) && w.walkJoined(send) && w.walkTriples(send) &&
		w.walkEmpty(send) && w.walkSingles(send) && w.walkPairs(send)
	if !stopped && visited != Product {
		return visited, fmt.Errorf("the walk visited %d requests, the bound declares %d", visited, Product)
	}
	return visited, w.failure()
}

func (w *Walker) walkRefused(send func(reuse.Request) bool) bool {
	for _, kind := range kinds {
		holds := w.holding[kind]
		for _, records := range [][]reuse.Record{nil, {holds}} {
			req := w.request(kind, oneRun, nil)
			req.Records = w.set(records, []string{"unreadable.json"})
			if !send(req) {
				return false
			}
		}
		for _, bad := range w.refused[kind] {
			for _, records := range [][]reuse.Record{{bad}, {bad, holds}, {holds, bad}} {
				req := w.request(kind, oneRun, nil)
				req.Records = w.set(records, nil)
				if !send(req) {
					return false
				}
			}
		}
	}
	return true
}

func (w *Walker) walkMisbehaving(send func(reuse.Request) bool) bool {
	for _, misbehave := range callers {
		for _, first := range w.classes[0] {
			for _, second := range w.classes[1] {
				req := w.request(reuse.UnitTest, oneRun, everyAnswer("h0"), first, second)
				misbehave(&req)
				if !send(req) {
					return false
				}
			}
		}
	}
	return true
}

func (w *Walker) walkTriples(send func(reuse.Request) bool) bool {
	world := everyAnswer("h0")
	for _, fresh := range tierFreshnesses {
		for _, first := range w.classes[0] {
			for _, second := range w.classes[1] {
				for _, third := range w.classes[2] {
					if !send(w.request(reuse.UnitTest, fresh, world, first, second, third)) {
						return false
					}
				}
			}
		}
	}
	return true
}

func (w *Walker) walkEmpty(send func(reuse.Request) bool) bool {
	for _, kind := range kinds {
		for _, fresh := range freshnesses {
			for _, world := range worldsOfThree(answers) {
				if !send(w.request(kind, fresh, world)) {
					return false
				}
			}
		}
	}
	return true
}

func (w *Walker) walkSingles(send func(reuse.Request) bool) bool {
	for i, kind := range kinds {
		for _, fresh := range freshnesses {
			for _, world := range worlds(answers) {
				for _, one := range w.singles[i] {
					if !send(w.request(kind, fresh, world, one)) {
						return false
					}
				}
			}
		}
	}
	return true
}

func (w *Walker) walkPairs(send func(reuse.Request) bool) bool {
	for _, fresh := range tierFreshnesses {
		for _, world := range worlds(pairAnswers) {
			for _, first := range w.pairs[0] {
				for _, second := range w.pairs[1] {
					if !send(w.request(reuse.UnitTest, fresh, world, first, second)) {
						return false
					}
				}
			}
		}
	}
	return true
}

func (w *Walker) request(kind reuse.UnitKind, fresh freshness, world reuse.AnswerMap, candidates ...candidate) reuse.Request {
	records := make([]reuse.Record, 0, len(candidates))
	var withdrawn reuse.Invalidations
	for _, c := range candidates {
		records = append(records, c.record)
		if !c.withdrawn {
			continue
		}
		if withdrawn == nil {
			withdrawn = reuse.Invalidations{}
		}
		withdrawn[c.record.ID] = reuse.Cause{Run: "weekly", Commit: "commit", Reason: "wrong"}
	}
	return reuse.Request{
		Unit:      asked(kind),
		Records:   w.set(records, nil),
		Answers:   world,
		Trust:     reuse.TrustedWriters{trustedWriter},
		Invalid:   withdrawn,
		Freshness: fresh.value,
	}
}

func (w *Walker) set(records []reuse.Record, unreadable []string) reuse.RecordSet {
	set := reuse.RecordSetOf(records...)
	if unreadable != nil {
		set = reuse.RecordSetFrom(records, unreadable)
	}
	held := set.Records()
	switch {
	case len(held) != len(records):
		w.failed(fmt.Errorf("a set built from %d records hands back %d", len(records), len(held)))
	case !slices.Equal(set.Unreadable(), unreadable):
		w.failed(fmt.Errorf("a set built from the unreadable names %q hands back %q", unreadable, set.Unreadable()))
	default:
		for i := range records {
			if !sameRecord(held[i], records[i]) {
				w.failed(fmt.Errorf("a set hands back %+v at place %d, the bound built it from %+v", held[i], i, records[i]))
				break
			}
		}
	}
	return set
}

func asked(kind reuse.UnitKind) reuse.Unit {
	return reuse.Unit{Kind: kind, Name: []string{"u", "here", "TestX"}}
}

func recordUnits(kind reuse.UnitKind) []reuse.Unit {
	other := reuse.UnitModuleBuild
	if kind == other {
		other = reuse.UnitTest
	}
	return []reuse.Unit{
		asked(kind),
		{Kind: kind, Name: []string{"u", "other", "TestX"}},
		{Kind: kind, Name: []string{"u", "here", "TestX", "sub"}},
		asked(other),
	}
}

func (w *Walker) build(unit reuse.Unit, result reuse.Result, run, commit, writer string, reads []reuse.Read, complete bool) reuse.Record {
	handed := reuse.Unit{Kind: unit.Kind, Name: slices.Clone(unit.Name)}
	handedReads := slices.Clone(reads)
	rec := reuse.NewRecord(handed, result, run, commit, writer, handedReads, complete)
	wanted := reuse.Record{
		ID: rec.ID, Unit: unit, Result: result, Run: run, Commit: commit, Reads: reads, Writer: writer, Complete: complete,
	}
	if !sameRecord(rec, wanted) {
		w.failed(fmt.Errorf("the bound asked for the record %+v and was given %+v", wanted, rec))
		return rec
	}
	for i := range handed.Name {
		handed.Name[i] = "edited after the record was made"
	}
	for i := range handedReads {
		handedReads[i] = reuse.Read{Question: questions[0], Answer: reuse.Answer{Hash: "edited after the record was made"}}
	}
	if !sameRecord(rec, wanted) {
		w.failed(fmt.Errorf("the record %+v changed when its caller edited the name and the reads it was given", wanted))
	}
	return rec
}

func (w *Walker) space(kind reuse.UnitKind, run string, results []reuse.Result, lists [][]reuse.Read) []candidate {
	var all []candidate
	for _, unit := range recordUnits(kind) {
		for _, complete := range []bool{true, false} {
			for _, result := range results {
				for _, reads := range lists {
					for _, writer := range []string{trustedWriter, otherWriter} {
						rec := w.build(unit, result, run, "commit", writer, reads, complete)
						all = append(all, candidate{record: rec}, candidate{record: rec, withdrawn: true})
					}
				}
			}
		}
	}
	return all
}

func readLists(answers []reuse.Answer, longest int) [][]reuse.Read {
	lists := [][]reuse.Read{nil}
	grown := lists
	for range longest {
		var next [][]reuse.Read
		for _, list := range grown {
			for _, q := range questions[:2] {
				if slices.ContainsFunc(list, func(r reuse.Read) bool { return r.Question == q }) {
					continue
				}
				for _, a := range answers {
					next = append(next, append(slices.Clone(list), reuse.Read{Question: q, Answer: a}))
				}
			}
		}
		lists = append(lists, next...)
		grown = next
	}
	return lists
}

func worlds(answers []reuse.Answer) []reuse.AnswerMap {
	var all []reuse.AnswerMap
	for _, first := range answers {
		for _, second := range answers {
			world := reuse.AnswerMap{questions[1]: second}
			if !first.Absent {
				world[questions[0]] = first
			}
			all = append(all, world)
		}
	}
	return all
}

func worldsOfThree(answers []reuse.Answer) []reuse.AnswerMap {
	var all []reuse.AnswerMap
	for _, first := range answers {
		for _, second := range answers {
			for _, third := range answers {
				world := reuse.AnswerMap{questions[1]: second, questions[2]: third}
				if !first.Absent {
					world[questions[0]] = first
				}
				all = append(all, world)
			}
		}
	}
	return all
}

func everyAnswer(hash string) reuse.AnswerMap {
	world := reuse.AnswerMap{}
	for _, q := range questions {
		world[q] = reuse.Answer{Hash: hash}
	}
	return world
}

func readsAnswered(a reuse.Answer) []reuse.Read {
	reads := make([]reuse.Read, 0, len(questions))
	for _, q := range questions {
		reads = append(reads, reuse.Read{Question: q, Answer: a})
	}
	return reads
}

func (w *Walker) classRecords(run string) []candidate {
	unit, held := asked(reuse.UnitTest), reuse.Answer{Hash: "h0"}
	pass, failure := results[0], results[2]
	record := func(unit reuse.Unit, result reuse.Result, writer string, reads []reuse.Read, complete bool) candidate {
		return candidate{record: w.build(unit, result, run, "commit", writer, reads, complete)}
	}
	differsAt := func(at int) candidate {
		reads := readsAnswered(held)
		reads[at].Answer = reuse.Answer{Hash: "moved"}
		return record(unit, pass, trustedWriter, reads, true)
	}
	withdrawn := record(unit, pass, trustedWriter, readsAnswered(held), true)
	withdrawn.withdrawn = true
	return []candidate{
		record(unit, pass, trustedWriter, readsAnswered(held), true),
		record(unit, results[1], trustedWriter, readsAnswered(held), true),
		record(unit, failure, trustedWriter, readsAnswered(held), true),
		record(unit, pass, trustedWriter, append(readsAnswered(held), reuse.Read{Question: questions[0], Answer: held}), true),
		record(unit, pass, trustedWriter, readsAnswered(reuse.Answer{Absent: true}), true),
		differsAt(0),
		differsAt(1),
		differsAt(2),
		record(unit, pass, trustedWriter, readsAnswered(held), false),
		record(recordUnits(reuse.UnitTest)[1], pass, trustedWriter, readsAnswered(held), true),
		record(unit, pass, otherWriter, readsAnswered(held), true),
		withdrawn,
	}
}

func (w *Walker) refusedRecords(kind reuse.UnitKind) []reuse.Record {
	unit, result := asked(kind), results[0]
	of := func(unit reuse.Unit, result reuse.Result, run, commit, writer string, reads ...reuse.Read) reuse.Record {
		return reuse.NewRecord(unit, result, run, commit, writer, reads, true)
	}
	reading := func(q reuse.Question, a reuse.Answer) reuse.Record {
		return of(unit, result, "run", "commit", trustedWriter, reuse.Read{Question: q, Answer: a})
	}
	damaged := w.build(unit, result, "run", "commit", trustedWriter, nil, true)
	damaged.Result.Hash = "r1"
	absent := reuse.Answer{Absent: true}
	return []reuse.Record{
		damaged,
		of(reuse.Unit{Name: unit.Name}, result, "run", "commit", trustedWriter),
		of(reuse.Unit{Kind: "nothing", Name: unit.Name}, result, "run", "commit", trustedWriter),
		of(reuse.Unit{Kind: kind}, result, "run", "commit", trustedWriter),
		of(reuse.Unit{Kind: kind, Name: []string{notUTF8, "here"}}, result, "run", "commit", trustedWriter),
		of(unit, reuse.Result{Kind: "nothing"}, "run", "commit", trustedWriter),
		of(unit, reuse.Result{Kind: reuse.ResultPass, Hash: notUTF8}, "run", "commit", trustedWriter),
		of(unit, result, "", "commit", trustedWriter),
		of(unit, result, notUTF8, "commit", trustedWriter),
		of(unit, result, "run", "", trustedWriter),
		of(unit, result, "run", notUTF8, trustedWriter),
		of(unit, result, "run", "commit", ""),
		of(unit, result, "run", "commit", notUTF8),
		reading(reuse.Question{Kind: notUTF8, Name: "q0"}, absent),
		reading(reuse.Question{Kind: "decl", Name: notUTF8}, absent),
		reading(questions[0], reuse.Answer{Hash: notUTF8}),
		reading(questions[0], reuse.Answer{Absent: true, Hash: "h0"}),
		of(unit, result, "run", "commit", trustedWriter,
			reuse.Read{Question: questions[0], Answer: absent}, reuse.Read{Question: questions[0], Answer: reuse.Answer{Hash: "h0"}}),
	}
}

type movingAnswers struct {
	world reuse.AnswerMap
	asked map[reuse.Question]bool
}

func (m *movingAnswers) Answer(q reuse.Question) reuse.Answer {
	if m.asked[q] {
		return reuse.Answer{Hash: "moved"}
	}
	m.asked[q] = true
	return m.world.Answer(q)
}

type editingAnswers struct {
	world reuse.AnswerMap
	edit  func()
}

func (e *editingAnswers) Answer(q reuse.Question) reuse.Answer {
	e.edit()
	return e.world.Answer(q)
}

type movingTrust struct {
	writers reuse.TrustedWriters
	asked   map[string]bool
}

func (m *movingTrust) Trusted(writer string) bool {
	first := !m.asked[writer]
	m.asked[writer] = true
	return slices.Contains(m.writers, writer) == first
}

type editingTrust struct {
	writers reuse.TrustedWriters
	edit    func()
	edited  bool
}

func (e *editingTrust) Trusted(writer string) bool {
	if !e.edited {
		e.edited = true
		e.edit()
	}
	return slices.Contains(e.writers, writer)
}

func editsWhatItHandedOver(req reuse.Request) bool {
	_, answers := req.Answers.(*editingAnswers)
	_, trust := req.Trust.(*editingTrust)
	return answers || trust
}

var callers = []func(*reuse.Request){
	func(req *reuse.Request) {
		req.Answers = &movingAnswers{world: req.Answers.(reuse.AnswerMap), asked: map[reuse.Question]bool{}}
	},
	func(req *reuse.Request) {
		unit, records := req.Unit.Name, req.Records.Records()
		trust := req.Trust.(reuse.TrustedWriters)
		withdrawn := req.Invalid
		if withdrawn == nil {
			withdrawn = reuse.Invalidations{}
			req.Invalid = withdrawn
		}
		req.Answers = &editingAnswers{world: req.Answers.(reuse.AnswerMap), edit: func() {
			unit[0], trust[0] = "edited", "nobody"
			for i := range records {
				withdrawn[records[i].ID] = reuse.Cause{}
				clear(records[i].Reads)
				clear(records[i].Unit.Name)
			}
		}}
	},
	func(req *reuse.Request) { req.Answers = nil },
	func(req *reuse.Request) {
		req.Trust = &movingTrust{writers: req.Trust.(reuse.TrustedWriters), asked: map[string]bool{}}
	},
	func(req *reuse.Request) { req.Trust = nil },
	func(req *reuse.Request) {
		writers := slices.Clone(req.Trust.(reuse.TrustedWriters))
		req.Trust = &writers
		req.Answers = &editingAnswers{world: req.Answers.(reuse.AnswerMap), edit: func() {
			writers = reuse.TrustedWriters{otherWriter}
		}}
	},
	func(req *reuse.Request) {
		records := req.Records.Records()
		withdrawn := req.Invalid
		if withdrawn == nil {
			withdrawn = reuse.Invalidations{}
			req.Invalid = withdrawn
		}
		req.Trust = &editingTrust{writers: req.Trust.(reuse.TrustedWriters), edit: func() {
			clear(withdrawn)
			withdrawn[records[0].ID] = reuse.Cause{Run: "weekly", Commit: "commit", Reason: "wrong"}
		}}
	},
}

func (w *Walker) callerKeys(callers []func(*reuse.Request)) []string {
	all := make([]string, 0, len(callers))
	for _, misbehave := range callers {
		req := w.request(reuse.UnitTest, oneRun, everyAnswer("h0"), w.classes[0][0], w.classes[1][0])
		misbehave(&req)
		all = append(all, w.callerKey(req))
	}
	return all
}

func (w *Walker) callerKey(req reuse.Request) string {
	var key strings.Builder
	fmt.Fprintf(&key, "answers=%T trust=%T", req.Answers, req.Trust)
	for range 2 {
		for _, q := range questions {
			answer := reuse.Answer{Absent: true}
			if req.Answers != nil {
				answer = req.Answers.Answer(q)
			}
			fmt.Fprintf(&key, " %s", pair(q, answer))
		}
		for _, writer := range []string{trustedWriter, otherWriter} {
			fmt.Fprintf(&key, " %s=%t", writer, req.Trust != nil && req.Trust.Trusted(writer))
		}
	}
	fmt.Fprintf(&key, "\n%s", w.Describe(req))
	return key.String()
}
