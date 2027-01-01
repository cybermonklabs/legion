package holdrecord

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
)

func workflows() []Workflow {
	return []Workflow{WorkflowCutover, WorkflowRollback, WorkflowSelectionRecovery, WorkflowBucketsRecreate, WorkflowBucketsRestore,
		WorkflowStreamsUpdate, WorkflowHubRestore, WorkflowStreamsCensus}
}

func TestASecondProcessRunningTheSameCommandIsAdmitted(t *testing.T) {
	running := Done{Workflow: WorkflowCutover, Ops: []Operation{{Command: CommandSet, State: StateIntent},
		{Command: CommandSet, State: StateDone}, {Command: "replay", State: StateIntent}}}
	if err := Decide(running, Request{Command: "replay"}); err != nil {
		t.Errorf("replay with its own intent pending answered %v, want admitted", err)
	}
	if err := Decide(running, Request{Command: "create-bucket"}); !errors.Is(err, ErrBusy) {
		t.Errorf("create-bucket with replay's intent pending answered %v, want ErrBusy", err)
	}
}

func admittedOps(w Workflow, c string) []Operation {
	ops := []Operation{{Command: CommandSet, State: StateIntent}, {Command: CommandSet, State: StateDone}}
	if Epochal(w, c) {
		ops = append(ops, Operation{Command: CommandProve, State: StateIntent}, Operation{Command: CommandProve, State: StateDone})
	}
	for _, q := range Requires(w, c) {
		if q == CommandProve && Epochal(w, c) {
			continue
		}
		ops = append(ops, Operation{Command: q, State: StateIntent}, Operation{Command: q, State: StateDone})
	}
	return ops
}

