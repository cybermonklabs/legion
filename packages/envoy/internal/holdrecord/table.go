package holdrecord

import "slices"

type rules struct {
	ProveEpochs            bool
	PlainReprove           bool
	AfterCompleteStrict    bool
	SelRecFinalRepeatable  bool
	RestoreKeyInTable      bool
	Serialize              bool
	StopEntries            bool
	SetCommand             bool
	ConvertStoppable       bool
	WayOut                 bool
	EveryCommandStoppable  bool
	EndIsFinal             bool
	BackupCommand          bool
	HubAbortAfterStop      bool
	AbortAfterOwnStop      bool
	ReleasedPrepareAbort   bool
	ReleasedNoJournalAbort bool
	StreamsLower           bool
	HeldDelete             bool
}

var currentRules = rules{ProveEpochs: true, AfterCompleteStrict: true, SelRecFinalRepeatable: true, RestoreKeyInTable: true,
	Serialize: true, StopEntries: true, SetCommand: true, ConvertStoppable: true, WayOut: true, EveryCommandStoppable: true,
	EndIsFinal: true, BackupCommand: true, HubAbortAfterStop: true, AbortAfterOwnStop: true, ReleasedPrepareAbort: true,
	ReleasedNoJournalAbort: true, StreamsLower: true, HeldDelete: true}

var current = tableFor(currentRules)

const commandBackup = "buckets backup"

const commandBarrierCapture = "streams update --barrier-capture"

const commandHeldDelete = "store held-delete"

const commandStreamsLower = "streams lower"

type entry struct {
	name              string
	requires          []string
	excludes          []string
	final             bool
	repeatable        bool
	stoppable         bool
	epochal           bool
	skipsSet          bool
	needsStop         bool
	stopLiftsExcludes bool
	ownStopLifts      bool
}

func (e entry) excludesLifted(d Done, c string) bool {
	return e.stopLiftsExcludes && (stoppedSinceProve(d) || (e.ownStopLifts && (latestIsStop(d.Ops, c) || slices.Contains(pending(d), c))))
}

type table struct {
	rows  map[Workflow][]entry
	Rules rules
}

func tableFor(r rules) table {
	stop := r.StopEntries
	cut := []entry{{name: "create-bucket"}, {name: "replay", repeatable: true}, {name: "convert", stoppable: stop && r.ConvertStoppable},
		{name: "streams census", requires: []string{"convert"}, final: true}}
	rb := []entry{{name: "restore --prepare"}}
	if r.RestoreKeyInTable {
		rb = append(rb, entry{name: "restore --key", requires: []string{"restore --prepare"}, repeatable: true})
	}
	rb = append(rb, entry{name: "restore --finish", requires: []string{"restore --prepare"}, final: true, stoppable: stop})
	sr := []entry{{name: "create-bucket --after-loss", final: true},
		{name: "replay", requires: []string{"create-bucket --after-loss"}, repeatable: true},
		{name: "replay --final", requires: []string{"create-bucket --after-loss"}, final: true, repeatable: r.SelRecFinalRepeatable}}
	prove := entry{name: CommandProve, repeatable: r.PlainReprove || r.ProveEpochs, stoppable: stop}
	var hub []entry
	if r.SetCommand {
		hub = []entry{prove}
	} else {
		prove.requires = []string{"snapshot restore"}
		hub = []entry{{name: "snapshot restore"}, prove}
	}
	hub = append(hub,
		entry{name: "streams census", requires: []string{CommandProve}, final: true, epochal: r.ProveEpochs, repeatable: r.ProveEpochs,
			stoppable: stop},
		entry{name: CommandAbort, excludes: []string{CommandProve}, final: true, stoppable: stop, skipsSet: true,
			stopLiftsExcludes: r.HubAbortAfterStop, ownStopLifts: r.AbortAfterOwnStop})
	buckets := func(name string) []entry { return []entry{{name: name, final: true, stoppable: stop && r.WayOut}} }
	recreate, restore := buckets("buckets recreate"), buckets("buckets restore")
	if r.BackupCommand {
		backup := entry{name: commandBackup, repeatable: true, stoppable: stop && r.WayOut}
		recreate[0].requires = []string{commandBackup}
		recreate = append([]entry{backup}, recreate...)
		restore = append([]entry{backup}, restore...)
	}
	update := []entry{{name: "streams update", final: true}}
	if r.StreamsLower {
		update = append([]entry{{name: commandBarrierCapture, repeatable: true}, {name: commandStreamsLower, requires: []string{commandBarrierCapture}}}, update...)
	}
	rows := map[Workflow][]entry{
		WorkflowCutover:           cut,
		WorkflowRollback:          rb,
		WorkflowSelectionRecovery: sr,
		WorkflowBucketsRecreate:   recreate,
		WorkflowBucketsRestore:    restore,
		WorkflowStreamsUpdate:     update,
		WorkflowStreamsCensus:     {{name: "streams census", final: true}},
		WorkflowHubRestore:        hub,
		WorkflowMeasure:           {{name: CommandMeasure, final: true, skipsSet: true}},
	}
	if r.HeldDelete {
		rows[WorkflowHeldDelete] = []entry{{name: commandHeldDelete, final: true}}
	}
	if r.WayOut {
		for w := range rows {
			if w != WorkflowHubRestore {
				rows[w] = append(rows[w], entry{name: CommandAbort, final: true, stoppable: stop, skipsSet: true, needsStop: true})
			}
		}
	}
	if r.EveryCommandStoppable {
		for _, entries := range rows {
			for i := range entries {
				entries[i].stoppable = stop
			}
		}
	}
	return table{Rules: r, rows: rows}
}

