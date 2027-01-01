package holdrecord

import "fmt"

type modelEdge struct {
	to     modelState
	label  string
	op     bool
	unsafe string
}

func released(r modelRules, s modelState, abort bool) string {
	switch {
	case !abort:
		return ""
	case r.HubAbortAfterStop && s.Proved:
		for tg := range targets {
			if s.Cur[tg].ID != s.expected(tg) {
				return "abort released over a disk the done prove did not prove"
			}
		}
		return ""
	case s.Cur[0].Snap != 0 || s.Cur[1].Snap != 0:
		return "abort released over a restored disk"
	}
	return ""
}

const (
	setRead int8 = 1 + iota
	setPre
	setIntent
	setMove
	setRestore
	setAge
	setSteps
)

func runs(sl modelSlot) bool {
	switch sl.Cmd {
	case noCmd, cmdAbortPrepare, cmdAbortNoJournal:
		return false
	case cmdSet:
		return sl.Step >= setRestore
	}
	return sl.Step >= 1
}

func running(s modelState) int {
	n := 0
	for _, sl := range s.Slots {
		if runs(sl) {
			n++
		}
	}
	return n
}

func othersRunning(s modelState, k int) bool {
	for j, sl := range s.Slots {
		if j != k && runs(sl) {
			return true
		}
	}
	return false
}

func idle(s modelState, k int) modelState { s.Slots[k] = modelSlot{}; return s }

