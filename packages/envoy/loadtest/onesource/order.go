package onesource

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
)

// Build is one server build that a half runs, by its place in the order.
type Build string

// The builds of the lists' run.
const (
	Original   Build = "original"
	Bridge     Build = "bridge"
	BeforeThem Build = "before"
	Fill       Build = "fill"
	Middle     Build = "middle"
	Graph      Build = "graph"
	Deletes    Build = "deletes"
)

// Waits is what a client that writes beside a migration saw.
type Waits struct {
	Writes  int     `json:"writes"`
	Failed  int     `json:"failed"`
	Longest float64 `json:"longest_ms"`
	Kind    string  `json:"kind,omitempty"`

	Migrations []Alongside `json:"migrations,omitempty"`

	Changed []ItemOf `json:"changed,omitempty"`
	Unknown bool     `json:"broke_off,omitempty"`
}

// Before is what a clone held before a migration: the rows of each measured item, the lengths of the
// queues of the search, and how many of their answers each of up to 200 sessions gets.
type Before struct {
	Rows    []RowsOf         `json:"rows"`
	Queues  map[string]int64 `json:"queues"`
	Answers []int64          `json:"answers,omitempty"`
}

// RowsOf are the rows of one item of a list.
type RowsOf struct {
	ItemOf
	Rows int64 `json:"rows"`
}

// Cloned names a clone and the copy that it was made from.
type Cloned struct {
	Name    string    `json:"name"`
	Copy    string    `json:"copy"`
	Machine string    `json:"machine,omitempty"`
	Ready   time.Time `json:"ready,omitzero"`
}

// ErrGone says that the clone of a half is not there any more, or never will be.
var ErrGone = Refuse("the clone of this half is gone")

var errLate = failure{said: "no clone for this half came before its latest hour", cause: ErrGone}

// Rig is what a run does to the clone, its servers and its load. Clone waits for the clone of a half,
// of which seen is the name where an earlier pod has seen it. Repair runs a file with statements on the
// clone, as one transaction, and gives the rows that it changed. Shut closes before the first server what a
// restore leaves open. Faults compares the rows with the
// graph, and percent of the comments. Serve starts a build on a clone without servers and runs its
// migrations, and Roll brings a later one while the older serves. Alone measures each list and each
// write, or only the subjects that it is given. Behind gives the tables whose rows wait for a build's
// own work. Held and Changed are what the clone holds before a migration, and what it holds otherwise
// once the queues are as short again. Drop first stops every worker, since a worker builds a missing
// index again.
type Rig interface {
	Rights(ctx context.Context) error
	Clone(ctx context.Context, half int, seen string) (Cloned, error)
	Copied(ctx context.Context, half int) (string, error)
	Stands(ctx context.Context, half int) error
	Fair(ctx context.Context) error
	Repair(ctx context.Context, file string) (map[string]int64, error)
	Shut(ctx context.Context) error
	Going(ctx context.Context) (int64, error)
	Tables(ctx context.Context) (tables map[string]TableRows, ran bool, err error)
	Faults(ctx context.Context, percent int) (int64, error)
	Use(picks *Picks)
	Picks() *Picks
	Serve(ctx context.Context, build Build) error
	Alone(ctx context.Context, build Build, pass Pass) ([]Item, error)
	Behind(ctx context.Context) ([]Waiting, error)
	Now(ctx context.Context) (string, error)
	Due(ctx context.Context, since string) ([]Due, error)
	Hour(ctx context.Context, build Build, name string) (Hour, error)
	Followed(ctx context.Context) error
	Held(ctx context.Context) (Before, error)
	Roll(ctx context.Context, from, to Build) (Waits, error)
	Changed(ctx context.Context, before Before) ([]ItemOf, error)
	Settle(ctx context.Context) error
	Unfilled() map[Build][]string
	Analyze(ctx context.Context, vacuum bool) error
	Keep(ctx context.Context, sets bool) error
	Drift(ctx context.Context) (Drift, error)
	Indexes(ctx context.Context) ([]string, error)
	Drop(ctx context.Context, indexes []string) error
	Anew(ctx context.Context) error
	Down(ctx context.Context) error
	Free(ctx context.Context) (int64, error)
}

// Keeper keeps the record of a run outside its pod. Aside gives a half of another copy another name.
type Keeper interface {
	Read(ctx context.Context) (Record, error)
	Write(ctx context.Context, record Record) error
	Aside(ctx context.Context, half int, copied string) error
	Beat(ctx context.Context, at time.Time) error
}

// Record is what outlives the pod: a half for each clone.
type Record [2]*Half

func encode(half *Half) ([]byte, error) {
	var packed bytes.Buffer
	to := gzip.NewWriter(&packed)
	if err := errors.Join(json.NewEncoder(to).Encode(half), to.Close()); err != nil {
		return nil, Fail("the record", err)
	}
	return packed.Bytes(), nil
}

func decode(raw []byte) (*Half, error) {
	from, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, Fail("the stored record", err)
	}
	half := newHalf(time.Time{}, Cloned{}, nil)
	if err := errors.Join(json.NewDecoder(from).Decode(half), from.Close()); err != nil {
		return nil, Fail("the stored record", err)
	}
	return half, nil
}

// Builds says of each build which commit it is, or where the run has only its program the first 40
// digits of the program's SHA-256.
type Builds map[Build]string

