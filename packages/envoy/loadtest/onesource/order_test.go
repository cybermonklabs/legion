package onesource_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

const (
	pass      = "the pass that ends overdue short answers"
	oneCopy   = "0123456789abcdef0123456789abcdef01234567"
	otherCopy = "fedcba9876543210fedcba9876543210fedcba98"
	always    = -1
)

type died struct{}

type world struct {
	untold bool
	then   map[string]string
	shapes map[onesource.Build]string
	now    time.Time
	acts   []string
	kept   onesource.Record
	aside  []string
	held   []onesource.Pass
	slows  func(build onesource.Build, pass int) float64
	beats  int

	faults, going int64
	loads         map[string]float64
	broken, fails map[string]int
	dies          string
	gone          map[int]bool
	names, copies map[int]string
	ready         time.Time

	rows, cost map[onesource.Build]float64
	medians    map[onesource.Build]float64
	runs       map[onesource.Build]int
	changed    map[onesource.Build][]onesource.ItemOf
	more       []onesource.Item
	later      map[onesource.Build][]onesource.Item
	shares     map[string]float64
	worked     map[onesource.Build]float64
	fixed      map[onesource.Build]float64
	percents   []int
	behind     [][]onesource.Waiting
	due        [][]onesource.Due
	since      []string
	nows       int
	recounts   map[string]float64
	answers    map[onesource.Build][]int64
	uses       []string
	keeps      []string

	stops, repairs string

	dropped, blunt, quick, none, empty, strange bool
	beside, open                                bool
	shut, sets                                  []string
	clone                                       string
	followed                                    float64
	unnamed, nested                             bool
	ran                                         map[string]bool
	drifts                                      []onesource.Drift
	half                                        int
	picks                                       *onesource.Picks
	most                                        onesource.Stand
	exit                                        int
	lacks                                       map[onesource.Build]bool
	late                                        map[string]int
	readied                                     float64
	left                                        int64
	ungated                                     []onesource.Ungated
	light, unsent                               []string
	beyond                                      map[onesource.Build]map[string]onesource.Sends
	rounds                                      map[onesource.Build][]onesource.Round
	unfilled                                    map[onesource.Build][]string
	ids                                         map[onesource.Build][]string
	inPlan                                      string
	toldAt                                      time.Time
	rare                                        map[onesource.Build][]float64
	rareAside                                   map[onesource.Build]map[string]onesource.Sends
	rarePages                                   map[onesource.Build]float64
}

func newWorld() *world {
	return &world{
		now: time.Date(2027, 1, 14, 7, 0, 0, 0, time.UTC), loads: map[string]float64{}, broken: map[string]int{}, fails: map[string]int{}, gone: map[int]bool{},
		rows: map[onesource.Build]float64{}, cost: map[onesource.Build]float64{}, medians: map[onesource.Build]float64{},
	}
}

func (w *world) quiet(name string) error {
	if name == w.dies {
		w.dies = ""
		panic(died{})
	}
	if w.fails[name] != 0 {
		w.fails[name]--
		return errors.New("a-planted-word")
	}
	return nil
}

func (w *world) act(name string, took time.Duration) error {
	w.acts = append(w.acts, name)
	w.now = w.now.Add(took)
	return w.quiet(name)
}

func (w *world) Rights(context.Context) error { return w.act("rights", 0) }

func (w *world) Clone(_ context.Context, half int, _ string) (onesource.Cloned, error) {
	w.half = half
	clone := onesource.Cloned{Name: fmt.Sprintf("clone-%d", half), Copy: oneCopy, Ready: w.ready}
	if w.gone[half] {
		return onesource.Cloned{}, errors.Join(onesource.ErrGone, w.act(fmt.Sprintf("clone %d", half), 0))
	}
	if name, other := w.names[half]; other {
		clone.Name = name
	}
	if copied, other := w.copies[half]; other {
		clone.Copy = copied
	}
	w.clone = clone.Name
	return clone, w.act(fmt.Sprintf("clone %d", half), 0)
}

func (w *world) Copied(_ context.Context, half int) (string, error) {
	return w.copies[half], w.quiet("copied")
}

func (w *world) Stands(_ context.Context, half int) error {
	if w.gone[half] {
		return onesource.ErrGone
	}
	return w.quiet("stands")
}

func (w *world) Fair(context.Context) error { return w.quiet("fair") }

func (w *world) Shut(context.Context) error {
	if w.open {
		return onesource.Refuse("everybody may still run a function")
	}
	w.shut = append(w.shut, w.acts[len(w.acts)-1])
	return w.quiet("shut")
}

func (w *world) Keep(_ context.Context, sets bool) error {
	w.sets = append(w.sets, fmt.Sprintf("%t after %s of half %d", sets, w.acts[len(w.acts)-1], w.half))
	if w.ran == nil {
		w.ran = map[string]bool{}
	}
	w.ran[w.clone] = true
	return w.quiet("keep")
}

func (w *world) Drift(context.Context) (drift onesource.Drift, err error) {
	if len(w.drifts) > 0 {
		drift, w.drifts = w.drifts[0], w.drifts[1:]
	}
	return drift, w.quiet("drift")
}

func (w *world) Followed(context.Context) error {
	if w.untold {
		return fmt.Errorf("the clone: %w", onesource.ErrUntold)
	}
	return w.quiet("followed")
}

func (w *world) Going(context.Context) (int64, error) { return w.going, w.quiet("going") }

func (w *world) Tables(context.Context) (map[string]onesource.TableRows, bool, error) {
	loads := int64(0)
	for _, act := range w.acts {
		if strings.HasPrefix(act, "load ") {
			loads++
		}
	}
	return map[string]onesource.TableRows{"comments": {Added: 90 + 10*loads, Changed: loads}, "labels": {Added: 7}}, w.ran[w.clone], w.quiet("tables")
}

func (w *world) Anew(context.Context) error { return w.act("anew", 0) }

func (w *world) Faults(_ context.Context, percent int) (int64, error) {
	w.percents = append(w.percents, percent)
	return w.faults, w.act("faults", 0)
}

func (w *world) Repair(_ context.Context, file string) (map[string]int64, error) {
	if err := w.act("repair "+file, 0); err != nil {
		return nil, err
	}
	if file == w.stops {
		return nil, onesource.Unanswered(onesource.Refuse("it stopped itself"))
	}
	if file == w.repairs {
		w.faults = 0
	}
	return map[string]int64{"public." + file: 8}, nil
}

func (w *world) Behind(context.Context) ([]onesource.Waiting, error) {
	if len(w.behind) == 0 {
		return nil, nil
	}
	now := w.behind[0]
	w.behind = w.behind[1:]
	return now, w.act("behind", 0)
}

func (w *world) Now(context.Context) (string, error) {
	w.nows++
	return strconv.Itoa(76 + w.nows), w.quiet("now")
}

func (w *world) Due(_ context.Context, since string) (now []onesource.Due, err error) {
	w.since = append(w.since, since)
	if len(w.due) > 0 {
		now, w.due = w.due[0], w.due[1:]
	}
	return now, w.quiet("due")
}

func (w *world) Use(picks *onesource.Picks) { w.picks = picks }

func (w *world) Picks() *onesource.Picks {
	if w.picks == nil {
		w.picks = &onesource.Picks{Salt: fmt.Sprintf("the choice on clone %d", w.half), Stock: onesource.Stock{Most: w.most}}
	}
	return w.picks
}

func (w *world) Serve(_ context.Context, build onesource.Build) error {
	w.dropped = false
	return w.act("serve "+string(build), 0)
}

func (w *world) Alone(_ context.Context, build onesource.Build, pass onesource.Pass) ([]onesource.Item, error) {
	w.held = append(w.held, pass)
	only := pass.Only
	item := onesource.Item{Subject: onesource.ControlSubject, Item: "INFRA-1", Runs: 30, Rows: 100, Pages: 100, Median: 5, Request: 6, Limit: 300}
	if rows, set := w.rows[build]; set {
		item.Rows = int64(rows)
	}
	if median, set := w.medians[build]; set {
		item.Median = median
	}
	if cost, set := w.cost[build]; set {
		item.Pages *= cost
	}
	if w.nested {
		item.Takes = &onesource.Taken{Calls: map[string]float64{"1": 1}, Alone: map[string]onesource.Cost{"1": {Pages: item.Pages}}, Within: map[string]onesource.Inner{"9": {Pages: item.Pages - 2, Said: "select notes"}}}
	}
	if runs, set := w.runs[build]; set {
		item.Runs = runs
	}
	item.Rounds, item.IDs = slices.Clone(w.rounds[build]), w.ids[build]
	if w.rounds == nil || w.fixed == nil && len(item.Rounds) == 0 {
		item.Rounds = make([]onesource.Round, 1)
	}
	for i, round := range item.Rounds {
		if round.Fixed == [2]float64{} && (w.rounds == nil || w.fixed == nil) {
			item.Rounds[i].Fixed = [2]float64{100, 100}
		}
	}
	if w.ids != nil {
		asked := w.now
		if item.ToldAt = &asked; build == onesource.Graph && w.toldAt.IsZero() {
			w.toldAt = asked
		}
	}
	if w.inPlan != "" && build == onesource.Graph {
		item.Plans = map[string]onesource.Plan{"1": {Node: onesource.Node{Index: w.inPlan}}}
	}
	if pass.AtStart && w.then != nil {
		item.Plans, item.Otherwise = map[string]onesource.Plan{"1": {}}, w.then
	}
	name := "alone " + string(build)
	if w.dropped {
		name += " without the indexes"
		if !w.blunt {
			item.Pages, item.Median, item.Request = 90000, 400, 401
		}
		if w.quick {
			item.Request = 41
		}
		if !slices.Contains(only, onesource.ControlSubject) || !slices.Contains(only, onesource.KnownSessions) {
			return nil, errors.New("the control measures every list")
		}
	}
	more := w.more
	if later, known := w.later[build]; known {
		more = later
	}
	items := append([]onesource.Item{item}, more...)
	if old, known := w.lacks[build]; known {
		answers := onesource.Item{Subject: "an agent's answers", Item: "#1 one", Runs: 30, Rows: 40, Pages: 9, Median: 1, Request: 1, Limit: 300}
		if old {
			answers = onesource.Item{Subject: answers.Subject, None: "its start is so long ago that the server refuses it"}
		}
		items = append(items, answers)
	}
	for i := range items {
		if w.dropped && !w.blunt && items[i].Subject == onesource.ControlSubject {
			items[i].Pages, items[i].Median, items[i].Request = item.Pages, item.Median, item.Request
		}
	}
	for i := range items {
		if w.slows != nil && items[i].Write {
			items[i].Request += w.slows(build, len(w.held))
		}
		if items[i].Write && w.rounds != nil {
			items[i].Rounds = slices.Clone(item.Rounds)
		}
	}
	if w.none {
		items = nil
	}
	return items, w.act(name, time.Hour/2)
}

func (w *world) Hour(_ context.Context, build onesource.Build, name string) (onesource.Hour, error) {
	from := w.now
	if w.late[name] > 0 {
		w.late[name]--
		return onesource.Hour{Late: true}, errors.Join(errors.New("a-planted-word"), w.act("load "+string(build)+" "+name, time.Hour/2))
	}
	err := w.act("load "+string(build)+" "+name, time.Hour)
	value, set := w.loads[strings.TrimSuffix(name, "-try1")]
	if !set {
		value = 200
	}
	cost, set := w.cost[build]
	if !set {
		cost = 1
	}
	hour := onesource.Hour{
		Build: string(build), From: from, To: w.now, Sent: 1000, Readied: w.readied, Numbers: []onesource.Number{{Name: number, Subject: subject, Limit: 300, Value: value, Beside: w.beside}},
		Every: map[string]onesource.Statement{"1": {Use: onesource.Use{Calls: 10, ExecMs: 10 * cost, Pages: 1000 * cost}, Plans: []string{cmp.Or(w.shapes[build], "Limit")}}},
		Requests: map[string]onesource.Taken{
			subject: {Calls: map[string]float64{"1": 1}}, onesource.ControlSubject: {Calls: map[string]float64{"1": 1}},
		},
		Fives: map[string][]float64{number: {value, 200}}, Middle: map[string]float64{subject: value / 2},
	}
	if w.strange {
		hour.Requests = nil
	}
	if w.lacks[build] {
		hour.Unread = []string{"p95 of an agent's answers", "p99 of an agent's answers"}
	}
	if build == onesource.Graph {
		hour.Indexes = w.uses
	}
	followed := onesource.Number{Name: "p95 of " + onesource.ControlSubject, Subject: onesource.ControlSubject, Limit: 300, Value: cmp.Or(w.followed, 6)}
	if w.dropped && w.unnamed {
		followed.Name = "another number of " + onesource.ControlSubject
	}
	if w.dropped {
		followed.Value = value
	}
	if !w.dropped || !w.empty {
		hour.Numbers = append(hour.Numbers, followed)
	}
	hour.Ungated, hour.Light, hour.LeftOut = slices.Clone(w.ungated), w.light, w.unsent
	for i, work := range w.rare[build] {
		name := fmt.Sprintf("a rare family %d", i)
		hour.Ungated = append(hour.Ungated, onesource.Ungated{Name: "p95 of " + name, Subject: name, Limit: 300, Why: "the hour held no request of it"}, onesource.Ungated{Name: "p99 of " + name, Subject: name, Limit: 1000, Why: "the hour held no request of it"})
		hour.Requests[name] = onesource.Taken{Calls: map[string]float64{name: 1}, Alone: map[string]onesource.Cost{name: {Pages: 100 * cmp.Or(w.rarePages[build], 1), WorkMs: work}}, Aside: w.rareAside[build]}
	}
	if taken, sent := hour.Requests[subject]; sent {
		taken.Aside = w.beyond[build]
		hour.Requests[subject] = taken
	}
	if used, set := w.worked[build]; set {
		hour.Worked = &used
	}
	took, set := w.fixed[build]
	if w.fixed == nil {
		took, set = 100, true
	}
	if set {
		hour.Fixed = &[2]float64{took - 10, took + 10}
	}
	hour.Recounts = w.recounts[strings.TrimSuffix(name, "-try1")]
	if share, set := w.shares[name]; set {
		hour.Shares = map[string]float64{pass: share}
	}
	if w.broken[name] > 0 {
		w.broken[name]--
		hour.Broken = "the load ended early"
	}
	return hour, err
}

func (w *world) Held(context.Context) (onesource.Before, error) {
	last := w.acts[len(w.acts)-1]
	_, build, _ := strings.Cut(last, " ")
	return onesource.Before{Rows: []onesource.RowsOf{{ItemOf: onesource.ItemOf{Item: last}, Rows: 7}}, Answers: w.answers[onesource.Build(build)]}, w.quiet("held")
}

func (w *world) Roll(_ context.Context, from, to onesource.Build) (onesource.Waits, error) {
	return onesource.Waits{Writes: 10, Longest: 12, Kind: string(from)}, w.act("roll "+string(to), time.Hour/4)
}

func (w *world) Changed(_ context.Context, before onesource.Before) ([]onesource.ItemOf, error) {
	if len(before.Rows) != 1 || before.Rows[0].Rows != 7 {
		return nil, errors.New("nobody gave the rows from before")
	}
	last := w.acts[len(w.acts)-1]
	_, build, _ := strings.Cut(last, " ")
	return w.changed[onesource.Build(build)], w.quiet("changed after " + last)
}

func (w *world) Unfilled() map[onesource.Build][]string { return w.unfilled }

func (w *world) Settle(context.Context) error { return w.act("settle", time.Hour/4) }

func (w *world) Analyze(_ context.Context, vacuum bool) error {
	if vacuum {
		return w.act("vacuum", time.Hour/4)
	}
	return w.act("analyze", 0)
}

func (w *world) Indexes(context.Context) ([]string, error) {
	all := []string{"asks_open"}
	if !slices.Contains(w.acts, "roll deletes") {
		all = append(all, "asks_closed_at")
	}
	for _, index := range onesource.ControlIndexes {
		if !w.dropped || slices.Contains(w.keeps, index) {
			all = append(all, index)
		}
	}
	return all, nil
}

func (w *world) Drop(context.Context, []string) error {
	if h := w.kept[1]; h == nil || !h.Drops {
		return errors.New("the record does not say that the indexes go")
	}
	w.dropped = true
	return w.act("drop", 0)
}

func (w *world) Down(context.Context) error { return w.act("down", 0) }

func (w *world) Free(context.Context) (int64, error) { return w.left, w.quiet("free") }

func (w *world) Read(context.Context) (onesource.Record, error) { return w.kept, nil }

func (w *world) Write(ctx context.Context, record onesource.Record) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	kept, err := onesource.AsKept(record)
	w.kept = kept
	return err
}

func (w *world) Aside(_ context.Context, half int, copied string) error {
	w.aside = append(w.aside, fmt.Sprintf("%d of %s", half, copied))
	return nil
}

func (w *world) Beat(context.Context, time.Time) error { return nil }

func usual() onesource.Options {
	return onesource.Options{Runs: [2]onesource.Word{"i10253-1", "i10253-2"}, LoadHours: 1}
}

func (w *world) run(t *testing.T, options onesource.Options) (out string, err error, lost bool) {
	t.Helper()
	var log bytes.Buffer
	defer func() {
		if e := recover(); e != nil {
			if _, ok := e.(died); !ok {
				panic(e)
			}
			lost = true
		}
		out = log.String()
		holdsNoWord(t, out)
	}()
	clock := func() time.Time { return w.now }
	options.Pause = func(_ context.Context, long time.Duration) error {
		w.now = w.now.Add(long)
		return nil
	}
	err = onesource.Run(context.Background(), onesource.NewLog(&log, clock), w, w, clock, options)
	var unmet onesource.Unmet
	if w.exit = 0; errors.As(err, &unmet) {
		w.exit, err = unmet.Status, nil
	}
	return log.String(), err, false
}

