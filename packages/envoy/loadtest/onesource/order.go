package onesource

import (
	"bytes"
	"compress/gzip"
	"context"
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
	BeforeThem Build = "before"
	Fill       Build = "fill"
	Graph      Build = "graph"
	Deletes    Build = "deletes"
)

// Waits is what a client that writes beside a migration saw.
type Waits struct {
	Writes  int     `json:"writes"`
	Failed  int     `json:"failed"`
	Longest float64 `json:"longest_ms"`
	Kind    string  `json:"kind,omitempty"`
}

// Rig is what a run does to the clone, its servers and its load.
type Rig interface {
	Rights(ctx context.Context) error
	Clone(ctx context.Context, half int) (string, error)
	Answers(ctx context.Context, half int) bool
	Serve(ctx context.Context) error
	Faults(ctx context.Context) (int64, error)
	Alone(ctx context.Context, build Build) ([]Item, error)
	Hour(ctx context.Context, build Build, name string) (Hour, error)
	Roll(ctx context.Context, to Build) (Waits, error)
	Settle(ctx context.Context) error
	Analyze(ctx context.Context, vacuum bool) error
	Indexes(ctx context.Context) ([]string, error)
	Drop(ctx context.Context, indexes []string) error
	Down(ctx context.Context) error
	Name() string
	Minutes(ctx context.Context, clone string) (minutes []Minute, others int, err error)
}

// Keeper keeps the record of a run outside its pod.
type Keeper interface {
	Read(ctx context.Context) (Record, error)
	Write(ctx context.Context, record Record) error
}

// Record is what outlives the pod.
type Record struct {
	First  *FirstHalf  `json:"first,omitempty"`
	Second *SecondHalf `json:"second,omitempty"`
}

func encode(record Record) ([]byte, error) {
	var packed bytes.Buffer
	to := gzip.NewWriter(&packed)
	if err := errors.Join(json.NewEncoder(to).Encode(record), to.Close()); err != nil {
		return nil, Fail("the record", err)
	}
	return packed.Bytes(), nil
}

func decode(raw []byte, record *Record) error {
	from, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return Fail("the stored record", err)
	}
	if err := errors.Join(json.NewDecoder(from).Decode(record), from.Close()); err != nil {
		return Fail("the stored record", err)
	}
	return nil
}

// FirstHalf is the half on the first clone, with the original build.
type FirstHalf struct {
	Started time.Time  `json:"started"`
	Copy    string     `json:"copy,omitempty"`
	Builds  Builds     `json:"builds,omitempty"`
	Ended   *time.Time `json:"ended,omitempty"`
	Hours   float64    `json:"hours,omitempty"`
	Failed  string     `json:"failed,omitempty"`
	Faults  int64      `json:"faults,omitempty"`
	Numbers []Number   `json:"numbers,omitempty"`
	Errors  []Number   `json:"errors,omitempty"`
	Unread  []string   `json:"unread,omitempty"`
	Items   []Item     `json:"items,omitempty"`

	Middle   map[string]float64 `json:"middle_ms,omitempty"`
	Shares   map[string]float64 `json:"pass_shares,omitempty"`
	Unshared []string           `json:"passes_without_a_share,omitempty"`
	Hour     *Loaded            `json:"hour,omitempty"`
}

// Builds says of each build which commit it is, or where the run has only its program the first 40
// digits of the program's SHA-256.
type Builds map[Build]string

func (f *FirstHalf) counts() bool { return f != nil && f.Ended != nil && f.Failed == "" }

// SecondHalf is what the half on the second clone writes down as it goes.
type SecondHalf struct {
	Started   time.Time  `json:"started"`
	Copy      string     `json:"copy,omitempty"`
	Builds    Builds     `json:"builds,omitempty"`
	Course    string     `json:"course,omitempty"`
	Original  []Number   `json:"original,omitempty"`
	Migrating *time.Time `json:"migrating,omitempty"`
	Ended     *time.Time `json:"ended,omitempty"`
	Failed    string     `json:"failed,omitempty"`
	Result    *Result    `json:"result,omitempty"`
}