// Half is what one half writes down as it goes. A new pod goes on at the first step that it lacks, with
// the build that Serving names.
type Half struct {
	Seen    time.Time  `json:"seen"`
	Clone   Cloned     `json:"clone"`
	Builds  Builds     `json:"builds,omitempty"`
	Head    Build      `json:"head,omitempty"`
	Wanted  []string   `json:"wanted,omitempty"`
	Said    []State    `json:"said,omitempty"`
	Serving Build      `json:"serving,omitempty"`
	Served  bool       `json:"served,omitempty"`
	Held    *Before    `json:"held,omitempty"`
	Drops   bool       `json:"drops,omitempty"`
	Ended   *time.Time `json:"ended,omitempty"`
	Failed  string     `json:"failed,omitempty"`
	EndsAll bool       `json:"ends_all,omitempty"`

	Loading  string `json:"loading,omitempty"`
	Repeated bool   `json:"repeated,omitempty"`

	Picks    *Picks               `json:"picks,omitempty"`
	Steps    map[string]float64   `json:"step_hours,omitempty"`
	Items    map[string][]Item    `json:"items,omitempty"`
	Loads    map[string]Hour      `json:"loads,omitempty"`
	Indexes  map[string][]string  `json:"indexes,omitempty"`
	Waits    map[Build]Waits      `json:"waits,omitempty"`
	Unfilled map[Build][]string   `json:"steps_of_the_key_fill_that_nobody_filled,omitempty"`
	Drift    map[string]Drift     `json:"beside_the_kept_statistics,omitempty"`
	Broke    []string             `json:"broke,omitempty"`
	Tried    []Tried              `json:"hours_that_do_not_count,omitempty"`
	Late     []string             `json:"loads_not_ready,omitempty"`
	Going    *int64               `json:"short_answers_of_the_copy,omitempty"`
	Tables   map[string]TableRows `json:"changed_before_its_first_server,omitempty"`
	After    bool                 `json:"after_the_first_half_on_one_clone,omitempty"`
	Left     map[string]TableRows `json:"what_the_first_half_left,omitempty"`
	Enough   bool                 `json:"the_first_hour_is_enough,omitempty"`
	Repairs  []Repaired           `json:"repairs,omitempty"`
	Faults   map[string]int64     `json:"faults,omitempty"`
	Beside   map[Build][]string   `json:"beside,omitempty"`
	Since    string               `json:"since,omitempty"`
	Jobs     map[string][]Due     `json:"jobs,omitempty"`
	Answers  map[Build][]int64    `json:"answers_of_sessions,omitempty"`
	Result   *Result              `json:"result,omitempty"`
}

// Tried is an hour of the load that does not count, with the word for it. Broke says that the load or
// the measuring broke off in it, Stopped that this program was stopped meanwhile, and Began that
// requests of the load came, or that nobody knows it.
type Tried struct {
	Hour    string `json:"hour"`
	Build   Build  `json:"build"`
	Why     string `json:"why"`
	Broke   bool   `json:"broke,omitempty"`
	Stopped bool   `json:"stopped,omitempty"`
	Began   bool   `json:"began,omitempty"`
}

const wasStopped Word = "the program was stopped while this hour was under way"

// Repaired is a file that has repaired rows of a clone: the first 40 digits of its SHA-256, and how
// many rows it changed in each table that it names.
type Repaired struct {
	File string           `json:"file"`
	Rows map[string]int64 `json:"rows"`
}

func (h *Half) ran(file string) bool {
	return slices.ContainsFunc(h.Repairs, func(one Repaired) bool { return one.File == file })
}

func (h *Half) percent() int {
	if slices.ContainsFunc(h.Repairs, func(one Repaired) bool { _, names := one.Rows["public.comments"]; return names }) {
		return allComments
	}
	return ofAClone
}

func (h *Half) counts() bool { return h != nil && h.Ended != nil && h.Failed == "" }

func (h *Half) counted(build Build) (hours []Hour) {
	for n := 1; n <= countedRuns; n++ {
		if hour, there := h.Loads[loadOf(build, n)]; there {
			hour.old = h.old(build, n)
			hours = append(hours, hour)
		}
	}
	if h.Enough && len(hours) == 1 {
		hours = slices.Repeat(hours, countedRuns)
	}
	return hours
}

func loadOf(build Build, n int) string {
	if n == 0 {
		return string(build) + "-warm"
	}
	return fmt.Sprintf("%s-%d", build, n)
}

func aloneOf(build Build) string { return "alone " + string(build) }

// Options are the inputs of a run.
type Options struct {
	Runs         [2]Word
	Half         int
	LoadHours    float64
	Expected     map[Word]float64
	SkipDeletion bool
	Builds       Builds

	FirstCounts, FaultsGoOn bool
	Anew, Apart             bool
	OwnAnswers              bool

	Three        Word
	Items        Items
	EnoughWithin time.Duration

	Trial, WholeLoad bool
	OfATrial         []string

	SecondBy time.Time

	NoLimits bool

	Answers func() (Answers, error)

	Pause func(ctx context.Context, long time.Duration) error
	Beat  time.Duration

	Head         Build
	JudgeByPages bool
	GiveUp       bool
}

func (o Options) wanted(n int) []string {
	all := slices.Clone(o.OfATrial)
	for _, one := range []struct {
		is   bool
		name string
	}{{o.WholeLoad, "the load of R1"}, {o.Trial, "a trial"}, {n == 2 && o.SkipDeletion, "no part 3"}, {o.Three != "", "part 3 alone: " + string(o.Three)}, {len(o.Items) > 0, "only " + o.Items.String()}} {
		if one.is {
			all = append(all, one.name)
		}
	}
	return all
}

// The two comparisons of part 3 alone: the head that deletes with the one before it, and any two builds, of
// which the later one may lack an index that the earlier one uses.
const (
	ThreeDeletes Word = "deletion"
	ThreeBuilds  Word = "builds"

	storedAnswers = 50
)

const (
	hoursByPlan   = 21.0
	hoursAtMost   = 26.0
	between       = 2 * time.Hour
	troubleHours  = 2 * time.Hour
	lookAgain     = 10 * time.Minute
	lookForEnough = 30 * time.Second
	retries       = 2
)

const (
	stepOriginal Word = "a"
	stepBefore   Word = "b"
	stepFill     Word = "c"
	stepGraph    Word = "d"
	stepHead     Word = "e"
	stepThree    Word = "f"
	stepDeletes  Word = "g"
	stepControl  Word = "h"
)

var everyStep = []Word{stepOriginal, stepBefore, stepFill, stepGraph, stepHead, stepThree, stepDeletes, stepControl}

// ControlIndexes are the two indexes whose loss the control has to show.
var ControlIndexes = []string{"graph_tuples_current_in", "graph_tuples_as_of_in"}

const (
	controlHour = "control"
	controlLoad = 10 * time.Minute
	againHour   = "again"
	againLoad   = 20 * time.Minute
	secondTry   = "-once-more"
)

func longFor(name string, hour time.Duration) time.Duration {
	switch {
	case strings.HasPrefix(name, controlHour):
		return min(hour, controlLoad)
	case strings.HasPrefix(name, againHour):
		return min(hour, againLoad)
	}
	return hour
}