func (w *world) passes(t *testing.T, options onesource.Options) string {
	t.Helper()
	out, err, lost := w.run(t, options)
	if err != nil || lost {
		t.Fatalf("the run ends with %v, lost %v:\n%s", err, lost, out)
	}
	return out
}

func (w *world) result() *onesource.Result { return w.kept[1].Result }

func (w *world) loadsRun(build string) (names []string) {
	for _, act := range w.acts {
		if name, ok := strings.CutPrefix(act, "load "+build+" "); ok {
			names = append(names, name)
		}
	}
	return names
}

func steps(out string) (lines []string) {
	for line := range strings.Lines(out) {
		if rest, ok := strings.CutPrefix(line, "loadtest-step/1 run=i10253-"); ok {
			rest = strings.TrimSpace(rest)
			lines = append(lines, strings.Replace(rest, " step=lists state=", " ", 1))
		}
	}
	return lines
}

func wantSteps(t *testing.T, out string, want ...string) {
	t.Helper()
	if got := steps(out); !slices.Equal(got, want) {
		t.Errorf("the lines are %q; want %q", got, want)
	}
}

func wantActs(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("the acts are\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func loadsOf(build string) []string {
	return []string{"load " + build + " " + build + "-warm-try1", "load " + build + " " + build + "-1-try1", "load " + build + " " + build + "-2-try1", "load " + build + " " + build + "-3-try1"}
}

var (
	toBefore = []string{"roll before", "settle", "faults", "vacuum", "alone before"}
	toGraph  = []string{"roll fill", "analyze", "roll graph", "vacuum", "alone graph"}
	three    = []string{"vacuum", "alone graph", "roll deletes", "vacuum", "alone deletes"}
	last     = []string{"drop", "alone deletes without the indexes", "down"}
)

func join(parts ...[]string) []string { return slices.Concat(parts...) }

func TestTheWholeCourseRunsEachBuildThreeTimesAfterAnHourThatWarmsTheMemory(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.ready = w.now.Add(-20 * time.Hour)
	w.loads["original-warm"], w.loads["graph-warm"] = 900, 900
	out := w.passes(t, usual())
	wantSteps(t, out, "1 started", "1 ended", "2 started", "2 ended")
	wantActs(t, w.acts, join([]string{"rights", "clone 1", "faults", "serve original", "alone original"}, loadsOf("original"), []string{"down", "clone 2", "faults", "serve original"},
		toBefore, toGraph, loadsOf("graph"), three, last)...)
	result := w.result()
	if !result.PartTwoPassed || !result.PartThreePassed || !result.ControlPassed || len(result.PartTwo) != 2 || w.exit != 0 {
		t.Errorf("the result is %+v", result)
	}
	if !slices.Equal(result.GoneIndexes, []string{"asks_closed_at"}) || len(result.GoneInPlans) != 0 {
		t.Errorf("gone indexes %q, in plans %q", result.GoneIndexes, result.GoneInPlans)
	}
	for _, build := range []onesource.Build{onesource.Original, onesource.Graph} {
		if over := result.Warm[build]; len(over) != 1 || over[0].Value != 900 || over[0].Minutes != 5 {
			t.Errorf("the hour that warmed the memory for %s names %+v; want the one number, over its limit for five minutes", build, over)
		}
	}
	if first := w.kept[0]; result.Hours != 13.25 || first.Ended.Sub(first.Seen) != 4*time.Hour+30*time.Minute {
		t.Errorf("both clones took %v hours, the first one %v", result.Hours, first.Ended.Sub(first.Seen))
	}
	if got := w.kept[1].Loads["graph-1"].FromReady; got != 28 {
		t.Errorf("the head's first counted hour began %v hours after the copy was ready; want 28", got)
	}
	if w.kept[1].Picks.Salt != "the choice on clone 1" {
		t.Errorf("the second half measures %q; want the items of the first", w.kept[1].Picks.Salt)
	}
	if got := w.kept[1].Waits[onesource.Graph]; got.Kind != "fill" || got.Unknown {
		t.Errorf("the writes beside the rollout to graph saw %+v; want those of the build fill", got)
	}
}

func TestTheResultNamesTheStepsOfTheStoredKeysThatNobodyFilled(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.unfilled = map[onesource.Build][]string{onesource.Graph: {"direct_posts", "going_runs"}}
	w.dies = "alone deletes"
	if _, _, lost := w.run(t, usual()); !lost {
		t.Fatal("the pod goes on")
	}
	w.unfilled = map[onesource.Build][]string{onesource.Graph: {"comments"}, onesource.Deletes: {"graph_tuples"}}
	out := w.passes(t, usual())
	for _, want := range []string{
		`"what":"nobody filled these steps of the stored keys, which this build opened","build":"deletes","steps":"graph_tuples"`,
		`"what":"nobody filled these steps of the stored keys, which this build opened","build":"graph","steps":"comments direct_posts going_runs"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the log lacks %s", want)
		}
	}
	if result := w.result(); len(result.Unfilled) != 2 {
		t.Errorf("the result names %v", result.Unfilled)
	}
}

func TestABuildBetweenTwoOthersBringsTheMigrationsThatTheLaterOneNoLongerHolds(t *testing.T) {
	t.Parallel()
	w, options := newWorld(), usual()
	options.Builds = onesource.Builds{onesource.Original: "1", onesource.Bridge: "2", onesource.BeforeThem: "3", onesource.Fill: "4", onesource.Graph: "5", onesource.Deletes: "6"}
	w.passes(t, options)
	first := slices.Index(w.acts, "clone 2")
	wantActs(t, w.acts[first:first+5], "clone 2", "faults", "serve original", "roll bridge", "roll before")
	if w.exit != 0 || w.kept[1].Waits[onesource.Bridge].Kind != "original" || w.kept[1].Waits[onesource.BeforeThem].Kind != "bridge" {
		t.Errorf("the run ends with %d, and the writes beside the two rollouts are %+v", w.exit, w.kept[1].Waits)
	}
}

func TestABuildBetweenTheTwoThatAreMeasuredFinishesTheOldMessagesBeforeTheNextRollout(t *testing.T) {
	t.Parallel()
	w, options := newWorld(), usual()
	options.Builds = onesource.Builds{onesource.Middle: "a"}
	w.passes(t, options)
	at := slices.Index(w.acts, "roll middle")
	if at < 0 {
		t.Fatalf("nobody moves to the build in the middle: %q", w.acts)
	}
	wantActs(t, w.acts[at:at+3], "roll middle", "settle", "roll graph")
	if w.exit != 0 || w.kept[1].Waits[onesource.Graph].Kind != "middle" {
		t.Errorf("the run ends with %d, and the writes beside the rollouts are %+v", w.exit, w.kept[1].Waits)
	}
	w, options.Head = newWorld(), onesource.Fill
	w.passes(t, options)
	if slices.Contains(w.acts, "roll middle") {
		t.Errorf("a run that ends at fill goes on to the build after it: %q", w.acts)
	}
}

func TestNoServerStartsOnACloneThatARestoreLeftOpen(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.passes(t, usual())
	if want := []string{"faults", "faults"}; !slices.Equal(w.shut, want) || slices.Index(w.acts, "serve original") != slices.Index(w.acts, "faults")+1 {
		t.Errorf("the rights are taken after %q in %q; want it once on each clone, right before the first server", w.shut, w.acts)
	}
	w = newWorld()
	w.open = true
	if _, err, _ := w.run(t, usual()); err == nil || !strings.Contains(err.Error(), "everybody may still run a function") || slices.Contains(w.acts, "serve original") || w.kept[0].Ended != nil {
		t.Errorf("on a clone that stays open the run ends with %v after %q", err, w.acts)
	}
}

func TestTheMedianOfTheThreeRunsDecides(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name            string
		original, heads [3]float64
		cost            float64
		strange         bool
		exit            int
	}{
		{"two of the head's runs keep the limit", [3]float64{200, 200, 200}, [3]float64{900, 300, 300}, 2, false, 0},
		{"two of the head's runs miss it", [3]float64{200, 200, 200}, [3]float64{100, 301, 301}, 1, false, onesource.PartFailed},
		{"the original build misses it too, and a request takes a tenth more", [3]float64{301, 301, 100}, [3]float64{900, 900, 900}, 1.1, false, 0},
		{"the original build misses it too, and a request takes more than that", [3]float64{301, 301, 100}, [3]float64{900, 900, 900}, 1.11, false, onesource.PartFailed},
		{"nobody knows the requests, and no statement takes more", [3]float64{301, 301, 301}, [3]float64{900, 900, 900}, 1, true, onesource.NotJudged},
		{"nobody knows the requests, and a statement takes more", [3]float64{301, 301, 301}, [3]float64{900, 900, 900}, 1.2, true, onesource.NotJudged},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld()
			for i := range 3 {
				w.loads[fmt.Sprintf("original-%d", i+1)], w.loads[fmt.Sprintf("graph-%d", i+1)] = c.original[i], c.heads[i]
			}
			w.cost[onesource.Graph], w.cost[onesource.Deletes], w.strange = c.cost, c.cost, c.strange
			w.passes(t, usual())
			if v := w.result().PartTwo[0]; w.exit != c.exit || v.Pass != (c.exit == 0) || v.Open != (c.exit == onesource.NotJudged) {
				t.Errorf("the run ends with %d and the verdict %+v; want %d", w.exit, v, c.exit)
			}
		})
	}
}

func TestBothHalvesOnOneCloneNameWhatTheFirstOneLeft(t *testing.T) {
	t.Parallel()
	left := map[string]onesource.TableRows{"comments": {Added: 40, Changed: 4}}
	for _, one := range []struct {
		name  string
		names map[int]string
		left  map[string]onesource.TableRows
	}{{"one clone", map[int]string{2: "clone-1"}, left}, {"a clone for each half", nil, nil}} {
		w, options := newWorld(), usual()
		w.names = one.names
		w.passes(t, options)
		if second := w.kept[1]; second.After != (one.left != nil) || !reflect.DeepEqual(second.Left, one.left) || !reflect.DeepEqual(w.result().Left, one.left) {
			t.Errorf("%s: the second half finds %v, after the first one: %v; want %v", one.name, second.Left, second.After, one.left)
		}
		w = newWorld()
		w.names, w.dies = one.names, "load graph graph-3-try1"
		if _, _, lost := w.run(t, options); !lost {
			t.Fatal("the pod did not die")
		}
		w.passes(t, options)
		if second := w.kept[1]; !reflect.DeepEqual(second.Left, one.left) {
			t.Errorf("%s: a pod that starts anew in the second half finds %v; want %v", one.name, second.Left, one.left)
		}
		w = newWorld()
		w.names = one.names
		options.Half = 1
		w.passes(t, options)
		w.going, w.faults, w.acts, options.Half = 3, 2, nil, 2
		if _, err, _ := w.run(t, options); (err == nil) != (one.left != nil) {
			t.Errorf("%s: short answers and differences that stand there before the second half end it with %v", one.name, err)
		}
	}
}

func TestTheDatabaseStartsAnewBeforeEachBuildThatIsMeasured(t *testing.T) {
	t.Parallel()
	w, options := newWorld(), usual()
	w.names, options.Anew = map[int]string{2: "clone-1"}, true
	w.passes(t, options)
	var before []string
	for i, act := range w.acts {
		if act == "anew" {
			before = append(before, strings.Join(slices.Concat(w.acts[max(i-2, 0):i], w.acts[i+1:i+3]), ", "))
		}
	}
	want := []string{"faults, vacuum, serve original, alone original", "vacuum, down, serve before, alone before", "vacuum, down, serve graph, alone graph",
		"vacuum, down, serve graph, alone graph", "vacuum, down, serve deletes, alone deletes"}
	if !slices.Equal(before, want) {
		t.Errorf("around each new start of the database run %q; want %q", before, want)
	}
	if want := "false after anew of half 1"; w.sets[0] != want {
		t.Errorf("the statistics of the start are kept %s; want %s", w.sets[0], want)
	}
}

func lostHalf(at time.Time) *onesource.Half {
	return &onesource.Half{Seen: at.Add(-3 * time.Hour), Ended: &at, Clone: onesource.Cloned{Name: "clone-1", Copy: oneCopy}, Failed: "the clone of this half is gone", Said: []onesource.State{onesource.Started, onesource.Failed}}
}

func TestWithNoFirstResultTheSecondCloneMeasuresBothBuilds(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.kept[0] = lostHalf(w.now)
	w.kept[0].Loads = map[string]onesource.Hour{"original-1": {Numbers: []onesource.Number{{Name: number, Limit: 300, Value: 900}}}}
	w.loads["graph-1"], w.loads["graph-2"] = 301, 301
	out := w.passes(t, usual())
	wantSteps(t, out, "1 failed", "2 started", "2 ended")
	wantActs(t, w.acts, join([]string{"rights", "clone 2", "faults", "serve original", "alone original"}, loadsOf("original"), toBefore, toGraph, loadsOf("graph"), three, last)...)
	if result := w.result(); result.PartTwoPassed || result.PartTwo[0].Original != 200 || !strings.Contains(out, `"original_half":"second"`) {
		t.Errorf("part 2 is judged by %+v; want the original build's runs on this clone", result.PartTwo[0])
	}
}

func TestAFirstHalfThatStandsElsewhereIsNotMeasuredAgain(t *testing.T) {
	t.Parallel()
	w, options := newWorld(), usual()
	options.Half, options.FirstCounts, options.SkipDeletion = 2, true, true
	w.passes(t, options)
	if got := w.loadsRun("original"); len(got) != 0 || w.exit != onesource.NotJudged {
		t.Errorf("the original build ran %q and the run ends with %d; want no run and an end that says so", got, w.exit)
	}
}

type fromAnotherRun struct {
	*world
	firsts []*onesource.Half
	reads  int
	after  string
}

func (f *fromAnotherRun) Write(ctx context.Context, record onesource.Record) error {
	err := f.world.Write(ctx, record)
	if _, ended := record[1].Steps[f.after]; ended {
		f.after = ""
		panic(died{})
	}
	return err
}

func (f *fromAnotherRun) Read(ctx context.Context) (onesource.Record, error) {
	record, err := f.world.Read(ctx)
	record[0] = f.firsts[min(f.reads, len(f.firsts)-1)]
	f.reads++
	return record, err
}

func TestTwoRunsMeasureTheTwoHalvesAtOneTime(t *testing.T) {
	t.Parallel()
	one, options := newWorld(), usual()
	options.Half, options.Apart = 1, true
	later := lostHalf(one.now)
	one.kept[1] = later
	one.passes(t, options)
	if first := one.kept[0]; first.Ended == nil || first.Picks == nil || one.kept[1] != nil {
		t.Fatalf("the first half is %+v, and it stores the other one too: %v", first, one.kept[1] != nil)
	}
	goesOn := *one.kept[0]
	goesOn.Ended, goesOn.Loads = nil, nil
	chooses, copied := goesOn, goesOn
	chooses.Picks = nil
	copied.Clone.Copy = otherCopy
	options.Half = 2
	for _, c := range []struct {
		name   string
		firsts []*onesource.Half
		says   string
	}{
		{"the first half begins later and ends later", []*onesource.Half{nil, nil, &copied, &chooses, &goesOn, &goesOn, one.kept[0]}, ""},
		{"the first half has ended already", []*onesource.Half{one.kept[0]}, ""},
		{"the first half never begins", []*onesource.Half{nil}, "the other half did not come so far"},
		{"the first half fails before it has its items", []*onesource.Half{nil, lostHalf(one.now)}, "the other half ended before it chose its items"},
	} {
		w := newWorld()
		f := &fromAnotherRun{world: w, firsts: c.firsts}
		clock := func() time.Time { return w.now }
		options.Pause = func(_ context.Context, long time.Duration) error {
			w.now = w.now.Add(long)
			return nil
		}
		err := onesource.Run(t.Context(), onesource.NewLog(io.Discard, clock), w, f, clock, options)
		if got := w.loadsRun("original"); len(got) != 0 {
			t.Errorf("%s: the second half measures the original build too: %q", c.name, got)
		}
		if c.says != "" {
			if err == nil || !strings.Contains(err.Error(), c.says) || slices.Contains(w.acts, "alone before") {
				t.Errorf("%s: the run ends with %v after %q; want %q", c.name, err, w.acts, c.says)
			}
			continue
		}
		if err != nil || w.exit != 0 || w.kept[0] != nil {
			t.Errorf("%s: the run ends with %v and %d, and stores the other half too: %v", c.name, err, w.exit, w.kept[0] != nil)
			continue
		}
		if result := w.result(); !result.PartTwoPassed || result.PartTwo[0].Original != one.kept[0].Loads["original-1"].Numbers[0].Value || w.kept[1].Picks.Salt != one.kept[0].Picks.Salt {
			t.Errorf("%s: part 2 is %+v with the items %+v; want the hours and the items of the first half", c.name, result.PartTwo[0], w.kept[1].Picks)
		}
	}
}

func TestASecondHalfThatStartsAgainAfterTheOtherOneEndedStillComparesWithIt(t *testing.T) {
	t.Parallel()
	one, options := newWorld(), usual()
	options.Half, options.Apart = 1, true
	one.passes(t, options)
	options.Half = 2
	for name, dies := range map[string]fromAnotherRun{
		"in part 3":                     {world: &world{dies: "drop"}},
		"before part 2 is judged":       {world: &world{}, after: "the end of the first half"},
		"after the items of this build": {world: &world{}, after: "the items of the first half"},
	} {
		w := newWorld()
		w.dies = dies.dies
		f := &fromAnotherRun{world: w, firsts: []*onesource.Half{one.kept[0]}, after: dies.after}
		options.Pause = func(_ context.Context, long time.Duration) error {
			w.now = w.now.Add(long)
			return nil
		}
		starts := func() (err error, lost bool) {
			defer func() {
				if e := recover(); e != nil {
					_, lost = e.(died)
				}
			}()
			clock := func() time.Time { return w.now }
			return onesource.Run(t.Context(), onesource.NewLog(io.Discard, clock), w, f, clock, options), false
		}
		if _, lost := starts(); !lost {
			t.Fatalf("%s: the pod stands", name)
		}
		if err, lost := starts(); err != nil || lost || !w.result().PartTwoPassed || w.result().PartTwo[0].Original != one.kept[0].Loads["original-1"].Numbers[0].Value {
			t.Errorf("a pod that dies %s: the second start ends with %v, lost %v; want the hours of the first half", name, err, lost)
		}
	}
}

func TestWhatTheCopyItselfHoldsEndsTheWholeRun(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		prepare func(*world)
		acts    []string
	}{
		"a fault after the multiply": {func(w *world) { w.faults = 2 }, []string{"rights", "clone 1", "faults", "down"}},
		"a short answer":             {func(w *world) { w.going = 1 }, []string{"rights", "clone 1", "down"}},
	} {
		w := newWorld()
		c.prepare(w)
		out, err, _ := w.run(t, usual())
		if err == nil {
			t.Errorf("%s: the run went on", name)
		}
		wantSteps(t, out, "1 started", "1 failed")
		wantActs(t, w.acts, c.acts...)
		w.acts = nil
		if out, err, _ = w.run(t, usual()); err == nil {
			t.Errorf("%s: a second start went on", name)
		}
		wantSteps(t, out, "1 failed")
		wantActs(t, w.acts, "rights")
	}
	w, options := newWorld(), usual()
	w.faults, options.FaultsGoOn = 2, true
	if w.passes(t, options); w.exit != 0 || w.kept[1].Faults["the copy"] != 2 || w.kept[1].Faults["the old messages"] != 2 {
		t.Errorf("a trial on made-up rows ends with %d and stores %v", w.exit, w.kept[1].Faults)
	}
}

func answered(said ...onesource.Answers) func() (onesource.Answers, error) {
	return func() (onesource.Answers, error) {
		now := said[0]
		if len(said) > 1 {
			said = said[1:]
		}
		return now, nil
	}
}

func TestTheFilesThatRepairRowsRunFirstOnEachClone(t *testing.T) {
	t.Parallel()
	both := usual()
	both.SkipDeletion, both.Answers = true, answered(onesource.Answers{Repairs: []string{"asks", "comments"}})
	w := newWorld()
	w.passes(t, both)
	wantActs(t, w.acts[:6], "rights", "clone 1", "repair asks", "repair comments", "faults", "serve original")
	at := slices.Index(w.acts, "clone 2")
	wantActs(t, w.acts[at:at+5], "clone 2", "repair asks", "repair comments", "faults", "serve original")
	for _, half := range w.kept {
		if len(half.Repairs) != 2 || len(half.Repairs[0].File) != 40 || half.Repairs[0].Rows["public.asks"] != 8 || half.Repairs[1].Rows["public.comments"] != 8 {
			t.Errorf("the record names the files %+v", half.Repairs)
		}
	}
	if want := []int{100, 100, 100}; w.exit != 0 || !slices.Equal(w.percents, want) {
		t.Errorf("the run ends with %d and compares %v of a hundred comments; want %v", w.exit, w.percents, want)
	}

	one := usual()
	one.SkipDeletion, one.Answers = true, answered(onesource.Answers{Repairs: []string{"asks"}})
	for dies, again := range map[string]bool{"repair asks": true, "faults": false} {
		w := newWorld()
		w.dies = dies
		if _, _, lost := w.run(t, one); !lost {
			t.Fatal("the pod did not die")
		}
		w.acts = nil
		w.passes(t, one)
		if got := slices.Contains(w.acts[:slices.Index(w.acts, "faults")], "repair asks"); got != again {
			t.Errorf("after a pod that died at %q the file runs again: %v; want %v", dies, got, again)
		}
		if slices.ContainsFunc(w.percents, func(percent int) bool { return percent != 10 }) {
			t.Errorf("without a file for the comments the comparison reads %v of a hundred", w.percents)
		}
	}

	w = newWorld()
	w.dies = "alone original"
	if _, _, lost := w.run(t, one); !lost {
		t.Fatal("the pod did not die")
	}
	w.acts = nil
	one.Half, one.Answers = 1, answered(onesource.Answers{Repairs: []string{"asks", "comments"}})
	if w.run(t, one); slices.ContainsFunc(w.acts, func(act string) bool { return act == "faults" || strings.HasPrefix(act, "repair ") }) {
		t.Errorf("after our first server a new pod repairs or compares the rows of the clone again: %q", w.acts)
	}
	one.Half, one.Answers = 0, answered(onesource.Answers{Repairs: []string{"asks"}})

	w = newWorld()
	w.fails["repair asks"] = 1
	if out, err, _ := w.run(t, one); err == nil || !slices.Equal(steps(out), []string{"1 started"}) || slices.Contains(w.acts, "faults") {
		t.Errorf("a clone that does not answer ends the run with %v after %q and the lines %q", err, w.acts, steps(out))
	}
	w.passes(t, one)
}

func TestARunWaitsForAnotherFileThatRepairsRows(t *testing.T) {
	t.Parallel()
	files := func(names ...string) onesource.Answers { return onesource.Answers{Repairs: names} }
	for name, c := range map[string]struct {
		answers        func() (onesource.Answers, error)
		stops, repairs string
		faults         int64
		acts           []string
		minutes        int
		ends           bool
	}{
		"the file stops itself and is replaced": {answered(files("asks"), files("asks"), files("more")), "asks", "", 0, []string{"repair asks", "repair asks", "repair more", "faults"}, 20, true},
		"rows still differ after it":            {answered(files("asks"), files("asks", "more")), "", "more", 3, []string{"repair asks", "faults", "repair more", "faults"}, 10, true},
		"the answers cannot be read at first": {func() func() (onesource.Answers, error) {
			n := 0
			return func() (onesource.Answers, error) {
				if n++; n == 1 {
					return onesource.Answers{}, onesource.Refuse("unread")
				}
				return files("asks"), nil
			}
		}(), "", "", 0, []string{"repair asks", "faults"}, 10, true},
		"nobody gives another one":                {answered(files("asks")), "", "", 3, []string{"repair asks", "faults"}, 110, false},
		"rows differ and nobody has given a file": {answered(files()), "", "", 3, []string{"faults"}, 0, false},
	} {
		w, options := newWorld(), usual()
		options.SkipDeletion, options.Half, options.Answers = true, 1, c.answers
		w.stops, w.repairs, w.faults = c.stops, c.repairs, c.faults
		began := w.now
		out, err, _ := w.run(t, options)
		lines := map[bool][]string{true: {"1 started", "1 ended"}, false: {"1 started", "1 failed"}}[c.ends]
		if (err == nil) != c.ends || !slices.Equal(steps(out), lines) || w.kept[0].EndsAll == c.ends {
			t.Errorf("%s: the run ends with %v and the lines %q, and the other half too: %v", name, err, steps(out), w.kept[0].EndsAll)
		}
		acts := w.acts[slices.Index(w.acts, "clone 1")+1:]
		if serves := slices.Index(acts, "serve original"); serves >= 0 {
			acts = acts[:serves]
		} else {
			acts = acts[:slices.Index(acts, "down")]
		}
		wantActs(t, acts, c.acts...)
		var served time.Duration
		if c.ends {
			served = time.Duration(4.5 * float64(time.Hour))
		}
		if waited := w.now.Sub(began) - served; waited != time.Duration(c.minutes)*time.Minute {
			t.Errorf("%s: it waited %s; want %d minutes", name, waited, c.minutes)
		}
	}
}

func TestABuildIsMeasuredOnceSomebodyHasSpokenOfWhatItDoesOnce(t *testing.T) {
	t.Parallel()
	queue, once := onesource.Waiting{Table: "b_owed", Rows: 7}, onesource.Waiting{Table: "a_repair", Rows: 1}
	says := func(answer onesource.Word) onesource.Answers {
		return onesource.Answers{OneTime: map[string]onesource.Word{"a_repair": answer}}
	}
	always := func(tables ...onesource.Waiting) [][]onesource.Waiting {
		return slices.Repeat([][]onesource.Waiting{tables}, 12)
	}
	for name, c := range map[string]struct {
		behind  [][]onesource.Waiting
		answers func() (onesource.Answers, error)
		goOn    bool
		minutes int
		beside  []string
	}{
		"only a queue has rows":              {always(queue)[:1], answered(onesource.Answers{}), false, 0, nil},
		"somebody has said beside":           {always(queue, once)[:1], answered(says(onesource.BesideIt)), false, 0, []string{"a_repair"}},
		"somebody says beside later":         {always(once)[:3], answered(says(onesource.WaitForIt), says(onesource.WaitForIt), says(onesource.WaitForIt), says(onesource.BesideIt)), false, 20, []string{"a_repair"}},
		"it waits for the end":               {append(always(queue, once)[:2], []onesource.Waiting{queue}), answered(says(onesource.WaitForIt)), false, 20, nil},
		"the end does not come in two hours": {always(once), answered(says(onesource.WaitForIt)), false, 110, []string{"a_repair"}},
		"nobody has named it":                {always(once)[:1], answered(onesource.Answers{}), false, 0, []string{"a_repair"}},
		"a trial waits for nobody":           {always(once)[:1], answered(onesource.Answers{}), true, 0, []string{"a_repair"}},
	} {
		w, options := newWorld(), usual()
		options.Half, options.Answers, options.FaultsGoOn = 1, c.answers, c.goOn
		w.behind = c.behind
		looks, began := len(c.behind), w.now
		out := w.passes(t, options)
		wantActs(t, w.acts, join([]string{"rights", "clone 1", "faults", "serve original"}, slices.Repeat([]string{"behind"}, looks), []string{"alone original"}, loadsOf("original"), []string{"down"})...)
		if waited := w.now.Sub(began) - time.Duration(4.5*float64(time.Hour)); waited != time.Duration(c.minutes)*time.Minute || !slices.Equal(w.kept[0].Beside[onesource.Original], c.beside) {
			t.Errorf("%s: it waited %s and measured beside %q; want %d minutes and %q", name, waited, w.kept[0].Beside[onesource.Original], c.minutes, c.beside)
		}
		if !strings.Contains(out, `"rows wait for a build's own work before its first measurement","build":"original","table":"`) {
			t.Errorf("%s: the log names no table", name)
		}
	}

	w := newWorld()
	w.behind = [][]onesource.Waiting{{queue}, {queue}, {queue}, {queue}, {queue}}
	w.passes(t, usual())
	for n, act := range w.acts {
		if act == "behind" && !slices.Contains([]string{"alone original", "alone before", "alone graph", "alone deletes"}, w.acts[n+1]) {
			t.Errorf("it looks before %q", w.acts[n+1])
		}
	}
	if looks := strings.Count(strings.Join(w.acts, ";"), "behind"); looks != 4 {
		t.Errorf("it looks %d times for four builds", looks)
	}
}