// Result is the judgement of the second half.
type Result struct {
	Course          string          `json:"course"`
	PartTwo         []Verdict       `json:"part_two"`
	Fewer           []string        `json:"fewer_rows,omitempty"`
	AgeLosses       []Loss          `json:"age_losses,omitempty"`
	AgeLeftOut      []Loss          `json:"age_left_out,omitempty"`
	Broke           []string        `json:"broke,omitempty"`
	PartTwoPassed   bool            `json:"part_two_passed"`
	PartThree       string          `json:"part_three"`
	Losses          []Loss          `json:"losses,omitempty"`
	LeftOut         []Loss          `json:"left_out,omitempty"`
	GoneIndexes     []string        `json:"gone_indexes,omitempty"`
	GoneInPlans     []string        `json:"gone_in_plans,omitempty"`
	PartThreePassed bool            `json:"part_three_passed"`
	Control         string          `json:"control"`
	ControlPassed   bool            `json:"control_passed"`
	Waits           map[Build]Waits `json:"waits,omitempty"`
	Hours           float64         `json:"hours"`
	Narrow          []Number        `json:"narrow,omitempty"`
	Middle          []Loss          `json:"middle,omitempty"`

	Runs        int            `json:"runs"`
	Smaller     map[string]Met `json:"smaller,omitempty"`
	ControlGone []string       `json:"control_gone_indexes,omitempty"`
	Exit        int            `json:"exit"`
	NotPassed   []string       `json:"not_passed,omitempty"`

	Middles  map[Word]map[string]float64 `json:"middles_ms,omitempty"`
	Shares   map[Word]map[string]float64 `json:"pass_shares,omitempty"`
	Unshared map[Word][]string           `json:"passes_without_a_share,omitempty"`

	MissingMinutes []Gap            `json:"missing_minutes,omitempty"`
	StepHours      map[Word]float64 `json:"step_hours,omitempty"`
}

// Options are the inputs of a run.
type Options struct {
	Runs         [2]Word
	Half         int
	LoadHours    float64
	Expected     map[Word]float64
	SkipDeletion bool
	Builds       Builds

	MinutesWithin time.Duration
	Pause         func(ctx context.Context, long time.Duration) error

	Head          Build
	JudgeByPages  bool
	SmallerPlaces bool
}

const (
	shortHours  = 24.0
	longerHours = 32.0
	lostHours   = 12.0
	retries     = 2
)

const (
	courseShort  = "short"
	courseLonger = "longer"
)

const (
	stepAlone  Word = "a"
	stepBefore Word = "b"
	stepMiddle Word = "c"
	stepOurs   Word = "d"
	stepHead   Word = "e"
	stepThree  Word = "f"
	stepDrop   Word = "g"
)

// ControlIndexes are the two indexes whose loss the control has to show.
var ControlIndexes = []string{"graph_tuples_current_in", "graph_tuples_as_of_in"}

const (
	controlHour = "control"
	controlLoad = 10 * time.Minute
)

func longFor(name string, hour time.Duration) time.Duration {
	if strings.HasPrefix(name, controlHour) {
		return min(hour, controlLoad)
	}
	return hour
}

// ControlSubject is the list that needs them.
const ControlSubject = "the questions that a session follows"

var errFaults = Refuse("the comparison after the multiply is not 0, so nobody starts this run again")

// Unmet is the end of a run that came to its end and does not say that everything passed.
type Unmet struct {
	Status int
	why    Word
}

// The exit statuses of such an end: a part failed, or something was not judged.
const (
	PartFailed = 3
	NotJudged  = 4
)

// Error gives the first reason.
func (u Unmet) Error() string { return string(u.why) }

func (r *Result) judge(options Options) {
	add := func(status int, why Word) {
		if r.NotPassed = append(r.NotPassed, string(why)); r.Exit != PartFailed {
			r.Exit = status
		}
	}
	if !r.PartTwoPassed {
		status := NotJudged
		for _, v := range r.PartTwo {
			if !v.Pass && v.By != byNothing && v.By != byNobody {
				status = PartFailed
			}
		}
		if len(r.Broke)+len(r.AgeLosses) > 0 {
			status = PartFailed
		}
		add(status, map[int]Word{PartFailed: "part 2 failed", NotJudged: "a number of part 2 was not measured"}[status])
	}
	switch {
	case r.PartThree == partMeasured && !r.PartThreePassed:
		if len(r.Losses)+len(r.GoneInPlans) > 0 {
			add(PartFailed, "part 3 failed")
		} else {
			add(NotJudged, "part 3 compared not every item")
		}
	case r.PartThree != partMeasured && !options.SkipDeletion:
		add(NotJudged, "part 3 did not run")
	}
	if !r.ControlPassed {
		add(NotJudged, "the control did not show its loss")
	}
	if r.Runs < runsLeast {
		add(NotJudged, "an item ran fewer than 30 times")
	}
	if len(r.Smaller) > 0 && !options.SmallerPlaces {
		add(NotJudged, "no write met an item as large as the largest")
	}
}

func (r *Result) end() error {
	if r.Exit == 0 {
		return nil
	}
	return Unmet{r.Exit, Word(strings.Join(r.NotPassed, "; "))}
}

const partMeasured = "measured"