// ControlSubject is the list that needs them.
const ControlSubject = "the questions that a session follows"

type stop struct {
	error
	all bool
}

func (s stop) Unwrap() error { return s.error }

type notBegun struct{ error }

func (n notBegun) Unwrap() error { return n.error }

type run struct {
	log     *Log
	rig     Rig
	keeper  Keeper
	now     func() time.Time
	options Options
	record  Record
	other   *Half

	fresh, again, dropped bool
	begun                 string
	printed               [2][]State
}

// Run runs the two halves, or the one that the options name.
func Run(ctx context.Context, log *Log, rig Rig, keeper Keeper, now func() time.Time, options Options) error {
	r := &run{log: log, rig: rig, keeper: keeper, now: now, options: options}
	if options.GiveUp {
		if options.Half == 0 {
			return Refuse("-give-up needs -half")
		}
		return r.giveUp(ctx, options.Half)
	}
	if err := rig.Rights(ctx); err != nil {
		return Fail("the rights of the pod", err)
	}
	var err error
	if r.record, err = keeper.Read(ctx); err != nil {
		return Fail("the stored result", err)
	}
	if options.Apart {
		r.apart()
	}
	for _, build := range slices.Sorted(maps.Keys(options.Builds)) {
		log.Say("a build of this run", Name("build", Word(build)), ID("commit", options.Builds[build]))
	}
	if options.Beat > 0 {
		beating, still := context.WithCancel(ctx)
		defer still()
		go r.beat(beating)
	}
	if options.Half != 2 {
		if err := r.half(ctx, 1); err != nil {
			return err
		}
	}
	if options.Half != 1 {
		return r.half(ctx, 2)
	}
	if !r.record[0].counts() {
		return Refuse("the first half has no result that counts")
	}
	return nil
}

func (r *run) apart() {
	other := 2 - r.options.Half
	r.other, r.record[other] = r.record[other], nil
}

func (r *run) first() *Half {
	if r.options.Apart && r.options.Half == 2 {
		return r.other
	}
	return r.record[0]
}

func (r *run) awaits(ctx context.Context, what Word, good func(*Half) bool) error {
	for told := (time.Time{}); ; {
		record, err := r.keeper.Read(ctx)
		if err != nil {
			return Fail("the record of the other half", err)
		}
		if r.other = record[0]; r.other != nil && r.other.Clone.Copy == r.record[1].Clone.Copy && (good(r.other) || r.other.Ended != nil) {
			return r.alike()
		}
		if r.used() > r.allowed() {
			return stop{error: Refuse("the other half did not come so far within the hours of this clone")}
		}
		if told.IsZero() || r.now().Sub(told) >= lookAgain {
			r.log.Say("this half waits for the other one", Name("for", what))
			told = r.now()
		}
		if err := r.wait(ctx, lookForClone); err != nil {
			return err
		}
	}
}

func (r *run) itemsOfFirst(ctx context.Context, h *Half) error {
	if !r.options.Apart {
		return nil
	}
	return r.step(ctx, 2, h, stepBefore, "the items of the first half", func() error {
		if err := r.awaits(ctx, "its items", func(first *Half) bool { return first.Picks != nil }); err != nil {
			return err
		}
		if r.other.Picks == nil {
			return stop{error: Refuse("the other half ended before it chose its items")}
		}
		h.Picks = r.other.Picks
		r.rig.Use(h.Picks)
		return nil
	})
}

func (r *run) endOfFirst(ctx context.Context, h *Half) error {
	if !r.options.Apart {
		return nil
	}
	return r.step(ctx, 2, h, stepHead, "the end of the first half", func() error {
		return r.awaits(ctx, "its end", func(*Half) bool { return false })
	})
}

func (r *run) giveUp(ctx context.Context, n int) (err error) {
	if r.record, err = r.keeper.Read(ctx); err != nil {
		return Fail("the stored result", err)
	}
	h := r.record[n-1]
	if h == nil {
		h = newHalf(r.now(), Cloned{}, r.options.Builds)
		r.record[n-1] = h
	}
	if h.Ended == nil {
		if err := r.close(ctx, n, Refuse("somebody gave this half up")); err != nil {
			return err
		}
	}
	return r.say(ctx, n, Failed, 0)
}

func (r *run) beat(ctx context.Context) {
	for pause(ctx, r.options.Beat) == nil {
		if err := r.keeper.Beat(ctx, r.now()); err != nil && ctx.Err() == nil {
			r.log.Say("the time is not written anew", Failure("why", err))
		}
	}
}

func (r *run) save(ctx context.Context) error {
	if err := r.keeper.Write(ctx, r.record); err != nil {
		return Fail("storing the result", err)
	}
	return nil
}

func (r *run) say(ctx context.Context, n int, state State, exit int) error {
	h := r.record[n-1]
	if slices.Contains(r.printed[n-1], state) {
		return nil
	}
	var took time.Duration
	if h.Ended != nil {
		took = h.Ended.Sub(h.Seen)
	}
	r.log.Step(r.options.Runs[n-1], state, took, exit)
	r.printed[n-1] = append(r.printed[n-1], state)
	if slices.Contains(h.Said, state) {
		return nil
	}
	h.Said = append(h.Said, state)
	return r.save(ctx)
}

func (r *run) half(ctx context.Context, n int) error {
	if err := errors.Join(r.asWanted(n), r.ofThisRun(n)); err != nil {
		return err
	}
	h := r.record[n-1]
	if h != nil && h.Ended != nil {
		copied, err := r.rig.Copied(ctx, n)
		if err != nil {
			return Fail("the copy of the clone", err)
		}
		if copied == "" {
			r.log.Say("the clone of this half is gone, so nobody could check that its result is that of the copy that this run is to measure", Count("half", n), ID("copy", h.Clone.Copy))
		} else if h, err = r.ofThisCopy(ctx, n, copied); err != nil {
			return err
		}
	}
	if h == nil || h.Ended == nil {
		failed := r.goOn(ctx, n)
		var not notBegun
		if ctx.Err() != nil || errors.As(failed, &not) {
			return errors.Join(failed, ctx.Err())
		}
		if h = r.record[n-1]; h == nil {
			return failed
		}
		if err := r.close(ctx, n, failed); err != nil {
			return err
		}
	} else {
		r.log.Say("this half has ended already, so nothing is measured", Count("half", n), Yes("counts", h.counts()))
	}
	if !slices.Contains(h.Said, Ended) && !slices.Contains(h.Said, Failed) {
		if err := r.rig.Down(ctx); err != nil {
			r.log.Say("the servers of this half are not all removed", Failure("why", err))
		}
	}
	state, exit := Ended, 0
	if h.Failed != "" {
		state = Failed
	} else if h.Result != nil {
		exit = h.Result.Exit
	}
	if err := r.say(ctx, n, state, exit); err != nil {
		return err
	}
	switch {
	case h.EndsAll || n == 2 && h.Failed != "":
		return failure{said: h.Failed}
	case n == 2:
		return h.Result.end()
	}
	return nil
}