func TestThePartTwoSaysWhatTheProcessorsDidForEachBuild(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		fixed map[onesource.Build]float64
		says  string
	}{
		"both halves on one machine":  {map[onesource.Build]float64{onesource.Original: 500, onesource.Graph: 500}, `"seconds_original":200,"seconds_head":230,"ratio":1.15,"a_person_decides":true,`},
		"the head on a slower one":    {map[onesource.Build]float64{onesource.Original: 500, onesource.Graph: 625}, `"seconds_original":200,"seconds_head":230,"ratio":0.92,"a_person_decides":false,`},
		"nobody knows the other half": {map[onesource.Build]float64{onesource.Graph: 500}, ""},
	} {
		w := newWorld()
		w.worked, w.fixed = map[onesource.Build]float64{onesource.Original: 200, onesource.Graph: 230}, c.fixed
		out := w.passes(t, usual())
		if c.says == "" && strings.Contains(out, "over that of the fixed calculation") || !strings.Contains(out, c.says) {
			t.Errorf("%s: the result has %+v; want the line %s", name, w.result().Worked, c.says)
		}
	}
	if out := newWorld().passes(t, usual()); strings.Contains(out, "PostgreSQL's own processes") {
		t.Error("a clone whose files nobody may read has a time of its processes")
	}
}

func TestANumberBesideItsFamilyIsSaidAndFailsNothing(t *testing.T) {
	t.Parallel()
	for beside, exit := range map[bool]int{true: 0, false: onesource.PartFailed} {
		w := newWorld()
		w.beside, w.loads["graph-1"], w.loads["graph-3"] = beside, 301, 301
		out := w.passes(t, usual())
		if v := w.result().PartTwo[0]; w.exit != exit || v.Pass || v.Beside != beside || !strings.Contains(out, fmt.Sprintf(`"what":"part 2","number":"inbox p95","judged":%v,"pass":false`, !beside)) {
			t.Errorf("beside %v: the run ends with %d and the verdict %+v; want %d", beside, w.exit, v, exit)
		}
	}
}

func TestStoredHoursAreJudgedOnceMore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stored := func(name string, build onesource.Build, loads int, cost float64) string {
		half := &onesource.Half{Clone: onesource.Cloned{Name: "a-clone"}, Builds: onesource.Builds{build: oneCopy}, Loads: map[string]onesource.Hour{}}
		for n := range loads {
			hour := hoursOf(200)[0]
			hour.Build = string(build)
			hour.Every = map[string]onesource.Statement{"1": {Use: onesource.Use{Calls: 100, ExecMs: 1000, Pages: 10000 * cost}}}
			half.Loads[fmt.Sprintf("%s-%d", build, n+1)] = hour
		}
		path := filepath.Join(dir, name)
		if err := onesource.InFile(path).Write(t.Context(), onesource.Record{half, nil}); err != nil {
			t.Fatal(err)
		}
		return path + "-1=" + string(build)
	}
	first, second, dearer, short := stored("first", "original", 3, 1), stored("second", "original", 3, 1.1), stored("third", "graph", 3, 1.11), stored("fourth", "graph", 2, 1)
	for _, c := range []struct {
		name string
		args []string
		exit int
		says string
	}{
		{"the original build against itself, by what a request takes", []string{first, second, "-every-limit-missed"}, 0, `"pass":true`},
		{"a head that reads more, by what a request takes", []string{first, dearer, "-every-limit-missed"}, onesource.PartFailed, `"why":"one call of it takes over a tenth more"`},
		{"a head that reads more and keeps the limit", []string{first, dearer}, 0, `"by":"the median of the three runs against its limit"`},
		{"a build with two hours", []string{first, short}, onesource.NotJudged, `"hours_of_the_head":2`},
	} {
		var log bytes.Buffer
		args := append([]string{"-judge-stored", c.args[0], "-judge-stored", c.args[1]}, c.args[2:]...)
		err := onesource.RunLists(t.Context(), flag.NewFlagSet("one-source-lists", flag.ContinueOnError), (*flag.FlagSet).Parse, onesource.Also{}, args, &log)
		var unmet onesource.Unmet
		if errors.As(err, &unmet); unmet.Status != c.exit || (err != nil) != (c.exit != 0) || !strings.Contains(log.String(), c.says) {
			t.Errorf("%s: %v with the status %d; want %d and %s:\n%s", c.name, err, unmet.Status, c.exit, c.says, log.String())
		}
	}
	for _, args := range [][]string{{first}, {first, "no-build"}, {first, strings.Replace(first, "=original", "=graph", 1)}, {first, filepath.Join(dir, "nobody") + "=graph"}} {
		var all []string
		for _, one := range args {
			all = append(all, "-judge-stored", one)
		}
		if err := onesource.RunLists(t.Context(), flag.NewFlagSet("one-source-lists", flag.ContinueOnError), (*flag.FlagSet).Parse, onesource.Also{}, all, io.Discard); err == nil || errors.As(err, new(onesource.Unmet)) {
			t.Errorf("%q gives %v; want a refusal", args, err)
		}
	}
}