func (t table) row(w Workflow, c string) (entry, bool) {
	for _, e := range t.rows[w] {
		if e.name == c {
			return e, true
		}
	}
	return entry{}, false
}

func (t table) Commands(w Workflow) []string {
	var out []string
	for _, e := range t.rows[w] {
		out = append(out, e.name)
	}
	return out
}

func (t table) Admits(w Workflow, c string) bool {
	if c == CommandSet {
		return t.Rules.SetCommand && w != WorkflowMeasure
	}
	_, ok := t.row(w, c)
	return ok
}

func (t table) Final(w Workflow, c string) bool { e, _ := t.row(w, c); return e.final }

func (t table) Requires(w Workflow, c string) []string { e, _ := t.row(w, c); return e.requires }

func (t table) Excludes(w Workflow, c string) []string { e, _ := t.row(w, c); return e.excludes }

func (t table) Repeatable(w Workflow, c string) bool { e, _ := t.row(w, c); return e.repeatable }

func (t table) Stoppable(w Workflow, c string) bool {
	switch c {
	case CommandRelease:
		return t.Rules.StopEntries
	case CommandSet:
		return t.Rules.SetCommand && t.Rules.StopEntries
	}
	e, _ := t.row(w, c)
	return e.stoppable
}

func (t table) Epochal(w Workflow, c string) bool { e, _ := t.row(w, c); return e.epochal }

type modelRequest struct {
	Request
	Plain bool
}