func next(r modelRules, t modelTable, sc modelScenario, s modelState, bound int, out []modelEdge) []modelEdge {
	for k := range sc.Slots {
		sl := s.Slots[k]
		if sl.Cmd == noCmd {
			switch s.Row {
			case 'P':
				if a2(s, cmdSet) && (!r.SetCommand || !s.Rec || t.admits(sc, s.modelJournal, modelAsk{cmd: cmdSet})) {
					ns := s
					ns.Slots[k] = modelSlot{Cmd: cmdSet, Step: setRead}
					out = append(out, modelEdge{to: ns, label: "hold set: started", op: true})
				}
				if a2(s, cmdAbortPrepare) {
					ns := s
					ns.Slots[k] = modelSlot{Cmd: cmdAbortPrepare, Step: 1}
					out = append(out, modelEdge{to: ns, label: "hold abort from prepare: started", op: true})
				}
			case 'H':
				for _, o := range sc.Ops {
					if !admitted(r, t, sc, s, o) {
						continue
					}
					out = append(out, admit(r, sc, s, k, o))
				}
			case 'R':
				if s.PrepLost == 'O' && a2(s, cmdAbortReleased) &&
					t.admits(sc, s.modelJournal, modelAsk{cmd: cmdAbort, rowReleased: true}) {
					ns := writeIntent(s, cmdAbort)
					ns.Slots[k] = modelSlot{Cmd: cmdAbortReleased, Step: 1}
					out = append(out, modelEdge{to: ns, label: cmdAbortReleased.String() + ": admitted, intent written", op: true})
				}
				if s.PrepLost == 'N' && a2(s, cmdAbortNoJournal) &&
					t.decide(Done{}, modelRequest{Request: Request{Command: CommandAbort, RowReleased: true}}) == nil {
					ns := s
					ns.Slots[k] = modelSlot{Cmd: cmdAbortNoJournal, Step: 1}
					out = append(out, modelEdge{to: ns, label: cmdAbortNoJournal.String() + ": started", op: true})
				}
			}
			continue
		}
		out = append(out, steps(r, t, sc, s, k)...)
		if int(s.Crashes) < bound {
			cs := idle(s, k)
			cs.Crashes++
			out = append(out, modelEdge{to: cs, label: "crash in " + modelOp{sl.Cmd, sl.Set}.label()})
		}
	}
	if s.Row == 'H' && s.RowGen < 1 {
		ns := s
		ns.RowGen++
		out = append(out, modelEdge{to: ns, label: "outside: the row is lost and restored held at a new gen"})
	}
	if r.PrepareRowLoss && s.Row == 'P' && s.RowGen < 1 {
		ns := s
		ns.Row, ns.RowGen, ns.PrepLost = 'R', s.RowGen+1, 'N'
		if s.Rec {
			ns.PrepLost = 'O'
		}
		out = append(out, modelEdge{to: ns, label: "outside: the row is lost in prepare and restored released at a new gen"})
	}
	if sc.Hub && s.Row == 'H' {
		window := false
		for _, sl := range s.Slots {
			if (sl.Cmd == cmdAbort && sl.Step >= 2) || (sl.Cmd == cmdRelease && sl.Step == 2) {
				window = true
			}
		}
		if int(s.Restores) < bound && !window {
			for tg, n := range targets {
				for _, snap := range []byte{'H', 'F'} {
					ns := s
					ns.Cur[tg] = modelDisk{ID: s.NextID, Snap: snap}
					ns.NextID++
					ns.Restores++
					from := map[byte]string{'H': "the hold's snapshot", 'F': "another snapshot"}[snap]
					out = append(out, modelEdge{to: ns, label: fmt.Sprintf("outside: a restore lands on %s from %s", n, from)})
				}
			}
		}
		if sc.Fail && s.Doomed != noCmd && r.HubAbortAfterStop && r.RestoreBack && s.Proved && !window {
			for tg, n := range targets {
				if want := s.expected(tg); s.Cur[tg].ID != want && s.Lost&(1<<tg) == 0 {
					ns := s
					ns.Cur[tg] = modelDisk{ID: want, Snap: 'H'}
					if s.ProvenSet&(1<<tg) == 0 {
						ns.Cur[tg] = s.Step1[tg]
					}
					out = append(out, modelEdge{to: ns, label: "operator: restores " + n + " back onto the done prove's disk", op: true})
				}
			}
		}
		if sc.Fail && s.Proved && (s.Doomed == cmdProve || s.Doomed == cmdCensus) && s.Losts < 1 && !window {
			for tg, n := range targets {
				if s.ProvenSet&(1<<tg) != 0 && s.Lost&(1<<tg) == 0 && s.Cur[tg].ID != s.Proven[tg] {
					ns := s
					ns.Lost, ns.Losts = s.Lost|1<<tg, s.Losts+1
					out = append(out, modelEdge{to: ns, label: "outside: the done prove's disk of " + n + " is lost"})
				}
			}
		}
		if r.DiskGoneRestore && s.GoneStop && !window {
			for tg, n := range targets {
				if s.Lost&(1<<tg) != 0 && s.Cur[tg].ID != anotherDisk+int8(tg) {
					ns := s
					ns.Cur[tg] = modelDisk{ID: anotherDisk + int8(tg), Snap: 'F'}
					ns.GoneStop = false
					out = append(out, modelEdge{to: ns, label: "operator: restores " + n + " onto another disk", op: true})
				}
			}
		}
	}
	return out
}

const anotherDisk = 90

func admit(r modelRules, sc modelScenario, s modelState, k int, o modelOp) modelEdge {
	ns := s
	ns.Slots[k] = modelSlot{Cmd: o.cmd, Set: o.set, Gen: s.RowGen}
	if sc.Hub {
		if r.Step1Recorded {
			ns.Slots[k].Base = s.Step1
		} else {
			ns.Slots[k].Base = s.Cur
		}
		for tg := range targets {
			if o.set&(1<<tg) != 0 {
				ns.Slots[k].Named[tg] = s.Cur[tg].ID
			}
		}
	}
	first := int8(1)
	if o.cmd == cmdSet {
		first = setSteps
	}
	lock := o.cmd != cmdRelease || r.Serialize
	switch {
	case !lock:
		ns.Slots[k].Step = first
		return modelEdge{to: ns, label: o.label() + ": checked", op: true}
	case r.AtomicAdmit:
		ns = writeIntent(ns, o.cmd)
		ns.Slots[k].Step = first
		return modelEdge{to: ns, label: o.label() + ": admitted, intent written", op: true}
	}
	return modelEdge{to: ns, label: o.label() + ": admitted", op: true}
}