// Run runs the two halves, or the one that the options name.
func Run(ctx context.Context, log *Log, rig Rig, keeper Keeper, now func() time.Time, options Options) error {
	r := &run{log: log, rig: rig, keeper: keeper, now: now, options: options}
	if err := rig.Rights(ctx); err != nil {
		return Fail("the rights of the pod", err)
	}
	var err error
	if r.record, err = keeper.Read(ctx); err != nil {
		return Fail("the stored result", err)
	}
	if options.Half != 2 {
		if err := r.first(ctx); err != nil {
			return err
		}
	}
	if options.Half == 1 {
		if !r.record.First.counts() {
			return Refuse("the first half has no result that counts")
		}
		return nil
	}
	return r.second(ctx)
}

type run struct {
	log     *Log
	rig     Rig
	keeper  Keeper
	now     func() time.Time
	options Options
	record  Record
	steps   map[Word]float64
}

func (r *run) save(ctx context.Context) error {
	if err := r.keeper.Write(ctx, r.record); err != nil {
		return Fail("storing the result", err)
	}
	return nil
}

func (r *run) first(ctx context.Context) error {
	line := r.options.Runs[0]
	if first := r.record.First; first != nil {
		switch {
		case first.Faults != 0:
			r.log.Step(line, Failed, 0, 0)
			return errFaults
		case first.counts():
			r.log.Say("the first half has a result, so the second one goes on", Count("hours", first.Hours))
			r.log.Step(line, Ended, hours(first.Hours), 0)
			return nil
		case first.Ended == nil:
			spent := r.now().Sub(first.Started).Hours()
			if first.Hours = spent; !r.rig.Answers(ctx, 1) {
				first.Hours = min(spent, lostHours)
			}
			if err := r.rig.Down(ctx); err != nil {
				return Fail("removing the servers of the lost pod", err)
			}
			ended := r.now()
			first.Ended, first.Failed = &ended, "the pod of this half was lost"
			if err := r.save(ctx); err != nil {
				return err
			}
		}
		r.log.Say("the first half has no result that counts", Count("hours", first.Hours))
		r.log.Step(line, Failed, hours(first.Hours), 0)
		return nil
	}

	id, err := r.rig.Clone(ctx, 1)
	if err != nil {
		r.log.Step(line, Failed, 0, 0)
		return Fail("the first clone", err)
	}
	half := &FirstHalf{Started: r.now(), Copy: id, Builds: r.options.Builds}
	r.record.First = half
	if err := r.save(ctx); err != nil {
		return err
	}
	r.log.Step(line, Started, 0, 0)
	failed := r.firstMeasures(ctx, half)
	if err := r.rig.Down(ctx); err != nil {
		failed = errors.Join(failed, Fail("removing the servers", err))
	}
	ended := r.now()
	half.Ended, half.Hours = &ended, ended.Sub(half.Started).Hours()
	state := Ended
	if failed != nil {
		state, half.Failed = Failed, said(failed)
		r.log.Say("the first half failed", Failure("why", failed), Count("faults", half.Faults))
	}
	if err := r.save(ctx); err != nil {
		r.log.Step(line, Failed, ended.Sub(half.Started), 0)
		return err
	}
	r.log.Step(line, state, ended.Sub(half.Started), 0)
	if half.Faults != 0 {
		return errFaults
	}
	return nil
}

func (r *run) firstMeasures(ctx context.Context, half *FirstHalf) error {
	faults, err := r.rig.Faults(ctx)
	if err != nil {
		return Fail("the comparison after the multiply", err)
	}
	if half.Faults = faults; faults != 0 {
		return errFaults
	}
	if err := r.rig.Serve(ctx); err != nil {
		return Fail("starting the original build", err)
	}
	if half.Items, err = r.alone(ctx, Original, "the first half"); err != nil {
		return err
	}
	hour, err := r.hour(ctx, Original, "first-1")
	if err != nil {
		return err
	}
	half.Numbers, half.Errors, half.Unread, half.Hour = hour.Numbers, hour.Errors, hour.Unread, &Loaded{r.rig.Name(), hour.From, hour.To}
	half.Middle, half.Shares, half.Unshared = hour.Middle, hour.Shares, hour.Unshared
	r.log.counted("first", r.rig.Name(), []Hour{hour})
	return nil
}