func TestANewPodGoesOnAtTheStepThatIsNotStored(t *testing.T) {
	t.Parallel()
	all := func(parts ...[]string) []string { return join(append([][]string{{"rights"}}, parts...)...) }
	second := join([]string{"clone 2", "faults", "serve original"}, toBefore, toGraph, loadsOf("graph"), three, last)
	after := func(act string) []string { return second[slices.Index(second, act):] }
	graph := loadsOf("graph")
	for _, c := range []struct {
		dies     string
		half     int
		acts     []string
		repeated bool
		steps    []string
	}{
		{"alone original", 1, all([]string{"clone 1", "down", "serve original", "alone original"}, loadsOf("original"), []string{"down"}, second), false, []string{"1 started", "1 ended", "2 started", "2 ended"}},
		{"load original original-2-try1", 1, all([]string{"clone 1", "down", "serve original", "load original again-original-2"}, loadsOf("original")[2:], []string{"down"}, second), true, []string{"1 started", "1 ended", "2 started", "2 ended"}},
		{"clone 2", 2, all(second), false, []string{"1 ended", "2 started", "2 ended"}},
		{"roll before", 2, all([]string{"clone 2", "down", "serve before"}, after("settle")), false, []string{"1 ended", "2 started", "2 ended"}},
		{"changed after roll before", 2, all([]string{"clone 2", "down", "serve before"}, after("settle")), false, []string{"1 ended", "2 started", "2 ended"}},
		{"roll graph", 2, all([]string{"clone 2", "down", "serve graph", "vacuum", "alone graph"}, graph, three, last), false, []string{"1 ended", "2 started", "2 ended"}},
		{"load graph graph-warm-try1", 2, all([]string{"clone 2", "down", "serve graph"}, graph, three, last), true, []string{"1 ended", "2 started", "2 ended"}},
		{"load graph graph-3-try1", 2, all([]string{"clone 2", "down", "serve graph", "load graph again-graph-3"}, graph[3:], three, last), true, []string{"1 ended", "2 started", "2 ended"}},
		{"alone deletes without the indexes", 2, all([]string{"clone 2", "down", "serve deletes"}, last), false, []string{"1 ended", "2 started", "2 ended"}},
	} {
		t.Run(c.dies, func(t *testing.T) {
			t.Parallel()
			w := newWorld()
			w.dies = c.dies
			if _, _, lost := w.run(t, usual()); !lost {
				t.Fatal("the pod did not die")
			}
			w.acts, w.picks = nil, nil
			w.now = w.now.Add(time.Hour)
			out := w.passes(t, usual())
			wantSteps(t, out, c.steps...)
			wantActs(t, w.acts, c.acts...)
			if got := w.kept[c.half-1].Repeated; got != c.repeated {
				t.Errorf("an hour of the load began twice: %v; want %v", got, c.repeated)
			}
			if result := w.result(); w.exit != 0 || result.Hours != 14.25+map[bool]float64{true: 1}[strings.Contains(strings.Join(w.acts, ";"), "again-")]+w.lost(c.dies) {
				t.Errorf("the run ends with %d after %v hours", w.exit, result.Hours)
			}
			if c.dies == "roll before" && !w.kept[1].Waits[onesource.BeforeThem].Unknown {
				t.Error("a rollout that broke off says how long a write waited")
			}
		})
	}
}

func (w *world) lost(act string) float64 {
	switch {
	case strings.HasPrefix(act, "load"):
		return 1
	case strings.HasPrefix(act, "alone"):
		return 0.5
	case act == "clone 2":
		return -1
	}
	return 0
}

func TestACloneThatIsGoneEndsItsHalf(t *testing.T) {
	t.Parallel()
	t.Run("the first, before anybody has seen it", func(t *testing.T) {
		t.Parallel()
		w := newWorld()
		w.gone[1] = true
		out := w.passes(t, usual())
		wantSteps(t, out, "1 failed", "2 started", "2 ended")
		if len(w.loadsRun("original")) != 4 {
			t.Errorf("the original build ran %q; want its four hours on the second clone", w.loadsRun("original"))
		}
	})
	t.Run("the first, under a name that no longer fits", func(t *testing.T) {
		t.Parallel()
		w := newWorld()
		w.dies = "alone original"
		w.run(t, usual())
		w.names = map[int]string{1: "another-clone"}
		wantSteps(t, w.passes(t, usual()), "1 failed", "2 started", "2 ended")
	})
	t.Run("the second, after part 2", func(t *testing.T) {
		t.Parallel()
		w := newWorld()
		w.dies = "roll deletes"
		w.run(t, usual())
		w.gone[2] = true
		out, err, _ := w.run(t, usual())
		if err == nil || !strings.Contains(err.Error(), "the clone of this half is gone") {
			t.Errorf("the run ends with %v", err)
		}
		wantSteps(t, out, "1 ended", "2 failed")
		if result := w.result(); result == nil || !result.PartTwo[0].Pass || result.PartTwoPassed || result.Exit != onesource.NotJudged {
			t.Errorf("what was stored is judged as %+v; want the numbers of part 2, and no pass without their control", result)
		}
	})
}

func TestAStepThatFailsRunsAgainEveryTenMinutesForTwoHours(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.fails["alone before"] = 2
	w.passes(t, usual())
	at := slices.Index(w.acts, "alone before")
	wantActs(t, w.acts[at:at+8], "alone before", "down", "serve before", "alone before", "down", "serve before", "alone before", "roll fill")
	if w.exit != 0 {
		t.Errorf("the run ends with %d", w.exit)
	}

	w = newWorld()
	w.fails["roll fill"] = always
	w.fails["serve fill"] = always
	out, err, _ := w.run(t, usual())
	if err == nil {
		t.Fatal("no error")
	}
	wantSteps(t, out, "1 started", "1 ended", "2 started", "2 failed")
	var tries int
	for _, act := range w.acts {
		if act == "serve fill" {
			tries++
		}
	}
	if tries < 11 || tries > 12 || w.acts[len(w.acts)-1] != "down" || w.kept[1].Failed == "" {
		t.Errorf("the start was tried %d times, the last act is %q and the record says %q", tries, w.acts[len(w.acts)-1], w.kept[1].Failed)
	}

	w = newWorld()
	w.fails["load original original-1-try1"] = 2
	wantSteps(t, w.passes(t, usual()), "1 started", "1 failed", "2 started", "2 ended")
}

func TestAFollowWithoutItsEventEndsTheRunBeforeTheRolloutAndKeepsTheClone(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.untold = true
	out, err, _ := w.run(t, usual())
	if !errors.Is(err, onesource.ErrUntold) || slices.Contains(steps(out), "2 failed") || w.kept[1] == nil || w.kept[1].Ended != nil {
		t.Fatalf("the run ends with %v and the lines %q", err, steps(out))
	}
	if slices.ContainsFunc(w.acts, func(act string) bool { return strings.HasPrefix(act, "roll ") }) {
		t.Errorf("a later build came to the clone all the same: %q", w.acts)
	}
	w.untold = false
	if w.passes(t, usual()); w.exit != 0 {
		t.Errorf("the repaired run ends with %d", w.exit)
	}

	w = newWorld()
	w.fails["followed"] = 1
	if w.passes(t, usual()); w.exit != 0 {
		t.Errorf("a look that failed once ends the run with %d", w.exit)
	}
}

func TestARunWhoseFirstServerNeverStartsEndsWithoutAWordAndCanBeGivenUp(t *testing.T) {
	t.Parallel()
	for _, fails := range []string{"stands", "serve original", "clone 1"} {
		w := newWorld()
		w.fails[fails] = always
		out, err, _ := w.run(t, usual())
		if err == nil || slices.Contains(steps(out), "1 failed") || w.kept[0] != nil && w.kept[0].Ended != nil {
			t.Errorf("%s: the run ends with %v and the lines %q", fails, err, steps(out))
		}
		if left := w.acts[len(w.acts)-1]; fails == "serve original" && left != "down" {
			t.Errorf("the servers that did not start are still there: the last act is %q", left)
		}
		delete(w.fails, fails)
		if w.passes(t, usual()); w.exit != 0 {
			t.Errorf("%s: the repaired run ends with %d", fails, w.exit)
		}
	}

	w, options := newWorld(), usual()
	w.fails["serve original"] = 1
	w.run(t, options)
	w.acts = nil
	options.Half, options.GiveUp = 1, true
	wantSteps(t, w.passes(t, options), "1 failed")
	wantActs(t, w.acts)
	wantSteps(t, w.passes(t, usual()), "1 failed", "2 started", "2 ended")
	if got := w.loadsRun("original"); len(got) != 4 {
		t.Errorf("after the first half was given up, the original build ran %q on the second clone", got)
	}
}

func TestTheResultOfAnotherCopyGetsAnotherNameAndDoesNotCount(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.passes(t, usual())
	w.acts, w.copies = nil, map[int]string{2: otherCopy}
	w.kept[1].Ended, w.kept[1].Said = nil, nil
	w.passes(t, usual())
	if want := []string{"1 of " + oneCopy, "2 of " + oneCopy}; !slices.Equal(w.aside, want) || w.kept[0] != nil || w.kept[1].Clone.Copy != otherCopy {
		t.Errorf("put aside: %q; want %q", w.aside, want)
	}
	if got := w.loadsRun("original"); len(got) != 4 {
		t.Errorf("the original build ran %q; want it on the new copy", got)
	}
}

func TestALoadThatIsNotReadyInTimeGetsOneMoreTry(t *testing.T) {
	t.Parallel()
	const second = "-once-more"
	w := newWorld()
	w.late, w.left = map[string]int{"graph-2-try1": 1}, 2
	out := w.passes(t, usual())
	at := slices.Index(w.acts, "load graph graph-2-try1")
	wantActs(t, w.acts[at:at+5], "load graph graph-2-try1", "down", "serve graph", "load graph graph-2-try1"+second, "load graph graph-3-try1")
	if result := w.kept[1].Result; w.exit != 0 || !slices.Equal(result.Late, []string{"graph-2-try1"}) || !w.kept[1].Repeated || len(result.Broke) != 0 {
		t.Errorf("with one slow start the run ends with %d and the result %+v", w.exit, result)
	}
	for _, want := range []string{`"what":"a load was not ready in time and got a second try","hour":"graph-2-try1"`, `"what":"statements of an earlier try still ran and are ended now","many":2`} {
		if !strings.Contains(out, want) {
			t.Errorf("the log lacks %s", want)
		}
	}

	w = newWorld()
	w.late = map[string]int{"graph-2-try1": 1, "graph-2-try1" + second: 1}
	out, err, _ := w.run(t, usual())
	wantSteps(t, out, "1 started", "1 ended", "2 started", "2 failed")
	if last := w.loadsRun("graph"); err == nil || last[len(last)-1] != "graph-2-try1"+second || !slices.Equal(w.kept[1].Late, []string{"graph-2-try1", "graph-2-try1" + second}) {
		t.Errorf("after two slow starts the run ends with %v, the loads %q and %q named", err, last, w.kept[1].Late)
	}

	w = newWorld()
	w.late = map[string]int{"original-3-try1": 1}
	options := usual()
	options.SecondBy = w.now.Add(6*time.Hour + 45*time.Minute)
	out, _, _ = w.run(t, options)
	if last := w.loadsRun("original"); !slices.Contains(steps(out), "1 failed") || len(last) < 4 || last[3] != "original-3-try1" || slices.Contains(last, "original-3-try1"+second) {
		t.Errorf("where the hours do not allow a second try, the loads are %q and the lines %q", last, steps(out))
	}

	w = newWorld()
	w.late, w.loads["control"], w.quick = map[string]int{"control": 1}, 301, true
	w.passes(t, usual())
	at = slices.Index(w.acts, "load deletes control")
	if at < 0 || w.exit != 0 {
		t.Fatalf("the run ends with %d and the control's load is at %d", w.exit, at)
	}
	wantActs(t, w.acts[at:at+5], "load deletes control", "down", "serve deletes", "drop", "load deletes control")
}

func TestAStepRunsOnlyIfTheRestFitsIntoTheHours(t *testing.T) {
	t.Parallel()
	expected := func(pairs ...any) map[onesource.Word]float64 {
		hours := map[onesource.Word]float64{}
		for i := 0; i < len(pairs); i += 2 {
			hours[onesource.Word(pairs[i].(string))] = pairs[i+1].(float64)
		}
		return hours
	}
	for _, c := range []struct {
		name    string
		prepare func(*world, *onesource.Options)
		lines   []string
		three   string
		says    string
	}{
		{"part 3 just fits into 21 hours", func(_ *world, o *onesource.Options) { o.Expected = expected("f", 10.0) }, []string{"1 started", "1 ended", "2 started", "2 ended"}, "measured", ""},
		{"part 3 does not fit", func(_ *world, o *onesource.Options) { o.Expected = expected("f", 10.3) }, []string{"1 started", "1 ended", "2 started", "2 ended"}, "the hours of the clones were not enough", ""},
		{"an hour that began twice opens five hours more", func(w *world, o *onesource.Options) { o.Expected, w.broken["original-1-try1"] = expected("f", 10.3), 1 }, []string{"1 started", "1 ended", "2 started", "2 ended"}, "measured", ""},
		{"no result of the first half opens them too", func(w *world, o *onesource.Options) { o.Expected, w.kept[0] = expected("f", 6.0), lostHalf(w.now) }, []string{"1 failed", "2 started", "2 ended"}, "measured", ""},
		{"each load needs a quarter of an hour to get ready", func(w *world, o *onesource.Options) { o.Expected, w.readied = expected("h", 9.5), 900 }, []string{"1 started", "1 ended", "2 started", "2 failed"}, "", "the rest of part 2 does not fit into the hours of the clones"},
		{"each load is ready at once", func(_ *world, o *onesource.Options) { o.Expected = expected("h", 9.5) }, []string{"1 started", "1 ended", "2 started", "2 ended"}, "measured", ""},
		{"the head's hours do not fit", func(_ *world, o *onesource.Options) { o.Expected = expected("h", 11.0) }, []string{"1 started", "1 ended", "2 started", "2 failed"}, "", "the rest of part 2 does not fit into the hours of the clones"},
		{"the original build's hours leave none for the head", func(_ *world, o *onesource.Options) { o.Expected = expected("b", 18.0) }, []string{"1 started", "1 failed", "2 started", "2 failed"}, "", "the rest of part 2 does not fit into the hours of the clones"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w, options := newWorld(), usual()
			c.prepare(w, &options)
			out, err, _ := w.run(t, options)
			wantSteps(t, out, c.lines...)
			if (err == nil) != (c.says == "") || err != nil && !strings.Contains(err.Error(), c.says) {
				t.Errorf("the run ends with %v; want %q", err, c.says)
			}
			if c.three != "" && w.result().PartThree != c.three {
				t.Errorf("part 3 is %q; want %q", w.result().PartThree, c.three)
			}
			if c.three != "" && c.three != "measured" && !slices.Contains(w.acts, "alone graph without the indexes") {
				t.Error("the control did not run on the head of part 2")
			}
		})
	}
}

func TestTheFirstHalfEndsEarlyEnoughForTheSecondClone(t *testing.T) {
	t.Parallel()
	for hours, lines := range map[time.Duration][]string{
		0:                            {"1 started", "1 ended", "2 started", "2 ended"},
		6*time.Hour + 30*time.Minute: {"1 started", "1 ended", "2 started", "2 ended"},
		6*time.Hour + 29*time.Minute: {"1 started", "1 failed", "2 started", "2 ended"},
	} {
		w, options := newWorld(), usual()
		if hours > 0 {
			options.SecondBy = w.now.Add(hours)
		}
		wantSteps(t, w.passes(t, options), lines...)
	}
}

func TestAgentsAnswersHaveNoComparisonWhereALaterBuildGivesASessionFewer(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		answers map[onesource.Build][]int64
		build   onesource.Build
		want    onesource.Fetched
		exit    int
	}{
		"each gets as many":         {map[onesource.Build][]int64{"original": {3, 1}, "before": {3, 1}, "graph": {4, 1}}, "graph", onesource.Fetched{Sessions: 2, Rows: 5}, 0},
		"one gets fewer of ours":    {map[onesource.Build][]int64{"original": {3, 1}, "before": {3, 1}, "graph": {9, 0}}, "graph", onesource.Fetched{Sessions: 2, Rows: 9, Fewer: 1}, onesource.NotJudged},
		"each gets fewer before":    {map[onesource.Build][]int64{"original": {3, 1}, "before": {0, 0}, "graph": {3, 1}}, "before", onesource.Fetched{Sessions: 2, Fewer: 2}, onesource.NotJudged},
		"nobody asks any more":      {map[onesource.Build][]int64{"original": {3, 1}}, "graph", onesource.Fetched{}, 0},
		"nobody asked the original": {map[onesource.Build][]int64{"graph": {3, 1}}, "graph", onesource.Fetched{Sessions: 2, Rows: 4}, 0},
	} {
		w := newWorld()
		w.answers = c.answers
		out := w.passes(t, usual())
		result := w.result()
		if w.exit != c.exit || result.Answers[c.build] != c.want || !result.PartTwoPassed {
			t.Errorf("%s: the run ends with %d for %q, and %s gives %+v; want %d and %+v", name, w.exit, result.NotPassed, c.build, result.Answers[c.build], c.exit, c.want)
		}
		if why := result.Without["an agent's answers"]; (why != "") != (c.exit != 0) {
			t.Errorf("%s: the answers have no comparison for %q", name, why)
		}
		line := fmt.Sprintf(`"what":"the answers that sessions get from a build","build":%q,"sessions":%d,"rows":%d,"sessions_with_fewer":%d`, c.build, c.want.Sessions, c.want.Rows, c.want.Fewer)
		if strings.Contains(out, line) != (c.want.Sessions > 0) {
			t.Errorf("%s: the log says it otherwise than %s", name, line)
		}
	}
}

func TestABrokenHourRunsAgainAndCountsAgainstTheHead(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		broken string
		times  int
		lines  []string
		broke  []string
		exit   int
	}{
		{"original-2-try1", 1, []string{"1 started", "1 ended", "2 started", "2 ended"}, nil, 0},
		{"graph-2-try1", 1, []string{"1 started", "1 ended", "2 started", "2 ended"}, []string{"graph-2"}, onesource.PartFailed},
	} {
		w := newWorld()
		w.broken[c.broken] = c.times
		out := w.passes(t, usual())
		wantSteps(t, out, c.lines...)
		if why := fmt.Sprintf(`"what":"the hour broke off","hour":%q,"why":"the load ended early"`, c.broken); strings.Count(out, why) != 1 {
			t.Errorf("the log does not say once why the hour %s broke off", c.broken)
		}
		if result := w.result(); w.exit != c.exit || !slices.Equal(result.Broke, c.broke) || !result.PartTwo[0].Pass {
			t.Errorf("%s: the run ends with %d, and the broken hours of the head are %q", c.broken, w.exit, result.Broke)
		}
		if runs := len(w.loadsRun("original")) + len(w.loadsRun("graph")); runs != 9 {
			t.Errorf("%s: %d hours ran; want nine", c.broken, runs)
		}
	}
	w := newWorld()
	w.broken["original-2-try1"], w.broken["original-2-try2"], w.broken["original-2-try3"] = 1, 1, 1
	wantSteps(t, w.passes(t, usual()), "1 started", "1 failed", "2 started", "2 ended")
}

