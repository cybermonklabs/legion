package holdrecord

import (
	"fmt"
	"iter"
	"math/bits"
	"sort"
	"strconv"
	"strings"
)

type modelCmd uint8

const (
	noCmd modelCmd = iota
	cmdBackup
	cmdBucketsCreate
	cmdBucketsRecreate
	cmdBucketsRestore
	cmdConvert
	cmdCreateBucket
	cmdCreateBucketAfterLoss
	cmdAbort
	cmdAbortPrepare
	cmdAbortReleased
	cmdAbortNoJournal
	cmdProve
	cmdRelease
	cmdSet
	cmdReplay
	cmdReplayFinal
	cmdRestoreFinish
	cmdRestoreKey
	cmdRestorePrepare
	cmdSnapRestore
	cmdCensus
	cmdStreamsUpdate
	numCmds
)

const _ = 32 - numCmds

var cmdNames = [numCmds]string{
	cmdBackup:                commandBackup,
	cmdBucketsCreate:         "buckets create",
	cmdBucketsRecreate:       "buckets recreate",
	cmdBucketsRestore:        "buckets restore",
	cmdConvert:               "convert",
	cmdCreateBucket:          "create-bucket",
	cmdCreateBucketAfterLoss: "create-bucket --after-loss",
	cmdAbort:                 CommandAbort,
	cmdAbortPrepare:          "hold abort (prepare)",
	cmdAbortReleased:         "hold abort (released)",
	cmdAbortNoJournal:        "hold abort (released, no journal)",
	cmdProve:                 CommandProve,
	cmdRelease:               CommandRelease,
	cmdSet:                   CommandSet,
	cmdReplay:                "replay",
	cmdReplayFinal:           "replay --final",
	cmdRestoreFinish:         "restore --finish",
	cmdRestoreKey:            "restore --key",
	cmdRestorePrepare:        "restore --prepare",
	cmdSnapRestore:           "snapshot restore",
	cmdCensus:                "streams census",
	cmdStreamsUpdate:         "streams update",
}

var cmdByName = map[string]modelCmd{}

func init() {
	if !sort.StringsAreSorted(cmdNames[:]) {
		panic("holdmodel: cmdNames is not in its names' sorted order, which a set's order and slotLess rely on")
	}
	for c, name := range cmdNames {
		cmdByName[name] = modelCmd(c)
	}
}

func (c modelCmd) String() string { return cmdNames[c] }

type modelCmds uint32

func (s modelCmds) has(c modelCmd) bool          { return s&(1<<c) != 0 }
func (s modelCmds) with(c modelCmd) modelCmds    { return s | 1<<c }
func (s modelCmds) without(c modelCmd) modelCmds { return s &^ (1 << c) }

func (s modelCmds) all() iter.Seq[modelCmd] {
	return func(yield func(modelCmd) bool) {
		for t := s; t != 0; t &= t - 1 {
			if !yield(modelCmd(bits.TrailingZeros32(uint32(t)))) {
				return
			}
		}
	}
}

// String is the set's names in order, joined by "|".
func (s modelCmds) String() string {
	var names []string
	for c := range s.all() {
		names = append(names, c.String())
	}
	return strings.Join(names, "|")
}

type modelDisk struct {
	ID   int8
	Snap byte
}

type modelSlot struct {
	Cmd     modelCmd
	Set     int8
	Step    int8
	Gen     int8
	Base    [2]modelDisk
	Named   [2]int8
	Checked [2]int8
}

type modelJournal struct {
	Rec        bool
	Ever       modelCmds
	Since      modelCmds
	Last       modelCmd
	Proved     bool
	Proven     [2]int8
	ProvenSet  int8
	Intent     modelCmds
	Complete   bool
	StopLatest modelCmds
	StopBefore modelCmds
	Left       byte
	Step1      [2]modelDisk
}

type modelState struct {
	modelJournal
	Row        byte
	HoldGen    int8
	RowGen     int8
	Unresolved bool
	NoStart    bool
	Doomed     modelCmd
	Wrote      modelCmds
	DoomedOn   [2]modelDisk
	Lost       int8
	Losts      int8
	GoneStop   bool
	Cur        [2]modelDisk
	Restores   int8
	Crashes    int8
	NextID     int8
	PrepLost   byte
	Slots      [2]modelSlot
}