func (r *run) second(ctx context.Context) error {
	line := r.options.Runs[1]
	started := r.now()
	if before := r.record.Second; before != nil {
		if before.Ended != nil && before.Failed == "" && before.Result != nil {
			r.log.Say("the second half has a result already, so nothing is measured")
			r.sayEnd(before.Result)
			r.log.Step(line, Ended, before.Ended.Sub(before.Started), before.Result.Exit)
			return before.Result.end()
		}
		if before.Migrating != nil {
			r.log.Step(line, Failed, 0, 0)
			return errors.Join(Refuse("the migrations of the second clone had begun when its pod ended, and the original build cannot start after them"), r.rig.Down(ctx))
		}
		started = before.Started
	}
	id, err := r.rig.Clone(ctx, 2)
	if err != nil {
		r.log.Step(line, Failed, 0, 0)
		return Fail("the second clone", err)
	}
	if err := r.alike(id); err != nil {
		r.log.Step(line, Failed, 0, 0)
		return err
	}
	if r.record.Second == nil {
		started = r.now()
	}
	half := &SecondHalf{Started: started, Copy: id, Builds: r.options.Builds}
	r.record.Second, r.steps = half, map[Word]float64{}
	if err := r.save(ctx); err != nil {
		return err
	}
	r.log.Step(line, Started, 0, 0)
	failed := r.secondMeasures(ctx, half)
	if err := r.rig.Down(ctx); err != nil {
		failed = errors.Join(failed, Fail("removing the servers", err))
	}
	ended := r.now()
	half.Ended = &ended
	state := Ended
	if failed != nil {
		state, half.Failed = Failed, said(failed)
		r.log.Say("the second half failed", Failure("why", failed))
	}
	if err := r.save(ctx); err != nil {
		failed, state = errors.Join(failed, err), Failed
	}
	if failed != nil {
		r.log.Step(line, state, ended.Sub(half.Started), 0)
		return failed
	}
	r.log.Step(line, state, ended.Sub(half.Started), half.Result.Exit)
	return half.Result.end()
}

func (r *run) alike(copied string) error {
	for _, build := range slices.Sorted(maps.Keys(r.options.Builds)) {
		r.log.Say("a build of this run", Name("build", Word(build)), ID("commit", r.options.Builds[build]))
	}
	first := r.record.First
	if !first.counts() {
		return nil
	}
	r.log.Say("the copies that the two clones name", ID("first", first.Copy), ID("second", copied), Yes("the_same", first.Copy == copied))
	if first.Copy != copied {
		return Refuse("the two clones are not of one copy")
	}
	if first.Builds[Original] != r.options.Builds[Original] {
		return Refuse("the first half measured another original build than the one of this half")
	}
	return nil
}