func TestAListWithFewerRowsHasToPassByWhatItTakesForEachRow(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		head, rows float64
		pass       bool
	}{
		{"as much for each row", 0.8, 80, true},
		{"a tenth more for each row", 0.88, 80, true},
		{"more for each row", 1, 80, false},
		{"no row", 0.01, 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld()
			for _, build := range []onesource.Build{onesource.Graph, onesource.Deletes} {
				w.rows[build], w.cost[build] = c.rows, c.head
			}
			w.passes(t, usual())
			verdicts := w.result().PartTwo
			if len(verdicts) != 3 {
				t.Fatalf("the verdicts are %+v; want one for the list with fewer rows", verdicts)
			}
			v := verdicts[2]
			if other := strings.Contains(string(v.By), "from one moment on one clone"); v.Pass != c.pass || v.Open == c.pass || other == c.pass || w.result().PartTwoPassed != c.pass || w.exit == onesource.PartFailed {
				t.Errorf("the verdict is %+v with the end %d; want pass %v, or the other way", v, w.exit, c.pass)
			}
			if rows := w.result().Returned[onesource.ControlSubject]; rows != [2]int64{100, int64(c.rows)} {
				t.Errorf("the result says that the list returned %v rows; want 100 and %v", rows, c.rows)
			}
		})
	}
	w := newWorld()
	w.rows[onesource.Graph], w.rows[onesource.Deletes] = 90, 90
	if w.passes(t, usual()); len(w.result().PartTwo) != 2 {
		t.Errorf("a list with a tenth fewer rows is judged by its rows: %+v", w.result().PartTwo)
	}
}

func TestARowThatIsMissingWithTheHeadHasToBeTooOld(t *testing.T) {
	t.Parallel()
	row := func(w *world, id string, ago time.Duration) string {
		return id + "@" + strconv.FormatInt(w.now.Add(-ago).Unix(), 36)
	}
	probe := newWorld()
	began := probe.now
	probe.ids = map[onesource.Build][]string{}
	probe.passes(t, usual())
	listed := probe.toldAt.Sub(began)
	for _, c := range []struct {
		name string
		with func(w *world) (original, head []string)
		exit int
	}{
		{"each row is there", func(w *world) ([]string, []string) { all := []string{row(w, "a", time.Hour)}; return all, all }, 0},
		{"one has become too old", func(w *world) ([]string, []string) {
			return []string{row(w, "a", time.Hour), row(w, "b", 7*24*time.Hour-time.Hour)}, []string{row(w, "a", time.Hour)}
		}, 0},
		{"one became too old before the list ran", func(w *world) ([]string, []string) {
			return []string{row(w, "a", time.Hour), row(w, "b", 7*24*time.Hour-listed+time.Minute)}, []string{row(w, "a", time.Hour)}
		}, 0},
		{"one is missing and not too old", func(w *world) ([]string, []string) {
			return []string{row(w, "a", time.Hour), row(w, "b", 6*24*time.Hour)}, []string{row(w, "a", time.Hour)}
		}, onesource.PartFailed},
		{"one is missing that became too old only after the list ran", func(w *world) ([]string, []string) {
			return []string{row(w, "a", time.Hour), row(w, "b", 7*24*time.Hour-listed-10*time.Minute)}, []string{row(w, "a", time.Hour)}
		}, onesource.PartFailed},
		{"the head gives no row at all", func(w *world) ([]string, []string) {
			return []string{row(w, "a", time.Hour)}, []string{}
		}, onesource.PartFailed},
	} {
		w := newWorld()
		original, head := c.with(w)
		w.ids = map[onesource.Build][]string{onesource.Original: original, onesource.Graph: head}
		if out := w.passes(t, usual()); w.exit != c.exit || !strings.Contains(out, `"the rows of a list that goes by their age"`) {
			t.Errorf("%s: the run ends with %d, %q", c.name, w.exit, w.result().NotPassed)
		}
	}
	none := onesource.Item{IDs: []string{}}
	if kept, err := json.Marshal(none); err != nil {
		t.Fatal(err)
	} else if none = (onesource.Item{}); json.Unmarshal(kept, &none) != nil || none.IDs == nil {
		t.Errorf("a list without a row is %s in the record, which reads as a list whose rows nobody noted", kept)
	}
}

func TestTimesOfTwoMachinesCountOnlyAgainstTheDifferenceOfTheirSpeed(t *testing.T) {
	t.Parallel()
	const graph, deletes = onesource.Graph, onesource.Deletes
	rounds := func(fixed float64) []onesource.Round {
		if fixed == 0 {
			return make([]onesource.Round, 3)
		}
		return slices.Repeat([]onesource.Round{{Fixed: [2]float64{fixed, fixed + 50}}}, 3)
	}
	for _, c := range []struct {
		name    string
		two     float64
		three   float64
		loads   map[string]float64
		cost    map[onesource.Build]float64
		medians map[onesource.Build]float64
		rare    float64
		writes  float64
		exit    int
		of      string
	}{
		{name: "both are as fast", two: 105, three: 109},
		{name: "a family without a request reads as much on a slower one", two: 120, three: 100, rare: 1},
		{name: "it reads more there", two: 120, three: 100, rare: 2, exit: onesource.PartFailed, of: "part 2 failed"},
		{name: "a write takes longer on one as fast", two: 100, three: 100, writes: 20, exit: onesource.PartFailed, of: "part 3 failed"},
		{name: "a write takes longer on a slower one", two: 100, three: 120, writes: 20, exit: onesource.NotJudged, of: "part 3: the later build ran on a slower machine"},
		{name: "the head of part 2 runs on a faster machine", two: 80, three: 100, exit: onesource.NotJudged, of: "part 2: the later build ran on a faster machine"},
		{name: "it misses a limit there", two: 80, three: 100, loads: map[string]float64{"graph-1": 400, "graph-2": 400}, exit: onesource.PartFailed, of: "part 2 failed"},
		{name: "it runs on a slower one and keeps each limit", two: 120, three: 100},
		{name: "it misses a limit there by its time", two: 120, three: 100, loads: map[string]float64{"graph-1": 400, "graph-2": 400}, exit: onesource.NotJudged, of: "part 2: the later build ran on a slower machine"},
		{name: "it runs on one as fast and misses a limit", two: 100, three: 100, loads: map[string]float64{"graph-1": 400, "graph-2": 400}, exit: onesource.PartFailed, of: "part 2 failed"},
		{name: "nobody knows its machine", three: 100, exit: onesource.NotJudged, of: "part 2: nobody knows how fast"},
		{name: "the later build of part 3 runs on a faster machine", two: 100, three: 80, exit: onesource.NotJudged, of: "part 3: the later build ran on a faster machine"},
		{name: "it takes longer there", two: 100, three: 80, medians: map[onesource.Build]float64{deletes: 40}, exit: onesource.PartFailed, of: "part 3 failed"},
		{name: "it runs on a slower one and takes no longer", two: 100, three: 120},
		{name: "it takes longer on a slower one", two: 100, three: 120, medians: map[onesource.Build]float64{deletes: 40}, exit: onesource.NotJudged, of: "part 3: the later build ran on a slower machine"},
		{name: "it takes longer on one as fast", two: 100, three: 100, medians: map[onesource.Build]float64{deletes: 40}, exit: onesource.PartFailed, of: "part 3 failed"},
		{name: "it reads more on a slower one", two: 100, three: 120, cost: map[onesource.Build]float64{deletes: 2}, exit: onesource.PartFailed, of: "part 3 failed"},
		{name: "nobody knows the machine of part 3", two: 100, exit: onesource.NotJudged, of: "part 3: nobody knows how fast"},
	} {
		w := newWorld()
		w.worked, w.fixed = map[onesource.Build]float64{onesource.Original: 1, graph: 1}, map[onesource.Build]float64{onesource.Original: 100, graph: c.two}
		w.rounds = map[onesource.Build][]onesource.Round{graph: rounds(100), deletes: rounds(c.three)}
		if c.two == 0 {
			delete(w.fixed, graph)
		}
		maps.Copy(w.loads, c.loads)
		maps.Copy(w.cost, c.cost)
		maps.Copy(w.medians, c.medians)
		if c.rare > 0 {
			w.rare, w.rarePages = map[onesource.Build][]float64{onesource.Original: {1}, graph: {1}}, map[onesource.Build]float64{graph: c.rare}
		}
		if c.writes > 0 {
			w.more = []onesource.Item{{Subject: "a write", Item: "open issue #1", Write: true, Runs: 30, Pages: 1, Median: 1, Request: 9}}
			w.slows = func(build onesource.Build, _ int) float64 {
				return map[onesource.Build]float64{deletes: c.writes}[build]
			}
		}
		out := w.passes(t, usual())
		said := strings.Join(w.result().NotPassed, "; ")
		if w.exit != c.exit || (said == "") != (c.of == "") || !strings.Contains(said, c.of) || strings.Count(out, `"the fixed calculation at its fastest with each build"`) != 2 {
			t.Errorf("%s: the run ends with %d: %s; want %d and %q", c.name, w.exit, said, c.exit, c.of)
		}
	}
}

func TestOnOneCloneANumberThatTheHeadMissesIsNoResultYet(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		clone map[int]string
		exit  int
	}{{map[int]string{2: "clone-1"}, onesource.NotJudged}, {nil, onesource.PartFailed}} {
		w := newWorld()
		w.names, w.loads = c.clone, map[string]float64{"graph-1": 400, "graph-2": 400}
		if w.passes(t, usual()); w.exit != c.exit {
			t.Errorf("with the clones %v it ends with %d, %q; want %d", c.clone, w.exit, w.result().NotPassed, c.exit)
		}
	}
}

func TestPartThreeAloneWaitsForTheWorkThatSomebodyNames(t *testing.T) {
	t.Parallel()
	w, options := newWorld(), usual()
	options.Half, options.Three, options.FaultsGoOn = 2, onesource.ThreeBuilds, true
	options.Answers = answered(onesource.Answers{OneTime: map[string]onesource.Word{"a_repair": onesource.WaitForIt}})
	once := onesource.Waiting{Table: "a_repair", Rows: 1}
	w.behind, w.faults = [][]onesource.Waiting{{once}, {once}, {}}, 5
	w.passes(t, options)
	if looks := strings.Count(strings.Join(w.acts, ";"), "behind"); looks != 3 {
		t.Errorf("it looks %d times at the work that a build does once", looks)
	}
	if w.result().Faults != 5 {
		t.Errorf("the result names %d rows that differ from the graph", w.result().Faults)
	}
}

func TestAResultOfOpenItemsHoldsForTheseAlone(t *testing.T) {
	t.Parallel()
	w, options := newWorld(), usual()
	options.Half, options.Three, options.FaultsGoOn, options.Items = 2, onesource.ThreeBuilds, true, onesource.Items{"a queued run", "comment"}
	w.passes(t, options)
	if result := w.result(); result.Verdict != "passed, for these items alone" || !slices.Equal(result.OfItems, options.Items) {
		t.Errorf("the result is %q of %q", result.Verdict, result.OfItems)
	}
	options.Items = options.Items[:1]
	if _, err, _ := w.run(t, options); err == nil || !strings.Contains(err.Error(), "made with other options") {
		t.Errorf("a run of other items goes on with this record: %v", err)
	}
}

func TestOnlyTheHeadHasOneHourThatIsEnough(t *testing.T) {
	t.Parallel()
	w, options := newWorld(), usual()
	w.gone = map[int]bool{1: true}
	options.Answers, options.EnoughWithin = answered(onesource.Answers{Enough: "graph-1"}), time.Minute
	w.dies = "drop"
	first, _, lost := w.run(t, options)
	if !lost {
		t.Fatal("the pod stands")
	}
	second := w.passes(t, options)
	const enough = `"what":"the first hour of this build that counts is enough, so the other two did not run","half":"second","build":"`
	if strings.Contains(first+second, enough+"original") || !strings.Contains(first, enough+"graph") || !w.kept[1].Enough || len(w.loadsRun("original")) != 4 || len(w.loadsRun("graph")) != 2 {
		t.Errorf("the original build runs %q and the head %q", w.loadsRun("original"), w.loadsRun("graph"))
	}
}

func TestARowMayTakeATenthMorePagesAndATenthMoreTime(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		pages, work, rows float64
		pass              bool
	}{{80, 80, 80, true}, {87.9, 87.9, 80, true}, {88.1, 80, 80, false}, {80, 88.1, 80, false}, {80, 80, 0, false}} {
		got := onesource.EachRow(onesource.Request{PagesOriginal: 100, PagesHead: c.pages, WorkOriginalMs: 100, WorkHeadMs: c.work}, 100, c.rows)
		if got.Pass != c.pass || c.rows > 0 && (got.PagesOriginal != 1 || got.PagesHead != c.pages/c.rows) {
			t.Errorf("%v pages and %v ms for %v rows: %+v; want pass %v", c.pages, c.work, c.rows, got, c.pass)
		}
	}
}

func TestPartThreeIsNoPassWhereAnItemIsLeftOutOrNoneIsThere(t *testing.T) {
	t.Parallel()
	same := onesource.Item{Subject: "another list", Item: "INFRA-2", Runs: 30, Rows: 1, Pages: 1, Median: 1, Request: 1, Limit: 300}
	for _, c := range []struct {
		name       string
		rows       float64
		more       []onesource.Item
		none, pass bool
	}{
		{"every item is compared", 100, []onesource.Item{same}, false, true},
		{"one of two items is left out", 99, []onesource.Item{same}, false, false},
		{"the only item is left out", 99, nil, false, false},
		{"no item is there", 100, nil, true, false},
	} {
		w := newWorld()
		w.rows[onesource.Deletes], w.more, w.none = c.rows, c.more, c.none
		w.passes(t, usual())
		if result := w.result(); result.PartThree != "measured" || result.PartThreePassed != c.pass || len(result.Losses) != 0 {
			t.Errorf("%s: part 3 is %q, passed %v, and names %+v; want %v", c.name, result.PartThree, result.PartThreePassed, result.Losses, c.pass)
		}
	}
}

func TestPartThreeIsHeldAgainstTheHeadRightBeforeTheRollout(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.more = []onesource.Item{
		{Subject: "a write", Item: "open issue #1", Write: true, Runs: 30, Pages: 1, Median: 1, Plans: map[string]onesource.Plan{"1": {}}, Rounds: make([]onesource.Round, 3), Stands: []onesource.Stand{{Issue: "ONE-7", Comments: 41, Questions: 5}}},
		{Subject: pass, Item: "all", Runs: 30, Rows: 71, Pages: 1, Median: 1},
	}
	w.most = onesource.Stand{Issue: "ONE-1", Comments: 90, Questions: 9}
	out := w.passes(t, usual())
	for _, want := range []string{
		`"item":"open issue #1","side":"before","issue":"ONE-7","comments":41,"questions":5`, `"item":"open issue #1","side":"after","issue":"ONE-7","comments":41,"questions":5`,
		`"issue":"ONE-1","comments":90,"questions":9`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the log lacks %s", want)
		}
	}
	if len(w.held) != 6 {
		t.Fatalf("%d passes ran; want one of the original, of the build before and of the control, two of the head and one of the deletion", len(w.held))
	}
	for i, pass := range w.held {
		held, either := i == 3 || i == 4, i == 3
		if (len(pass.Against) > 0) != held || pass.Either != either || (len(pass.Only) > 0) != (i == 5) {
			t.Errorf("pass %d is held against %d items, either way %v, for %q", i+1, len(pass.Against), pass.Either, pass.Only)
		}
		if want := map[int]int64{4: 71}[i]; pass.Answers != want {
			t.Errorf("pass %d has to find %d short answers; want %d", i+1, pass.Answers, want)
		}
		for _, item := range pass.Against {
			if item.Plans != nil || item.Rounds != nil || item.Runs != 30 {
				t.Errorf("pass %d gets %+v; want the numbers alone", i+1, item)
			}
		}
	}
	if kept := w.kept[1].Items["alone graph"]; kept[1].Plans == nil || len(kept[1].Rounds) != 3 {
		t.Errorf("the record lost the plans or the rounds of %+v", kept[1])
	}
}

func TestPartThreeRunsWithTheStatisticsThatWereKeptRightBeforeIt(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.passes(t, usual())
	wantActs(t, w.sets, "false after faults of half 1", "false after faults of half 2", "true after vacuum of half 2")
	for i, pass := range w.held {
		if pass.Sets != (i >= 3) || pass.AtStart != (i == 2) {
			t.Errorf("pass %d has the kept sets %v and asks for the plans of the start %v; want the sets in the last three and that question with the head under trial", i+1, pass.Sets, pass.AtStart)
		}
	}
}