func writeIntent(s modelState, c modelCmd) modelState {
	s.Intent = s.Intent.with(c)
	s.StopLatest, s.StopBefore = s.StopLatest.without(c), s.StopBefore.without(c)
	if c != cmdRelease && c != cmdAbort {
		s.Complete = false
	}
	return s
}

func finish(t modelTable, sc modelScenario, s modelState, k int) modelState {
	sl := s.Slots[k]
	c := sl.Cmd
	s.Ever, s.Last = s.Ever.with(c), c
	if c == cmdProve {
		if sl.Set != 0 {
			s.ProvenSet = sl.Set
		}
		s.Proved, s.Since = true, 0
		s.Lost, s.GoneStop = 0, false
		s.StopBefore |= s.StopLatest
		s.StopLatest = 0
		for tg := range targets {
			s.Proven[tg] = 0
			if s.ProvenSet&(1<<tg) != 0 {
				s.Proven[tg] = sl.Checked[tg]
			}
		}
	} else {
		s.Since = s.Since.with(c)
		if s.StopLatest.has(cmdRelease) {
			s.StopLatest, s.StopBefore = s.StopLatest.without(cmdRelease), s.StopBefore.with(cmdRelease)
		}
	}
	s.Intent = s.Intent.without(c)
	s.StopLatest, s.StopBefore = s.StopLatest.without(c), s.StopBefore.without(c)
	if t.final(sc.W, c.String()) {
		s.Complete, s.HoldGen = true, s.RowGen
	}
	return idle(s, k)
}

func refuse(r modelRules, t modelTable, sc modelScenario, s modelState, k int, why string, rerun bool) modelEdge {
	return refuseLeft(r, t, sc, s, k, why, rerun, 'C')
}

func refuseLeft(r modelRules, t modelTable, sc modelScenario, s modelState, k int, why string, rerun bool, left byte) modelEdge {
	c := s.Slots[k].Cmd
	ns := idle(s, k)
	if t.stoppable(sc.W, c.String()) && s.Intent.has(c) {
		ns.Intent = ns.Intent.without(c)
		if stopsRecorded(r) {
			ns.StopLatest, ns.StopBefore = ns.StopLatest.with(c), ns.StopBefore.without(c)
		}
		label := c.String() + ": " + why + ", stop entry"
		if stopsRecorded(r) && c != cmdSet && c != cmdRelease {
			if left == 'C' || ns.Left == 0 {
				ns.Left = left
			}
			switch left {
			case 'U':
				label += " left unchanged"
			case 'C':
				label += " left changed"
			}
		}
		return modelEdge{to: ns, label: label, op: true}
	}
	suffix := ""
	switch {
	case !s.Intent.has(c):
	case rerun:
		suffix = ", its intent pending for its rerun"
	case r.Serialize:
		suffix = ", its intent left pending"
	}
	return modelEdge{to: ns, label: c.String() + ": " + why + suffix, op: true}
}

func stopsRecorded(r modelRules) bool {
	return r.WayOut || r.EveryCommandStoppable || r.EndIsFinal || r.BackupCommand || r.HubAbortAfterStop || r.AbortAfterOwnStop
}

var transient = map[string]string{
	"streams move backup":        "stops, an absent stream's verified archive is missing",
	"streams move restore":       "stops, a present stream differs from its backup",
	"streams census":             "refuses, the run is not clean",
	"convert":                    "stops for K, F's info cannot be read",
	"create-bucket":              "stops as UNKNOWN, the bucket's configuration or content is not this hold's",
	"create-bucket --after-loss": "stops, the inputs or the bucket are not the selection record's",
	"restore --finish":           "refuses, a server's id is still the one restore --prepare recorded",
	commandBackup:                "stops, a bucket's snapshot cannot be read",
}

