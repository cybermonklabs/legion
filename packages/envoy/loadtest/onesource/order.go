package onesource

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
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
	Ended   *time.Time `json:"ended,omitempty"`
	Hours   float64    `json:"hours,omitempty"`
	Failed  string     `json:"failed,omitempty"`
	Faults  int64      `json:"faults,omitempty"`
	Numbers []Number   `json:"numbers,omitempty"`
	Items   []Item     `json:"items,omitempty"`

	Shares map[string]float64 `json:"pass_shares,omitempty"`
	Hour   *Loaded            `json:"hour,omitempty"`
}

func (f *FirstHalf) counts() bool { return f != nil && f.Ended != nil && f.Failed == "" }

// SecondHalf is what the half on the second clone writes down as it goes.
type SecondHalf struct {
	Started   time.Time  `json:"started"`
	Copy      string     `json:"copy,omitempty"`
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

	Shares map[Word]map[string]float64 `json:"pass_shares,omitempty"`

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

	MinutesWithin time.Duration
	Pause         func(ctx context.Context, long time.Duration) error

	Head         Build
	JudgeByPages bool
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
	if name == controlHour {
		return min(hour, controlLoad)
	}
	return hour
}

// ControlSubject is the list that needs them.
const ControlSubject = "the questions that a session follows"

var errFaults = Refuse("the comparison after the multiply is not 0, so nobody starts this run again")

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
			r.log.Step(line, Failed, 0)
			return errFaults
		case first.counts():
			r.log.Say("the first half has a result, so the second one goes on", Count("hours", first.Hours))
			r.log.Step(line, Ended, hours(first.Hours))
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
		r.log.Step(line, Failed, hours(first.Hours))
		return nil
	}

	id, err := r.rig.Clone(ctx, 1)
	if err != nil {
		r.log.Step(line, Failed, 0)
		return Fail("the first clone", err)
	}
	half := &FirstHalf{Started: r.now(), Copy: id}
	r.record.First = half
	if err := r.save(ctx); err != nil {
		return err
	}
	r.log.Step(line, Started, 0)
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
		r.log.Step(line, Failed, ended.Sub(half.Started))
		return err
	}
	r.log.Step(line, state, ended.Sub(half.Started))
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
	half.Numbers, half.Shares, half.Hour = hour.Numbers, hour.Shares, &Loaded{r.rig.Name(), hour.From, hour.To}
	r.log.counted("first", r.rig.Name(), []Hour{hour})
	return nil
}

func (r *run) second(ctx context.Context) error {
	line := r.options.Runs[1]
	started := r.now()
	if before := r.record.Second; before != nil {
		if before.Migrating != nil {
			r.log.Step(line, Failed, 0)
			return errors.Join(Refuse("the migrations of the second clone had begun when its pod ended, and the original build cannot start after them"), r.rig.Down(ctx))
		}
		started = before.Started
	}
	id, err := r.rig.Clone(ctx, 2)
	if err != nil {
		r.log.Step(line, Failed, 0)
		return Fail("the second clone", err)
	}
	if first := r.record.First; first.counts() {
		r.log.Say("the copies that the two clones name", ID("first", first.Copy), ID("second", id), Yes("the_same", first.Copy == id))
	}
	if r.record.Second == nil {
		started = r.now()
	}
	half := &SecondHalf{Started: started, Copy: id}
	r.record.Second, r.steps = half, map[Word]float64{}
	if err := r.save(ctx); err != nil {
		return err
	}
	r.log.Step(line, Started, 0)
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
	r.log.Step(line, state, ended.Sub(half.Started))
	return failed
}

func (r *run) secondMeasures(ctx context.Context, half *SecondHalf) error {
	first := r.record.First
	result := &Result{Waits: map[Build]Waits{}, PartThree: "not run", Control: "not run"}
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
	result.Fewer = Fewer(firstItems, atOneAge)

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
	numbers, shares := originalFirst.Numbers, []Hour{originalFirst}
	if first.counts() {
		numbers, shares = first.Numbers, []Hour{{Shares: first.Shares}}
	}
	if half.Course == courseLonger {
		shares = original
	}
	result.Shares = map[Word]map[string]float64{Word(Original): sharesOf(shares), Word(head): sharesOf(hours)}
	if half.Course == courseLonger {
		result.PartTwo = JudgeLonger(originalFirst, original, hours)
	} else {
		result.PartTwo = JudgeShort(numbers, hours)
	}
	r.sayForTheProcessors(half.Course, head, originalFirst, original, hours)
	result.PartTwoPassed = len(result.Broke) == 0
	for _, v := range result.PartTwo {
		result.PartTwoPassed = result.PartTwoPassed && v.Pass
	}
	half.Result = result

	var before []Item
	if err := r.step(stepThree, func() error {
		if before, err = r.alone(ctx, head, "the head under test"); err != nil {
			return err
		}
		of := func(items []Item) (out []Item) {
			for _, item := range items {
				if slices.Contains(result.Fewer, item.Subject) {
					out = append(out, item)
				}
			}
			return out
		}
		result.AgeLosses, result.AgeLeftOut, _ = CompareTimes(of(atOneAge), of(before))
		result.PartTwoPassed = result.PartTwoPassed && len(result.AgeLosses) == 0 && len(result.AgeLeftOut) == 0
		r.sayPartTwo(result)
		return r.save(ctx)
	}); err != nil {
		return err
	}

	serving, reference := head, before
	switch {
	case r.options.SkipDeletion:
		result.PartThree = "not run: the head that deletes is not there"
	case r.used()+r.options.Expected[stepThree] > r.allowed():
		result.PartThree = "not run: the hours of the clones are not enough"
	default:
		if err := r.step(stepThree, func() error { return r.partThree(ctx, head, hours, before, result, &reference) }); err != nil {
			return err
		}
		serving = Deletes
	}
	if err := r.step(stepDrop, func() error { return r.control(ctx, serving, reference, result) }); err != nil {
		return err
	}
	result.Hours, result.StepHours = r.used(), r.steps
	r.log.Say("the second half is measured", Yes("part_two_passed", result.PartTwoPassed), Name("part_three", Word(result.PartThree)),
		Yes("part_three_passed", result.PartThreePassed), Name("control", Word(result.Control)), Yes("control_passed", result.ControlPassed), Count("hours", result.Hours))
	return nil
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
	result.PartThree, *reference = "measured", after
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
	if err := r.rig.Drop(ctx, ControlIndexes); err != nil {
		return Fail("dropping the indexes of the control", err)
	}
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
	missed := r.options.JudgeByPages && len(losses) > 0
	for _, item := range of(without) {
		missed = missed || item.Request > item.Limit
	}
	if !missed {
		hour, err := r.tryHour(ctx, serving, controlHour)
		if err != nil {
			return err
		}
		for _, n := range hour.Missed() {
			missed = missed || n.Subject == ControlSubject
		}
	}
	switch {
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
		r.log.Say("alone", Name("build", Word(build)), Name("subject", Word(item.Subject)), Placed("item", item.Item), Yes("largest", item.Largest), Count("runs", item.Runs),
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