func slotLess(a, b modelSlot) bool {
	if (a.Cmd == noCmd) != (b.Cmd == noCmd) {
		return b.Cmd == noCmd
	}
	if a.Cmd != b.Cmd {
		return a.Cmd < b.Cmd
	}
	if a.Set != b.Set {
		return a.Set < b.Set
	}
	if a.Step != b.Step {
		return a.Step < b.Step
	}
	if a.Gen != b.Gen {
		return a.Gen < b.Gen
	}
	if a.Base != b.Base {
		return fmt.Sprint(a.Base) < fmt.Sprint(b.Base)
	}
	if a.Named != b.Named {
		return fmt.Sprint(a.Named) < fmt.Sprint(b.Named)
	}
	if a.Checked != b.Checked {
		return fmt.Sprint(a.Checked) < fmt.Sprint(b.Checked)
	}
	return false
}

func canon(s modelState) modelState {
	if slotLess(s.Slots[1], s.Slots[0]) {
		s.Slots[0], s.Slots[1] = s.Slots[1], s.Slots[0]
	}
	return s
}

type modelScenario struct {
	Name       string
	W          Workflow
	Ops        []modelOp
	Init       []modelState
	Hub        bool
	Slots      int
	Fail       bool
	OwnRunOnly bool
}

type modelOp struct {
	cmd modelCmd
	set int8
}

var targets = []string{"A", "B"}

var proveLabels = func() []string {
	out := make([]string, 1<<len(targets))
	out[0] = "hold prove (plain)"
	for set := 1; set < len(out); set++ {
		var ts []string
		for t, n := range targets {
			if set&(1<<t) != 0 {
				ts = append(ts, n)
			}
		}
		out[set] = "hold prove --restored " + strings.Join(ts, ",")
	}
	return out
}()

func (o modelOp) label() string {
	if o.cmd != cmdProve {
		return o.cmd.String()
	}
	return proveLabels[o.set]
}

func operatorCmd(c modelCmd) modelCmd {
	if c == cmdAbortPrepare || c == cmdAbortReleased || c == cmdAbortNoJournal {
		return cmdAbort
	}
	return c
}

func scenarios(r modelRules, fail, ownRunOnly bool) []modelScenario {
	slots, hubSlots := 2, 2
	if oneHubProcess[r.Name] {
		hubSlots = 1
	}
	prep := modelState{Row: 'P'}
	ops := func(cs ...modelCmd) []modelOp {
		var out []modelOp
		for _, c := range cs {
			out = append(out, modelOp{cmd: c})
		}
		return append(out, modelOp{cmd: cmdAbort}, modelOp{cmd: cmdRelease})
	}
	recreate, restore := ops(cmdBucketsRecreate), ops(cmdBucketsRestore)
	if r.BackupCommand {
		recreate, restore = ops(cmdBackup, cmdBucketsRecreate), ops(cmdBackup, cmdBucketsRestore)
	}
	out := []modelScenario{
		{Name: "cutover", W: WorkflowCutover, Slots: slots, Init: []modelState{prep, {Row: 'P', NoStart: true}},
			Ops: ops(cmdCreateBucket, cmdReplay, cmdConvert, cmdCensus)},
		{Name: "rollback", W: WorkflowRollback, Slots: slots, Init: []modelState{prep, {Row: 'P', Unresolved: true}},
			Ops: ops(cmdRestorePrepare, cmdRestoreKey, cmdRestoreFinish)},
		{Name: "selection-recovery", W: WorkflowSelectionRecovery, Slots: slots, Init: []modelState{prep},
			Ops: ops(cmdCreateBucketAfterLoss, cmdReplay, cmdReplayFinal)},
		{Name: "buckets-create", W: WorkflowBucketsCreate, Slots: slots, Init: []modelState{prep}, Ops: ops(cmdBucketsCreate)},
		{Name: "buckets-recreate", W: WorkflowBucketsRecreate, Slots: slots, Init: []modelState{prep}, Ops: recreate},
		{Name: "buckets-restore", W: WorkflowBucketsRestore, Slots: slots, Init: []modelState{prep}, Ops: restore},
		{Name: "streams-update", W: WorkflowStreamsUpdate, Slots: slots, Init: []modelState{prep}, Ops: ops(cmdStreamsUpdate)},
		{Name: "streams-census", W: WorkflowStreamsCensus, Slots: slots, Init: []modelState{prep}, Ops: ops(cmdCensus)},
	}
	hub := modelScenario{Name: "hub-restore", W: WorkflowHubRestore, Hub: true, Slots: hubSlots,
		Ops: []modelOp{{cmdProve, 1}, {cmdProve, 2}, {cmdProve, 3}, {cmd: cmdCensus}, {cmd: cmdAbort}, {cmd: cmdRelease}}}
	if r.PlainReprove {
		hub.Ops = append([]modelOp{{cmdProve, 0}}, hub.Ops...)
	}
	hub.Init = []modelState{{Row: 'P', Cur: [2]modelDisk{{ID: 1}, {ID: 2}}, NextID: 3}}
	out = append(out, hub)
	for i := range out {
		out[i].Fail, out[i].OwnRunOnly = fail, ownRunOnly
		if r.SetCommand {
			out[i].Ops = append([]modelOp{{cmd: cmdSet}}, out[i].Ops...)
		}
	}
	return out
}