func (r *run) asWanted(n int) error {
	for i, h := range r.record[:n] {
		if h == nil || slices.Equal(h.Wanted, r.options.wanted(i+1)) {
			continue
		}
		for what, all := range map[Word][]string{"the stored half": h.Wanted, "this run": r.options.wanted(i + 1)} {
			r.log.Say("the stored half was made with other options than those of this run", Count("half", i+1), Name("of", what), Name("options", Word(cmp.Or(strings.Join(all, ", "), "none"))))
		}
		return Refuse("the stored result was made with other options than those of this run, so give this run another name for its result")
	}
	return nil
}

func (r *run) ofThisRun(n int) error {
	h := r.record[n-1]
	if h == nil {
		return nil
	}
	builds := []Build{Original}
	if n == 2 {
		builds = slices.Sorted(maps.Keys(h.Builds))
		for build := range r.options.Builds {
			if _, stored := h.Builds[build]; !stored {
				builds = append(builds, build)
			}
		}
	}
	other := false
	for _, build := range builds {
		stored, given := h.Builds[build], r.options.Builds[build]
		if stored == given {
			continue
		}
		other = true
		r.log.Say("the stored half is of another commit of a build than this run", Count("half", n), Name("build", Word(build)), ID("stored", stored), ID("of_this_run", given))
	}
	if n == 2 && h.Head != r.head() {
		other = true
		r.log.Say("the stored half judges another build than this run", Count("half", n), Name("stored", Word(h.Head)), Name("of_this_run", Word(r.head())))
	}
	if other {
		return Refuse("the stored result is that of another build than the one of this run, so give this run another name for its result")
	}
	return nil
}

func (r *run) close(ctx context.Context, n int, failed error) error {
	h := r.record[n-1]
	ended := r.now()
	h.Ended = &ended
	if failed != nil {
		var end stop
		h.Failed, h.EndsAll = said(failed), errors.As(failed, &end) && end.all
		r.log.Say("this half failed", Count("half", n), Failure("why", failed), Yes("the_other_half_would_too", h.EndsAll))
	}
	if n == 2 && h.Served && (failed == nil || len(h.Loads) > 0) {
		if h.Result == nil {
			r.judgeTwo(h)
		}
		h.Result.Hours, h.Result.Drift, h.Result.Left = r.used(), h.Drift, h.Left
		h.Result.After, h.Result.Faults = h.After, h.Faults[ofTheClone]
		h.Result.judge(r.options, r.head())
		r.sayEnd(h)
	}
	return r.save(ctx)
}

func (r *run) goOn(ctx context.Context, n int) error {
	h, seen := r.record[n-1], ""
	if h != nil {
		seen = h.Clone.Name
		r.log.Say("an earlier pod began this half", Count("half", n), Name("serving", Word(h.Serving)), Count("steps", len(h.Steps)))
	}
	clone, err := r.rig.Clone(ctx, n, seen)
	if err == nil && seen != "" && h.Clone.Copy == clone.Copy && seen != clone.Name {
		err = ErrGone
	}
	gone := errors.Is(err, ErrGone)
	if err != nil && !gone {
		return notBegun{Fail("the clone", err)}
	}
	if !gone {
		if h, err = r.ofThisCopy(ctx, n, clone.Copy); err != nil {
			return err
		}
	}
	if h == nil {
		h = newHalf(r.now(), clone, r.options.Builds)
		h.Head, h.Wanted = r.head(), r.options.wanted(n)
		r.record[n-1] = h
		if err := r.save(ctx); err != nil {
			return err
		}
	}
	if gone {
		return stop{error: err}
	}
	r.log.Say("the clone", Count("half", n), Name("clone", nameOf(clone.Name)), ID("copy", clone.Copy), Name("machine", nameOf(clone.Machine)), At("copy_ready", clone.Ready), At("seen", h.Seen))
	if n == 2 && !r.options.Apart {
		if err := r.alike(); err != nil {
			return err
		}
	}
	if !h.Served {
		if err := r.rig.Stands(ctx, n); err != nil {
			return notBegun{Fail("reaching the clone", err)}
		}
	}
	if err := r.say(ctx, n, Started, 0); err != nil {
		return err
	}
	r.fresh, r.again, r.dropped = h.Served, false, false
	return r.measure(ctx, n, h)
}

func newHalf(seen time.Time, clone Cloned, builds Builds) *Half {
	return &Half{
		Seen: seen, Clone: clone, Builds: builds, Steps: map[string]float64{}, Items: map[string][]Item{}, Loads: map[string]Hour{},
		Indexes: map[string][]string{}, Waits: map[Build]Waits{}, Faults: map[string]int64{}, Beside: map[Build][]string{},
		Jobs: map[string][]Due{}, Answers: map[Build][]int64{}, Drift: map[string]Drift{},
	}
}

func (r *run) ofThisCopy(ctx context.Context, n int, copied string) (*Half, error) {
	for i, h := range r.record {
		if h == nil || h.Clone.Copy == copied || h.Clone.Copy == "" {
			continue
		}
		r.log.Say("the stored result is that of another copy, so it gets another name and does not count", Count("half", i+1), ID("copy", h.Clone.Copy))
		if err := r.keeper.Aside(ctx, i+1, h.Clone.Copy); err != nil {
			return nil, Fail("giving the result of another copy another name", err)
		}
		r.record[i], r.printed[i] = nil, nil
	}
	return r.record[n-1], nil
}