func TestEveryCommandHasAWayOut(t *testing.T) {
	stranded, checked := 0, 0
	for _, w := range workflows() {
		for _, c := range Commands(w) {
			if c == CommandAbort {
				continue
			}
			before := Done{Workflow: w, Ops: admittedOps(w, c)}
			if err := Decide(before, Request{Command: c}); err != nil {
				t.Errorf("%s's %q is not admitted after the entries it needs: %v", w, c, err)
				continue
			}
			checked++
			live := Done{Workflow: w, Ops: append(append([]Operation{}, before.Ops...), Operation{Command: c, State: StateIntent})}
			if !Stoppable(w, c) && Decide(live, Request{Command: CommandRelease}) != nil && Decide(live, Request{Command: CommandAbort}) != nil {
				stranded++
				t.Errorf("%s's %q strands the hold: it is not Stoppable, and with its intent pending release and abort are refused", w, c)
				continue
			}
			stopped := Done{Workflow: w, Ops: append(append([]Operation{}, live.Ops...), Operation{Command: c, State: StateStop})}
			if err := Decide(stopped, Request{Command: CommandAbort}); err != nil {
				t.Errorf("%s's %q stopped: abort answered %v, want admitted", w, c, err)
			}
			for _, x := range Commands(w) {
				if x == c || x == CommandAbort || Decide(stopped, Request{Command: x}) != nil {
					continue
				}
				busy := Done{Workflow: w, Ops: append(append([]Operation{}, stopped.Ops...), Operation{Command: x, State: StateIntent})}
				if err := Decide(busy, Request{Command: CommandAbort}); !errors.Is(err, ErrBusy) {
					t.Errorf("%s's %q stopped and %q live: abort answered %v, want ErrBusy", w, c, x, err)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no command was checked")
	}
	t.Logf("%d commands checked, %d stranded", checked, stranded)
}

func TestNoCommandIsAdmittedAfterTheHoldEnded(t *testing.T) {
	op := func(c, s string) Operation { return Operation{Command: c, State: s} }
	set := []Operation{op(CommandSet, StateIntent), op(CommandSet, StateDone)}
	cutover := append(append([]Operation{}, set...),
		op("create-bucket", StateIntent), op("create-bucket", StateDone),
		op("convert", StateIntent), op("convert", StateDone),
		op("streams census", StateIntent), op("streams census", StateDone),
		op(CommandRelease, StateIntent), op(CommandRelease, StateDone))
	for _, complete := range []bool{true, false} {
		d := Done{Workflow: WorkflowCutover, Ops: cutover, Complete: complete}
		if err := Decide(d, Request{Command: "replay"}); !errors.Is(err, ErrAlreadyDone) {
			t.Errorf("replay after a complete cutover and a done release (complete %v) answered %v, want ErrAlreadyDone", complete, err)
		}
	}
	ended := 0
	for _, w := range workflows() {
		for _, end := range []string{CommandRelease, CommandAbort} {
			ops := append(append([]Operation{}, set...), op(end, StateIntent), op(end, StateDone))
			d := Done{Workflow: w, Ops: ops, Complete: end == CommandAbort}
			for _, c := range append([]string{CommandSet, CommandRelease}, Commands(w)...) {
				ended++
				if err := Decide(d, Request{Command: c}); !errors.Is(err, ErrAlreadyDone) {
					t.Errorf("%s after a done %s: %q answered %v, want ErrAlreadyDone", w, end, c, err)
				}
			}
		}
	}
	t.Logf("%d commands asked after a done release or abort", ended)
}

func TestACutRunCountsAsAChange(t *testing.T) {
	op := func(c, s string) Operation { return Operation{Command: c, State: s} }
	for _, x := range []struct {
		w Workflow
		c string
	}{{WorkflowCutover, "replay"}, {WorkflowBucketsRestore, "buckets restore"}, {WorkflowStreamsUpdate, "streams update"}} {
		stop := Operation{Command: x.c, State: StateStop, Outputs: map[string]string{stopLeftKey: LeftUnchanged}}
		cut := Done{Workflow: x.w, Ops: []Operation{op(CommandSet, StateIntent), op(CommandSet, StateDone),
			op(x.c, StateIntent), op(x.c, StateIntent), stop}}
		if err := Decide(cut, Request{Command: CommandRelease}); !errors.Is(err, ErrOutOfOrder) {
			t.Errorf("%s: release after a cut %q run and its rerun's unchanged stop answered %v, want ErrOutOfOrder", x.w, x.c, err)
		}
		if err := Decide(cut, Request{Command: CommandAbort}); err != nil {
			t.Errorf("%s: abort after the rerun's stop answered %v, want admitted", x.w, err)
		}
		whole := Done{Workflow: x.w, Ops: []Operation{op(CommandSet, StateIntent), op(CommandSet, StateDone), op(x.c, StateIntent), stop}}
		if err := Decide(whole, Request{Command: CommandRelease}); err != nil {
			t.Errorf("%s: release after one %q run's unchanged stop answered %v, want admitted", x.w, x.c, err)
		}
	}
}

func TestDecideRefusesInItsDocumentedOrder(t *testing.T) {
	op := func(c, s string) Operation { return Operation{Command: c, State: s} }
	set := []Operation{op(CommandSet, StateIntent), op(CommandSet, StateDone)}
	with := func(ops ...Operation) []Operation { return append(append([]Operation{}, set...), ops...) }
	for _, x := range []struct {
		name    string
		d       Done
		command string
		want    error
		names   string
	}{
		{"the hold ended, though another command's intent is pending", Done{Workflow: WorkflowCutover,
			Ops: with(op("replay", StateIntent), op(CommandRelease, StateIntent), op(CommandRelease, StateDone))}, "create-bucket", ErrAlreadyDone, "the hold has ended"},
		{"busy, though release is out of order too", Done{Workflow: WorkflowCutover, Ops: with(op("create-bucket", StateIntent))},
			CommandRelease, ErrBusy, "create-bucket"},
		{"release before completion", Done{Workflow: WorkflowCutover, Ops: with(op("replay", StateIntent), op("replay", StateDone))},
			CommandRelease, ErrOutOfOrder, "not complete"},
		{"a second hold set", Done{Workflow: WorkflowCutover, Ops: with()}, CommandSet, ErrAlreadyDone, CommandSet},
		{"before hold set's done, though the command is not admitted either", Done{Workflow: WorkflowCutover,
			Ops: []Operation{op(CommandSet, StateIntent), op(CommandSet, StateStop)}}, "buckets restore", ErrOutOfOrder, CommandSet},
		{"not admitted", Done{Workflow: WorkflowCutover, Ops: with()}, "buckets restore", ErrNotAdmitted, "cutover"},
		{"after completion, though the command is done too", Done{Workflow: WorkflowBucketsRestore,
			Ops: with(op("buckets restore", StateIntent), op("buckets restore", StateDone)), Complete: true}, "buckets restore", ErrAlreadyDone, "the record is complete"},
		{"excluded", Done{Workflow: WorkflowHubRestore, Ops: with(op(CommandProve, StateIntent), op(CommandProve, StateDone))},
			CommandAbort, ErrExcluded, CommandProve},
		{"abort with no command stopped", Done{Workflow: WorkflowCutover, Ops: with()}, CommandAbort, ErrOutOfOrder, "no command has stopped"},
		{"a required command with no done entry", Done{Workflow: WorkflowCutover, Ops: with()}, "streams census", ErrOutOfOrder, "convert"},
		{"already done", Done{Workflow: WorkflowCutover, Ops: with(op("create-bucket", StateIntent), op("create-bucket", StateDone))},
			"create-bucket", ErrAlreadyDone, "create-bucket"},
	} {
		if err := Decide(x.d, Request{Command: x.command}); !errors.Is(err, x.want) || !strings.Contains(err.Error(), x.names) {
			t.Errorf("%s: Decide(%q) answered %v, want %v naming %q", x.name, x.command, err, x.want, x.names)
		}
	}
}

func TestHubRestoreAbortFollowsAStopAfterAProve(t *testing.T) {
	op := func(c, s string) Operation { return Operation{Command: c, State: s} }
	proved := []Operation{op(CommandSet, StateIntent), op(CommandSet, StateDone), op(CommandProve, StateIntent), op(CommandProve, StateDone)}
	stopped := Done{Workflow: WorkflowHubRestore, Ops: append(append([]Operation{}, proved...), op("streams census", StateIntent),
		Operation{Command: "streams census", State: StateStop, Outputs: map[string]string{stopLeftKey: "UNKNOWN: a stream's info cannot be read"}})}
	if err := Decide(stopped, Request{Command: CommandAbort}); err != nil {
		t.Errorf("abort after a done prove and a stopped census answered %v, want admitted", err)
	}
	if err := Decide(stopped, Request{Command: CommandRelease}); !errors.Is(err, ErrOutOfOrder) {
		t.Errorf("release after a done prove and a stopped census answered %v, want ErrOutOfOrder", err)
	}
	if err := Decide(Done{Workflow: WorkflowHubRestore, Ops: proved}, Request{Command: CommandAbort}); !errors.Is(err, ErrExcluded) {
		t.Errorf("abort after a done prove and no stop answered %v, want ErrExcluded", err)
	}
	reproved := Done{Workflow: WorkflowHubRestore, Ops: append(append([]Operation{}, stopped.Ops...), op(CommandProve, StateIntent),
		op(CommandProve, StateDone))}
	if err := Decide(reproved, Request{Command: CommandAbort}); !errors.Is(err, ErrExcluded) {
		t.Errorf("abort after the census's stop and a later done prove answered %v, want ErrExcluded", err)
	}
}

func TestHubRestoreAbortReturnsAfterItsOwnStop(t *testing.T) {
	op := func(c, s string) Operation { return Operation{Command: c, State: s} }
	gone := Operation{Command: CommandAbort, State: StateStop, Outputs: map[string]string{stopLeftKey: LeftUnchanged,
		"reason": "the done prove's disk of A is gone: disk-7 answers 404"}}
	d := Done{Workflow: WorkflowHubRestore, Ops: []Operation{op(CommandSet, StateIntent), op(CommandSet, StateDone),
		op(CommandProve, StateIntent), {Command: CommandProve, State: StateDone, Outputs: map[string]string{"disk_id.A": "7"}},
		op(CommandAbort, StateIntent), gone}}
	if err := Decide(d, Request{Command: CommandProve}); err != nil {
		t.Fatalf("a new prove after abort's gone-disk stop answered %v, want admitted", err)
	}
	d.Ops = append(d.Ops, op(CommandProve, StateIntent), Operation{Command: CommandProve, State: StateDone, Outputs: map[string]string{"disk_id.A": "9"}})
	if p, ok := Proven(d); !ok || p.DiskIDs["A"] != "9" {
		t.Fatalf("after the new prove Proven answers %v, %v; want the new epoch's disk 9", p.DiskIDs, ok)
	}
	if err := Decide(d, Request{Command: CommandAbort}); err != nil {
		t.Errorf("abort after its own stop and the new prove answered %v, want admitted", err)
	}
}

// A complete record is release's to end, in every workflow, until the hub refuses that release.
func TestAbortOfACompleteRecordFollowsReleasesStop(t *testing.T) {
	op := func(c, s string) Operation { return Operation{Command: c, State: s} }
	for _, w := range workflows() {
		var final string
		for _, c := range Commands(w) {
			if Final(w, c) && c != CommandAbort {
				final = c
			}
		}
		complete := append(admittedOps(w, final), op(final, StateIntent), op(final, StateDone))
		abort := func(more ...Operation) error {
			return Decide(Done{Workflow: w, Complete: true, Ops: append(append([]Operation{}, complete...), more...)}, Request{Command: CommandAbort})
		}
		intent, stop := op(CommandRelease, StateIntent), op(CommandRelease, StateStop)
		if err := abort(); !errors.Is(err, ErrAlreadyDone) || !strings.Contains(err.Error(), "the record is complete") {
			t.Errorf("%s: abort of a complete record answered %v, want ErrAlreadyDone", w, err)
		}
		if err := abort(intent); !errors.Is(err, ErrBusy) {
			t.Errorf("%s: abort with release's intent pending answered %v, want ErrBusy", w, err)
		}
		if err := abort(intent, stop); err != nil {
			t.Errorf("%s: abort after release's stop answered %v, want admitted", w, err)
		}
		if err := abort(intent, stop, op(CommandAbort, StateIntent), op(CommandAbort, StateStop)); err != nil {
			t.Errorf("%s: abort after release's stop and its own answered %v, want admitted", w, err)
		}
		if err := abort(intent, stop, op(final, StateIntent), op(final, StateDone)); !errors.Is(err, ErrAlreadyDone) {
			t.Errorf("%s: abort of a record completed again after release's stop answered %v, want ErrAlreadyDone", w, err)
		}
	}
}

func TestExpectedAbsentIsWhatEveryHoldSetRecordedLessWhatTheHoldMade(t *testing.T) {
	d := Done{Workflow: WorkflowStreamsUpdate, Ops: []Operation{
		{Command: CommandSet, State: StateIntent, Inputs: ExpectedAbsentInputs([]string{"KV_b", "KV_a"})},
		{Command: CommandSet, State: StateStop},
		{Command: CommandSet, State: StateIntent, Inputs: ExpectedAbsentInputs([]string{"KV_a", "KV_b", "KV_lost_since"})},
		{Command: CommandSet, State: StateDone},
	}}
	if got := ExpectedAbsent(d); !slices.Equal(got, []string{"KV_a", "KV_b"}) {
		t.Errorf("ExpectedAbsent answered %q, want KV_a and KV_b, which both sets recorded", got)
	}
	d.Ops = append(d.Ops, Operation{Command: "streams update", State: StateDone, Outputs: MadeOutputs(d, []string{"KV_a", "KV_c"})})
	if got := ExpectedAbsent(d); !slices.Equal(got, []string{"KV_b"}) {
		t.Errorf("ExpectedAbsent answered %q after the update made KV_a, want KV_b alone", got)
	}
	if got := d.Ops[len(d.Ops)-1].Outputs; !maps.Equal(got, map[string]string{"made.KV_a": "true"}) {
		t.Errorf("the update's done entry records %v, want the excepted KV_a alone", got)
	}
	if got := ExpectedAbsent(Done{Workflow: WorkflowStreamsUpdate}); got != nil {
		t.Errorf("ExpectedAbsent of a hold with no hold set answered %q, want none", got)
	}
}

func TestAStoreThatOneHoldSetReadIsExceptedNoMore(t *testing.T) {
	set := func(absent ...string) Operation {
		return Operation{Command: CommandSet, State: StateIntent, Inputs: ExpectedAbsentInputs(absent)}
	}
	stop := Operation{Command: CommandSet, State: StateStop}
	d := Done{Workflow: WorkflowStreamsUpdate, Ops: []Operation{set("KV_a", "KV_b"), stop, set("KV_b"), stop, set("KV_a", "KV_b"), {Command: CommandSet, State: StateDone}}}
	if got := ExpectedAbsent(d); !slices.Equal(got, []string{"KV_b"}) {
		t.Errorf("ExpectedAbsent answered %q after the second run read KV_a and stopped, want KV_b alone", got)
	}
}