func leftBy(c modelCmd) byte {
	if c == cmdBackup {
		return 'U'
	}
	return 'C'
}

func leftOf(sc modelScenario, s modelState, c modelCmd, own byte) byte {
	if own == 'C' || (!sc.OwnRunOnly && s.Wrote.has(c)) {
		return 'C'
	}
	return 'U'
}

func setStep(r modelRules, t modelTable, sc modelScenario, s modelState, k int) []modelEdge {
	sl := s.Slots[k]
	ns := s
	to := func(step int8, label string) modelEdge {
		n := ns
		n.Slots[k].Step = step
		return modelEdge{to: n, label: label, op: true}
	}
	switch sl.Step {
	case setRead:
		if s.Rec {
			return []modelEdge{to(setPre, "hold set: its record found")}
		}
		ins := ns
		ins.Rec = true
		if sc.Hub {
			ins.Step1 = s.Cur
		}
		ins.Slots[k].Step = setPre
		out := []modelEdge{{to: ins, label: "hold set: step 1 read, record inserted", op: true}}
		if sc.Hub {
			for tg, n := range targets {
				if r.Step1Whole {
					out = append(out, refuse(r, t, sc, s, k, "target "+n+"'s disk cannot be read, UNKNOWN, refused", false))
					continue
				}
				p := ins
				p.Step1[tg] = modelDisk{}
				out = append(out, modelEdge{to: p, label: "hold set: target " + n + " unread, record inserted without it", op: true})
			}
		}
		return out
	case setPre:
		nx := setMove
		if r.SetCommand {
			nx = setIntent
		}
		return []modelEdge{refuse(r, t, sc, s, k, "the preflight refuses", false), to(nx, "hold set: the preflight passes")}
	case setIntent:
		if s.Row != 'P' || !t.admits(sc, s.modelJournal, modelAsk{cmd: cmdSet}) {
			return []modelEdge{refuse(r, t, sc, s, k, "Admit refuses", false)}
		}
		ns = writeIntent(ns, cmdSet)
		return []modelEdge{to(setMove, "hold set: admitted with the row prepare, intent written")}
	case setMove:
		if s.Row != 'P' {
			return []modelEdge{refuse(r, t, sc, s, k, "409, the row moved", false)}
		}
		ns.Row = 'H'
		if !r.SetCommand && sc.Hub {
			return []modelEdge{to(setRestore, "hold set: row moved to held")}
		}
		return []modelEdge{to(setSteps, "hold set: row moved to held")}
	case setRestore:
		if !t.admits(sc, s.modelJournal, modelAsk{cmd: cmdSnapRestore}) {
			return []modelEdge{refuse(r, t, sc, s, k, "Admit refuses snapshot restore", false)}
		}
		ns = writeIntent(ns, cmdSnapRestore)
		return []modelEdge{to(setAge, cmdSnapRestore.String()+": admitted, intent written")}
	case setAge:
		ns.Ever, ns.Last, ns.Since = ns.Ever.with(cmdSnapRestore), cmdSnapRestore, ns.Since.with(cmdSnapRestore)
		ns.Intent = ns.Intent.without(cmdSnapRestore)
		return []modelEdge{to(setSteps, cmdSnapRestore.String()+": done")}
	case setSteps:
		out := []modelEdge{refuse(r, t, sc, s, k, "a step of 2 to 6 fails", false)}
		if r.SetCommand {
			return append(out, modelEdge{to: finish(t, sc, ns, k), label: "hold set: steps 2 to 6 pass, done", op: true})
		}
		return append(out, modelEdge{to: idle(ns, k), label: "hold set: steps 2 to 6 pass, the report printed", op: true})
	}
	panic("holdmodel: no hold set step " + itoa(sl.Step))
}