func (r *run) firstCounts() bool {
	return r.options.FirstCounts || r.options.Apart || r.first().counts()
}

func (r *run) alike() error {
	first := r.first()
	if (first.counts() || r.options.Apart) && first.Builds[Original] != r.options.Builds[Original] {
		return stop{error: Refuse("the first half measured another original build than the one of this half")}
	}
	return nil
}

func (r *run) measure(ctx context.Context, n int, h *Half) error {
	if err := r.fair(ctx, n); err != nil {
		return err
	}
	original := r.options.Three == "" && (n == 1 || !r.firstCounts())
	picks := h.Picks
	if picks == nil && n == 2 && r.record[0].counts() {
		picks = r.record[0].Picks
	}
	r.rig.Use(picks)
	if err := r.sound(ctx, n, h); err != nil {
		return err
	}
	if !h.Served {
		if h.Serving == "" {
			if h.Serving = Original; r.options.Three != "" {
				h.Serving = r.head()
			}
			if err := r.save(ctx); err != nil {
				return err
			}
		}
		if err := r.rig.Shut(ctx); err != nil {
			return notBegun{Fail("the rights on the clone", err)}
		}
		if err := r.due(ctx, h, beforeServers); err != nil {
			return notBegun{err}
		}
		if r.options.Anew && !h.After {
			if err := r.rig.Analyze(ctx, true); err != nil {
				return notBegun{err}
			}
			if err := r.rig.Anew(ctx); err != nil {
				return notBegun{err}
			}
		}
		if err := r.rig.Keep(ctx, false); err != nil {
			return notBegun{err}
		}
		if err := r.rig.Serve(ctx, h.Serving); err != nil {
			if left := r.rig.Down(ctx); left != nil {
				r.log.Say("the servers of this half are not all removed", Failure("why", left))
			}
			return notBegun{Fail("starting the first build on the clone", err)}
		}
		h.Served = true
		if err := r.save(ctx); err != nil {
			return err
		}
	}
	if original {
		if err := r.original(ctx, n, h); err != nil {
			return err
		}
	}
	switch {
	case n == 1:
		return nil
	case r.options.Three != "":
		return r.threeAlone(ctx, h)
	}
	return r.ours(ctx, h)
}

func (r *run) fair(ctx context.Context, n int) error {
	for until := r.now().Add(troubleHours); ; {
		err := r.rig.Fair(ctx)
		if err == nil || ctx.Err() != nil {
			return err
		}
		if gone := r.rig.Stands(ctx, n); errors.Is(gone, ErrGone) {
			return stop{error: gone}
		}
		r.log.Say("the clone is no fair place for a measurement", Failure("why", err))
		if !r.now().Add(lookAgain).Before(until) {
			return stop{error: err}
		}
		if err := r.wait(ctx, lookAgain); err != nil {
			return err
		}
	}
}

func sumOf(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])[:commitDigits]
}

func (r *run) original(ctx context.Context, n int, h *Half) error {
	if err := r.alone(ctx, n, h, stepOriginal, Original, aloneOf(Original), ""); err != nil {
		return err
	}
	return r.loads(ctx, n, h, stepOriginal, Original)
}

func (r *run) ours(ctx context.Context, h *Half) error {
	head := r.head()
	steps := []func() error{
		func() error {
			if _, crosses := r.options.Builds[Bridge]; !crosses {
				return nil
			}
			return r.roll(ctx, h, stepBefore, Bridge)
		},
		func() error { return r.roll(ctx, h, stepBefore, BeforeThem) },
		func() error { return r.settle(ctx, h, stepBefore, "settle") },
		func() error {
			return r.step(ctx, 2, h, stepBefore, "faults", func() error {
				faults, err := r.rig.Faults(ctx, h.percent())
				if h.Faults["the old messages"] = faults; faults != 0 {
					r.log.Say("the comparison after the old messages is not 0, which the next migration judges", Count("faults", faults))
				}
				return err
			})
		},
		func() error { return r.itemsOfFirst(ctx, h) },
		func() error { return r.fresher(ctx, h, stepBefore, BeforeThem, true) },
		func() error { return r.alone(ctx, 2, h, stepBefore, BeforeThem, aloneOf(BeforeThem), "") },
		func() error { return r.roll(ctx, h, stepFill, Fill) },
		func() error { return r.fresher(ctx, h, stepFill, Fill, head == Fill) },
		func() error { return r.middle(ctx, h) },
		func() error {
			if head == Fill {
				return nil
			}
			return r.roll(ctx, h, stepGraph, Graph)
		},
		func() error {
			if head == Fill {
				return nil
			}
			return r.fresher(ctx, h, stepGraph, Graph, true)
		},
		func() error { return r.alone(ctx, 2, h, stepGraph, head, aloneOf(head), "") },
		func() error { return r.loads(ctx, 2, h, stepHead, head) },
		func() error { return r.endOfFirst(ctx, h) },
		func() error {
			return r.step(ctx, 2, h, stepHead, "judge part 2", func() error { r.judgeTwo(h); return nil })
		},
		func() error { return r.partThree(ctx, h) },
		func() error { return r.control(ctx, h) },
	}
	for _, do := range steps {
		if err := do(); err != nil {
			return err
		}
	}
	return nil
}

func (r *run) threeAlone(ctx context.Context, h *Half) error {
	head := r.head()
	if h.Result == nil {
		h.Result = &Result{PartThree: "it did not run", Control: "it did not run", Runs: math.MaxInt}
	}
	for _, do := range []func() error{
		func() error { return r.fresher(ctx, h, stepGraph, head, true) },
		func() error { return r.alone(ctx, 2, h, stepGraph, head, aloneOf(head), "") },
		func() error { return r.partThree(ctx, h) },
		func() error { return r.control(ctx, h) },
	} {
		if err := do(); err != nil {
			return err
		}
	}
	return nil
}

func (r *run) middle(ctx context.Context, h *Half) error {
	if _, given := r.options.Builds[Middle]; !given || r.head() == Fill {
		return nil
	}
	if err := r.roll(ctx, h, stepGraph, Middle); err != nil {
		return err
	}
	return r.settle(ctx, h, stepGraph, "settle "+string(Middle))
}