func (r *run) secondMeasures(ctx context.Context, half *SecondHalf) error {
	first := r.record.First
	result := &Result{
		Waits: map[Build]Waits{}, PartThree: "not run", Control: "not run",
		Middles: map[Word]map[string]float64{}, Shares: map[Word]map[string]float64{}, Unshared: map[Word][]string{},
	}
	head := r.options.Head
	if head == "" {
		head = Graph
	}
	faults, err := r.rig.Faults(ctx)
	if err != nil {
		return Fail("the comparison after the multiply", err)
	}
	if faults != 0 {
		return errFaults
	}
	if err := r.rig.Serve(ctx); err != nil {
		return Fail("starting the original build", err)
	}

	var atOneAge []Item
	if err := r.step(stepAlone, func() (err error) {
		atOneAge, err = r.alone(ctx, Original, "the original build on the second clone")
		return err
	}); err != nil {
		return err
	}
	var firstItems []Item
	if first.counts() {
		firstItems = first.Items
	}
	result.Fewer, result.Runs = Fewer(firstItems, atOneAge), math.MaxInt
	result.holds(atOneAge)

	var originalFirst Hour
	var original []Hour
	if err := r.step(stepBefore, func() error {
		var missed []Number
		var of Loaded
		if first.counts() {
			if first.Hour != nil {
				of = *first.Hour
			}
			missed, result.Narrow = Hour{Numbers: first.Numbers}.Missed(), narrow(first.Numbers)
		} else {
			if err := r.fits(stepBefore, 1); err != nil {
				return err
			}
			hour, err := r.hour(ctx, Original, "original-1")
			if err != nil {
				return err
			}
			originalFirst, missed, result.Narrow = hour, hour.Missed(), narrow(hour.Numbers)
			of = Loaded{r.rig.Name(), hour.From, hour.To}
		}
		why := missedATime
		if len(missed) == 0 {
			why = r.processors(ctx, of, result)
		}
		half.Course = courseShort
		if why != keptAll {
			half.Course = courseLonger
		}
		r.log.Say("the course", Name("course", Word(half.Course)), Name("why", why), Count("missed", len(missed)), Yes("first_half_counts", first.counts()),
			Count("hours_used", r.used()), Count("hours_left", r.allowed()-r.used()))
		for _, n := range missed {
			r.sayNumber("a limit that the original build missed", n)
		}
		for _, n := range result.Narrow {
			r.sayNumber("a limit that it kept by less than a tenth", n)
		}
		if half.Course == courseShort {
			return nil
		}
		if len(originalFirst.Numbers) == 0 {
			if err := r.fits(stepBefore, 4); err != nil {
				return err
			}
			if originalFirst, err = r.hour(ctx, Original, "original-1"); err != nil {
				return err
			}
		}
		for n := 2; n <= 4; n++ {
			if err := r.fits(stepBefore, 5-n); err != nil {
				return err
			}
			hour, err := r.hour(ctx, Original, fmt.Sprintf("original-%d", n))
			if err != nil {
				return err
			}
			original = append(original, hour)
		}
		for _, n := range originalFirst.Numbers {
			n.Value = middleOf(original, n.Name, false).value
			half.Original = append(half.Original, n)
		}
		return nil
	}); err != nil {
		return err
	}
	result.Course = half.Course
	if err := r.save(ctx); err != nil {
		return err
	}

	if err := r.step(stepMiddle, func() error {
		migrating := r.now()
		half.Migrating = &migrating
		if err := r.save(ctx); err != nil {
			return err
		}
		if _, err := r.rig.Roll(ctx, BeforeThem); err != nil {
			return Fail("moving to the last release before pull request 3", err)
		}
		if err := r.rig.Settle(ctx); err != nil {
			return Fail("copying the old messages", err)
		}
		faults, err := r.rig.Faults(ctx)
		if err != nil {
			return Fail("the comparison after the old messages", err)
		}
		if faults != 0 {
			return Refuse("the comparison after the old messages is not 0")
		}
		if err := r.vacuum(ctx); err != nil {
			return err
		}
		middle, err := r.alone(ctx, BeforeThem, "the middle measurement")
		if err != nil {
			return err
		}
		result.Middle, _, _ = Compare(atOneAge, middle)
		return nil
	}); err != nil {
		return err
	}

	if err := r.step(stepOurs, func() error {
		for _, build := range []Build{Fill, Graph} {
			if build != Fill {
				if head == Fill {
					break
				}
				if err := r.rig.Analyze(ctx, false); err != nil {
					return Fail("analyze between the two pull requests", err)
				}
			}
			if err := r.roll(ctx, build, result); err != nil {
				return err
			}
		}
		return r.vacuum(ctx)
	}); err != nil {
		return err
	}

	hours, err := r.headHours(ctx, head, half.Course, result)
	if err != nil {
		return err
	}
	before := []Hour{originalFirst}
	if first.counts() {
		before = []Hour{{Numbers: first.Numbers, Errors: first.Errors, Unread: first.Unread, Middle: first.Middle, Shares: first.Shares, Unshared: first.Unshared}}
	}
	if half.Course == courseLonger {
		before = original
		result.PartTwo = JudgeLonger(originalFirst, original, hours)
	} else {
		result.PartTwo = JudgeShort(before[0], hours)
	}
	result.PartTwo = append(result.PartTwo, JudgeErrors(before, hours)...)
	for build, all := range map[Word][]Hour{Word(Original): before, Word(head): hours} {
		shares := mediansOf(all, func(h Hour) map[string]float64 { return h.Shares })
		result.Shares[build], result.Unshared[build] = shares, unsharedIn(all, shares)
		result.Middles[build] = mediansOf(all, func(h Hour) map[string]float64 { return h.Middle })
	}
	r.sayForTheProcessors(half.Course, head, originalFirst, original, hours)
	result.PartTwoPassed = len(result.Broke) == 0
	for _, v := range result.PartTwo {
		result.PartTwoPassed = result.PartTwoPassed && v.Pass
	}
	half.Result = result

	var ofHead []Item
	if err := r.step(stepThree, func() error {
		if ofHead, err = r.alone(ctx, head, "the head under test"); err != nil {
			return err
		}
		result.holds(ofHead)
		of := func(items []Item) (out []Item) {
			for _, item := range items {
				if slices.Contains(result.Fewer, item.Subject) {
					out = append(out, item)
				}
			}
			return out
		}
		result.AgeLosses, result.AgeLeftOut, _ = CompareTimes(of(atOneAge), of(ofHead))
		result.PartTwoPassed = result.PartTwoPassed && len(result.AgeLosses) == 0 && len(result.AgeLeftOut) == 0
		r.sayPartTwo(result)
		return r.save(ctx)
	}); err != nil {
		return err
	}

	serving, reference := head, ofHead
	switch {
	case r.options.SkipDeletion:
		result.PartThree = "not run: the head that deletes is not there"
	case r.used()+r.options.Expected[stepThree] > r.allowed():
		result.PartThree = "not run: the hours of the clones are not enough"
	default:
		if err := r.step(stepThree, func() error { return r.partThree(ctx, head, hours, ofHead, result, &reference) }); err != nil {
			return err
		}
		serving = Deletes
	}
	if err := r.step(stepDrop, func() error { return r.control(ctx, serving, reference, result) }); err != nil {
		return err
	}
	result.Hours, result.StepHours = r.used(), r.steps
	result.judge(r.options)
	r.sayEnd(result)
	return nil
}