func TestTheResultSaysWhatPlanTheHeadHadWithTheStatisticsOfTheStart(t *testing.T) {
	t.Parallel()
	for shape, want := range map[string]string{"Limit": "the plan of the original build", "Sort": "a third plan", "": "the plan that it runs now"} {
		w, options := newWorld(), usual()
		options.NoLimits = true
		w.shapes, w.then = map[onesource.Build]string{onesource.Graph: "Seq Scan"}, map[string]string{}
		if shape != "" {
			w.then["1"] = shape
		}
		w.passes(t, options)
		var said []string
		for _, verdict := range w.result().PartTwo {
			for _, request := range verdict.Requests {
				for _, pair := range request.Differ {
					said = append(said, string(pair.AtStart))
				}
			}
		}
		if len(said) == 0 || slices.ContainsFunc(said, func(one string) bool { return !strings.HasSuffix(one, want) }) {
			t.Errorf("with the plan %q then, the result says %q; want %q", shape, said, want)
		}
	}
}

func TestOnlyTheDeletionAndTheControlTakeWhatTheKeptStatisticsHold(t *testing.T) {
	t.Parallel()
	gone := func(names ...string) onesource.Drift { return onesource.Drift{Gone: names} }
	deleted := gone("asks.answer", "asks_closed_at")
	control := gone(append([]string{"asks.answer", "asks_closed_at"}, onesource.ControlIndexes...)...)
	for name, c := range map[string]struct {
		drifts  []onesource.Drift
		refused string
	}{
		"each of them takes its own":               {[]onesource.Drift{{}, {Gone: deleted.Gone, Newer: []string{"asks_answered_at"}}, control}, ""},
		"something is gone before the deletion":    {[]onesource.Drift{gone("comments.author"), {}, deleted, control}, "comments.author"},
		"something more is gone after the control": {[]onesource.Drift{{}, deleted, gone(append([]string{"comments.author"}, control.Gone...)...), control}, "comments.author"},
	} {
		w := newWorld()
		w.drifts = c.drifts
		out := w.passes(t, usual())
		if refused := strings.Contains(out, "neither the deletion nor the control took this from the clone: "+c.refused+`"`); refused != (c.refused != "") {
			t.Errorf("%s: the step is refused: %v", name, refused)
		}
		if result := w.result(); w.exit != 0 || !slices.Equal(result.Drift["alone deletes"].Gone, deleted.Gone) || !slices.Equal(result.Drift["alone without the two"].Gone, control.Gone) {
			t.Errorf("%s: the run ends with %d, and the result names %+v", name, w.exit, result.Drift)
		}
		for _, one := range deleted.Gone {
			if !strings.Contains(out, `"before":"alone deletes","name":"`+one+`"`) {
				t.Errorf("%s: the log does not name %s", name, one)
			}
		}
		if c.refused == "" && !strings.Contains(out, `"before":"alone deletes","name":"asks_answered_at"`) {
			t.Errorf("%s: the log does not name the index that only the head of the deletion has", name)
		}
	}
}

func TestAWriteThatTakesLongerAfterSixRoundsFailsAlsoWhereItsStatementsDoNot(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		slows          func(build onesource.Build, pass int) float64
		longer, spread int
		exit           int
	}{
		"each pass takes as long": {nil, 0, 0, 0},
		"the deletion takes longer": {func(build onesource.Build, _ int) float64 {
			return map[onesource.Build]float64{onesource.Deletes: 20}[build]
		}, 1, 0, onesource.PartFailed},
		"the first pass of the head takes longer": {func(_ onesource.Build, pass int) float64 { return map[int]float64{3: 20}[pass] }, 0, 1, 0},
	} {
		w := newWorld()
		w.slows = c.slows
		w.more = []onesource.Item{{Subject: "a write", Item: "open issue #1", Write: true, Runs: 30, Pages: 1, Median: 1, Request: 9, Rounds: make([]onesource.Round, 3)}}
		out := w.passes(t, usual())
		result := w.result()
		if len(result.Longer) != c.longer || len(result.Spread) != c.spread || len(result.Losses) != 0 || w.exit != c.exit || result.PartThreePassed != (c.longer == 0) {
			t.Errorf("%s: longer %+v, spread %+v, losses %+v, passed %v, exit %d %q", name, result.Longer, result.Spread, result.Losses, result.PartThreePassed, w.exit, result.NotPassed)
		}
		if said := strings.Count(out, `"what":"part 3 names a write that takes longer, and not by its statements","subject":"a write"`); said != c.longer {
			t.Errorf("%s: the log names it %d times", name, said)
		}
		if said := strings.Count(out, `"what":"the head differs from itself in two passes, which decides nothing","subject":"a write"`); said != c.spread {
			t.Errorf("%s: the log names the spread %d times", name, said)
		}
		if said := strings.Count(out, `"what":"a round of this item","subject":"a write"`); said != 6*(c.longer+c.spread) {
			t.Errorf("%s: the log shows %d rounds", name, said)
		}
	}
}

func TestAnItemWhoseRowsChangeBesideAMigrationIsLeftOutForBothBuilds(t *testing.T) {
	t.Parallel()
	item := onesource.ItemOf{Subject: onesource.ControlSubject, Item: "INFRA-1"}
	other := onesource.Item{Subject: onesource.ControlSubject, Item: "INFRA-2", Runs: 30, Rows: 100, Pages: 100, Median: 5, Request: 5, Limit: 300}
	for name, c := range map[string]struct {
		beside   onesource.Build
		rows     float64
		more     []onesource.Item
		uncounts []string
		three    bool
	}{
		"the list has another item":                    {onesource.Deletes, 99, []onesource.Item{other}, nil, true},
		"it changed beside an earlier migration":       {onesource.Fill, 99, []onesource.Item{other}, nil, true},
		"it is the only item of its list":              {onesource.Deletes, 99, nil, []string{onesource.ControlSubject}, false},
		"it changed, and returns as many rows as ever": {onesource.Deletes, 100, nil, []string{onesource.ControlSubject}, false},
	} {
		w := newWorld()
		w.rows[onesource.Deletes], w.more, w.changed = c.rows, c.more, map[onesource.Build][]onesource.ItemOf{c.beside: {item}}
		out := w.passes(t, usual())
		result := w.result()
		if result.PartThreePassed != c.three || !slices.Equal(result.Uncompared, c.uncounts) || len(result.LeftOut) != 0 || !slices.Equal(result.Changed, []onesource.ItemOf{item}) {
			t.Errorf("%s: part 3 passed %v, left out %+v, without an item %q, changed %+v, names %+v and the indexes %q", name, result.PartThreePassed, result.LeftOut, result.Uncompared, result.Changed, result.Losses, result.GoneInPlans)
		}
		if said := strings.Contains(out, `"what":"no item of a list or a write was compared","subject":"the questions that a session follows"`); said != (c.uncounts != nil) {
			t.Errorf("%s: the log names a list without an item: %v", name, said)
		}
	}
}

func TestAListWithoutAComparisonIsNamedAndNoFaultOfABuild(t *testing.T) {
	t.Parallel()
	named := []string{"a list has no comparison, and the result names it"}
	for name, c := range map[string]struct {
		original, head, deletes bool
		because                 []string
	}{
		"each build has it":                {false, false, false, nil},
		"no build has it":                  {true, true, true, named},
		"the second half comes too late":   {false, true, true, named},
		"the last build alone is too late": {false, false, true, named},
	} {
		w := newWorld()
		w.lacks = map[onesource.Build]bool{onesource.Original: c.original, "graph": c.head, onesource.Deletes: c.deletes}
		out := w.passes(t, usual())
		result := w.result()
		if want := map[bool]int{true: onesource.NotJudged}[c.because != nil]; w.exit != want || !slices.Equal(result.NotPassed, c.because) || len(result.Losses) != 0 {
			t.Errorf("%s: the run ends with %d because of %q, and part 3 names %+v; want %d because of %q", name, w.exit, result.NotPassed, result.Losses, want, c.because)
		}
		for _, line := range []string{`"what":"a list has no comparison","build":"deletes","subject":"an agent's answers","why":"its start is so long ago that the server refuses it"`,
			`"what":"a list has no comparison, which is no fault of a build and no pass","subject":"an agent's answers","why":"its start is so long ago that the server refuses it"`} {
			if strings.Contains(out, line) != c.deletes {
				t.Errorf("%s: the log has %s: %v", name, line, !c.deletes)
			}
		}
		if i := slices.IndexFunc(result.PartTwo, func(v onesource.Verdict) bool { return v.Number == "p95 of an agent's answers" }); (i >= 0) != c.head || i >= 0 && (result.PartTwo[i].Pass || !result.PartTwo[i].Beside) {
			t.Errorf("%s: part 2 judges the list: %+v", name, result.PartTwo)
		}
		if !result.PartTwoPassed || !result.PartThreePassed || (len(result.Without) > 0) != c.deletes {
			t.Errorf("%s: part 2 passed %v, part 3 %v, without a comparison %q", name, result.PartTwoPassed, result.PartThreePassed, result.Without)
		}
	}
}

func TestTheLoadOfTheControlIsShorterThanAnHour(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		hour, want time.Duration
	}{{"graph-1-try1", time.Hour, time.Hour}, {"control", time.Hour, 10 * time.Minute}, {"control", time.Minute, time.Minute}, {"again-graph-1", time.Hour, 20 * time.Minute}} {
		if got := onesource.LongFor(c.name, c.hour); got != c.want {
			t.Errorf("the load %s of %s lasts %s; want %s", c.name, c.hour, got, c.want)
		}
	}
}

func TestPartThreeAloneMeasuresTwoBuildsWithoutALoad(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name           string
		three          onesource.Word
		uses           string
		dearer         float64
		going          int64
		own            bool
		exit, in, gone int
	}{
		{name: "the deletion", three: onesource.ThreeDeletes, gone: 1},
		{name: "the deletion takes an index of a plan", three: onesource.ThreeDeletes, uses: "asks_closed_at", exit: 3, in: 1, gone: 1},
		{name: "the later of two builds lacks an index of a plan", three: onesource.ThreeBuilds, uses: "asks_closed_at", gone: 1},
		{name: "the later build reads more", three: onesource.ThreeBuilds, dearer: 1.3, exit: 3, gone: 1},
		{name: "short answers that an earlier run made", three: onesource.ThreeBuilds, going: 9, own: true, gone: 1},
	} {
		w, options := newWorld(), usual()
		options.Half, options.Three, options.FaultsGoOn, options.OwnAnswers = 2, c.three, true, c.own
		w.inPlan, w.going = c.uses, c.going
		if c.dearer > 0 {
			w.cost[onesource.Deletes] = c.dearer * 2
		}
		out := w.passes(t, options)
		result := w.result()
		if w.exit != c.exit || result.PartThreePassed != (c.exit == 0) || !result.ControlThree || len(result.GoneInPlans) != c.in || len(result.GoneIndexes) != c.gone {
			t.Errorf("%s: it ends with %d, part 3 passed %v, its control found them %v, gone %q, in a plan %q:\n%s", c.name, w.exit, result.PartThreePassed, result.ControlThree, result.GoneIndexes, result.GoneInPlans, out)
		}
		wantActs(t, w.acts, join([]string{"rights", "clone 2", "faults", "serve graph", "vacuum", "alone graph"}, three, last)...)
		for n, pass := range w.held {
			if pass.Stored != 50 && pass.Only == nil {
				t.Errorf("%s: pass %d begins with %d short answers", c.name, n+1, pass.Stored)
			}
		}
	}
	w, options := newWorld(), usual()
	options.Half, options.Three, options.FaultsGoOn = 2, onesource.ThreeBuilds, true
	w.blunt = true
	if w.passes(t, options); w.exit == 0 || w.result().ControlThree {
		t.Errorf("a control that finds nothing ends with %d", w.exit)
	}
}

func TestTheFirstCountedHourIsEnoughOnceTheProcessorsKeepTheirLimits(t *testing.T) {
	t.Parallel()
	enough := onesource.Answers{Enough: "graph-1"}
	for _, c := range []struct {
		name    string
		answers func() (onesource.Answers, error)
		within  time.Duration
		missed  bool
		hours   int
		minutes int
	}{
		{"somebody says so at once", answered(enough), 15 * time.Minute, false, 2, 0},
		{"somebody says so later", answered(onesource.Answers{}, onesource.Answers{}, onesource.Answers{}, onesource.Answers{}, enough), 15 * time.Minute, false, 2, 1},
		{"nobody says so", answered(onesource.Answers{}), 15 * time.Minute, false, 4, 15},
		{"somebody names another hour", answered(onesource.Answers{Enough: "graph-2"}), 15 * time.Minute, false, 4, 15},
		{"the hour misses a limit", answered(enough), 15 * time.Minute, true, 4, 0},
		{"nobody waits for it", answered(enough), 0, false, 4, 0},
	} {
		w, options := newWorld(), usual()
		options.Answers, options.EnoughWithin = c.answers, c.within
		if c.missed {
			w.loads["graph-1"] = 400
		}
		out := w.passes(t, options)
		result := w.result()
		if hours := len(w.loadsRun("graph")); hours != c.hours || w.kept[1].Enough != (c.hours == 2) || !result.PartTwoPassed || w.exit != 0 {
			t.Errorf("%s: the head has %d hours, enough %v, part 2 passed %v and the end %d:\n%s", c.name, hours, w.kept[1].Enough, result.PartTwoPassed, w.exit, out)
		}
		if hours := len(w.loadsRun("original")); hours != 4 {
			t.Errorf("%s: the original build has %d hours", c.name, hours)
		}
		if asked := strings.Count(out, `"what":"the first hour that counts keeps each limit, so the other two are not needed once somebody says`); asked > 1 || asked == 1 && !strings.Contains(out, `processors keep theirs","hour":"graph-1"`) {
			t.Errorf("%s: %d hours ask whether they are enough; want the first of the head alone", c.name, asked)
		}
	}
	w, options := newWorld(), usual()
	options.Answers, options.EnoughWithin = answered(enough), time.Minute
	w.dies = "load graph graph-2-try1"
	w.loads["graph-1"] = 400
	if _, _, lost := w.run(t, options); !lost {
		t.Fatal("the pod stands")
	}
	w.passes(t, options)
	if w.kept[1].Enough {
		t.Error("an hour that misses a limit is enough after a new start")
	}
}

func TestPartThreeFailsWhereAPlanOfTheHeadUsesAnIndexThatGoes(t *testing.T) {
	t.Parallel()
	for _, uses := range [][]string{{"asks_open"}, {"asks_open", "asks_closed_at"}} {
		w := newWorld()
		w.uses = uses
		w.passes(t, usual())
		result := w.result()
		if want := len(uses) == 1; result.PartThreePassed != want || len(result.GoneInPlans) != len(uses)-1 || !slices.Equal(result.GoneIndexes, []string{"asks_closed_at"}) {
			t.Errorf("plans with %q: part 3 passed %v, gone %q, in a plan %q", uses, result.PartThreePassed, result.GoneIndexes, result.GoneInPlans)
		}
	}
}

func TestARunEndsWithTheStatusOfWhatDidNotPass(t *testing.T) {
	t.Parallel()
	const noControlTwo, noControlThree = "no list went over its limit without its indexes, so part 2 does not count", "part 3 did not name a list without its indexes, so it does not count"
	for name, c := range map[string]struct {
		change  func(*world, *onesource.Options)
		exit    int
		because []string
	}{
		"everything passes":                {func(*world, *onesource.Options) {}, 0, nil},
		"the head misses a limit":          {func(w *world, _ *onesource.Options) { w.loads["graph-1"], w.loads["graph-3"] = 301, 301 }, onesource.PartFailed, []string{"part 2 failed"}},
		"an hour of the head broke off":    {func(w *world, _ *onesource.Options) { w.broken["graph-1-try1"] = 1 }, onesource.PartFailed, []string{"part 2 failed"}},
		"the head that deletes reads more": {func(w *world, _ *onesource.Options) { w.cost[onesource.Deletes] = 1.11 }, onesource.PartFailed, []string{"part 3 failed"}},
		"a plan uses an index that goes":   {func(w *world, _ *onesource.Options) { w.uses = []string{"asks_closed_at"} }, onesource.PartFailed, []string{"part 3 failed"}},
		"an item has other rows":           {func(w *world, _ *onesource.Options) { w.rows[onesource.Deletes] = 99 }, onesource.NotJudged, []string{"part 3 compared not every item"}},
		"no hours are left for part 3": {func(_ *world, o *onesource.Options) { o.Expected = map[onesource.Word]float64{"f": 19} },
			onesource.NotJudged, []string{"part 3 did not run"}},
		"part 3 is left out on purpose":                                     {func(_ *world, o *onesource.Options) { o.SkipDeletion = true }, 0, nil},
		"the control shows no loss":                                         {func(w *world, _ *onesource.Options) { w.blunt = true }, onesource.NotJudged, []string{noControlTwo, noControlThree}},
		"the list keeps its limit without its indexes, and part 3 names it": {func(w *world, _ *onesource.Options) { w.quick = true }, onesource.NotJudged, []string{noControlTwo}},
		"an item ran 29 times": {func(w *world, _ *onesource.Options) {
			w.runs = map[onesource.Build]int{"original": 29, "graph": 29, "deletes": 29}
		}, onesource.NotJudged, []string{"an item ran fewer than 30 times"}},
		"the later build ran it more often": {func(w *world, _ *onesource.Options) { w.runs = map[onesource.Build]int{"deletes": 31} },
			onesource.NotJudged, []string{"part 3 compared not every item"}},
		"somebody read the statistics anew in a round": {func(w *world, _ *onesource.Options) {
			w.rounds = map[onesource.Build][]onesource.Round{"deletes": {{Set: 1, Runs: 15}, {Set: 2, Runs: 15, Changed: true}}}
		}, onesource.NotJudged, []string{"somebody read the statistics anew during a round of part 3, so the two builds did not run with the same ones"}},
		"somebody did so beside the head alone": {func(w *world, _ *onesource.Options) {
			w.rounds = map[onesource.Build][]onesource.Round{"graph": {{Set: 1, Runs: 30, Changed: true}}}
		}, onesource.NotJudged, []string{"somebody read the statistics anew during a round of part 3, so the two builds did not run with the same ones"}},
		"one build meets a slow machine more often": {func(w *world, _ *onesource.Options) {
			w.rounds = map[onesource.Build][]onesource.Round{"graph": {{Runs: 15}, {Runs: 15}}, "deletes": {{Runs: 15}, {Runs: 15, BesideSlow: []onesource.Round{{Runs: 15}}}}}
		}, onesource.NotJudged, []string{"one build of part 3 met a slow machine in clearly more turns than the other, and a person has to say whether its own work is the cause"}},
		"one build waits for the machine more often": {func(w *world, _ *onesource.Options) {
			w.rounds = map[onesource.Build][]onesource.Round{"graph": {{Runs: 15}, {Runs: 15, WaitedMs: 9}}, "deletes": {{Runs: 15}, {Runs: 15}}}
		}, onesource.NotJudged, []string{"one build of part 3 met a slow machine in clearly more turns than the other, and a person has to say whether its own work is the cause"}},
		"both builds meet it as often": {func(w *world, _ *onesource.Options) {
			w.rounds = map[onesource.Build][]onesource.Round{"graph": {{Runs: 15, WaitedMs: 9}, {Runs: 15}}, "deletes": {{Runs: 15}, {Runs: 15, BesideSlow: []onesource.Round{{Runs: 15}}}}}
		}, 0, nil},
		"a failure counts more than what nobody judged": {func(w *world, _ *onesource.Options) { w.cost[onesource.Deletes], w.blunt = 1.11, true },
			onesource.PartFailed, []string{"part 3 failed", noControlTwo, noControlThree}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, options := newWorld(), usual()
			c.change(w, &options)
			out := w.passes(t, options)
			result := w.result()
			if w.exit != c.exit || result.Exit != c.exit || !slices.Equal(result.NotPassed, c.because) {
				t.Errorf("the run ends with %d, the record says %d because of %q; want %d because of %q", w.exit, result.Exit, result.NotPassed, c.exit, c.because)
			}
			const line = "run=i10253-2 step=lists state=ended\n"
			if more := fmt.Sprintf(`"run":"i10253-2","state":"ended","exit":%d,`, c.exit); !strings.Contains(out, line) || !strings.Contains(out, more) {
				t.Errorf("the log lacks %q or %q", line, more)
			}
			w.acts = nil
			if again := w.passes(t, options); w.exit != c.exit || !strings.Contains(again, line) {
				t.Errorf("a second start ends with %d:\n%s", w.exit, again)
			}
			wantActs(t, w.acts, "rights")
		})
	}
}

