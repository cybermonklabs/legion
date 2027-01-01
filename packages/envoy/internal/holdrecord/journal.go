package holdrecord

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Workflow string

const (
	WorkflowCutover           Workflow = "cutover"
	WorkflowRollback          Workflow = "rollback"
	WorkflowSelectionRecovery Workflow = "selection-recovery"
	WorkflowBucketsRecreate   Workflow = "buckets-recreate"
	WorkflowBucketsRestore    Workflow = "buckets-restore"
	WorkflowStreamsUpdate     Workflow = "streams-update"
	WorkflowHubRestore        Workflow = "hub-restore"
	WorkflowStreamsCensus     Workflow = "streams-census"
)

type Operation struct {
	Command string            `json:"command"`
	State   string            `json:"state"`
	Inputs  map[string]string `json:"inputs,omitempty"`
	Outputs map[string]string `json:"outputs,omitempty"`
	Row     *RowRef           `json:"row,omitempty"`
}

type RowRef struct {
	Gen      uint64    `json:"gen"`
	SignedAt time.Time `json:"signed_at"`
}

type Done struct {
	Workflow Workflow          `json:"workflow"`
	Ops      []Operation       `json:"ops"`
	Complete bool              `json:"complete"`
	HoldGen  uint64            `json:"hold_gen"`
	Step1    map[string]string `json:"step1,omitempty"`
}

type Proof struct {
	Disks   map[string]string
	DiskIDs map[string]string
}

type Request struct {
	Command     string
	DisksMoved  bool
	RowReleased bool
}

var (
	ErrUnknown     = errors.New("holdrecord: unknown")
	ErrNotHeld     = errors.New("holdrecord: the row is not held with this hold id")
	ErrTakenOver   = errors.New("holdrecord: another run moved this hold's row")
	ErrNotAdmitted = errors.New("holdrecord: the workflow does not admit this command")
	ErrOutOfOrder  = errors.New("holdrecord: a required command has no done entry")
	ErrAlreadyDone = errors.New("holdrecord: the command is already done")
	ErrExcluded    = errors.New("holdrecord: an excluding command is done")
	ErrNoIntent    = errors.New("holdrecord: the command's latest entry is not its intent")
	ErrBusy        = errors.New("holdrecord: another command's intent is pending")
)

const CommandRelease = "hold release"

const CommandSet = "hold set"

const CommandProve = "hold prove"

const CommandAbort = "hold abort"

const LeftUnchanged = "unchanged"

const stopLeftKey = "left"

const (
	StateIntent = "intent"
	StateDone   = "done"
	StateStop   = "stop"
)

type Entry struct {
	Index int
	Operation
}

type LeftItem struct {
	Stop    int
	Command string
	Left    string
}

func (d Done) Latest(command string, states ...string) (Entry, bool) {
	return latest(d.Ops, command, states...)
}

func (e Entry) Left() ([]LeftItem, bool) {
	switch {
	case e.State == StateStop:
		return []LeftItem{{Stop: e.Index, Command: e.Command, Left: stopLeft(e.Operation)}}, true
	case e.State == StateIntent && e.Command == CommandAbort:
		var items []LeftItem
		for k, v := range e.Inputs {
			index, ok := strings.CutPrefix(k, leftInputPrefix)
			stop, err := strconv.Atoi(index)
			if !ok || err != nil {
				continue
			}
			command, left, _ := strings.Cut(v, leftInputSeparator)
			if left == leftNothing {
				left = ""
			}
			items = append(items, LeftItem{Stop: stop, Command: command, Left: left})
		}
		slices.SortFunc(items, func(a, b LeftItem) int { return a.Stop - b.Stop })
		return items, true
	default:
		return nil, false
	}
}

const (
	leftInputPrefix    = "left."
	leftInputSeparator = ": "
	leftNothing        = "nothing recorded, so counted as changed"
)

const (
	expectedAbsentPrefix = "expected_absent."
	missingStorePrefix   = "missing_store."
	madePrefix           = "made."
)

func ExpectedAbsentInputs(stores []string) map[string]string {
	return keyed(expectedAbsentPrefix, stores)
}

func MissingStoreInputs(stores []string) map[string]string { return keyed(missingStorePrefix, stores) }

// MadeOutputs records each store that the hold excepts as absent (ExpectedAbsent) and that present,
// what a command of the hold read last, holds: the exception of that store ends there.
func MadeOutputs(d Done, present []string) map[string]string {
	return keyed(madePrefix, slices.DeleteFunc(ExpectedAbsent(d), func(store string) bool { return !slices.Contains(present, store) }))
}

func keyed(prefix string, stores []string) map[string]string {
	out := make(map[string]string, len(stores))
	for _, store := range stores {
		out[prefix+store] = "true"
	}
	return out
}

// ExpectedAbsent are the stores that every hold set of the hold recorded as absent, less each one
// that a done or stop entry of the hold records as there since. Any other store was there in the
// hold, so it is missing only if the hub lost it.
func ExpectedAbsent(d Done) []string {
	var sets []map[string]string
	for _, o := range d.Ops {
		if o.Command == CommandSet && o.State == StateIntent {
			sets = append(sets, o.Inputs)
		}
	}
	if len(sets) == 0 {
		return nil
	}
	var absent []string
	for key := range sets[0] {
		store, recorded := strings.CutPrefix(key, expectedAbsentPrefix)
		found := slices.ContainsFunc(sets, func(inputs map[string]string) bool { return inputs[key] == "" }) ||
			slices.ContainsFunc(d.Ops, func(o Operation) bool { return o.Outputs[madePrefix+store] != "" })
		if recorded && !found {
			absent = append(absent, store)
		}
	}
	slices.Sort(absent)
	return absent
}