func (r *run) settle(ctx context.Context, h *Half, letter Word, name string) error {
	return r.step(ctx, 2, h, letter, name, func() error {
		if err := r.serving(ctx, h); err != nil {
			return err
		}
		return r.rig.Settle(ctx)
	})
}

func (r *run) head() Build {
	if r.options.Head == "" {
		return Graph
	}
	return r.options.Head
}

func (r *run) step(ctx context.Context, n int, h *Half, letter Word, name string, do func() error) error {
	if _, done := h.Steps[name]; done {
		return nil
	}
	began := r.now()
	var trouble time.Time
	r.log.Say("a step begins", Name("step", letter), Name("does", Word(name)), Count("hours_used", r.used()))
	for {
		err := do()
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return Fail("the program is stopped", ctx.Err())
		}
		var end stop
		if errors.Is(err, ErrNotPublic) {
			return stop{err, true}
		}
		var not notBegun
		if errors.As(err, &end) || errors.As(err, &not) {
			return err
		}
		if gone := r.rig.Stands(ctx, n); errors.Is(gone, ErrGone) {
			return stop{error: gone}
		}
		if trouble.IsZero() {
			trouble = r.now()
		}
		r.log.Say("a step did not come to its end", Name("step", letter), Name("does", Word(name)), Failure("why", err))
		if r.now().Add(lookAgain).After(trouble.Add(troubleHours)) {
			return stop{error: err}
		}
		if err := r.wait(ctx, lookAgain); err != nil {
			return err
		}
		r.fresh = true
	}
	h.Steps[name] = r.now().Sub(began).Hours()
	r.log.Say("a step ends", Name("step", letter), Name("does", Word(name)), Count("hours", h.Steps[name]))
	for build, steps := range r.rig.Unfilled() {
		h.Unfilled = endedBy(h.Unfilled, build, steps)
	}
	return r.save(ctx)
}

func (r *run) serving(ctx context.Context, h *Half) error {
	if !r.fresh {
		return nil
	}
	if err := r.rig.Down(ctx); err != nil {
		return Fail("removing the servers", err)
	}
	ended, err := r.rig.Free(ctx)
	if err != nil {
		return err
	}
	if ended > 0 {
		r.log.Say("statements of an earlier try still ran and are ended now", Count("many", ended))
	}
	if err := r.rig.Serve(ctx, h.Serving); err != nil {
		return Fail("starting the build that served last", err)
	}
	r.fresh, r.again = false, true
	return nil
}

func (r *run) roll(ctx context.Context, h *Half, letter Word, to Build) error {
	return r.step(ctx, 2, h, letter, "roll "+string(to), func() error {
		from, waits := h.Serving, Waits{Unknown: true}
		if err := r.serving(ctx, h); err != nil {
			return err
		}
		if from == to {
			r.log.Say("this rollout broke off, so nobody knows how long a write waited", Name("build", Word(to)))
		} else {
			if err := r.rig.Followed(ctx); errors.Is(err, ErrUntold) {
				return notBegun{err}
			} else if err != nil {
				return err
			}
			held, err := r.rig.Held(ctx)
			if err != nil {
				return Fail("the rows of each item before a later build", err)
			}
			h.Held, h.Serving = &held, to
			if err := r.save(ctx); err != nil {
				return err
			}
			if waits, err = r.rig.Roll(ctx, from, to); err != nil {
				return Fail("moving to a later build", err)
			}
		}
		var err error
		if waits.Changed, err = r.rig.Changed(ctx, *h.Held); err != nil {
			return Fail("the rows of each item after a later build", err)
		}
		h.Waits[to] = waits
		r.log.Say("writes beside a migration", Name("build", Word(to)), Count("writes", waits.Writes), Count("failed", waits.Failed),
			Count("longest_ms", waits.Longest), Name("kind", Word(waits.Kind)))
		return nil
	})
}

func (r *run) fresher(ctx context.Context, h *Half, letter Word, of Build, vacuum bool) error {
	err := r.step(ctx, 2, h, letter, "statistics "+string(of), func() error { return r.rig.Analyze(ctx, vacuum) })
	if err != nil || !vacuum || !r.options.Anew {
		return err
	}
	return r.step(ctx, 2, h, letter, "anew "+string(of), func() error {
		if err := r.rig.Down(ctx); err != nil {
			return Fail("removing the servers", err)
		}
		if err := r.rig.Anew(ctx); err != nil {
			return err
		}
		if err := r.rig.Serve(ctx, h.Serving); err != nil {
			return Fail("starting the build that served last", err)
		}
		r.fresh = false
		return nil
	})
}

func (r *run) alone(ctx context.Context, n int, h *Half, letter Word, build Build, name, against string) error {
	if name == aloneOf(build) {
		if err := r.behind(ctx, n, h, letter, build); err != nil {
			return err
		}
	}
	return r.step(ctx, n, h, letter, name, func() error {
		if err := r.serving(ctx, h); err != nil {
			return err
		}
		pass := Pass{
			Against: numbersOf(h.Items[against]), Either: name == "alone "+again, AtStart: n == 2 && name == aloneOf(r.head()),
			Sets: name == "alone "+again || name == aloneOf(Deletes),
		}
		if build == Deletes {
			pass.Answers = answersIn(h.Items[against])
		}
		if r.options.Three != "" {
			pass.Stored = storedAnswers
		}
		if pass.Sets {
			if err := r.sets(ctx, h, name); err != nil {
				return err
			}
		}
		items, err := r.rig.Alone(ctx, build, pass)
		if err != nil {
			return Fail("each list and each write alone", err)
		}
		if h.Items[name] = items; h.Picks == nil {
			h.Picks = r.rig.Picks()
		}
		if name == aloneOf(build) {
			held, err := r.rig.Held(ctx)
			if err != nil {
				return Fail("the answers that each session gets", err)
			}
			h.Answers[build] = held.Answers
		}
		for _, item := range items {
			if item.None != "" {
				r.log.Say("a list has no comparison", Name("build", Word(build)), Name("subject", Word(item.Subject)), Name("why", item.None))
				continue
			}
			r.log.Say("alone", Name("build", Word(build)), Name("subject", Word(item.Subject)), Placed("item", item.Item), Yes("largest", item.Largest), Count("runs", item.Runs), Count("writes_only_planned", item.Planned),
				Count("rows", item.Rows), Count("pages", item.Pages), Count("median_ms", item.Median), Count("request_ms", item.Request), Count("more_runs", item.More))
		}
		r.log.turns(build, items)
		return nil
	})
}