func TestALossNamesTheStatementWithinTheWriteThatReadsMore(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.cost[onesource.Deletes], w.nested = 1.5, true
	out := w.passes(t, usual())
	if want := `"what":"a statement within those of the write reads more","subject":"` + onesource.ControlSubject + `","item":"INFRA-1","statement":"9","said":"select notes","its_pages_before":98,"its_pages_after":148`; w.exit != onesource.PartFailed || !strings.Contains(out, want) {
		t.Errorf("the run ends with %d and its log lacks %s", w.exit, want)
	}
}

func TestAWriteThatMetASmallerPlaceIsNamedAndFailsNothing(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.more = []onesource.Item{{Subject: "a write", Item: "open issue #1", Write: true, Runs: 30, Pages: 1, Median: 1, Smaller: &onesource.Met{Rows: 5502, Largest: 9537}}}
	if out := w.passes(t, usual()); w.exit != 0 || !strings.Contains(out, `"subject":"a write","rows":5502,"largest_rows":9537`) {
		t.Errorf("the run ends with %d and does not name both sizes", w.exit)
	}
}

func TestAFirstHalfAloneThatGivesNoResultIsAnError(t *testing.T) {
	t.Parallel()
	for fails, good := range map[string]bool{"": true, "alone original": false} {
		w, options := newWorld(), usual()
		w.fails[fails], options.Half = always, 1
		if _, err, _ := w.run(t, options); (err == nil) != good {
			t.Errorf("a first half in which %q fails ends with %v", fails, err)
		}
	}
}

func TestTheTwoHalvesAreOfOneOriginalBuild(t *testing.T) {
	t.Parallel()
	w, options := newWorld(), usual()
	options.Half, options.Builds = 1, onesource.Builds{"original": oneCopy, "graph": oneCopy}
	w.passes(t, options)
	w.acts = nil
	options.Half, options.Builds = 2, onesource.Builds{"original": otherCopy}
	out, err, _ := w.run(t, options)
	if err == nil || err.Error() != "the first half measured another original build than the one of this half" {
		t.Errorf("another original build gives %v", err)
	}
	wantSteps(t, out, "2 failed")
	wantActs(t, w.acts, "rights", "clone 2", "down")
	w.kept[1] = nil
	options.Builds = onesource.Builds{"original": oneCopy, "graph": otherCopy}
	if out = w.passes(t, options); w.kept[1].Builds["graph"] != otherCopy || w.kept[0].Builds["original"] != oneCopy || !strings.Contains(out, `"what":"a build of this run","build":"graph","commit":"`+otherCopy+`"`) {
		t.Errorf("the record names the builds %v and %v", w.kept[0].Builds, w.kept[1].Builds)
	}
}

func TestTheResultKeepsTheMediansOfBothBuilds(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.loads["original-1"], w.loads["original-2"], w.loads["graph-1"], w.loads["graph-3"] = 100, 120, 240, 260
	w.shares = map[string]float64{"original-1-try1": 0.2, "original-2-try1": 0.1, "original-3-try1": 0.5, "graph-1-try1": 0.9, "graph-2-try1": 0.9, "graph-3-try1": 0.7}
	out := w.passes(t, usual())
	for _, line := range []string{
		`"what":"the p50 of a kind of request","of":"inbox","build":"original","median_ms":60`, `"what":"the p50 of a kind of request","of":"inbox","build":"graph","median_ms":120`,
		`"what":"a background pass's share of the database's processors","pass":"` + pass + `","build":"original","share":0.2`,
		`"what":"a background pass's share of the database's processors","pass":"` + pass + `","build":"graph","share":0.9`, `"processors":"not judged yet`,
	} {
		if !strings.Contains(out, line) {
			t.Errorf("the log lacks %s", line)
		}
	}
	if w.exit != 0 {
		t.Errorf("the run ends with %d", w.exit)
	}
}

func TestTheControlPassesOnlyByAWholeHourAndTheTwoIndexes(t *testing.T) {
	t.Parallel()
	const (
		failed     = "the list failed without its indexes"
		unmeasured = "no whole hour measured the list without its indexes"
		unnamed    = "the comparison of the indexes did not name the two that were dropped, and them alone"
	)
	for name, c := range map[string]struct {
		change func(*world, *onesource.Options)
		says   string
		pass   bool
		loads  int
	}{
		"the list alone shows it":               {func(w *world, _ *onesource.Options) { w.quick = false }, failed, true, 0},
		"its pages show it on a small database": {func(_ *world, o *onesource.Options) { o.JudgeByPages = true }, failed, true, 0},
		"the load shows it":                     {func(w *world, _ *onesource.Options) { w.loads["control"] = 301 }, failed, true, 1},
		"the list keeps its limit in the load":  {func(*world, *onesource.Options) {}, "the list kept its limit without its indexes", false, 1},
		"the list misses its limit with its indexes too": {func(w *world, _ *onesource.Options) {
			for _, build := range []string{"original", "graph"} {
				for n := 1; n <= 3; n++ {
					w.loads[fmt.Sprintf("%s-%d", build, n)] = 310
				}
			}
			w.followed, w.loads["control"] = 310, 320
		}, "the list kept its limit without its indexes", false, 1},
		"no hour of the head has the number":        {func(w *world, _ *onesource.Options) { w.unnamed, w.loads["control"] = true, 301 }, "the list kept its limit without its indexes", false, 1},
		"the hour broke off and the next one shows": {func(w *world, _ *onesource.Options) { w.broken["control"], w.loads["control"] = 1, 301 }, failed, true, 2},
		"each hour broke off":                       {func(w *world, _ *onesource.Options) { w.broken["control"], w.loads["control"] = 2, 301 }, unmeasured, false, 2},
		"no hour has a number for the list":         {func(w *world, _ *onesource.Options) { w.empty, w.loads["control"] = true, 301 }, unmeasured, false, 1},
		"one of the indexes is still there":         {func(w *world, _ *onesource.Options) { w.keeps, w.quick = onesource.ControlIndexes[:1], false }, unnamed, false, 0},
		"part 3 does not name the list":             {func(w *world, _ *onesource.Options) { w.blunt, w.loads["control"] = true, 301 }, "part 3 did not name the list without its indexes", false, 1},
	} {
		w, options := newWorld(), usual()
		w.quick = true
		c.change(w, &options)
		out := w.passes(t, options)
		if result := w.result(); result.Control != c.says || result.ControlPassed != c.pass || len(w.loadsRun("deletes")) != c.loads {
			t.Errorf("%s: the control says %q, passed %v, after %d loads; want %q after %d", name, result.Control, result.ControlPassed, len(w.loadsRun("deletes")), c.says, c.loads)
		}
		if !strings.Contains(out, `"what":"alone without the two indexes"`) {
			t.Errorf("%s: the log does not name the lists without the two indexes", name)
		}
	}
}

func TestThePodTriesItsRightsBeforeItWaits(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.fails["rights"] = always
	if out, err, _ := w.run(t, usual()); err == nil || len(steps(out)) != 0 {
		t.Errorf("a pod with no right answers %v and prints %q", err, steps(out))
	}
	wantActs(t, w.acts, "rights")
}