func (r *Result) holds(items []Item) {
	if len(items) == 0 {
		r.Runs = 0
	}
	for _, item := range items {
		r.Runs = min(r.Runs, item.Runs)
		if item.Smaller == nil {
			continue
		}
		if r.Smaller == nil {
			r.Smaller = map[string]Met{}
		}
		r.Smaller[item.Subject] = *item.Smaller
	}
}

func (r *run) sayEnd(result *Result) {
	for _, subject := range slices.Sorted(maps.Keys(result.Smaller)) {
		met := result.Smaller[subject]
		r.log.Say("a write met a smaller place than the largest", Name("subject", Word(subject)), Count("rows", float64(met.Rows)), Count("largest_rows", float64(met.Largest)))
	}
	r.log.Say("the second half is measured", Yes("part_two_passed", result.PartTwoPassed), Name("part_three", Word(result.PartThree)),
		Yes("part_three_passed", result.PartThreePassed), Name("control", Word(result.Control)), Yes("control_passed", result.ControlPassed), Count("hours", result.Hours),
		Count("runs", result.Runs), Count("exit", result.Exit), Name("not_passed", Word(strings.Join(result.NotPassed, "; "))), Name("processors", "not judged by this call"))
}

func (r *run) headHours(ctx context.Context, head Build, course string, result *Result) ([]Hour, error) {
	var hours []Hour
	want := 1
	if course == courseLonger {
		want = 7
	}
	err := r.step(stepHead, func() error {
		for n := 1; n <= want; n++ {
			if err := r.fits(stepHead, want+1-n); err != nil {
				return err
			}
			hour, err := r.tryHour(ctx, head, fmt.Sprintf("head-%d", n))
			if err != nil {
				return err
			}
			if hour.Broken != "" {
				result.Broke = append(result.Broke, fmt.Sprintf("hour %d of the head", n))
				if n > 1 || course == courseLonger {
					again, err := r.hour(ctx, head, fmt.Sprintf("head-%d-again", n))
					if err != nil {
						return err
					}
					if n > 1 {
						hour = again
					}
				}
			}
			hours = append(hours, hour)
			if course != courseShort || n != 1 {
				continue
			}
			why := missedATime
			switch {
			case hour.Broken != "":
				why = brokeOff
			case len(hour.Missed()) == 0:
				why = r.processors(ctx, Loaded{r.rig.Name(), hour.From, hour.To}, result)
			}
			if why != keptAll {
				want = 4
				r.log.Say("three more hours of the head follow", Name("why", why), Count("missed", len(hour.Missed())), Count("hours_left", r.allowed()-r.used()))
			}
		}
		return nil
	})
	return hours, err
}

func (r *run) partThree(ctx context.Context, head Build, hours []Hour, before []Item, result *Result, reference *[]Item) error {
	indexes, err := r.rig.Indexes(ctx)
	if err != nil {
		return Fail("the list of the indexes", err)
	}
	if err := r.roll(ctx, Deletes, result); err != nil {
		return err
	}
	if err := r.vacuum(ctx); err != nil {
		return err
	}
	after, err := r.alone(ctx, Deletes, "the head that deletes")
	if err != nil {
		return err
	}
	left, err := r.rig.Indexes(ctx)
	if err != nil {
		return Fail("the list of the indexes", err)
	}
	for _, index := range indexes {
		if !slices.Contains(left, index) {
			result.GoneIndexes = append(result.GoneIndexes, index)
		}
	}
	result.GoneInPlans = usedIndexes(result.GoneIndexes, hours, before)
	var compared int
	result.Losses, result.LeftOut, compared = Compare(before, after)
	result.PartThree, *reference = partMeasured, after
	result.holds(after)
	result.PartThreePassed = compared > 0 && len(result.Losses) == 0 && len(result.LeftOut) == 0 && len(result.GoneInPlans) == 0
	r.log.Say("part 3 counts only where part 2 passed, by the processors too", Yes("part_two_passed", result.PartTwoPassed), Count("compared", compared), Count("losses", len(result.Losses)),
		Count("left_out", len(result.LeftOut)), Yes("pass", result.PartThreePassed))
	for _, loss := range result.Losses {
		r.sayLoss("part 3 names an item", loss)
	}
	for _, left := range result.LeftOut {
		r.sayLoss("part 3 leaves an item out", left)
	}
	for _, index := range result.GoneIndexes {
		r.log.Say("the deletion removes an index", Name("index", Word(index)), Yes("in_a_plan_of_part_two", slices.Contains(result.GoneInPlans, index)))
	}
	return nil
}