func steps(r modelRules, t modelTable, sc modelScenario, s modelState, k int) []modelEdge {
	sl := s.Slots[k]
	c := sl.Cmd
	ns := s
	adv := func(ns modelState, label string) modelEdge {
		ns.Slots[k].Step++
		return modelEdge{to: ns, label: label, op: true}
	}
	if sl.Step == 0 {
		ns = writeIntent(ns, c)
		if c == cmdSet {
			ns.Slots[k].Step = setSteps
			return []modelEdge{{to: ns, label: c.String() + ": intent written", op: true}}
		}
		return []modelEdge{adv(ns, modelOp{c, sl.Set}.label()+": intent written")}
	}
	switch c {
	case cmdSet:
		return setStep(r, t, sc, s, k)
	case cmdAbortPrepare:
		if sl.Step == 1 {
			return []modelEdge{adv(ns, "hold abort from prepare: cohort deleted")}
		}
		if s.Row != 'P' {
			return []modelEdge{{to: idle(ns, k), label: "hold abort from prepare: 409, the row moved", op: true}}
		}
		m := idle(ns, k)
		m.Row = 'R'
		u := ""
		if othersRunning(m, k) {
			u = "the row is released while another command runs"
		}
		return []modelEdge{{to: m, label: "hold abort from prepare: row released", op: true, unsafe: u}}
	case cmdAbortReleased:
		if sl.Step == 1 {
			return []modelEdge{adv(ns, cmdAbortReleased.String()+": cohort deleted")}
		}
		ns.Slots[k].Cmd = cmdAbort
		m := finish(t, sc, ns, k)
		m.PrepLost = 'E'
		return []modelEdge{{to: m, label: cmdAbortReleased.String() + ": done, the journal ended", op: true}}
	case cmdAbortNoJournal:
		m := idle(ns, k)
		m.PrepLost = 'E'
		return []modelEdge{{to: m, label: cmdAbortNoJournal.String() + ": cohort deleted", op: true}}
	}
	putRow := func(ns modelState, abort bool) (modelState, string) {
		ns.Row = 'R'
		u := ""
		if sc.Hub {
			u = released(r, ns, abort)
		}
		if u == "" && othersRunning(ns, k) {
			u = "the row is released while another command runs"
		}
		return ns, u
	}
	reread := func() string {
		if sc.Hub && sl.Base != s.Step1 {
			return "a disk judged by a re-read step-1 id"
		}
		return ""
	}
	lacks := func() bool {
		return r.Step1Whole && (sl.Base[0].ID == 0 || sl.Base[1].ID == 0)
	}
	name := c.String()
	switch {
	case c == cmdRelease:
		if sl.Step == 1 && !r.CompletionSurvivesRowRestore && s.Complete && s.HoldGen != s.RowGen {
			return []modelEdge{refuse(r, t, sc, s, k, "refused, hold_gen is not the row's gen", false)}
		}
		const missing = "refused, a store is missing for good"
		if sc.Fail && sl.Step == 1 && s.Doomed == cmdRelease {
			return []modelEdge{refuse(r, t, sc, s, k, missing, false)}
		}
		var out []modelEdge
		if sc.Fail && sl.Step == 1 && s.Doomed == noCmd && s.Complete {
			ds := s
			ds.Doomed = cmdRelease
			out = append(out, refuse(r, t, sc, ds, k, missing, false))
		}
		if !sc.Hub || sl.Step == 2 {
			if sc.Hub && s.RowGen != sl.Gen {
				return []modelEdge{refuse(r, t, sc, s, k, "409 gen_mismatch, the row was restored since its read", true)}
			}
			m, u := putRow(idle(ns, k), false)
			m.Intent = m.Intent.without(c)
			if u == "" && !m.Complete && m.Wrote != 0 {
				u = releasedOverAChange
			}
			return append(out, modelEdge{to: m, label: name + ": PUT", op: true, unsafe: u})
		}
		if r.Step1Whole && (s.Step1[0].ID == 0 || s.Step1[1].ID == 0) {
			return []modelEdge{refuse(r, t, sc, s, k, "UNKNOWN, a target the step-1 map lacks", false)}
		}
		ok := s.Proved
		for tg := range targets {
			ok = ok && s.Cur[tg].ID == s.expected(tg)
		}
		if !ok {
			return []modelEdge{refuse(r, t, sc, s, k, "refused, a disk is not the expected one", false)}
		}
		ns.Slots[k].Gen = s.RowGen
		return append(out, adv(ns, name+": disks checked"))
	case !sc.Hub && c != cmdAbort:
		doomable := sc.Fail && s.Doomed == noCmd
		if sl.Step == 1 {
			if sc.Fail && s.Doomed == c {
				return []modelEdge{refuseLeft(r, t, sc, s, k, "fails again, nothing more changed", false, leftOf(sc, s, c, 'U'))}
			}
			switch {
			case c == cmdRestoreFinish && s.Unresolved:
				return []modelEdge{refuse(r, t, sc, s, k, "stops, a name has no start", false)}
			case c == cmdRestorePrepare && s.Unresolved && !r.PrepareMarksUnresolved:
				return []modelEdge{refuse(r, t, sc, s, k, "stops, a name has no start", false)}
			case c == cmdConvert && s.NoStart:
				return []modelEdge{refuse(r, t, sc, s, k, "stops, no safe start for K", false)}
			}
			switch c {
			case cmdRestoreKey:
				ns.Unresolved = false
			case cmdReplay:
				ns.NoStart = false
			}
			if sc.Fail && c != cmdBackup {
				ns.Wrote = ns.Wrote.with(c)
			}
			out := []modelEdge{adv(ns, name+": effect")}
			if why, ok := transient[name]; ok {
				out = append(out, refuseLeft(r, t, sc, s, k, why, true, leftOf(sc, s, c, leftBy(c))))
			}
			if doomable {
				ds := s
				ds.Doomed = c
				out = append(out, refuseLeft(r, t, sc, ds, k, "fails for good before any change", false, leftOf(sc, ds, c, 'U')))
			}
			return out
		}
		label := name + ": done"
		if t.final(sc.W, name) {
			label += ", complete"
		}
		out := []modelEdge{{to: finish(t, sc, ns, k), label: label, op: true}}
		if doomable {
			ds := s
			ds.Doomed = c
			out = append(out, refuseLeft(r, t, sc, ds, k, "fails for good after its change", false, leftBy(c)))
		}
		return out
	case c == cmdProve:
		if sl.Step == 1 {
			if sc.Fail && s.Doomed == c && s.Cur == s.DoomedOn {
				return []modelEdge{refuseLeft(r, t, sc, s, k, "fails again, nothing more changed", false, 'U')}
			}
			if lacks() {
				return []modelEdge{refuse(r, t, sc, s, k, "UNKNOWN, a target the step-1 map lacks", false)}
			}
			ok := true
			u := ""
			for tg := range targets {
				if sl.Set == 0 {
					ok = ok && s.Cur[tg].ID == s.expected(tg)
				} else if sl.Set&(1<<tg) != 0 {
					ok = ok && s.Cur[tg].ID == sl.Named[tg] && s.Cur[tg].ID != sl.Base[tg].ID
					if sl.Base[tg].ID == 0 {
						u = "a disk judged against a target the step-1 map lacks"
					}
				} else {
					ok = ok && s.Cur[tg].ID == sl.Base[tg].ID
				}
			}
			if u == "" {
				u = reread()
			}
			if !ok {
				e := refuse(r, t, sc, ns, k, "check fails", false)
				if u != "a disk judged against a target the step-1 map lacks" {
					e.unsafe = u
				}
				return []modelEdge{e}
			}
			ns.Slots[k].Checked = [2]int8{s.Cur[0].ID, s.Cur[1].ID}
			e := adv(ns, name+": check passes")
			e.unsafe = u
			out := []modelEdge{e}
			if sc.Fail && s.Proved && s.Doomed == noCmd {
				ds := s
				ds.Doomed, ds.DoomedOn = c, s.Cur
				out = append(out, refuseLeft(r, t, sc, ds, k, "fails for good before any change", false, 'U'))
			}
			return out
		}
		return []modelEdge{{to: finish(t, sc, ns, k), label: name + ": done", op: true}}
	case c == cmdCensus:
		if sl.Step == 1 {
			if sc.Fail && s.Doomed == c {
				return []modelEdge{refuseLeft(r, t, sc, s, k, "fails again, nothing more changed", false, leftOf(sc, s, c, 'U'))}
			}
			out := []modelEdge{adv(ns, name+": read and removals"), refuse(r, t, sc, s, k, "refuses, the run is not clean", true)}
			if sc.Fail && s.Doomed == noCmd {
				ds := s
				ds.Doomed = c
				out = append(out, refuseLeft(r, t, sc, ds, k, "fails for good before any change", false, leftOf(sc, ds, c, 'U')))
			}
			return out
		}
		out := []modelEdge{{to: finish(t, sc, ns, k), label: name + ": done, complete", op: true}}
		if sc.Fail && s.Doomed == noCmd {
			ds := s
			ds.Doomed = c
			out = append(out, refuseLeft(r, t, sc, ds, k, "fails for good after its change", false, 'C'))
		}
		return out
	case c == cmdAbort:
		moveRow := func(ns modelState) ([]modelEdge, bool) {
			if s.RowGen != sl.Gen {
				return []modelEdge{refuse(r, t, sc, s, k, "409 gen_mismatch, the row was restored since its read", true)}, true
			}
			return nil, false
		}
		switch sl.Step {
		case 1:
			if s.Complete && s.Doomed != cmdRelease {
				return []modelEdge{refuseLeft(r, t, sc, s, k, "refused, no store is missing", false, leftOf(sc, s, c, 'U'))}
			}
			if !sc.Hub {
				return []modelEdge{adv(ns, name+": nothing to check outside hub-restore")}
			}
			if lacks() {
				return []modelEdge{refuse(r, t, sc, s, k, "UNKNOWN, a target the step-1 map lacks", false)}
			}
			proved := r.HubAbortAfterStop && s.Proved
			ok := true
			for tg := range targets {
				if proved {
					ok = ok && s.Cur[tg].ID == s.expected(tg)
				} else {
					ok = ok && s.Cur[tg].ID == sl.Base[tg].ID && s.Cur[tg].Snap != 'H'
				}
			}
			if !ok {
				why := "refused, a disk is not step 1's"
				gone := ""
				if proved {
					why = "refused, a disk is not the done prove's"
					for tg, n := range targets {
						if s.Lost&(1<<tg) != 0 {
							gone = n
						}
					}
					if gone != "" {
						why = "refused, the done prove's disk of " + gone + " is gone"
					}
				}
				e := refuse(r, t, sc, s, k, why, false)
				if gone != "" {
					e.to.GoneStop = true
				}
				e.unsafe = reread()
				return []modelEdge{e}
			}
			e := adv(ns, name+": disks checked")
			e.unsafe = reread()
			return []modelEdge{e}
		case 2:
			if r.AbortMoveBeforeDone {
				if e, stop := moveRow(ns); stop {
					return e
				}
				m, u := putRow(ns, true)
				m.Slots[k].Step = 3
				return []modelEdge{{to: m, label: name + ": row released", op: true, unsafe: u}}
			}
			d := finish(t, sc, ns, k)
			d.Slots[k] = sl
			d.Slots[k].Step = 3
			return []modelEdge{{to: d, label: name + ": done, complete", op: true}}
		default:
			if r.AbortMoveBeforeDone {
				return []modelEdge{{to: finish(t, sc, ns, k), label: name + ": done, complete", op: true}}
			}
			if e, stop := moveRow(ns); stop {
				return e
			}
			m, u := putRow(idle(ns, k), true)
			return []modelEdge{{to: m, label: name + ": row released", op: true, unsafe: u}}
		}
	}
	panic("holdmodel: no steps for " + name)
}