func (t table) Decide(d Done, req modelRequest) error {
	w, c := d.Workflow, req.Command
	if req.RowReleased {
		switch {
		case c != CommandAbort:
		case d.Workflow == "":
			if t.Rules.ReleasedNoJournalAbort {
				return nil
			}
		case t.Rules.ReleasedPrepareAbort && inPrepare(d):
			return nil
		}
		return wrap(ErrNotHeld, "the row is released: only hold abort is admitted on it, and only while the journal shows prepare or there is none")
	}
	if t.Rules.EndIsFinal {
		for _, end := range []string{CommandRelease, CommandAbort} {
			if hasDone(d.Ops, end) {
				return wrap(ErrAlreadyDone, "the hold has ended: "+end+" is done")
			}
		}
	}
	if t.Rules.Serialize {
		for _, p := range pending(d) {
			if p != c {
				return wrap(ErrBusy, p)
			}
		}
	}
	if c == CommandRelease {
		if d.Complete || t.unchanged(d.Ops) {
			return nil
		}
		return wrap(ErrOutOfOrder, "the record is not complete")
	}
	if t.Rules.SetCommand {
		if c == CommandSet {
			if w == WorkflowMeasure {
				return wrap(ErrNotAdmitted, "a measure hold stays in prepare, where no writer is refused")
			}
			if hasDone(d.Ops, CommandSet) {
				return wrap(ErrAlreadyDone, CommandSet)
			}
			return nil
		}
		if e, ok := t.row(w, c); !(ok && e.skipsSet) && !hasDone(d.Ops, CommandSet) {
			return wrap(ErrOutOfOrder, CommandSet)
		}
	}
	e, ok := t.row(w, c)
	if !ok {
		return wrap(ErrNotAdmitted, string(w))
	}
	if d.Complete && t.Rules.AfterCompleteStrict && !t.afterComplete(d, req) {
		return wrap(ErrAlreadyDone, "the record is complete")
	}
	if !e.excludesLifted(d, c) {
		for _, x := range e.excludes {
			if hasDone(d.Ops, x) {
				return wrap(ErrExcluded, x)
			}
		}
	}
	if e.needsStop && !anyStopped(d.Ops) && !slices.Contains(pending(d), c) {
		return wrap(ErrOutOfOrder, "no command has stopped")
	}
	for _, q := range e.requires {
		if e.epochal && q == CommandProve {
			continue
		}
		ops := d.Ops
		if e.epochal {
			_, ents, ok := Epoch(d)
			if !ok {
				return wrap(ErrOutOfOrder, CommandProve)
			}
			ops = ents
		}
		if !hasDone(ops, q) {
			return wrap(ErrOutOfOrder, q)
		}
	}
	if w == WorkflowHubRestore && c == CommandProve {
		return t.decideProve(d, req)
	}
	if e.epochal {
		_, ents, ok := Epoch(d)
		if !ok {
			return wrap(ErrOutOfOrder, CommandProve)
		}
		if hasDone(ents, c) {
			return wrap(ErrAlreadyDone, "in this epoch")
		}
		return nil
	}
	if hasDone(d.Ops, c) && !e.repeatable {
		return wrap(ErrAlreadyDone, c)
	}
	return nil
}

func inPrepare(d Done) bool {
	for _, o := range d.Ops {
		if o.Command != CommandMeasure && (o.State == StateDone || (o.Command != CommandSet && o.Command != CommandAbort)) {
			return false
		}
	}
	return true
}

func (t table) unchanged(ops []Operation) bool {
	latest := map[string]Operation{}
	for _, o := range ops {
		if o.Command == CommandRelease || (t.Rules.SetCommand && o.Command == CommandSet) {
			continue
		}
		if !t.Rules.WayOut || o.State == StateDone || (o.State == StateStop && stopLeft(o) != LeftUnchanged) {
			return false
		}
		if o.State == StateIntent && cutRun(ops, o.Command) {
			return false
		}
		latest[o.Command] = o
	}
	for _, o := range latest {
		if o.State != StateStop {
			return false
		}
	}
	return true
}

func (t table) decideProve(d Done, req modelRequest) error {
	_, proved := Proven(d)
	switch {
	case req.Plain && (!proved || !t.Rules.PlainReprove):
		return wrap(ErrNotAdmitted, "a prove that names no restored target")
	case req.Plain:
		if d.Complete {
			return wrap(ErrAlreadyDone, "a plain prove after completion")
		}
		return nil
	case !proved:
		return nil
	case !t.Rules.ProveEpochs:
		return wrap(ErrAlreadyDone, "a prove after a done prove")
	case d.Complete && !req.DisksMoved:
		return wrap(ErrAlreadyDone, "the record is complete and no disk moved")
	}
	return nil
}

func (t table) afterComplete(d Done, req modelRequest) bool {
	switch {
	case d.Workflow == WorkflowSelectionRecovery && (req.Command == "replay" || req.Command == "replay --final"):
		return true
	case d.Workflow == WorkflowHubRestore && req.Command == CommandProve && !req.Plain && req.DisksMoved && t.Rules.ProveEpochs:
		return true
	}
	return false
}