func TestAStoredHalfGoesOnOnlyWithTheBuildsThatItNames(t *testing.T) {
	t.Parallel()
	const headless = "no head"
	same := onesource.Builds{"original": oneCopy, "graph": oneCopy}
	for _, c := range []struct {
		name   string
		dies   string
		builds onesource.Builds
		head   onesource.Build
		good   bool
		differ string
	}{
		{"the pod dies in an hour of the head, and the next one has the same builds", "load graph graph-2-try1", same, "", true, ""},
		{"the pod dies in an hour of the head, and the next one has another commit of it", "load graph graph-2-try1", onesource.Builds{"original": oneCopy, "graph": otherCopy}, "", false, `"half":2,"build":"graph"`},
		{"the pod dies in an hour of the original build, and the next one has another commit of it", "load original original-2-try1", onesource.Builds{"original": otherCopy, "graph": oneCopy}, "", false, `"half":1,"build":"original"`},
		{"the run has ended, and the same builds ask again", "", same, "", true, ""},
		{"the run has ended, and another commit of the head asks", "", onesource.Builds{"original": oneCopy, "graph": otherCopy}, "", false, `"half":2,"build":"graph"`},
		{"the run has ended, and another original build asks", "", onesource.Builds{"original": otherCopy, "graph": oneCopy}, "", false, `"half":1,"build":"original"`},
		{"the run has ended, and another head asks", "", onesource.Builds{"original": oneCopy, "fill": otherCopy}, onesource.Fill, false, `"half":2,"stored":"graph","of_this_run":"fill"`},
		{"the run has ended, and one with a build between the two asks", "", onesource.Builds{"original": oneCopy, "before": otherCopy, "graph": oneCopy}, "", false, `"half":2,"build":"before"`},
		{"the run has ended, and its record names no head", headless, same, "", false, `"half":2,"stored":"","of_this_run":"graph"`},
	} {
		w, options := newWorld(), usual()
		dies := strings.TrimPrefix(c.dies, headless)
		options.Builds, w.dies = same, dies
		if _, err, lost := w.run(t, options); err != nil || lost != (dies != "") {
			t.Fatalf("%s: the first pod ends with %v, lost %v", c.name, err, lost)
		}
		if c.dies == headless {
			w.kept[1].Head = ""
		}
		kept, before := w.kept, len(w.loadsRun("graph"))+len(w.loadsRun("original"))
		options.Builds, options.Head = c.builds, c.head
		out, err, _ := w.run(t, options)
		if c.good {
			if err != nil || w.exit != 0 {
				t.Errorf("%s: it ends with %v and %d", c.name, err, w.exit)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "the stored result is that of another build") || !strings.Contains(out, c.differ) {
			t.Errorf("%s: it ends with %v and does not name %s:\n%s", c.name, err, c.differ, out)
		}
		if after := len(w.loadsRun("graph")) + len(w.loadsRun("original")) + len(w.loadsRun("fill")); after != before || kept[0].Failed != "" || w.kept[1] != nil && w.kept[1].Failed != "" {
			t.Errorf("%s: it measures %d more hours, or changes the record", c.name, after-before)
		}
	}
}

func TestAStoredHalfGoesOnOnlyWithTheOptionsOfItsRun(t *testing.T) {
	t.Parallel()
	const short = "-hour under 1h"
	plain := func(*onesource.Options) {}
	noPartThree := func(o *onesource.Options) { o.SkipDeletion = true }
	whole := func(o *onesource.Options) { o.WholeLoad = true }
	trial := func(o *onesource.Options) { o.Trial, o.OfATrial = true, []string{short} }
	shorter := func(o *onesource.Options) { o.OfATrial = []string{short} }
	for _, c := range []struct {
		name        string
		dies        string
		first, next func(*onesource.Options)
		half        int
		good        bool
		differ      string
	}{
		{"the same options ask again", "", whole, whole, 0, true, ""},
		{"the same options ask again without part 3", "", noPartThree, noPartThree, 0, true, ""},
		{"a run with part 3 asks for the result of one without it", "", noPartThree, plain, 0, false, `"half":2,"of":"the stored half","options":"no part 3"`},
		{"the pod dies in a run without part 3, and the next one wants it", "load graph graph-2-try1", noPartThree, plain, 0, false, `"half":2,"of":"this run","options":"none"`},
		{"a run with the load of R1 asks for the result of one of which nobody said so", "", plain, whole, 0, false, `"half":1,"of":"this run","options":"the load of R1"`},
		{"a run asks for the result of a trial", "", trial, whole, 0, false, `"half":1,"of":"the stored half","options":"-hour under 1h, a trial"`},
		{"a run with whole hours asks for the result of one with shorter ones", "", shorter, plain, 0, false, `"half":1,"of":"the stored half","options":"-hour under 1h"`},
		{"a second half with the load of R1 follows a first one of which nobody said so", "clone 2", plain, whole, 2, false, `"half":1,"of":"the stored half","options":"none"`},
	} {
		w, options := newWorld(), usual()
		c.first(&options)
		w.dies = c.dies
		if _, err, lost := w.run(t, options); err != nil || lost != (c.dies != "") {
			t.Fatalf("%s: the first pod ends with %v, lost %v", c.name, err, lost)
		}
		acts, next := len(w.acts), usual()
		c.next(&next)
		next.Half = c.half
		out, err, _ := w.run(t, next)
		if c.good {
			if err != nil || w.exit != 0 {
				t.Errorf("%s: it ends with %v and %d", c.name, err, w.exit)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "the stored result was made with other options") || !strings.Contains(out, c.differ) {
			t.Errorf("%s: it ends with %v and does not name %s:\n%s", c.name, err, c.differ, out)
		}
		if w.acts = w.acts[acts:]; slices.ContainsFunc(w.acts, func(act string) bool { return act != "rights" }) {
			t.Errorf("%s: it goes on with %q", c.name, w.acts)
		}
	}
}

func TestAResultWhoseCloneIsGoneSaysThatNobodyCheckedItsCopy(t *testing.T) {
	t.Parallel()
	for gone, copies := range map[bool]map[int]string{true: nil, false: {1: oneCopy, 2: oneCopy}} {
		w := newWorld()
		w.copies = map[int]string{1: oneCopy, 2: oneCopy}
		w.passes(t, usual())
		w.copies = copies
		if out := w.passes(t, usual()); strings.Contains(out, `"what":"the clone of this half is gone, so nobody could check`) != gone {
			t.Errorf("with the clones gone %v, the log of the later pod is:\n%s", gone, out)
		}
	}
}

type stoppedInAnHour struct {
	*world
	name string
	stop context.CancelFunc
}

func (s stoppedInAnHour) Hour(ctx context.Context, build onesource.Build, name string) (onesource.Hour, error) {
	hour, err := s.world.Hour(ctx, build, name)
	if name == s.name {
		s.stop()
	}
	return hour, err
}

func TestAnHourOfTheHeadThatBrokeOffCountsHoweverThePodEnds(t *testing.T) {
	t.Parallel()
	const second, warm = "graph-2-try1", "again-graph-2"
	for _, c := range []struct {
		name                string
		dies, broken, fails string
		stopped             bool
		exit                int
		broke               []string
	}{
		{"the load that warms the memory once more breaks off", "load graph " + second, warm, "", false, onesource.PartFailed, []string{"graph-2"}},
		{"the load that warms the memory once more breaks off and ends with an error", "load graph " + second, warm, "load graph " + warm, false, onesource.PartFailed, []string{"graph-2"}},
		{"the pod is stopped once the hour broke off", "", second, "", true, onesource.PartFailed, []string{"graph-2"}},
		{"the pod is stopped after an hour that did not break off", "", "", "", true, 0, nil},
	} {
		w := newWorld()
		w.broken[c.broken], w.fails[c.fails], w.dies = 1, 1, c.dies
		if c.stopped {
			ctx, stop := context.WithCancel(t.Context())
			options, clock := usual(), func() time.Time { return w.now }
			if err := onesource.Run(ctx, onesource.NewLog(io.Discard, clock), stoppedInAnHour{w, second, stop}, w, clock, options); !errors.Is(err, context.Canceled) {
				t.Fatalf("%s: the stopped pod ends with %v", c.name, err)
			}
		} else if _, _, lost := w.run(t, usual()); !lost {
			t.Fatalf("%s: the pod does not die", c.name)
		}
		w.passes(t, usual())
		if result := w.result(); w.exit != c.exit || !slices.Equal(result.Broke, c.broke) {
			t.Errorf("%s: the run ends with %d and the broken hours %q because of %q with %+v; want %d and %q", c.name, w.exit, result.Broke, result.NotPassed, result.PartTwo, c.exit, c.broke)
		}
	}
}

func TestAResultThatHasEndedIsNoneOfAnotherCopy(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.copies = map[int]string{1: oneCopy, 2: oneCopy}
	w.passes(t, usual())
	w.acts = nil
	w.passes(t, usual())
	wantActs(t, w.acts, "rights")
	w.copies, w.dropped = map[int]string{1: otherCopy, 2: otherCopy}, false
	w.passes(t, usual())
	if len(w.aside) != 2 || len(w.loadsRun("graph")) != 4 || w.kept[1].Clone.Copy != otherCopy {
		t.Errorf("with another copy %q is set aside, and %d hours of the head run", w.aside, len(w.loadsRun("graph")))
	}
}

func TestEachHourThatDoesNotCountStaysInTheRecordAndInTheResult(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name                string
		broken, fails, dies string
		exit                int
		broke               []string
		tried               string
	}{
		{"an hour of the head breaks off, and the pod dies in the second try", "graph-1-try1", "", "load graph graph-1-try2", onesource.PartFailed, []string{"graph-1"}, `"hour":"graph-1","build":"graph","why":"the load ended early","it_broke_off":true,"the_program_was_stopped":false`},
		{"an hour of the head breaks off and ends with an error", "graph-1-try1", "load graph graph-1-try1", "", onesource.PartFailed, []string{"graph-1"}, `"hour":"graph-1","build":"graph","why":"the load ended early","it_broke_off":true,"the_program_was_stopped":false`},
		{"an hour of the head ends with an error alone", "", "load graph graph-2-try1", "", onesource.NotJudged, nil, `"hour":"graph-2","build":"graph"`},
		{"an hour of the original build ends with an error alone", "", "load original original-2-try1", "", 0, nil, `"hour":"original-2","build":"original"`},
		{"the pod dies in an hour of the head", "", "", "load graph graph-2-try1", 0, nil, `"hour":"graph-2","build":"graph","why":"the program was stopped while this hour was under way","it_broke_off":false,"the_program_was_stopped":true`},
	} {
		w := newWorld()
		if c.broken != "" {
			w.broken[c.broken] = 1
		}
		if c.fails != "" {
			w.fails[c.fails] = 1
		}
		w.dies = c.dies
		out, err, lost := w.run(t, usual())
		if lost {
			out, err, _ = w.run(t, usual())
		}
		if err != nil || lost != (c.dies != "") {
			t.Fatalf("%s: %v, lost %v", c.name, err, lost)
		}
		if result := w.result(); w.exit != c.exit || !slices.Equal(result.Broke, c.broke) {
			t.Errorf("%s: the run ends with %d and the broken hours %q because of %q with %+v; want %d and %q", c.name, w.exit, result.Broke, result.NotPassed, result.PartTwo, c.exit, c.broke)
		}
		if line := `"what":"an hour of the load does not count",` + c.tried; !strings.Contains(out, line) {
			t.Errorf("%s: the log lacks %s", c.name, line)
		}
		if c.dies == "" && strings.Contains(out, `"the_program_was_stopped":true`) {
			t.Errorf("%s: the log says that the program was stopped, and it was not", c.name)
		}
	}
}

type stoppedAtItsEnd struct {
	*world
	stop context.CancelFunc
}

func (s stoppedAtItsEnd) Write(ctx context.Context, record onesource.Record) error {
	err := s.world.Write(ctx, record)
	if h := record[1]; h != nil {
		if _, done := h.Steps["alone without the two"]; done {
			s.stop()
		}
	}
	return err
}

func TestAProgramThatIsStoppedAtItsVeryEndDoesNotEndAsAPass(t *testing.T) {
	t.Parallel()
	w, options := newWorld(), usual()
	ctx, stop := context.WithCancel(context.Background())
	var log bytes.Buffer
	clock := func() time.Time { return w.now }
	err := onesource.Run(ctx, onesource.NewLog(&log, clock), w, stoppedAtItsEnd{w, stop}, clock, options)
	if !errors.Is(err, context.Canceled) || w.kept[1].Ended != nil {
		t.Errorf("the program ends with %v, and its record has an end: %v", err, w.kept[1].Ended != nil)
	}
}

type overItsLimit struct {
	*world
	more float64
}

func (o overItsLimit) Alone(ctx context.Context, build onesource.Build, pass onesource.Pass) ([]onesource.Item, error) {
	items, err := o.world.Alone(ctx, build, pass)
	for i := range items {
		items[i].Request, items[i].Median, items[i].Pages = 400, 400, 100
		if o.dropped {
			items[i].Pages += o.more
		}
	}
	return items, err
}

func TestTheControlOfAListThatMissesItsLimitAnywayNeedsWhatTheIndexesSave(t *testing.T) {
	t.Parallel()
	for more, shows := range map[float64]bool{0: false, 100: true} {
		w, options := newWorld(), usual()
		options.SkipDeletion = true
		clock := func() time.Time { return w.now }
		err := onesource.Run(context.Background(), onesource.NewLog(io.Discard, clock), overItsLimit{w, more}, w, clock, options)
		if r := w.result(); r.ControlTwo != shows || (err == nil) != shows {
			t.Errorf("400 ms with and without the two indexes, and %v pages more without them: the control of part 2 passes %v, and the run ends with %v; want %v", more, r.ControlTwo, err, shows)
		}
	}
}

func TestATrialAndALoadUnderThatOfR1AreNoPass(t *testing.T) {
	t.Parallel()
	light := []string{"load.live_sessions"}
	for _, c := range []struct {
		name    string
		options func(*onesource.Options)
		light   []string
		exit    int
		verdict onesource.Word
		because []string
	}{
		{"a run with the load of R1", func(o *onesource.Options) { o.WholeLoad = true }, nil, 0, "passed", nil},
		{"a run of which nobody knows that it had the load of R1", func(o *onesource.Options) { o.WholeLoad = true }, light, onesource.NotJudged, "not judged", []string{"nobody knows that the load was that of R1"}},
		{"a run on made-up rows with a smaller load", func(*onesource.Options) {}, light, 0, "passed", nil},
		{"a trial", func(o *onesource.Options) { o.Trial, o.OfATrial = true, []string{"-hour under 1h"} }, light, onesource.NotJudged, "not judged", []string{"this run is a trial, which decides nothing"}},
	} {
		w, options := newWorld(), usual()
		c.options(&options)
		w.light = c.light
		w.passes(t, options)
		if r := w.result(); w.exit != c.exit || r.Verdict != c.verdict || !slices.Equal(r.NotPassed, c.because) || !slices.Equal(r.Light, c.light) || !slices.Equal(r.OfATrial, options.OfATrial) {
			t.Errorf("%s: it ends with %d as %q because of %q; want %d, %q and %q", c.name, w.exit, r.Verdict, r.NotPassed, c.exit, c.verdict, c.because)
		}
	}
}

func TestARouteThatTheLoadLeavesOutNeedsThePersonWhoConfirmsIt(t *testing.T) {
	t.Parallel()
	const one, other, place = "DELETE /api/v1/comments/{id}", "GET /api/v1/lenses", "dispatch://ACME-1/comment/0197c5a4-1111-7abc-8def-0123456789ab"
	for _, c := range []struct {
		name      string
		confirmed map[string]string
		whole     bool
		exit      int
		because   []string
	}{
		{"nobody has confirmed them", nil, true, onesource.NotJudged, []string{"the load leaves out a route of which nobody has confirmed that it touches no table of ours"}},
		{"somebody has confirmed one of two", map[string]string{one: place}, true, onesource.NotJudged, []string{"the load leaves out a route of which nobody has confirmed that it touches no table of ours"}},
		{"somebody has confirmed both", map[string]string{one: place, other: place}, true, 0, nil},
		{"the run does not say that it has the load of R1", nil, false, 0, nil},
	} {
		w, options := newWorld(), usual()
		w.unsent, options.WholeLoad = []string{one, other}, c.whole
		options.Answers = answered(onesource.Answers{Confirmed: c.confirmed})
		out := w.passes(t, options)
		if r := w.result(); w.exit != c.exit || !slices.Equal(r.NotPassed, c.because) || !maps.Equal(r.Unsent, map[string]string{one: c.confirmed[one], other: c.confirmed[other]}) {
			t.Errorf("%s: it ends with %d because of %q, and the routes are %v; want %d and %q", c.name, w.exit, r.NotPassed, r.Unsent, c.exit, c.because)
		}
		if line := fmt.Sprintf(`"what":"the load leaves this route out in an hour that counts","route":%q,"a_person_has_confirmed_it":%v`, one, c.confirmed[one] != ""); !strings.Contains(out, line) {
			t.Errorf("%s: the log lacks %s", c.name, line)
		}
	}
}

func TestWhatTheSumsLeaveOutReachesAPersonWhereItIsNewOrGotDearer(t *testing.T) {
	t.Parallel()
	before := map[string]onesource.Sends{"7": {Calls: 2, Pages: 50, WorkMs: 5}}
	for _, c := range []struct {
		name          string
		before, after map[string]onesource.Sends
		exit          int
		why           string
	}{
		{"it takes as much", before, before, 0, ""},
		{"the head no longer sends it", before, nil, 0, ""},
		{"the original sends nothing of this kind", nil, before, onesource.NotJudged, "only the head sends it"},
		{"it takes more", before, map[string]onesource.Sends{"7": {Calls: 2, Pages: 60, WorkMs: 5}}, onesource.NotJudged, "its calls of one request take over a tenth more together"},
		{"only the head sends it", before, map[string]onesource.Sends{"7": before["7"], "8": {Calls: 1, Pages: 1, WorkMs: 0.1}}, onesource.NotJudged, "only the head sends it"},
	} {
		w := newWorld()
		w.beyond = map[onesource.Build]map[string]onesource.Sends{onesource.Original: c.before, onesource.Graph: c.after}
		out := w.passes(t, usual())
		var because []string
		if c.why != "" {
			because = []string{"a statement that the sums leave out is new or got dearer, and a person has to decide"}
		}
		if r := w.result(); w.exit != c.exit || !slices.Equal(r.NotPassed, because) || !r.PartTwoPassed || len(r.Aside[subject]) == 0 {
			t.Errorf("%s: it ends with %d because of %q with %+v; want %d and %q", c.name, w.exit, r.NotPassed, r.Aside, c.exit, because)
		}
		if named := strings.Contains(out, `"what":"a statement that the sums leave out is new or got dearer","of":"`+subject+`"`); named != (c.why != "") || !strings.Contains(out, `"why":"`+c.why+`"`) && c.why != "" {
			t.Errorf("%s: the log of part 2 names it: %v; want %q", c.name, named, c.why)
		}
	}
}

func TestFamiliesWithoutARequestThatAreSlowerTogetherAreNoChance(t *testing.T) {
	t.Parallel()
	same := []float64{1, 1, 1, 1, 1, 1, 1, 1}
	for _, c := range []struct {
		name            string
		head            []float64
		exit            int
		longer, shorter int
		pages           float64
		more            int
	}{
		{"none differs", same, 0, 0, 0, 1, 0},
		{"none differs, beside a family with requests whose limit both builds miss", same, 0, 0, 0, 1, 0},
		{"six of eight take over a tenth longer", []float64{1.2, 1.2, 1.2, 1.2, 1.2, 1.2, 1, 1}, 0, 6, 0, 1, 0},
		{"seven of eight do", []float64{1.2, 1.2, 1.2, 1.2, 1.2, 1.2, 1.2, 1}, onesource.NotJudged, 7, 0, 1, 0},
		{"seven do and one takes over a tenth less", []float64{1.2, 1.2, 1.2, 1.2, 1.2, 1.2, 1.2, 0.8}, 0, 7, 1, 1, 0},
		{"one takes over 5 ms longer", []float64{9, 1, 1, 1, 1, 1, 1, 1}, onesource.PartFailed, 1, 0, 1, 0},
		{"each reads a fifth more pages", same, onesource.PartFailed, 0, 0, 1.2, 8},
	} {
		w := newWorld()
		w.rare, w.rarePages = map[onesource.Build][]float64{onesource.Original: same, onesource.Graph: c.head}, map[onesource.Build]float64{onesource.Graph: c.pages}
		if strings.Contains(c.name, "both builds miss") {
			for _, hour := range []string{"original-1", "original-2", "original-3", "graph-1", "graph-2", "graph-3"} {
				w.loads[hour] = 400
			}
		}
		out := w.passes(t, usual())
		want := fmt.Sprintf(`"families":8,"over_a_tenth_longer":%d,"over_a_tenth_shorter":%d,"over_a_tenth_more_pages":%d,"chance":%v`, c.longer, c.shorter, c.more, c.exit != onesource.NotJudged)
		if said := strings.Join(w.result().NotPassed, "; "); w.exit != c.exit || !strings.Contains(out, want) || strings.Contains(said, "it is no chance") != (c.exit == onesource.NotJudged) || w.result().PartTwoPassed != (c.exit == 0) {
			t.Errorf("%s: it ends with %d because of %q, and the log lacks %s; want %d", c.name, w.exit, said, want, c.exit)
		}
	}
}

func TestWhatTheSumsLeaveOutOfARareFamilyIsHeldToTheRuleForRequestsAlone(t *testing.T) {
	t.Parallel()
	const rare = "a rare family 0"
	before := map[string]onesource.Sends{"7": {Calls: 1, Pages: 50, WorkMs: 1}}
	for _, c := range []struct {
		name   string
		after  map[string]onesource.Sends
		within []string
		exit   int
	}{
		{"it takes as much", before, nil, 0},
		{"it takes over a tenth more, but under ten pages and 5 ms", map[string]onesource.Sends{"7": {Calls: 1, Pages: 56, WorkMs: 1.5}}, []string{rare}, 0},
		{"only the head sends a small one", map[string]onesource.Sends{"7": before["7"], "8": {Calls: 1, Pages: 3, WorkMs: 0.1}}, []string{rare}, 0},
		{"it takes over a tenth and over ten pages more", map[string]onesource.Sends{"7": {Calls: 1, Pages: 61, WorkMs: 1}}, nil, onesource.NotJudged},
		{"it takes over a tenth and over 5 ms longer", map[string]onesource.Sends{"7": {Calls: 1, Pages: 50, WorkMs: 6.5}}, nil, onesource.NotJudged},
	} {
		w := newWorld()
		w.rare = map[onesource.Build][]float64{onesource.Original: {1}, onesource.Graph: {1}}
		w.rareAside = map[onesource.Build]map[string]onesource.Sends{onesource.Original: before, onesource.Graph: c.after}
		w.passes(t, usual())
		if r := w.result(); w.exit != c.exit || !slices.Equal(r.AsideWithin, c.within) {
			t.Errorf("%s: it ends with %d because of %q, and within the rule is %q; want %d and %q", c.name, w.exit, r.NotPassed, r.AsideWithin, c.exit, c.within)
		}
	}
}

func TestAFamilyThatNobodyAskedForNeedsThePersonWhoConfirmsIt(t *testing.T) {
	t.Parallel()
	const family, place = "the routes of search, write", "dispatch://ACME-1/comment/0197c5a4-1111-7abc-8def-0123456789ab"
	none := onesource.Ungated{Name: "p95 of " + family, Subject: family, Limit: 1000, Why: "the hour held no request of it"}
	high := 9000.0
	standIn := onesource.Ungated{Name: none.Name, Subject: family, Limit: 1000, Value: &high, Why: "a part of the load that stands in for another service can have made it"}
	for _, c := range []struct {
		name      string
		one       onesource.Ungated
		confirmed map[string]string
		exit      int
	}{
		{"nobody has confirmed it", none, nil, onesource.NotJudged},
		{"somebody has confirmed another one", none, map[string]string{"the routes of search, read": place}, onesource.NotJudged},
		{"somebody has confirmed it", none, map[string]string{family: place}, 0},
		{"another service can have made it, and nobody has confirmed it", standIn, nil, onesource.NotJudged},
		{"another service can have made it, and somebody has confirmed it", standIn, map[string]string{family: place}, 0},
	} {
		w, options := newWorld(), usual()
		w.ungated = []onesource.Ungated{c.one}
		options.Answers = answered(onesource.Answers{Confirmed: c.confirmed})
		out := w.passes(t, options)
		result := w.result()
		last := result.PartTwo[slices.IndexFunc(result.PartTwo, func(v onesource.Verdict) bool { return v.Number == none.Name })]
		if w.exit != c.exit || result.PartTwoPassed != (c.exit == 0) || last.Pass != (c.exit == 0) || (last.Confirmed == place) != (c.exit == 0) || !strings.Contains(out, `"what":"no run is held to the limit of this number","number":"`+none.Name+`"`) {
			t.Errorf("%s: it ends with %d because of %q, and the verdict is %+v; want %d", c.name, w.exit, result.NotPassed, last, c.exit)
		}
	}
}