func (r *run) control(ctx context.Context, serving Build, reference []Item, result *Result) error {
	with, err := r.rig.Indexes(ctx)
	if err != nil {
		return Fail("the list of the indexes", err)
	}
	if err := r.rig.Drop(ctx, ControlIndexes); err != nil {
		return Fail("dropping the indexes of the control", err)
	}
	left, err := r.rig.Indexes(ctx)
	if err != nil {
		return Fail("the list of the indexes", err)
	}
	for _, index := range lacking(with, left) {
		result.ControlGone = append(result.ControlGone, index)
		r.log.Say("the control removes an index", Name("index", Word(index)))
	}
	named := len(lacking(ControlIndexes, result.ControlGone)) == 0 && len(result.ControlGone) == len(ControlIndexes)
	without, err := r.alone(ctx, serving, "the control")
	if err != nil {
		return err
	}
	of := func(items []Item) (out []Item) {
		for _, item := range items {
			if item.Subject == ControlSubject {
				out = append(out, item)
			}
		}
		return out
	}
	losses, _, compared := Compare(of(reference), of(without))
	missed, measured := r.options.JudgeByPages && len(losses) > 0, true
	for _, item := range of(without) {
		missed = missed || item.Request > item.Limit
	}
	for _, name := range []string{controlHour, controlHour + "-again"} {
		if missed {
			break
		}
		hour, err := r.tryHour(ctx, serving, name)
		if err != nil {
			return err
		}
		measured = hour.Broken == "" && slices.ContainsFunc(hour.Numbers, func(n Number) bool { return n.Subject == ControlSubject })
		for _, n := range hour.Missed() {
			missed = missed || measured && n.Subject == ControlSubject
		}
		if measured {
			break
		}
	}
	switch {
	case !named:
		result.Control = "the comparison of the indexes did not name the two that were dropped, and them alone"
	case !measured:
		result.Control = "no whole hour measured the list without its indexes"
	case compared == 0:
		result.Control = "no item of the list was compared, so the control shows nothing"
	case len(losses) == 0:
		result.Control = "part 3 did not name the list without its indexes"
	case !missed:
		result.Control = "the list kept its limit without its indexes"
	default:
		result.Control, result.ControlPassed = "the list failed without its indexes", true
	}
	r.log.Say("the control", Yes("pass", result.ControlPassed), Name("said", Word(result.Control)), Count("items", compared), Count("losses", len(losses)), Yes("over_its_limit", missed))
	return nil
}

func (r *run) roll(ctx context.Context, to Build, result *Result) error {
	waits, err := r.rig.Roll(ctx, to)
	if err != nil {
		return Fail("moving to a later build", err)
	}
	result.Waits[to] = waits
	r.log.Say("writes beside a migration", Name("build", Word(to)), Count("writes", waits.Writes), Count("failed", waits.Failed),
		Count("longest_ms", waits.Longest), Name("kind", Word(waits.Kind)))
	return nil
}

func (r *run) vacuum(ctx context.Context) error {
	if err := r.rig.Analyze(ctx, true); err != nil {
		return Fail("vacuum (analyze)", err)
	}
	return nil
}

func (r *run) alone(ctx context.Context, build Build, what Word) ([]Item, error) {
	items, err := r.rig.Alone(ctx, build)
	if err != nil {
		return nil, Fail("each list and each write alone, "+what, err)
	}
	for _, item := range items {
		r.log.Say("alone", Name("build", Word(build)), Name("subject", Word(item.Subject)), Placed("item", item.Item), Yes("largest", item.Largest), Yes("smaller", item.Smaller != nil), Count("runs", item.Runs), Count("writes_only_planned", item.Planned),
			Count("rows", item.Rows), Count("pages", item.Pages), Count("median_ms", item.Median), Count("request_ms", item.Request))
	}
	return items, nil
}

func (r *run) hour(ctx context.Context, build Build, name string) (Hour, error) {
	for try := 1; ; try++ {
		hour, err := r.tryHour(ctx, build, fmt.Sprintf("%s-try%d", name, try))
		if err != nil || hour.Broken == "" {
			return hour, err
		}
		if try > retries {
			return hour, Refuse("an hour of the load broke off each time")
		}
	}
}