func latest(ops []Operation, command string, states ...string) (Entry, bool) {
	for i := len(ops) - 1; i >= 0; i-- {
		if ops[i].Command == command && (len(states) == 0 || slices.Contains(states, ops[i].State)) {
			return Entry{Index: i, Operation: ops[i]}, true
		}
	}
	return Entry{}, false
}

func stopLeft(o Operation) string { return o.Outputs[stopLeftKey] }

func Commands(w Workflow) []string { return current.Commands(w) }

func Admits(w Workflow, command string) bool { return current.Admits(w, command) }

func Final(w Workflow, command string) bool { return current.Final(w, command) }

func Requires(w Workflow, command string) []string { return current.Requires(w, command) }

func Excludes(w Workflow, command string) []string { return current.Excludes(w, command) }

func Repeatable(w Workflow, command string) bool { return current.Repeatable(w, command) }

func Stoppable(w Workflow, command string) bool { return current.Stoppable(w, command) }

func Epochal(w Workflow, command string) bool { return current.Epochal(w, command) }

func Decide(d Done, req Request) error { return current.Decide(d, modelRequest{Request: req}) }

func Proven(d Done) (Proof, bool) {
	b, _, ok := Epoch(d)
	if !ok {
		return Proof{}, false
	}
	p := Proof{Disks: map[string]string{}, DiskIDs: map[string]string{}}
	for k, v := range b.Outputs {
		switch {
		case strings.HasPrefix(k, "disk_id."):
			p.DiskIDs[strings.TrimPrefix(k, "disk_id.")] = v
		case strings.HasPrefix(k, "disk."):
			p.Disks[strings.TrimPrefix(k, "disk.")] = v
		}
	}
	return p, true
}

func Step1(d Done) (map[string]string, bool) { return d.Step1, len(d.Step1) > 0 }

func Expected(d Done) (map[string]string, bool) {
	s1, ok := Step1(d)
	if !ok {
		return nil, false
	}
	out := map[string]string{}
	for k, v := range s1 {
		if t, found := strings.CutPrefix(k, "step1_disk_id."); found {
			out[t] = v
		}
	}
	if p, proved := Proven(d); proved {
		for t, id := range p.DiskIDs {
			out[t] = id
		}
	}
	return out, true
}

func Moved(d Done, read map[string]string) (bool, error) {
	want, ok := Expected(d)
	if !ok || len(want) != len(read) {
		return false, wrap(ErrUnknown, "the targets read are not the step-1 map's")
	}
	moved := false
	for t, id := range read {
		w, found := want[t]
		if !found {
			return false, wrap(ErrUnknown, "target "+t+" is not in the step-1 map")
		}
		moved = moved || w != id
	}
	return moved, nil
}

func Epoch(d Done) (Operation, []Operation, bool) {
	for i := len(d.Ops) - 1; i >= 0; i-- {
		if d.Ops[i].Command == CommandProve && d.Ops[i].State == StateDone {
			return d.Ops[i], d.Ops[i+1:], true
		}
	}
	return Operation{}, nil, false
}

func hasDone(ops []Operation, command string) bool {
	for _, o := range ops {
		if o.Command == command && o.State == StateDone {
			return true
		}
	}
	return false
}

func pending(d Done) []string {
	latest := map[string]string{}
	var order []string
	for _, o := range d.Ops {
		if _, seen := latest[o.Command]; !seen {
			order = append(order, o.Command)
		}
		latest[o.Command] = o.State
	}
	var out []string
	for _, c := range order {
		if latest[c] == StateIntent {
			out = append(out, c)
		}
	}
	return out
}

func (d Done) CutRun(command string) bool { return cutRun(d.Ops, command) }

func cutRun(ops []Operation, command string) bool {
	for i, o := range ops {
		if o.Command != command || o.State != StateIntent {
			continue
		}
		if before, ok := latest(ops[:i], command); ok && before.State == StateIntent {
			return true
		}
	}
	return false
}

func latestIsStop(ops []Operation, command string) bool {
	e, ok := latest(ops, command)
	return ok && e.State == StateStop
}

func releaseStopped(ops []Operation) bool {
	release, ok := latest(ops, CommandRelease)
	return ok && release.State == StateStop &&
		!slices.ContainsFunc(ops[release.Index:], func(o Operation) bool { return o.State == StateDone })
}

func stoppedSinceProve(d Done) bool {
	_, ents, ok := Epoch(d)
	return ok && anyStopped(ents)
}

func anyStopped(ops []Operation) bool {
	latest := map[string]string{}
	for _, o := range ops {
		latest[o.Command] = o.State
	}
	for _, state := range latest {
		if state == StateStop {
			return true
		}
	}
	return false
}

func wrap(err error, what string) error { return fmt.Errorf("%w: %s", err, what) }