func toDone(sc modelScenario, j modelJournal) Done {
	d := Done{Workflow: sc.W, Complete: j.Complete}
	stopsOf := func(set modelCmds) []Operation {
		var out []Operation
		for c := range set.all() {
			o := Operation{Command: c.String(), State: StateStop}
			if j.Left == 'U' {
				o.Outputs = map[string]string{stopLeftKey: LeftUnchanged}
			}
			out = append(out, o)
		}
		return out
	}
	stops, before := stopsOf(j.StopLatest), stopsOf(j.StopBefore)
	done := func(c modelCmd, out map[string]string) {
		d.Ops = append(d.Ops, Operation{Command: c.String(), State: StateDone, Outputs: out})
	}
	for c := range j.Ever.all() {
		if c == cmdProve || c == j.Last || (j.Proved && j.Since.has(c)) {
			continue
		}
		done(c, nil)
	}
	if j.Proved {
		out := map[string]string{}
		for tg, n := range targets {
			if j.ProvenSet&(1<<tg) != 0 {
				out["disk_id."+n] = itoa(j.Proven[tg])
			}
		}
		d.Ops = append(d.Ops, before...)
		done(cmdProve, out)
		for c := range j.Since.all() {
			if c != j.Last {
				done(c, nil)
			}
		}
	}
	if j.Last != noCmd && !(j.Proved && j.Last == cmdProve) {
		done(j.Last, nil)
	}
	d.Ops = append(d.Ops, stops...)
	for c := range j.Intent.all() {
		d.Ops = append(d.Ops, Operation{Command: c.String(), State: StateIntent})
	}
	if sc.Hub && j.Rec {
		d.Step1 = map[string]string{}
		for tg, n := range targets {
			if j.Step1[tg].ID != 0 {
				d.Step1["step1_disk_id."+n] = itoa(j.Step1[tg].ID)
			}
		}
	}
	return d
}

func itoa(n int8) string { return strconv.Itoa(int(n)) }

func (j modelJournal) expected(tg int) int8 {
	if j.ProvenSet&(1<<tg) != 0 {
		return j.Proven[tg]
	}
	return j.Step1[tg].ID
}

func disksMoved(r modelRules, j modelJournal, cur [2]modelDisk) bool {
	if !j.Proved {
		return false
	}
	for tg := range targets {
		if j.ProvenSet&(1<<tg) == 0 && !r.ExpectedMap {
			continue
		}
		if cur[tg].ID != j.expected(tg) {
			return true
		}
	}
	return false
}

type modelAsk struct {
	cmd                            modelCmd
	disksMoved, rowReleased, plain bool
}

func (a modelAsk) request() modelRequest {
	return modelRequest{Request: Request{Command: a.cmd.String(), DisksMoved: a.disksMoved, RowReleased: a.rowReleased},
		Plain: a.plain}
}

func request(r modelRules, s modelState, o modelOp) modelAsk {
	return modelAsk{cmd: o.cmd, disksMoved: o.cmd == cmdProve && disksMoved(r, s.modelJournal, s.Cur),
		plain: o.cmd == cmdProve && o.set == 0}
}

func a2(s modelState, c modelCmd) bool {
	for _, sl := range s.Slots {
		if sl.Cmd != noCmd && operatorCmd(sl.Cmd) == operatorCmd(c) {
			return false
		}
	}
	return true
}

func admitted(r modelRules, t modelTable, sc modelScenario, s modelState, o modelOp) bool {
	return s.Row == 'H' && a2(s, o.cmd) && t.admits(sc, s.modelJournal, request(r, s, o))
}

func otherPendingAdmitted(r modelRules, t modelTable, sc modelScenario, s modelState, final modelCmd) bool {
	for c := range s.Intent.all() {
		if c == final || c == cmdRelease {
			continue
		}
		if t.admits(sc, s.modelJournal, modelAsk{cmd: c, disksMoved: disksMoved(r, s.modelJournal, s.Cur)}) {
			return true
		}
	}
	return false
}