func (r *run) tryHour(ctx context.Context, build Build, name string) (Hour, error) {
	hour, err := r.rig.Hour(ctx, build, name)
	if err != nil {
		return hour, Fail("an hour of the load", err)
	}
	r.log.Say("an hour of the load", Name("build", Word(build)), Name("hour", Word(name)), At("from", hour.From), At("to", hour.To), Yes("whole", hour.Broken == ""), Count("missed", len(hour.Missed())))
	if hour.Broken != "" {
		r.log.Say("the hour broke off", Name("hour", Word(name)), Name("why", Word(hour.Broken)))
	}
	for _, n := range hour.Numbers {
		r.sayNumber("a number of the hour", n)
	}
	return hour, nil
}

func (r *run) sayNumber(what Word, n Number) {
	r.log.Say(what, Name("number", Word(n.Name)), Count("value", n.Value), Count("limit", n.Limit), Count("requests", n.Requests), Yes("missed", n.Missed()))
}

func (r *run) sayLoss(what Word, loss Loss) {
	r.log.Say(what, Name("subject", Word(loss.Subject)), Placed("item", loss.Item), Name("why", loss.Why), Count("pages_before", loss.Before), Count("pages_after", loss.After),
		Count("median_before_ms", loss.MedianBefore), Count("median_after_ms", loss.MedianAfter))
}

func (r *run) sayPartTwo(result *Result) {
	r.log.verdicts(result.PartTwo)
	for _, build := range slices.Sorted(maps.Keys(result.Middles)) {
		for _, name := range slices.Sorted(maps.Keys(result.Middles[build])) {
			r.log.Say("the p50 of a kind of request", Name("of", Word(name)), Name("build", build), Count("median_ms", result.Middles[build][name]))
		}
	}
	for _, build := range slices.Sorted(maps.Keys(result.Unshared)) {
		for _, pass := range result.Unshared[build] {
			r.log.Say("nobody measured the share of a background pass, since it did not run", Name("pass", Word(pass)), Name("build", build))
		}
	}
	for _, build := range slices.Sorted(maps.Keys(result.Shares)) {
		for _, pass := range slices.Sorted(maps.Keys(result.Shares[build])) {
			r.log.Say("a background pass's share of the database's processors", Name("pass", Word(pass)), Name("build", build), Count("share", result.Shares[build][pass]))
		}
	}
	for _, loss := range slices.Concat(result.AgeLosses, result.AgeLeftOut) {
		r.sayLoss("part 2 names a list with fewer rows", loss)
	}
	r.log.Say("part 2 is judged by the numbers of this program", Name("processors", "not judged yet: each clone's file comes when the clone is gone"), Yes("pass", result.PartTwoPassed), Count("broken_hours", len(result.Broke)), Count("hours_left", r.allowed()-r.used()))
}

func (r *run) step(name Word, do func() error) error {
	began := r.now()
	r.log.Say("a step begins", Name("step", name), Count("hours_used", r.used()))
	err := do()
	r.steps[name] += r.now().Sub(began).Hours()
	r.log.Say("a step ends", Name("step", name), Count("hours", r.steps[name]), Yes("done", err == nil))
	return err
}

func (r *run) used() float64 {
	var spent float64
	if r.record.First != nil {
		spent = r.record.First.Hours
	}
	return spent + r.now().Sub(r.record.Second.Started).Hours()
}

func (r *run) allowed() float64 {
	if r.record.Second.Course == courseLonger {
		return longerHours
	}
	return shortHours
}

func (r *run) fits(at Word, loads int) error {
	rest := float64(loads) * r.options.LoadHours
	if at == stepBefore {
		head := 1
		if r.record.Second.Course == courseLonger {
			head = 7
		}
		rest += r.options.Expected[stepMiddle] + r.options.Expected[stepOurs] + float64(head)*r.options.LoadHours
	}
	if left := r.allowed() - r.used(); rest > left {
		r.log.Say("the rest does not fit into the hours of the clones", Name("step", at), Count("hours_left", left), Count("hours_needed", rest))
		return Refuse("the rest does not fit into the hours of the clones")
	}
	return nil
}

func narrow(numbers []Number) (out []Number) {
	for _, n := range numbers {
		if n.Narrow() {
			out = append(out, n)
		}
	}
	return out
}

func usedIndexes(indexes []string, hours []Hour, items []Item) (used []string) {
	for _, index := range indexes {
		inPlan := slices.ContainsFunc(items, func(item Item) bool {
			for _, plan := range item.Plans {
				if plan.Uses(index) {
					return true
				}
			}
			return false
		})
		for _, hour := range hours {
			inPlan = inPlan || slices.Contains(hour.Indexes, index)
		}
		if inPlan {
			used = append(used, index)
		}
	}
	return used
}

func hours(n float64) time.Duration { return time.Duration(n * float64(time.Hour)) }