func (r *run) sets(ctx context.Context, h *Half, name string) error {
	if name == "alone "+again {
		if err := r.rig.Keep(ctx, true); err != nil {
			return err
		}
	}
	drift, err := r.rig.Drift(ctx)
	if err != nil {
		return err
	}
	for _, gone := range drift.Gone {
		r.log.Say("the kept statistics hold this, and the clone does not any more", Name("before", Word(name)), Name("name", Word(gone)))
	}
	for _, newer := range drift.Newer {
		r.log.Say("the clone has this, and the kept statistics do not hold it, so its own stay", Name("before", Word(name)), Name("name", Word(newer)))
	}
	known := drift.Gone
	switch name {
	case "alone " + again:
		known = nil
	case withoutAlone:
		known = slices.Concat(h.Drift[aloneOf(Deletes)].Gone, ControlIndexes)
	}
	if others := lacking(drift.Gone, known); len(others) > 0 {
		return Refuse("neither the deletion nor the control took this from the clone: " + Word(strings.Join(others, ", ")))
	}
	h.Drift[name] = drift
	return nil
}

func (l *Log) turns(build Build, items []Item) {
	best, worst := calculationsOf(items)
	if worst == 0 {
		return
	}
	met := slowedIn(items)
	l.Say("a fixed calculation before and after the turn of each item alone", Name("build", Word(build)), Count("turns", met.Turns), Count("fastest_ms", best), Count("slowest_ms", worst),
		Count("turns_that_ran_again", met.Again), Count("turns_that_waited", met.Waited), Count("waited_ms", met.WaitedMs))
}

func answersIn(items []Item) int64 {
	for _, item := range items {
		if item.Subject == string(overduePass) {
			return item.Rows
		}
	}
	return 0
}

func numbersOf(items []Item) []Item {
	items = slices.Clone(items)
	for i := range items {
		items[i].Plans, items[i].Rounds, items[i].Otherwise = nil, nil, nil
		sets := maps.Clone(items[i].Sets)
		for set, one := range sets {
			one.Plans = nil
			sets[set] = one
		}
		items[i].Sets = sets
	}
	return items
}

func (r *run) loads(ctx context.Context, n int, h *Half, letter Word, build Build) error {
	for place := range countedRuns + 1 {
		name := loadOf(build, place)
		if enough, err := r.enough(ctx, h, build, place); err != nil {
			return err
		} else if enough {
			break
		}
		if err := r.step(ctx, n, h, letter, name, func() error {
			left := countedRuns + 1 - place
			if err := r.serving(ctx, h); err != nil {
				return err
			}
			if err := r.begins(ctx, h, name, build); err != nil {
				return err
			}
			if r.again && place > 0 {
				if err := r.fits(n, build, left); err != nil {
					return err
				}
				hour, err := r.loaded(ctx, n, h, build, againHour+"-"+name, left)
				if hour.Broken != "" {
					err = errors.Join(err, r.broke(ctx, h, name, Tried{Hour: againHour + "-" + name, Build: build, Why: hour.Broken}, hour))
				}
				if err != nil {
					return err
				}
			}
			for try := 1; ; try++ {
				if err := r.fits(n, build, left); err != nil {
					return err
				}
				if err := r.due(ctx, h, name); err != nil {
					return err
				}
				hour, err := r.loaded(ctx, n, h, build, fmt.Sprintf("%s-try%d", name, try), left)
				if ctx.Err() != nil && (err != nil || hour.Broken != "") {
					if hour.Broken != "" {
						err = errors.Join(err, r.broke(ctx, h, name, Tried{Hour: name, Build: build, Why: hour.Broken}, hour))
					}
					return errors.Join(err, ctx.Err())
				}
				if hour.Broken == "" {
					if err != nil {
						return errors.Join(err, r.tried(ctx, h, Tried{Hour: name, Build: build, Why: said(err)}, hour))
					}
					h.Loads[name], r.again = hour, false
					return nil
				}
				r.again = false
				if err := r.broke(ctx, h, name, Tried{Hour: name, Build: build, Why: hour.Broken}, hour); err != nil {
					return err
				}
				if err != nil {
					r.log.Say("the hour that broke off ended with an error too", Name("hour", Word(name)), Failure("why", err))
				}
				if try > retries {
					return stop{error: Refuse("an hour of the load broke off each time")}
				}
			}
		}); err != nil {
			return err
		}
	}
	if err := r.step(ctx, n, h, letter, "the jobs "+afterHours+string(build), func() error { return r.due(ctx, h, afterHours+string(build)) }); err != nil {
		return err
	}
	half := secondHalf
	if n == 1 {
		half = firstHalf
	}
	if h.Enough && build == r.head() {
		r.log.Say(oneHourIsEnough, Name("half", half), Name("build", Word(build)))
	}
	r.log.counted(half, h.Clone.Name, h.counted(build))
	return nil
}

func (r *run) enough(ctx context.Context, h *Half, build Build, place int) (bool, error) {
	first := loadOf(build, 1)
	hour, there := h.Loads[first]
	switch {
	case build != r.head():
		return false, nil
	case h.Enough:
		return true, nil
	case place != 2 || !there || r.options.EnoughWithin == 0:
		return false, nil
	case len(hour.Missed()) > 0:
		r.log.Say("the first hour that counts misses a limit, so the other two run", Name("hour", Word(first)), Count("missed", len(hour.Missed())))
		return false, nil
	}
	r.log.Say("the first hour that counts keeps each limit, so the other two are not needed once somebody says that the processors keep theirs", Name("hour", Word(first)), Millis("waits", r.options.EnoughWithin))
	for until := r.now().Add(r.options.EnoughWithin); ; {
		answers, err := r.answers()
		if err != nil {
			r.log.Say("the answers of the run cannot be read", Failure("why", err))
		}
		if err == nil && answers.Enough == first {
			h.Enough = true
			r.log.Say("somebody says that the first hour that counts is enough", Name("hour", Word(first)))
			return true, r.save(ctx)
		}
		if !r.now().Before(until) {
			r.log.Say("nobody has said so, so the other two run", Name("hour", Word(first)))
			return false, nil
		}
		if err := r.wait(ctx, lookForEnough); err != nil {
			return false, err
		}
	}
}

func (r *run) broke(ctx context.Context, h *Half, name string, one Tried, hour Hour) error {
	h.Broke, h.Repeated, one.Broke = append(h.Broke, name), h.Repeated || one.Build == Original, true
	return r.tried(context.WithoutCancel(ctx), h, one, hour)
}

func (r *run) tried(ctx context.Context, h *Half, one Tried, hour Hour) error {
	if hour.Late {
		return nil
	}
	one.Began = !hour.From.IsZero()
	h.Tried = append(h.Tried, one)
	return r.save(ctx)
}

func (r *run) begins(ctx context.Context, h *Half, name string, build Build) error {
	if h.Loading == name {
		r.log.Say("this hour of the load begins once more, which opens the hours above those of the plan", Name("hour", Word(name)))
		h.Repeated = true
		if r.begun != name {
			h.Tried = append(h.Tried, Tried{Hour: name, Build: build, Why: string(wasStopped), Stopped: true})
		}
	}
	h.Loading, r.begun = name, name
	return r.save(ctx)
}

func (r *run) loaded(ctx context.Context, n int, h *Half, build Build, name string, left int) (Hour, error) {
	hour, err := r.hour(ctx, h, build, name)
	if !hour.Late {
		return hour, err
	}
	if err := r.late(ctx, h, name); err != nil {
		return hour, err
	}
	if err := r.fits(n, build, left); err != nil {
		return hour, err
	}
	r.fresh = true
	if err := r.serving(ctx, h); err != nil {
		return Hour{}, err
	}
	if hour, err = r.hour(ctx, h, build, name+secondTry); hour.Late {
		return hour, stop{error: errors.Join(err, r.late(ctx, h, name+secondTry))}
	}
	return hour, err
}

func (r *run) late(ctx context.Context, h *Half, name string) error {
	h.Late, h.Repeated = append(h.Late, name), true
	r.log.Say("this hour of the load was not ready in time", Name("hour", Word(name)), Yes("it_was_the_second_try", strings.HasSuffix(name, secondTry)))
	return r.save(ctx)
}

func (r *run) hour(ctx context.Context, h *Half, build Build, name string) (Hour, error) {
	hour, err := r.rig.Hour(ctx, build, name)
	if err != nil {
		if hour.Broken != "" {
			r.log.Say("the hour broke off", Name("hour", Word(name)), Name("why", Word(hour.Broken)))
		}
		return hour, Fail("an hour of the load", err)
	}
	if !h.Clone.Ready.IsZero() {
		hour.FromReady = hour.From.Sub(h.Clone.Ready).Hours()
	}
	r.log.Say("an hour of the load", Name("build", Word(build)), Name("hour", Word(name)), At("from", hour.From), At("to", hour.To), Yes("whole", hour.Broken == ""), Count("missed", len(hour.Missed())),
		Count("hours_after_the_copy_was_ready", hour.FromReady), Count("seconds_until_the_load_was_ready", hour.Readied), Name("processors", "not known yet: the clone's file comes when the clone is gone"))
	if hour.Worked != nil {
		r.log.Say("the time of PostgreSQL's own processes in this hour of the load", Name("build", Word(build)), Name("hour", Word(name)), Count("seconds", *hour.Worked))
	}
	if hour.Broken != "" {
		r.log.Say("the hour broke off", Name("hour", Word(name)), Name("why", Word(hour.Broken)))
	}
	for _, one := range hour.Numbers {
		r.sayNumber("a number of the hour", one)
	}
	return hour, nil
}

func (r *run) sayNumber(what Word, n Number) {
	r.log.Say(what, Name("number", Word(n.Name)), Count("value", n.Value), Count("limit", n.Limit), Count("requests", n.Requests), Yes("missed", n.Missed()))
}

func (r *run) used() (spent float64) {
	for _, h := range r.record {
		if h == nil {
			continue
		}
		until := r.now()
		if h.Ended != nil {
			until = *h.Ended
		}
		spent += until.Sub(h.Seen).Hours()
	}
	return spent
}

func (r *run) allowed() float64 {
	repeated := slices.ContainsFunc(r.record[:], func(h *Half) bool { return h != nil && h.Repeated })
	if r.firstCounts() && !repeated {
		return hoursByPlan
	}
	return hoursAtMost
}

func (r *run) loadHours() float64 {
	var longest float64
	for _, h := range r.record {
		if h == nil {
			continue
		}
		for _, hour := range h.Loads {
			longest = max(longest, hour.Readied)
		}
	}
	return r.options.LoadHours + longest/time.Hour.Seconds()
}

func (r *run) fits(n int, build Build, loads int) error {
	each := r.loadHours()
	rest := float64(loads)*each + r.options.Expected[stepControl]
	if build == Original {
		rest += float64(countedRuns+1) * each
		for _, step := range []Word{stepBefore, stepFill, stepGraph} {
			rest += r.options.Expected[step]
		}
	}
	if left := r.allowed() - r.used(); rest > left {
		r.log.Say("the rest does not fit into the hours of the clones", Count("hours_left", left), Count("hours_needed", rest))
		return stop{error: Refuse("the rest of part 2 does not fit into the hours of the clones")}
	}
	if by := r.options.SecondBy; n == 1 && !by.IsZero() && r.now().Add(hours(float64(loads)*each)).After(by.Add(-between)) {
		return stop{error: Refuse("the first half cannot end early enough for the second clone")}
	}
	return nil
}

func (r *run) wait(ctx context.Context, long time.Duration) error {
	if r.options.Pause != nil {
		return r.options.Pause(ctx, long)
	}
	return pause(ctx, long)
}

func hours(n float64) time.Duration { return time.Duration(n * float64(time.Hour)) }

func calculationsOf(items []Item) (best, worst float64) {
	best = math.Inf(1)
	for _, item := range items {
		for _, round := range item.Rounds {
			for _, fixed := range round.Fixed {
				if fixed > 0 {
					best, worst = min(best, fixed), max(worst, fixed)
				}
			}
		}
	}
	return best, worst
}
