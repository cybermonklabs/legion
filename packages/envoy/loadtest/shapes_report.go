package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	shapesReportFile         = "shapes.json"
	shapesReportMarkdownFile = "SHAPES.md"
	shapeInstanceFile        = "instance.json"
	shapePriceFile           = "price.json"
	shapeNeighbourFile       = "neighbour.json"
	shapeGraphsWarmFile      = "graphs-warm.json"
	shapeRunRecordFile       = "run.json"
)

type shapeRunKind string

const (
	shapeKindFirst        shapeRunKind = "first"
	shapeKindSecond       shapeRunKind = "second"
	shapeKindControl      shapeRunKind = "control"
	shapeKindControlDelay shapeRunKind = "control-delay"
	shapeKindRerun        shapeRunKind = "rerun"
	shapeKindLadder       shapeRunKind = "ladder"
)

var shapeRunKinds = []shapeRunKind{shapeKindFirst, shapeKindSecond, shapeKindControl, shapeKindControlDelay, shapeKindRerun, shapeKindLadder}

func (k shapeRunKind) control() bool { return k == shapeKindControl || k == shapeKindControlDelay }

type shapeRunRecord struct {
	DumpSnapshot          time.Time         `json:"dump_snapshot"`
	Copy                  string            `json:"copy"`
	CloneOf               string            `json:"clone_of,omitempty"`
	Wave                  int               `json:"wave"`
	Kind                  shapeRunKind      `json:"kind"`
	Layout                string            `json:"layout"`
	ReplayStart           *time.Time        `json:"replay_start"`
	ServerCommit          string            `json:"server_commit"`
	HarnessCommit         string            `json:"harness_commit"`
	Fleet                 json.RawMessage   `json:"fleet,omitempty"`
	SQLProxy              *shapeSQLProxy    `json:"sql_proxy"`
	Warmup                *campaignWarmup   `json:"warmup,omitempty"`
	HarnessImageRef       string            `json:"harness_image_ref"`
	HarnessIdentityUnread string            `json:"harness_identity_unread,omitempty"`
	ProductionSettings    []campaignSetting `json:"production_settings"`
}

const (
	layoutA      = "A"
	layoutAPrime = "A'"
)

func (r shapeRunRecord) checkedCopy() string { return cmp.Or(r.CloneOf, r.Copy) }

func (r shapeRunRecord) versionPass() (campaignSetting, bool) {
	i := slices.IndexFunc(r.ProductionSettings, func(s campaignSetting) bool { return s.Name == tableVersionPassEnv && s.Value != "" })
	if i < 0 {
		return campaignSetting{}, false
	}
	return r.ProductionSettings[i], true
}

func (r shapeRunRecord) versionPassUnknown() string {
	pass, ok := r.versionPass()
	switch {
	case !ok:
		return fmt.Sprintf("%s's production_settings holds no value of %s, so it does not count", shapeRunRecordFile, tableVersionPassEnv)
	case r.Kind != shapeKindControl && pass.Set != nil && !*pass.Set:
		return fmt.Sprintf("its servers did not take %s=%s, so it does not count: %s", pass.Name, pass.Value, cmp.Or(pass.Why, "no reason recorded"))
	}
	return ""
}

func (r shapeRunRecord) versionPassText() string {
	pass, ok := r.versionPass()
	switch {
	case !ok:
		return "absent"
	case pass.Set == nil:
		return pass.Value + ", not confirmed"
	case !*pass.Set:
		return pass.Value + ", not taken"
	}
	return pass.Value
}

func (r shapeRunRecord) check() error {
	switch {
	case r.DumpSnapshot.IsZero():
		return fmt.Errorf("%s names no dump_snapshot, the RFC 3339 snapshot of the copy's dump", shapeRunRecordFile)
	case r.Copy == "":
		return fmt.Errorf("%s names no copy, the prepared copy's id", shapeRunRecordFile)
	case r.Wave < 1:
		return fmt.Errorf("%s's wave %d is not one of the copy's waves, numbered from 1", shapeRunRecordFile, r.Wave)
	case !slices.Contains(shapeRunKinds, r.Kind):
		return fmt.Errorf("%s's kind %q is not first, second, control, control-delay, rerun or ladder", shapeRunRecordFile, r.Kind)
	case r.Layout != layoutA && r.Layout != layoutAPrime:
		return fmt.Errorf("%s's layout %q is not %s or %s", shapeRunRecordFile, r.Layout, layoutA, layoutAPrime)
	}
	return nil
}

type shapeNextDumpRun struct {
	Shape        string       `json:"shape"`
	Kind         shapeRunKind `json:"kind"`
	Dir          string       `json:"dir"`
	DumpSnapshot time.Time    `json:"dump_snapshot"`
	WaitingSince time.Time    `json:"waiting_since"`
	Reason       string       `json:"reason"`
	HeldRuling   string       `json:"held_ruling,omitempty"`
	Steps        []string     `json:"steps,omitempty"`
}

type shapePrepared struct {
	Snapshot time.Time `json:"snapshot"`
	Instance struct {
		Name string `json:"name"`
	} `json:"instance"`
	FrozenAt time.Time `json:"frozen_at"`
}

type shapeDerive struct {
	DumpSnapshot time.Time `json:"dump_snapshot"`
	FinishedAt   time.Time `json:"finished_at"`
	DiskType     string    `json:"disk_type"`
	Shapes       []string  `json:"shapes"`
}

func (d shapeDerive) late(ready time.Time, room time.Duration) bool {
	_, end := runWindow(ready)
	return d.FinishedAt.Add(room).After(end)
}

func moveWindow(d shapeDerive, judged []judgedRun, preps []shapePrepared, planned []campaignPlan) (time.Time, time.Duration, error) {
	var ready *time.Time
	if i := slices.IndexFunc(judged, func(j judgedRun) bool {
		return slices.Contains(d.Shapes, j.arg.Name) && j.run.Record.DumpSnapshot.Equal(d.DumpSnapshot) && j.run.CopyReadyAt != nil
	}); i >= 0 {
		ready = judged[i].run.CopyReadyAt
	} else if i := slices.IndexFunc(preps, func(p shapePrepared) bool { return p.Snapshot.Equal(d.DumpSnapshot) }); i >= 0 {
		ready = &preps[i].FrozenAt
	}
	if ready == nil {
		return time.Time{}, 0, fmt.Errorf("-derived of dump %s: no run of %s records its copy_ready_at and no -prepared gives that dump's prepared copy, so nothing gives the ready time its runs' 24 hours run from",
			d.DumpSnapshot.UTC().Format(time.RFC3339), strings.Join(d.Shapes, ", "))
	}
	var room time.Duration
	for _, p := range planned {
		if !p.DumpSnapshot.Equal(d.DumpSnapshot) {
			continue
		}
		wait := 0.0
		for _, w := range p.Waves {
			for _, r := range w.Runs {
				if slices.Contains(d.Shapes, r.Name) {
					wait = max(wait, r.GraphWaitS)
				}
			}
		}
		room = max(room, time.Duration((p.CloneS+wait)*float64(time.Second)))
	}
	return *ready, room, nil
}

type shapeNextDumpRoute struct {
	Shape    string `json:"shape"`
	Route    string `json:"route"`
	DiskType string `json:"disk_type"`
	Reason   string `json:"reason"`
}

const shapeRouteRestore = "restore"

type shapeRecall struct {
	Copy          string          `json:"copy"`
	Host          string          `json:"host"`
	DumpSnapshot  time.Time       `json:"dump_snapshot"`
	Instance      string          `json:"instance"`
	ServerCommit  string          `json:"server_commit"`
	Depths        json.RawMessage `json:"depths,omitempty"`
	CommandSHA256 string          `json:"command_sha256"`
	StartedAt     time.Time       `json:"started_at"`
	EndedAt       time.Time       `json:"ended_at"`
	TookS         float64         `json:"took_s"`
	ExitStatus    *int            `json:"exit_status"`
	Outcome       string          `json:"outcome"`
	Reason        string          `json:"reason,omitempty"`
	Limit         json.RawMessage `json:"limit,omitempty"`
	ReadForms     json.RawMessage `json:"read_forms,omitempty"`
	Verdict       string          `json:"verdict,omitempty"`
	DecidedBy     string          `json:"decided_by,omitempty"`
	Fault         string          `json:"fault,omitempty"`
	Readings      json.RawMessage `json:"readings,omitempty"`
	Controls      json.RawMessage `json:"controls,omitempty"`
	OutputTail    []string        `json:"output_tail,omitempty"`
	NotReady      string          `json:"not_ready,omitempty"`
}

const (
	shapeRecallPass              = "pass"
	shapeRecallMiss              = "miss"
	shapeRecallIncompleteAtLimit = "incomplete_at_limit"
	shapeRecallNoResult          = "no_result"
	shapeRecallControlNeverFalls = "control_never_falls"
	shapeRecallInvalid           = "invalid"
	shapeRecallSetupStop         = "setup_stop"
)

var shapeRecallOutcomes = []string{shapeRecallPass, shapeRecallMiss, shapeRecallIncompleteAtLimit, shapeRecallNoResult, shapeRecallControlNeverFalls, shapeRecallInvalid}

const (
	shapeRecallFaultInput          = "campaign_input"
	shapeRecallFaultAwaitingDryRun = "awaiting_dry_run"
	shapeRecallVerdictNoProof      = "no_proof"
)

func (r shapeRecall) held() bool {
	return r.Fault != shapeRecallFaultAwaitingDryRun &&
		(r.Outcome == shapeRecallControlNeverFalls || r.Outcome == shapeRecallInvalid || r.Fault == shapeRecallFaultInput)
}

type shapeRecallArg struct{ copy, file string }

type shapeRecallArgs []shapeRecallArg

func (s *shapeRecallArgs) String() string {
	parts := make([]string, len(*s))
	for i, a := range *s {
		parts[i] = a.copy + "=" + a.file
	}
	return strings.Join(parts, ",")
}

func (s *shapeRecallArgs) Set(v string) error {
	copyName, file, ok := strings.Cut(v, "=")
	if !ok || copyName == "" || file == "" {
		return fmt.Errorf("-recall %q is not COPY=FILE", v)
	}
	*s = append(*s, shapeRecallArg{copy: copyName, file: file})
	return nil
}

type shapeHostLost struct {
	copy string
	dump time.Time
}

type shapeHostLosts []shapeHostLost

func (s *shapeHostLosts) String() string {
	parts := make([]string, len(*s))
	for i, h := range *s {
		parts[i] = recallKey(h.copy, h.dump)
	}
	return strings.Join(parts, ",")
}

func (s *shapeHostLosts) Set(v string) error {
	copyName, dump, ok := strings.Cut(v, "@")
	at, err := time.Parse(time.RFC3339, dump)
	switch {
	case !ok || copyName == "" || err != nil:
		return fmt.Errorf("-host-lost %q is not COPY@SNAPSHOT, the copy as run.json names it and its dump's RFC 3339 snapshot", v)
	case slices.ContainsFunc(*s, func(h shapeHostLost) bool { return h.copy == copyName && h.dump.Equal(at) }):
		return fmt.Errorf("-host-lost gives %s twice", v)
	}
	*s = append(*s, shapeHostLost{copy: copyName, dump: at})
	return nil
}

func readRecalls(args shapeRecallArgs, judged []judgedRun, dryRun bool) ([]shapeRecall, error) {
	recalls := []shapeRecall{}
	for _, a := range args {
		r, _, err := readStepFile[shapeRecall](a.file, "recall check", "a recall record", false)
		if err != nil {
			return nil, fmt.Errorf("-recall %s=%s: %w", a.copy, a.file, err)
		}
		if r.Instance == "" || r.ServerCommit == "" {
			return nil, fmt.Errorf("-recall %s=%s needs instance and server_commit: recall.json's fields with the server commit the check ran on", a.copy, a.file)
		}
		var hosts []judgedRun
		clone := ""
		for _, j := range judged {
			switch {
			case j.run.Instance.Name != r.Instance || j.run.Record.Kind == shapeKindControl:
			case j.run.Record.checkedCopy() == a.copy:
				hosts = append(hosts, j)
			default:
				clone = fmt.Sprintf("; a run of copy %s ran there: if %s is a clone of %s, give -clone-of %s=%s", j.run.Record.Copy, j.run.Record.Copy, a.copy, j.run.Record.Copy, a.copy)
			}
		}
		switch {
		case len(hosts) == 0:
			return nil, fmt.Errorf("-recall %s=%s: no -run of copy %s at the head's build (any kind but the base's control) ran on instance %s: give the run that hosted the check%s", a.copy, a.file, a.copy, r.Instance, clone)
		case slices.ContainsFunc(hosts, func(j judgedRun) bool { return !j.run.Record.DumpSnapshot.Equal(hosts[0].run.Record.DumpSnapshot) }):
			return nil, fmt.Errorf("-recall %s=%s: runs of copy %s on more than one dump ran on instance %s, so the check's dump is unknown", a.copy, a.file, a.copy, r.Instance)
		}
		r.Copy, r.Host, r.DumpSnapshot = a.copy, hosts[0].arg.Dir, hosts[0].run.Record.DumpSnapshot
		switch {
		case r.Outcome == shapeRecallSetupStop && !dryRun:
			return nil, fmt.Errorf("-recall %s=%s: its outcome %s comes only from a recall-part dry run (-recall-not-gating); a counted copy's check that stops at its setup ends no_result", a.copy, a.file, r.Outcome)
		case r.Outcome != shapeRecallSetupStop && !slices.Contains(shapeRecallOutcomes, r.Outcome):
			return nil, fmt.Errorf("-recall %s=%s: its outcome %q is not pass, miss, incomplete_at_limit, no_result, control_never_falls, invalid or, on a dry run, setup_stop, recall.json's outcome", a.copy, a.file, r.Outcome)
		case r.Fault != "" && r.Fault != shapeRecallFaultInput && r.Fault != shapeRecallFaultAwaitingDryRun:
			return nil, fmt.Errorf("-recall %s=%s: its fault %q is not %s or %s, the campaign's", a.copy, a.file, r.Fault, shapeRecallFaultInput, shapeRecallFaultAwaitingDryRun)
		case r.Outcome == shapeRecallPass && (r.Verdict == shapeRecallVerdictNoProof || r.Verdict == shapeRecallMiss || r.Limit != nil) && strings.TrimSpace(r.DecidedBy) == "":
			return nil, fmt.Errorf("-recall %s=%s: a pass whose verdict is no_proof or miss, or that was stopped at its limit, needs decided_by, the reference of the check owner's ruling", a.copy, a.file)
		}
		i := slices.IndexFunc(recalls, func(o shapeRecall) bool { return o.Copy == r.Copy && o.DumpSnapshot.Equal(r.DumpSnapshot) })
		switch {
		case i < 0:
			recalls = append(recalls, r)
		case r.EndedAt.Equal(recalls[i].EndedAt):
			return nil, fmt.Errorf("-recall gives two records of copy %s's check on dump %s ended at %s: which one is its check is unknown",
				r.Copy, r.DumpSnapshot.UTC().Format(time.RFC3339), r.EndedAt.UTC().Format(time.RFC3339))
		case r.EndedAt.After(recalls[i].EndedAt):
			recalls[i] = r
		}
	}
	return recalls, nil
}

func ruleRecalls(runs []judgedRun, recalls []shapeRecall) (voided []int) {
	stamp := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	void := func(i int, why string) {
		r := &runs[i].run
		r.Void, r.Passes, r.VoidClass = true, false, voidRecall
		r.VoidReasons = append([]string{why}, r.VoidReasons...)
		voided = append(voided, i)
	}
	for i := range runs {
		r := &runs[i].run
		rec := r.Record
		if r.Late || r.NextDump || rec.Kind == shapeKindControl {
			continue
		}
		m := slices.IndexFunc(recalls, func(c shapeRecall) bool {
			return c.Copy == rec.checkedCopy() && c.DumpSnapshot.Equal(rec.DumpSnapshot)
		})
		switch {
		case m < 0:
			continue
		case recalls[m].Fault == shapeRecallFaultAwaitingDryRun:
			r.Pending = cmp.Or(r.Pending, fmt.Sprintf("pending: its copy %s's recall check on dump %s waits for a fix's dry run", rec.checkedCopy(), stamp(rec.DumpSnapshot)))
		case recalls[m].held():
			why := "ended " + recalls[m].Outcome
			if recalls[m].Fault == shapeRecallFaultInput {
				why = "ended on one of the campaign's inputs"
			}
			r.Pending = cmp.Or(r.Pending, fmt.Sprintf("held: its copy %s's recall check on dump %s %s, so the copy's runs are held", rec.checkedCopy(), stamp(rec.DumpSnapshot), why))
		case recalls[m].Outcome == shapeRecallMiss:
			void(i, fmt.Sprintf("its copy %s's recall check on dump %s missed its floor (server commit %s)",
				recalls[m].Copy, stamp(recalls[m].DumpSnapshot), recalls[m].ServerCommit))
		case recalls[m].Outcome == shapeRecallIncompleteAtLimit:
			c := recalls[m]
			if k := slices.IndexFunc(recalls, func(o shapeRecall) bool { return o.Outcome == shapeRecallMiss && o.ServerCommit == c.ServerCommit }); k >= 0 {
				void(i, fmt.Sprintf("its copy %s's recall check on dump %s was stopped at its limit, and copy %s's on dump %s missed its floor at the same server commit %s",
					c.Copy, stamp(c.DumpSnapshot), recalls[k].Copy, stamp(recalls[k].DumpSnapshot), c.ServerCommit))
			}
		}
	}
	return voided
}

func provisionalRecall(recalls []shapeRecall, commit string) *string {
	var at []string
	for _, c := range recalls {
		ruled := c.Outcome == shapeRecallPass && c.Limit != nil
		if (ruled || c.Outcome == shapeRecallIncompleteAtLimit) && c.ServerCommit == commit {
			at = append(at, fmt.Sprintf("copy %s's on dump %s%s", c.Copy, c.DumpSnapshot.UTC().Format(time.RFC3339), ruledBy(ruled, c.DecidedBy)))
		}
	}
	if len(at) == 0 {
		return nil
	}
	why := fmt.Sprintf("the recall at ten times is not shown: the recall check was stopped at its limit before it had read every form (%s, server commit %s)", strings.Join(at, ", "), commit)
	return &why
}

func ruledBy(passed bool, ref string) string {
	if ref == "" {
		return ""
	}
	return fmt.Sprintf(", ruled a %s by %s", map[bool]string{true: shapeRecallPass, false: shapeRecallMiss}[passed], ref)
}

func missWhy(commit string, missed, passed []string, open bool) string {
	if len(missed) == 0 {
		return ""
	}
	beside, asks := "no other copy's check passed there", "whether the miss stands"
	if len(passed) > 0 {
		beside, asks = "the check of "+strings.Join(passed, ", ")+" passed there", "which of the two stands"
	}
	why := fmt.Sprintf("the recall check of %s missed its floor on server commit %s, and %s", strings.Join(missed, ", "), commit, beside)
	if !open {
		return why + ": the miss is ruled to stand, so no shape is named on that commit"
	}
	return why + ": no shape is named on that commit until the architect and the check's owner decide by hand " + asks
}

func standingMiss(recalls []shapeRecall, commit string) *string {
	var missed, passed []string
	open := false
	for _, c := range recalls {
		if c.ServerCommit != commit {
			continue
		}
		name := fmt.Sprintf("the copy %s (dump %s%s)", c.Copy, c.DumpSnapshot.UTC().Format(time.RFC3339), ruledBy(c.Outcome == shapeRecallPass, c.DecidedBy))
		switch c.Outcome {
		case shapeRecallPass:
			passed = append(passed, name)
		case shapeRecallMiss:
			missed, open = append(missed, name), open || c.DecidedBy == ""
		}
	}
	if why := missWhy(commit, missed, passed, open); why != "" {
		return &why
	}
	return nil
}

func heldChecks(runs []judgedRun, recalls []shapeRecall) []shapeCopyStop {
	held := []shapeCopyStop{}
	for _, c := range recalls {
		if !c.held() {
			continue
		}
		dump := c.DumpSnapshot.UTC().Format(time.RFC3339)
		h := shapeCopyStop{Copy: c.Copy, DumpSnapshots: []time.Time{c.DumpSnapshot},
			Reason: fmt.Sprintf("its recall check on dump %s had a control that never fell below the floor (server commit %s): its runs are held, with no rerun, for the architect",
				dump, c.ServerCommit)}
		switch {
		case c.Fault == shapeRecallFaultInput:
			h.Reason = fmt.Sprintf("its recall check on dump %s ended on one of the campaign's inputs (server commit %s; its output is in recalls): its runs are held for the architect, counting toward no stop, until the input is corrected and a later check of the copy on that dump replaces it",
				dump, c.ServerCommit)
		case c.Outcome == shapeRecallInvalid:
			h.Reason = fmt.Sprintf("its recall check on dump %s was invalid (server commit %s; its output is in recalls): its runs are held, with no rerun, for the check's owner, until a later check of the copy on that dump",
				dump, c.ServerCommit)
		}
		for _, j := range runs {
			if rec := j.run.Record; !rec.Kind.control() && rec.checkedCopy() == c.Copy && rec.DumpSnapshot.Equal(c.DumpSnapshot) && !slices.Contains(h.Shapes, j.arg.Name) {
				h.Shapes = append(h.Shapes, j.arg.Name)
			}
		}
		held = append(held, h)
	}
	return held
}

func ruleCopyStops(runs []judgedRun, recalls []shapeRecall, dumps []time.Time, prepared []shapePrepared) (stops []shapeCopyStop, campaign []string) {
	stamp := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	type noPass struct{ copy, outcome string }
	at, skip := make([]map[string]noPass, len(dumps)), make([]map[string]bool, len(dumps))
	for d := range at {
		at[d], skip[d] = map[string]noPass{}, map[string]bool{}
	}
	shapes := map[string]bool{}
	for _, j := range runs {
		rec := j.run.Record
		d := slices.IndexFunc(dumps, rec.DumpSnapshot.Equal)
		outcome := ""
		record := slices.IndexFunc(recalls, func(c shapeRecall) bool {
			return c.Copy == rec.checkedCopy() && c.DumpSnapshot.Equal(rec.DumpSnapshot)
		})
		waited := !j.run.Late && !j.run.NextDump && record >= 0
		switch {
		case rec.Kind.control():
			continue
		case waited && (recalls[record].Fault != "" || recalls[record].Outcome == shapeRecallIncompleteAtLimit):
			skip[d][j.arg.Name] = true
			continue
		case j.hostLost:
			outcome = "no result"
		case j.run.VoidClass == voidRecall:
			outcome = "a miss"
		case waited && recalls[record].held():
			outcome = recalls[record].Outcome
		default:
			continue
		}
		at[d][j.arg.Name] = noPass{copy: rec.checkedCopy(), outcome: outcome}
		shapes[j.arg.Name] = true
	}
	stops = []shapeCopyStop{}
	last := map[string]int{}
	for d := range dumps {
		for _, shape := range slices.Sorted(maps.Keys(shapes)) {
			if skip[d][shape] {
				continue
			}
			l, seen := last[shape]
			last[shape] = d
			before, was := at[l][shape]
			now, ok := at[d][shape]
			if !seen || !was || !ok {
				continue
			}
			i := slices.IndexFunc(stops, func(c shapeCopyStop) bool { return c.Copy == now.copy && c.DumpSnapshots[1].Equal(dumps[d]) })
			if i < 0 {
				why := fmt.Sprintf("its recall check had no pass on two dumps in a row: %s on dump %s (copy %s) and %s on dump %s (copy %s)",
					before.outcome, stamp(dumps[l]), before.copy, now.outcome, stamp(dumps[d]), now.copy)
				stops = append(stops, shapeCopyStop{Copy: now.copy, DumpSnapshots: []time.Time{dumps[l], dumps[d]}, Reason: why + "; its runs stop, posted for the architect"})
				i = len(stops) - 1
				if slices.ContainsFunc(prepared, func(p shapePrepared) bool { return p.Snapshot.Equal(dumps[d]) && p.Instance.Name == now.copy }) {
					campaign = append(campaign, fmt.Sprintf("the prepared copy %s stops: %s", now.copy, why))
				}
			}
			stops[i].Shapes = append(stops[i].Shapes, shape)
		}
	}
	return stops, campaign
}

type shapeControl struct {
	Name string `json:"name"`
	shapeRun
}

type shapeNearMiss struct {
	Shape string  `json:"shape"`
	Dir   string  `json:"dir"`
	Line  string  `json:"line"`
	Value float64 `json:"value"`
	Limit float64 `json:"limit"`
}

type shapeNeighbourReached struct {
	Group              string    `json:"group"`
	Judged             bool      `json:"judged"`
	CPUHourOfTarget    float64   `json:"cpu_hour_of_target"`
	CPUHourWithin      bool      `json:"cpu_hour_within"`
	CPUP95MinuteAt     time.Time `json:"cpu_p95_minute_at"`
	CPUP95ReplayedAt   time.Time `json:"cpu_p95_replayed_at"`
	CPUP95OfTarget     float64   `json:"cpu_p95_of_target"`
	CPUP95Within       bool      `json:"cpu_p95_within"`
	CPUPeakMinuteAt    time.Time `json:"cpu_peak_minute_at"`
	CPUPeakReplayedAt  time.Time `json:"cpu_peak_replayed_at"`
	CPUPeakOfTarget    float64   `json:"cpu_peak_of_target"`
	CPUPeakWithin      bool      `json:"cpu_peak_within"`
	BlocksHourOfTarget float64   `json:"blocks_hour_of_target"`
}

type shapePrewarmRow struct {
	Step                    string   `json:"step"`
	RestartToReadyS         float64  `json:"restart_to_ready_s"`
	ReadyToBackWithinLimitS *float64 `json:"ready_to_back_within_limit_s"`
	GraphsStillCold         int      `json:"graphs_still_cold"`
	prewarmStarts
}

type prewarmStarts struct {
	DatabaseStarts        int       `json:"database_starts"`
	FirstAcceptingAt      time.Time `json:"first_accepting_at,omitzero"`
	AcceptingAt           time.Time `json:"accepting_at,omitzero"`
	BetweenStartsCount5xx int       `json:"between_starts_count_5xx"`
}

var shapePrewarmStepFile = regexp.MustCompile(`^prewarm-((?:restart|stop)(?:-[0-9]+)?)\.json$`)

const shapePrewarmLogFile = "prewarm-log.txt"

const shapeMeasuredStep = "shape"

func shapeStepFile(name, step string) string {
	if step == "" || step == shapeMeasuredStep {
		return name
	}
	ext := filepath.Ext(name)
	return strings.TrimSuffix(name, ext) + "-" + strings.TrimPrefix(step, "prewarm-") + ext
}

type shapeStillCold struct {
	Graphs    []shapeColdGraph `json:"graphs"`
	Log       string           `json:"log"`
	PassLines []string         `json:"pass_lines"`
	LogAbsent bool             `json:"log_absent"`
}

type shapeColdGraph struct {
	Partition string        `json:"partition,omitempty"`
	Graph     string        `json:"graph"`
	Kind      string        `json:"kind,omitempty"`
	KindKey   string        `json:"kind_key,omitempty"`
	Bound     *meaningBound `json:"bound,omitempty"`
	Why       string        `json:"why"`
}

func shapeColdGraphLabel(partition, graph, kind string) string {
	if graph != "" {
		return graph
	}
	if kind != "" && kind != meaningGraphKindAll {
		return fmt.Sprintf("%s (%s, no graph)", partition, kind)
	}
	return fmt.Sprintf("%s (no graph)", partition)
}

const shapeGraphsWaitLate = "late"

type shapeGraphsWarm struct {
	WalkableAt    *string    `json:"walkable_at"`
	GaveUp        string     `json:"gave_up"`
	ReadAt        *time.Time `json:"read_at"`
	ServerStarted *time.Time `json:"server_started"`
	Graphs        []struct {
		Partition string        `json:"partition,omitempty"`
		Graph     string        `json:"graph"`
		Kind      string        `json:"kind,omitempty"`
		KindKey   string        `json:"kind_key,omitempty"`
		Bound     *meaningBound `json:"bound,omitempty"`
		Large     bool          `json:"large"`
		Walkable  bool          `json:"walkable"`
		Why       string        `json:"why"`
	} `json:"graphs"`
}

type shapeIndexUpkeep struct {
	InBuild   bool              `json:"in_build"`
	Why       string            `json:"why"`
	Lost      string            `json:"lost"`
	TablesSet bool              `json:"tables_set"`
	Started   []upkeepStatement `json:"started"`
	Rebuilds  []upkeepStatement `json:"rebuilds"`
	Passes    []coveragePass    `json:"coverage_passes"`
}

type shapeUpkeepRebuild struct {
	upkeepStatement
	Ended *upkeepStatement `json:"ended"`
}

type shapeUpkeepHour struct {
	MeasuredHour *reportWindow        `json:"measured_hour"`
	Rebuilds     []shapeUpkeepRebuild `json:"rebuilds"`
	Repairs      *shapeRepairs        `json:"repairs,omitempty"`
	Says         string               `json:"says"`
}

// shapeRepairs is what the server's coverage passes repaired up to the start of the measured hour, in
// it, and up to its end.
type shapeRepairs struct {
	AtStart int64 `json:"at_start"`
	InHour  int64 `json:"in_hour"`
	AtEnd   int64 `json:"at_end"`
	Passes  int   `json:"passes_in_hour"`
}

const shapeRepairsMean = "On a copy whose multiply gave its replicas the hash of their own text the number stands near 0. " +
	"One near the count of the replicas means a copy made without that step, whose texts the server embedded beside the load; " +
	"a smaller one means issues whose text changed without their hash."

func repairsInHour(passes []coveragePass, w reportWindow) (*shapeRepairs, string) {
	r := &shapeRepairs{}
	for _, p := range passes {
		switch {
		case p.At.Before(w.From):
			r.AtStart += p.Repaired
		case p.At.Before(w.To):
			r.InHour += p.Repaired
			r.Passes++
		}
	}
	r.AtEnd = r.AtStart + r.InHour
	says := fmt.Sprintf("The server's coverage passes had repaired %d issues' hashes at the hour's start and %d at its end (passes logged in the hour: %d).",
		r.AtStart, r.AtEnd, r.Passes)
	if r.AtEnd > 0 {
		says += " " + shapeRepairsMean
	}
	return r, says
}

const shapeUpkeepMultipleUnshown = `This check does not show R20's "at a chosen multiple of today's" for the index upkeep: no copy starts with the work the upkeep owes, ` +
	"since the restore carries no pg_stat counters and each graph is built fresh at the multiple."

// upkeepInHour names the index upkeep's rebuilds in the measured hour and, where the run's logs were
// read for coverage passes, what those repaired. Neither changes a verdict.
func upkeepInHour(u *shapeIndexUpkeep, w reportWindow) *shapeUpkeepHour {
	h := rebuildsInHour(u, w)
	if u != nil && u.Passes != nil && h.MeasuredHour != nil {
		var says string
		h.Repairs, says = repairsInHour(u.Passes, w)
		h.Says += " " + says
	}
	return h
}

func rebuildsInHour(u *shapeIndexUpkeep, w reportWindow) *shapeUpkeepHour {
	h := &shapeUpkeepHour{Rebuilds: []shapeUpkeepRebuild{}}
	if !w.From.IsZero() && w.To.After(w.From) {
		h.MeasuredHour = &w
	}
	switch {
	case u == nil:
		h.Says = "The run's " + shapeRecordFile + " holds no index_upkeep, so nothing records what the server's index upkeep did over the run."
		return h
	case !u.InBuild:
		h.Says = "The server build has no index upkeep: " + cmp.Or(u.Why, "no reason given") + "."
		return h
	case u.Lost != "":
		h.Says = "The record of the server's index upkeep over the run was lost: " + u.Lost + "."
		return h
	case !u.TablesSet:
		h.Says = "The run set no DISPATCH_INDEX_UPKEEP_TABLES, so the index upkeep had no table to keep."
		return h
	case h.MeasuredHour == nil:
		h.Says = "The judge's report gives no measured window (its run.window), so no rebuild is named in it. " + shapeUpkeepMultipleUnshown
		return h
	}
	stamp := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	var named []string
	for _, s := range u.Started {
		if s.Statement != upkeepStatementBuild || s.At.Before(w.From) || !s.At.Before(w.To) {
			continue
		}
		same := func(o upkeepStatement) bool { return o.Pod == s.Pod && o.Index == s.Index && !o.At.Before(s.At) }
		again := slices.IndexFunc(u.Started, func(o upkeepStatement) bool {
			return o.Statement == upkeepStatementBuild && same(o) && o.At.After(s.At)
		})
		r := shapeUpkeepRebuild{upkeepStatement: s}
		text := fmt.Sprintf("the graph %s on %s, started at %s in %s", s.Index, s.Table, stamp(s.At), s.Pod)
		if i := slices.IndexFunc(u.Rebuilds, func(e upkeepStatement) bool { return same(e) && (again < 0 || e.At.Before(u.Started[again].At)) }); i >= 0 {
			r.Ended = &u.Rebuilds[i]
			text += fmt.Sprintf(", ended %s at %s", r.Ended.Outcome, stamp(r.Ended.At))
		} else {
			text += ", with no end in the run's logs"
		}
		h.Rebuilds = append(h.Rebuilds, r)
		named = append(named, text)
	}
	h.Says = "The index upkeep started no rebuild in the measured hour. " + shapeUpkeepMultipleUnshown
	if len(named) > 0 {
		h.Says = fmt.Sprintf("The index upkeep started %s in the measured hour: %s. %s", plural(len(named), "rebuild"), strings.Join(named, "; "), shapeUpkeepMultipleUnshown)
	}
	return h
}

const shapePassingRuns = 2

const shapeVoidPrefix = "void."

type shapeCase string

const (
	shapeShared shapeCase = "shared"
	shapeAlone  shapeCase = "alone"
)

type shapeRunArg struct {
	Name string
	Case shapeCase
	Dir  string
}

type shapeRunArgs []shapeRunArg

func (s *shapeRunArgs) String() string {
	parts := make([]string, len(*s))
	for i, a := range *s {
		parts[i] = a.Name + ":" + string(a.Case) + ":" + a.Dir
	}
	return strings.Join(parts, ",")
}

func (s *shapeRunArgs) Set(v string) error {
	name, rest, ok := strings.Cut(v, ":")
	c, dir, ok2 := strings.Cut(rest, ":")
	switch {
	case !ok || !ok2 || name == "" || dir == "":
		return fmt.Errorf("-run %q is not NAME:shared|alone:DIR", v)
	case shapeCase(c) != shapeShared && shapeCase(c) != shapeAlone:
		return fmt.Errorf("-run %q: the case %q is not shared or alone", v, c)
	}
	for _, a := range *s {
		switch {
		case a.Name == name && a.Case != shapeCase(c):
			return fmt.Errorf("-run %q: shape %s was given as %s before", v, name, a.Case)
		case a.Dir == dir:
			return fmt.Errorf("-run %q: the directory %s is given twice", v, dir)
		}
	}
	*s = append(*s, shapeRunArg{Name: name, Case: shapeCase(c), Dir: dir})
	return nil
}

type shapeInstance struct {
	Name                          string      `json:"name"`
	Zone                          string      `json:"zone"`
	Tier                          string      `json:"tier"`
	Edition                       string      `json:"edition"`
	AvailabilityType              string      `json:"availabilityType"`
	DataDiskType                  string      `json:"dataDiskType"`
	DataDiskSizeGb                json.Number `json:"dataDiskSizeGb"`
	DataDiskProvisionedIops       json.Number `json:"dataDiskProvisionedIops,omitempty"`
	DataDiskProvisionedThroughput json.Number `json:"dataDiskProvisionedThroughput,omitempty"`
	DataCacheEnabled              bool        `json:"dataCacheEnabled"`
}

type shapePrice struct {
	record     json.RawMessage
	MonthlyUSD struct {
		Zonal    struct{ Total float64 } `json:"zonal"`
		Regional struct{ Total float64 } `json:"regional"`
	} `json:"monthly_usd"`
}

type shapeLine struct {
	ID    string       `json:"id"`
	Value *float64     `json:"value"`
	Limit *float64     `json:"limit,omitempty"`
	State measureState `json:"state"`
}

type shapeRun struct {
	Dir                string                  `json:"dir"`
	Record             shapeRunRecord          `json:"run"`
	Instance           shapeInstance           `json:"instance"`
	Late               bool                    `json:"late"`
	NextDump           bool                    `json:"next_dump"`
	LateRule           string                  `json:"late_rule,omitempty"`
	LateCause          string                  `json:"late_cause,omitempty"`
	CopyBuildStartedAt *time.Time              `json:"copy_build_started_at,omitempty"`
	CopyReadyAt        *time.Time              `json:"copy_ready_at,omitempty"`
	RunStartedAt       *time.Time              `json:"run_started_at,omitempty"`
	CopySourceKind     string                  `json:"copy_source_kind,omitempty"`
	StartBy            *time.Time              `json:"start_by,omitempty"`
	PrewarmRanS        *float64                `json:"prewarm_ran_s,omitempty"`
	JudgeCopyBuild     *shapeLine              `json:"judge_copy_build,omitempty"`
	JudgeRunStart      *shapeLine              `json:"judge_run_start,omitempty"`
	WindowFrom         string                  `json:"window_from,omitempty"`
	HarnessFault       string                  `json:"harness_fault,omitempty"`
	NotCounted         string                  `json:"not_counted,omitempty"`
	Undecided          string                  `json:"undecided,omitempty"`
	Pending            string                  `json:"pending,omitempty"`
	Counted            bool                    `json:"counted"`
	Void               bool                    `json:"void"`
	VoidClass          string                  `json:"void_class,omitempty"`
	VoidReasons        []string                `json:"void_reasons,omitempty"`
	CPU                bool                    `json:"cpu"`
	Search             bool                    `json:"search"`
	Passes             bool                    `json:"passes"`
	Reasons            []string                `json:"reasons,omitempty"`
	Lines              []shapeLine             `json:"lines"`
	IndexUpkeep        *shapeUpkeepHour        `json:"index_upkeep,omitempty"`
	LateJobs           *lateJobsHour           `json:"late_jobs,omitempty"`
	KeywordIndex       []string                `json:"keyword_index,omitempty"`
	KeywordParts       []string                `json:"keyword_parts,omitempty"`
	ProductionFlags    *shapeProductionFlags   `json:"production_flags,omitempty"`
	Readings           map[string]float64      `json:"readings"`
	Neighbour          []shapeNeighbourReached `json:"neighbour,omitempty"`
	DiskReads          *shapeDiskReads         `json:"disk_reads,omitempty"`
	NeighbourHours     *shapeNeighbourHours    `json:"neighbour_hours,omitempty"`
	ConnectionMemory   *shapeConnectionMemory  `json:"connection_memory,omitempty"`
	StartTables        []string                `json:"start_tables,omitempty"`
	SearchLeftOut      string                  `json:"search_left_out,omitempty"`
	SearchWarmBytes    string                  `json:"search_pages_warm_bytes,omitempty"`
	Prewarm            []shapePrewarmRow       `json:"prewarm,omitempty"`
	Schedule           *mixScheduleRecord      `json:"schedule"`
	ScheduleOver       []scheduleOverMinute    `json:"schedule_over,omitempty"`
	MixSHA256          string                  `json:"mix_sha256,omitempty"`
	TopUp              *mixTopUpRecord         `json:"top_up,omitempty"`
	Phrases            *searchPhraseReading    `json:"search_phrases,omitempty"`
	StillCold          *shapeStillCold         `json:"still_cold,omitempty"`
	JobEnded           string                  `json:"job_ended,omitempty"`
	Lost               []string                `json:"lost,omitempty"`
	ReadFrom           string                  `json:"read_from,omitempty"`
	ForLost            string                  `json:"for_lost,omitempty"`
	Planned            []string                `json:"planned_records,omitempty"`
	Lacks              []string                `json:"planned_records_lacking,omitempty"`
	JobRunning         bool                    `json:"job_running,omitempty"`
	env                map[string]string
	owesLost           bool
	neighbourCPU       *neighbourCPUFile
}

const (
	voidServerCPU       = "server_cpu"
	voidEmbedder        = "embedder"
	voidColdGraph       = "cold_meaning_graph"
	voidNoVoidLines     = "no_void_lines"
	voidShort           = "short_of_ten_times"
	voidNoReading       = "deciding_reading_missing"
	voidNeighbourShort  = "neighbour_short"
	voidRunStart        = "run_start"
	voidInstanceDiffers = "instance_differs"
	voidRecall          = "recall"
	voidSQLProxy        = "sql_proxy"
	voidNotSpread       = "replay_not_spread"
)

const scheduleMinuteSentFloor = 0.95

type shapeResult struct {
	Name              string           `json:"name"`
	Case              shapeCase        `json:"case"`
	Tier              string           `json:"tier"`
	Layout            string           `json:"layout"`
	PriceRegionalUSD  float64          `json:"price_regional_usd_month"`
	PriceZonalUSD     float64          `json:"price_zonal_usd_month"`
	ExtrasRegionalUSD float64          `json:"extras_regional_usd_month,omitempty"`
	ExtrasZonalUSD    float64          `json:"extras_zonal_usd_month,omitempty"`
	PriceRecord       json.RawMessage  `json:"price_record,omitempty"`
	Runs              []shapeRun       `json:"runs"`
	CountedPasses     int              `json:"counted_passes"`
	CountedFails      int              `json:"counted_fails"`
	CPUP95            *float64         `json:"cpu_p95"`
	Stopped           string           `json:"stopped,omitempty"`
	Held              bool             `json:"held,omitempty"`
	HeldRuling        *shapeHeldRuling `json:"held_ruling,omitempty"`
	WindowRuling      *shapeHeldRuling `json:"window_ruling,omitempty"`
	StopResolution    string           `json:"stop_resolution,omitempty"`
	Out               bool             `json:"out"`
	Eligible          bool             `json:"eligible"`
	State             string           `json:"state"`
	Taken             bool             `json:"taken,omitempty"`
	Notes             []string         `json:"notes,omitempty"`
}

type shapeCaseResult struct {
	Case             shapeCase `json:"case"`
	Shapes           []string  `json:"shapes"`
	Named            *string   `json:"named"`
	PriceRegionalUSD *float64  `json:"price_regional_usd_month"`
	WhyNone          *string   `json:"why_none"`
	Waiting          []string  `json:"waiting,omitempty"`
	LadderNext       bool      `json:"ladder_next,omitempty"`
	LadderTier       *string   `json:"ladder_tier"`
	LadderName       *string   `json:"ladder_name"`
	NoCandidate      bool      `json:"no_candidate,omitempty"`
	StoppedOut       []string  `json:"stopped_out,omitempty"`
	Blocked          *string   `json:"blocked"`
}

type shapesSummary struct {
	Rehearsal       string               `json:"rehearsal,omitempty"`
	RecallCheck     string               `json:"recall_check,omitempty"`
	Rule            string               `json:"rule"`
	Limits          map[string]float64   `json:"limits,omitempty"`
	Shapes          []shapeResult        `json:"shapes"`
	Controls        []shapeControl       `json:"controls,omitempty"`
	Cases           []shapeCaseResult    `json:"cases"`
	Named           *string              `json:"named"`
	Provisional     *string              `json:"provisional"`
	RecallMissed    *string              `json:"recall_missed"`
	NamedLayout     *string              `json:"named_layout"`
	Taken           *string              `json:"taken"`
	TakeAgain       *string              `json:"take_again"`
	Waiting         []string             `json:"waiting,omitempty"`
	Pending         []string             `json:"pending,omitempty"`
	HarnessFaults   []string             `json:"harness_faults,omitempty"`
	Rerun           []string             `json:"rerun,omitempty"`
	SecondRuns      []string             `json:"second_runs,omitempty"`
	SecondRunAsked  []string             `json:"second_run_asked,omitempty"`
	NearMisses      []shapeNearMiss      `json:"near_misses"`
	NextDump        []shapeNextDumpRun   `json:"next_dump"`
	NextDumpRoutes  []shapeNextDumpRoute `json:"next_dump_routes"`
	Recalls         []shapeRecall        `json:"recalls"`
	CopiesStopped   []shapeCopyStop      `json:"copies_stopped"`
	CopiesHeldCheck []shapeCopyStop      `json:"copies_held_check"`
	RecallNotGating bool                 `json:"recall_not_gating,omitempty"`
	CampaignStopped *string              `json:"campaign_stopped"`
}

type shapeCopyStop struct {
	Copy          string      `json:"copy"`
	Shapes        []string    `json:"shapes"`
	DumpSnapshots []time.Time `json:"dump_snapshots"`
	Reason        string      `json:"reason"`
}

const shapesRule = "a run is void when it started more than 24 hours after its copy was ready (the judge's run.ready_to_start_hours, where shape.json's " +
	"start lies within 60 s of it, a wider gap being a harness fault for the architect that leaves the run pending, and shape.json's times where the judge " +
	"left the line unmeasured, as on a seed's dry run), when a void.* line does not " +
	"pass or the report holds none, when its instance differs from its shape in the shape table, when Dispatch's servers or its neighbour load " +
	"did not connect through the Cloud SQL Auth Proxy in production's version, when its replay was not spread over the minutes of the hour as the " +
	"campaign's schedule is (none recorded, another one, or a minute that planned over 5% more or fewer requests than its factor gives; a rehearsal " +
	"on the replay seed sends no hour and is not held to it), when a shared run (but a rehearsal's) has " +
	"no reading of the other databases' hours as of its replay's start (neighbour-hours.json) or one that does not hold for its calibrated hour, " +
	"or when it is short (a gated run.* " +
	"or load.* line does not pass, a shared run's neighbour load sent under 0.95 of its calibrated schedule in any measured minute, or " +
	"any minute of its replay's schedule sent under 0.95 of what that minute offered) and no CPU or search " +
	"line fails, a short run that already misses a limit failing; a counted run passes when both database CPU lines pass " +
	"(db.cpu.p95_1m at most 0.65, db.cpu.max_1m at most 0.85), every gated search line passes (the search family's lines and the " +
	"route lines of search routes) and its case holds (a shared shape's run recorded its neighbour load, a shape alone's recorded " +
	"none); a shared run under a heavier load than the other databases' hour taken again (a fifth less work, or even less) is undecided " +
	"where it misses a limit, or where by arithmetic its CPU would miss one with that hour or is not worked out: it does not count and its shape is held " +
	"until INFRA-7170's architect decides (-held-ruling); a shape's runs count together only on the campaign's server commit; a control counts in no shape; " +
	"a late run (one that could not start within 24 hours of its copy's ready time), of any kind and for any " +
	"cause, counts for nothing and runs on the next dump, longest waiting first, and no rule blames a shape for it; a second run " +
	"and its two controls, which start in one wave of their case on clones of one copy, go to the next dump together where any " +
	"of the three is late; a run whose copy's build started more than 24 hours after its dump's snapshot (the judge's copy.snapshot_to_build_hours, " +
	"else shape.json's copy_build_started_at; none on a copy of the replay seed, which its own window alone bounds) goes to the next dump " +
	"with its copy void, and so do the planned runs of a copy that died, neither counting toward a stop or a hold, but n4-48's Hyperdisk copy's " +
	"death makes its runs late from their own steps; a planned run " +
	"whose clone could not be made and patched in time, with no run, goes to the next dump, late for want of a place only where every place it could take " +
	"was held by runs ahead of it in the order until too late for its clone and patch while its own steps would have fitted, else late from its own " +
	"steps; a shape late on two dumps in a row, each time not for want of a place, is held: " +
	"it runs no more, counts as stopped and its " +
	"measured prewarm times are posted, while every other shape goes on, until the database owner's ruling stops it, runs it " +
	"first on the next dump, which makes it pending again (no dearer shape of its case named before its own counted runs " +
	"judge it) and holds it again where it is late on two more dumps in a row, or sends its window to the window's ruling, " +
	"which keeps it on no dump until that ruling runs it first, as the owner's first does, or stops it, as a stop ruling; a shape a " +
	"derive's moved copy serves gets a restore straight onto the move's disk type on the next dump where its run there was late, " +
	"as does every shape of a move that ended too late for its runs, with their clone, patch and prewarm after it, to start within 24 hours of " +
	"the prepared copy's ready time; a run whose Job ended after its step 2 keeps its verdict, " +
	"and counts toward no stop; the readings it lost are posted, and the taken shape's " +
	"run that lost some is owed once more, of its kind and on steps 1, 2 and the lost steps alone, counting as any run of the " +
	"shape, its readings read from that run, a second loss of them holding the shape as a late hold does; a shape is out with " +
	"a failing counted run or a stop (an " +
	"operator's, the late-run rule's hold, a second run void for a Dispatch server's CPU, or two runs in a row void for reasons " +
	"other than a server's CPU), and a stop needs its posted resolution (a counted rerun after a void stop, a stop ruling on a " +
	"hold, the database owner's or the window's, or the owner's spec text); a shape is eligible when not out with two passing counted runs; a shape with no counted run always " +
	"runs again (on the next dump where that dump owes it a run); each case, shared and alone, decides within itself: its second " +
	"run goes to its cheapest shape not out (so past a stopped or held one) whose first run passed, a shape still pending, late " +
	"or held holding none back, and a shape whose own first pass came later than the case's earliest gets its own where it " +
	"costs no more than the shape holding the case's second run, each only " +
	"where it costs no more than the case's cheapest eligible one (or was asked for), and it names its cheapest eligible shape by " +
	"regional monthly price (a shape alone's with the other databases' own instance), of two at one price the one with the " +
	"lower highest CPU p95 over its counted runs, once none of its shapes that costs no more remains; with nothing named or left, the case's next ladder tier " +
	"comes only when every shape of the case has failed (its first or second run failed) or has a resolved stop, after its " +
	"ladder's last tier the case names none, and any stopped or held shape with no posted resolution makes its case name " +
	"nothing, add no tier and wait for the architect while the other case goes on; the named " +
	"shape is the cheaper of the cases' named shapes once each case has named one or none, with the layout its runs ran, and " +
	"every case naming none stops the campaign; the layout and search-load runs are those of the shape the database owner " +
	"takes, the named shape or the one -taken names, and where that shape has a counted second run, or a run owed for its " +
	"lost readings, that fails, or is stopped, the result says so and that the owner takes a shape again"

// shapesRecallRule is said only where -recall or -host-lost is given by hand, since no campaign runs a recall check.
const shapesRecallRule = "; a recall check's record that is given decides for its copy's runs on its dump: a check that missed voids every run of its copy on " +
	"that dump, each going to the next dump and counting toward no shape's stop, while the runs of a copy whose own check passed count; no " +
	"shape is named while a check that missed stands at the campaign's server commit, until the architect and the check's owner decide by " +
	"hand which of the two stands; a check stopped at its limit with no form below its " +
	"floor is no pass, but its copy's runs count, and the named shape is provisional, the recall at ten times not shown, unless a check " +
	"at the same server commit missed, which voids those runs as it does its own copy's; a check with no result and no run left to host " +
	"it moves its copy's runs on that dump to the next dump, late for want of a place, counting toward no stop and no hold; no " +
	"pass on two dumps in a row, whatever its end (a miss, no result, an invalid check or a control that never fell) in any mix, stops that copy's runs for the architect, no shape stop and no " +
	"hold, and of the prepared copy stops the campaign; a check whose control never fell below the floor, or that was invalid, holds " +
	"its copy's runs on that dump at once, with no rerun, until a later check of that copy " +
	"and dump replaces it; a second run late only because its case's verdicts waited on a recall check that counts toward no hold counts toward no hold either"

const shapesDryRunRule = "a counted campaign's, which this dry run follows, but no shape is chosen. In a counted campaign " + shapesRule

var shapeReadingPrefixes = []string{"db.", "search."}

func isSearchLine(id string) bool {
	if id == measureSearchKindLists || strings.HasPrefix(id, "family."+string(familySearch)+".") {
		return true
	}
	rest, ok := strings.CutPrefix(id, "route.")
	if !ok {
		return false
	}
	cut := strings.LastIndexByte(rest, '.')
	if cut < 0 {
		return false
	}
	method, pattern, ok := strings.Cut(rest[:cut], " ")
	return ok && classifyRoute(method, pattern).Family == familySearch
}

type shapeLimits struct {
	cpuP95, cpuMax, searchP95, searchP99, search5xx float64
}

func (l shapeLimits) of(id string) float64 {
	switch {
	case id == measureDBCPUP95:
		return l.cpuP95
	case id == measureDBCPUMax:
		return l.cpuMax
	case !isSearchLine(id):
		return 0
	case strings.HasSuffix(id, ".p95"):
		return l.searchP95
	case strings.HasSuffix(id, ".p99"):
		return l.searchP99
	case strings.HasSuffix(id, ".5xx_rate"):
		return l.search5xx
	}
	return 0
}

func rejudged(m measure, limit float64) measure {
	if m.Value == nil {
		m.Limit = &limit
		return m
	}
	pass := *m.Value <= limit
	if m.Comparison == compareBelow {
		pass = *m.Value < limit
	}
	m.Limit, m.State = &limit, measureFail
	if pass {
		m.State = measurePass
	}
	return m
}

type judgeOptions struct {
	table           *shapeTable
	limits          shapeLimits
	sqlProxyVersion string
	spread          *replaySpread
	rehearsal       bool
	running         bool
}

const shapeRecordFile = "shape.json"

const (
	shapeScopeSetting = "DISPATCH_MEANING_PREWARM_SCOPE"
	shapeScopeDefault = "graphs"
)

type shapeSettings struct {
	DispatchEnv        map[string]string `json:"dispatch_env"`
	VoidStep           string            `json:"void_step"`
	LateStep           string            `json:"late_step"`
	CopyBuildStartedAt *time.Time        `json:"copy_build_started_at"`
	CopyReadyAt        *time.Time        `json:"copy_ready_at"`
	RunStartedAt       *time.Time        `json:"run_started_at"`
	CopySourceKind     string            `json:"copy_source_kind"`
	StartBy            *time.Time        `json:"start_by"`
	Late               json.RawMessage   `json:"late"`
	IndexUpkeep        *shapeIndexUpkeep `json:"index_upkeep"`
	Settings           struct {
		ProductionFlags *shapeProductionFlags `json:"production_flags"`
	} `json:"settings"`
}

// shapeSQLProxy is run.json's record of the Auth Proxy that Dispatch's servers and the driver's
// neighbour load connected through, nil on a run that connected directly. shape.json holds it too, but
// a run is judged once its measured step has ended, before its shape.json is written.
type shapeSQLProxy struct {
	Image          string              `json:"image"`
	ConnectionName string              `json:"connection_name"`
	Servers        *shapeSQLProxySizes `json:"servers"`
	Driver         *shapeSQLProxySizes `json:"driver"`
}

type shapeSQLProxySizes struct {
	CPU    int    `json:"cpu"`
	Memory string `json:"memory"`
}

// difference says how a run's connections were not production's, "" where they were: its CPU lines
// then lack the proxy's part, or hold another version's.
func (p *shapeSQLProxy) difference(version string, neighbours bool) string {
	switch {
	case p == nil:
		return "its connections went to the instance directly"
	case p.Servers == nil:
		return "Dispatch's servers connected to the instance directly"
	case neighbours && p.Driver == nil:
		return "the neighbour load connected to the instance directly"
	}
	if got := sqlProxyVersion(p.Image); got != version {
		return fmt.Sprintf("its Auth Proxy is version %s, not production's %s", cmp.Or(got, "unknown"), version)
	}
	return ""
}

// sqlProxyVersion is the version that the tag of image, REF:<version>[-<base>]@sha256:<digest>, names.
func sqlProxyVersion(image string) string {
	ref, _, _ := strings.Cut(image, "@")
	version, _, _ := strings.Cut(ref[strings.LastIndexByte(ref, ':')+1:], "-")
	if strings.Contains(version, "/") {
		return ""
	}
	return version
}

// replaySpread is the schedule that a campaign gives each run's replay, from the source minute at
// which the measured window starts; nil is a rehearsal's, which gives none.
type replaySpread struct {
	schedule *mixScheduleInput
	start    int
}

func readReplaySpread(path string, start int) (*replaySpread, error) {
	if path == "" {
		return nil, nil
	}
	in, err := readMixSchedule(path)
	if err != nil {
		return nil, err
	}
	return &replaySpread{schedule: in, start: start}, nil
}

// replayArrivalDeviations is how many standard deviations a minute's count may lie from its factor's.
// The replay draws its arrivals at random, so a count varies by its square root, and five of those pass
// 5% of a minute of under 10,000 requests; they refuse one sound hour in 29,000.
const replayArrivalDeviations = 5

// difference says how a replay's record r shows another spread over the minutes than the campaign's,
// "" where it shows this one. It reads what each minute planned, since a name and a hash say only what
// the replay was given. What a minute sent of its plan is scheduleMinuteSentFloor's to judge: a server
// too slow for the busiest minute makes a run short, which may still fail, and not flat.
// window is the one that the judge measured, since the minutes that a record holds can agree among
// themselves while others are missing.
// copyKind is "" where a run is judged before its shape.json is there, and is then held to no kind.
func (s *replaySpread) difference(r *mixScheduleRecord, window reportWindow, copyKind string) string {
	if r.atMeanRate() {
		return "it was " + r.MeanRate + ", as a step after the measured hour is and that hour never"
	}
	if s == nil {
		if copyKind == "" || copyKind == copySourceSeed {
			return ""
		}
		return "the campaign names no schedule, as only a trial on the replay seed may, and its copy is of a " + copyKind
	}
	if r == nil {
		return "its summary.json records no schedule and no minute's count"
	}
	if r.SHA256 != s.schedule.sha256 || r.StartMinute != s.start {
		return fmt.Sprintf("it followed %s (sha256 %s) from source minute %d, not the campaign's %s (sha256 %s) from minute %d",
			cmp.Or(r.Name, "a schedule with no name"), cmp.Or(r.SHA256, "none"), r.StartMinute, s.schedule.name, s.schedule.sha256, s.start)
	}
	factors := s.schedule.doc.Factors
	var planned, weight, held float64
	for i, m := range r.Minutes {
		if m.Minute != s.start+i || m.Minute >= len(factors) {
			return fmt.Sprintf("its record counts source minute %d in the place of minute %d", m.Minute, s.start+i)
		}
		planned += float64(m.Offered)
		weight += factors[m.Minute] * m.Seconds
		held += m.Seconds
	}
	if measured := window.To.Sub(window.From).Seconds(); held < measured {
		return fmt.Sprintf("its record counts %.0f s of a measured window of %.0f s", held, measured)
	}
	if planned == 0 || weight == 0 {
		return fmt.Sprintf("its record of %d minutes counts no planned request", len(r.Minutes))
	}
	var furthest string
	var most float64
	off := 0
	for _, m := range r.Minutes {
		due := planned * factors[m.Minute] * m.Seconds / weight
		apart := math.Abs(float64(m.Offered) - due)
		if apart <= max((1-scheduleMinuteSentFloor)*due, replayArrivalDeviations*math.Sqrt(due)) {
			continue
		}
		off++
		if share := apart / due; furthest == "" || share > most {
			most = share
			furthest = fmt.Sprintf("source minute %d with %d planned where its factor %.3f gives %.0f", m.Minute, m.Offered, factors[m.Minute], due)
		}
	}
	if off == 0 {
		return ""
	}
	return fmt.Sprintf("%d of its %d minutes planned more or fewer requests than the campaign's %s gives them, the furthest %s", off, len(r.Minutes), s.schedule.name, furthest)
}

func instanceDifferences(shape tableShape, inst shapeInstance, env map[string]string) []string {
	var diff []string
	differs := func(what string, got, want any) {
		diff = append(diff, fmt.Sprintf("%s %v, not the shape's %v", what, got, want))
	}
	if inst.Tier != shape.Tier {
		differs("tier", inst.Tier, shape.Tier)
	}
	if !strings.EqualFold(inst.Edition, shape.Edition) {
		differs("edition", inst.Edition, shape.Edition)
	}
	if !strings.EqualFold(inst.DataDiskType, shape.DiskType) {
		differs("disk type", inst.DataDiskType, shape.DiskType)
	}
	if size, _ := inst.DataDiskSizeGb.Int64(); size != shape.StorageGB {
		differs("disk of GB", size, shape.StorageGB)
	}
	if strings.HasPrefix(strings.ToUpper(shape.DiskType), "HYPERDISK") {
		if iops, _ := inst.DataDiskProvisionedIops.Int64(); iops != shape.IOPS {
			differs("provisioned IOPS", iops, shape.IOPS)
		}
		if mibps, _ := inst.DataDiskProvisionedThroughput.Int64(); mibps != shape.ThroughputMiBps {
			differs("provisioned MiB/s", mibps, shape.ThroughputMiBps)
		}
	}
	if inst.DataCacheEnabled != (shape.DataCacheGB > 0) {
		differs("data cache enabled", inst.DataCacheEnabled, shape.DataCacheGB > 0)
	}
	if env == nil {
		return diff
	}
	for _, name := range slices.Sorted(maps.Keys(shape.DispatchEnv)) {
		if got, ok := env[name]; !ok || got != shape.DispatchEnv[name] {
			differs("setting "+name, cmp.Or(got, "unset"), shape.DispatchEnv[name])
		}
	}
	if scope := cmp.Or(env[shapeScopeSetting], shapeScopeDefault); shape.Scope != "" && scope != shape.Scope {
		differs("prewarm scope", scope, shape.Scope)
	}
	if got := env[tableSearchPagesWarmEnv]; shape.SearchWarmBytes > 0 && got != strconv.FormatInt(shape.SearchWarmBytes, 10) {
		differs("setting "+tableSearchPagesWarmEnv, cmp.Or(got, "unset"), shape.SearchWarmBytes)
	}
	return diff
}

func (r shapeRun) searchReadText() string {
	if r.SearchWarmBytes == "" && r.SearchLeftOut == "" {
		return ""
	}
	s := "; the read of search_items into the memory of " + r.Instance.Tier
	switch {
	case r.SearchLeftOut == "":
		return s + " takes at most " + r.SearchWarmBytes + " bytes"
	case r.SearchWarmBytes != "":
		s += ", at most " + r.SearchWarmBytes + " bytes,"
	}
	s += " left out " + r.SearchLeftOut
	if searchReadOfWords.MatchString(r.SearchLeftOut) {
		s += ". The table or its index by words was not whole in memory when the load began, so this time does not compare with a run that had both there"
	}
	return s
}

func expectedShape(t shapeTable, arg shapeRunArg, kind shapeRunKind) (shape tableShape, found bool, err error) {
	if tier, ok := ladderTierOf(t, arg, kind); ok {
		shape, err = t.ladderShape(arg.Case, tier)
		return shape, err == nil, err
	}
	if shape, found = t.shape(arg.Name); found || kind.control() {
		return shape, found, nil
	}
	return shape, false, fmt.Errorf("-table holds no shape %s and its %s ladder no tier of that run's name", arg.Name, arg.Case)
}

// ladderTierOf is the ladder tier of a run, of whatever kind: a tier whose ladder run passes gets a
// second run, under a name the table holds only in its ladder.
func ladderTierOf(t shapeTable, arg shapeRunArg, kind shapeRunKind) (string, bool) {
	if _, tabled := t.shape(arg.Name); tabled && kind != shapeKindLadder {
		return "", false
	}
	i := slices.IndexFunc(t.Ladders[arg.Case], func(tier string) bool {
		s, err := t.ladderShape(arg.Case, tier)
		return err == nil && s.Name == arg.Name
	})
	if i < 0 {
		return "", false
	}
	return t.Ladders[arg.Case][i], true
}

func judgeShapeRun(arg shapeRunArg, opts judgeOptions) (shapeRun, shapePrice, error) {
	run := shapeRun{Dir: arg.Dir, Readings: map[string]float64{}}
	var price shapePrice
	where := func(err error) error { return fmt.Errorf("shape %s, run %s: %w", arg.Name, arg.Dir, err) }
	var err error
	if run.Record, _, err = readStepFile[shapeRunRecord](filepath.Join(arg.Dir, shapeRunRecordFile), "run record", "a run record", false); err != nil {
		return run, price, where(err)
	}
	if err := run.Record.check(); err != nil {
		return run, price, where(err)
	}
	kind := run.Record.Kind
	warm, found, err := readStepFile[shapeGraphsWarm](filepath.Join(arg.Dir, shapeGraphsWarmFile), "graphs", "a graph-walkable output", true)
	if err != nil {
		return run, price, where(err)
	}
	run.Late = found && warm.WalkableAt == nil && warm.GaveUp == shapeGraphsWaitLate
	if run.Late && warm.ReadAt != nil && warm.ServerStarted != nil {
		ran := warm.ReadAt.Sub(*warm.ServerStarted).Seconds()
		run.PrewarmRanS = &ran
	}
	if run.Instance, _, err = readStepFile[shapeInstance](filepath.Join(arg.Dir, shapeInstanceFile), "instance", "an instance line", false); err != nil {
		return run, price, where(err)
	}
	if !kind.control() {
		if price, err = readShapePrice(filepath.Join(arg.Dir, shapePriceFile)); err != nil {
			return run, price, where(err)
		}
	}
	run.JobRunning = opts.running
	settings, haveSettings, err := readStepFile[shapeSettings](filepath.Join(arg.Dir, shapeRecordFile), "shape record", "a shape record", true)
	if err != nil {
		return run, price, where(err)
	}
	run.ProductionFlags = settings.Settings.ProductionFlags
	run.CopyBuildStartedAt, run.CopyReadyAt, run.RunStartedAt, run.StartBy = settings.CopyBuildStartedAt, settings.CopyReadyAt, settings.RunStartedAt, settings.StartBy
	if run.CopySourceKind = settings.CopySourceKind; run.CopySourceKind == copySourceSeed {
		run.WindowFrom = shapeSeedCopyBound
	}
	if len(settings.Late) > 0 && settings.Late[0] == '{' {
		var late struct {
			Cause string `json:"cause"`
		}
		if err := json.Unmarshal(settings.Late, &late); err != nil {
			return run, price, where(fmt.Errorf("%s's late: %w", shapeRecordFile, err))
		}
		run.Late, run.LateCause = true, cmp.Or(late.Cause, runLateOwnSteps)
	}
	if run.Late {
		return run, price, nil
	}
	if err := readRunRows(arg.Dir, &run); err != nil {
		return run, price, where(err)
	}
	run.ConnectionMemory = readShapeConnectionMemory(arg.Dir)
	run.StartTables, run.SearchLeftOut = startTablesText(arg.Dir), searchReadLeftOut(arg.Dir)
	void := func(class, reason string) {
		run.VoidReasons = append(run.VoidReasons, reason)
		if run.VoidClass == "" || class == voidServerCPU {
			run.VoidClass = class
		}
	}
	if haveSettings && kind != shapeKindControl && settings.DispatchEnv != nil {
		run.env = maps.Clone(settings.DispatchEnv)
		run.SearchWarmBytes = run.env[tableSearchPagesWarmEnv]
	}
	if opts.table != nil {
		shape, known, err := expectedShape(*opts.table, arg, kind)
		if err != nil {
			return run, price, where(err)
		}
		if diff := instanceDifferences(shape, run.Instance, run.env); known && len(diff) > 0 {
			void(voidInstanceDiffers, "the instance differs from its shape: "+strings.Join(diff, "; "))
		}
	}
	if opts.sqlProxyVersion != "" {
		if diff := run.Record.SQLProxy.difference(opts.sqlProxyVersion, arg.Case == shapeShared); diff != "" {
			void(voidSQLProxy, "it did not connect as production does, so its database's CPU is not production's: "+diff)
		}
	}
	if found && warm.WalkableAt == nil {
		var cold []string
		for _, g := range warm.Graphs {
			if g.Large && !g.Walkable {
				cold = append(cold, shapeColdGraphLabel(g.Partition, g.Graph, g.Kind))
			}
		}
		void(voidColdGraph, fmt.Sprintf("the meaning graphs were not walkable before the warm-up (%s gave up: %s; still cold: %s), so nothing was replayed",
			shapeGraphsWarmFile, cmp.Or(warm.GaveUp, "no reason given"), cmp.Or(strings.Join(cold, ", "), "none named")))
		run.Void = true
		return run, price, nil
	}
	rep, _, err := readStepFile[report](filepath.Join(arg.Dir, reportFile), "report", "a judge report", false)
	if err != nil {
		return run, price, where(err)
	}
	if i := slices.IndexFunc(rep.Measures, func(m measure) bool { return m.ID == measureSearchKindLists }); i >= 0 {
		run.StartTables = append(run.StartTables, rep.Measures[i].Reason)
	}
	run.IndexUpkeep = upkeepInHour(settings.IndexUpkeep, rep.Run.Window)
	run.LateJobs, run.KeywordIndex = rep.Background.LateJobs, rep.Background.KeywordIndex.lines(rep.Measures)
	run.KeywordParts = keywordPartsText(arg.Dir)
	if run.neighbourCPU != nil {
		run.DiskReads = shapeDiskReadsOf(rep.Readings, *run.neighbourCPU)
	}
	load, neighbours, err := readWrittenFile[neighbourFile](filepath.Join(arg.Dir, shapeNeighbourFile), "a neighbour-drive output")
	if err != nil {
		return run, price, where(err)
	}
	replay, _, err := readStepFile[struct {
		Mix *struct {
			MixSHA256 string             `json:"mix_sha256"`
			Schedule  *mixScheduleRecord `json:"schedule"`
			TopUp     *mixTopUpRecord    `json:"top_up"`
			Search    *searchRecord      `json:"search_text"`
		} `json:"mix"`
		Warmup warmupRecord `json:"warmup"`
	}](filepath.Join(arg.Dir, summaryFileName), "summary", "a run summary", true)
	if err != nil {
		return run, price, where(err)
	}
	if replay.Mix != nil {
		run.MixSHA256, run.Schedule = replay.Mix.MixSHA256, replay.Mix.Schedule
		run.TopUp = replay.Mix.TopUp
		run.Phrases = replay.Mix.Search.phraseReading()
	}
	run.ScheduleOver = scheduleOverMinutes(run.Schedule, &load)
	if apart := opts.spread.difference(run.Schedule, rep.Run.Window, run.CopySourceKind); apart != "" {
		void(voidNotSpread, "its replay was not spread over the minutes of the hour as the campaign's schedule is: "+apart)
	}
	run.Record.Warmup = warmupOf(run.Record.Warmup, replay.Warmup)
	if rep.Run.HarnessImageRef != "" || rep.Run.HarnessIdentityUnread != "" {
		run.Record.HarnessCommit = rep.Run.HarnessCommit
		run.Record.HarnessImageRef = rep.Run.HarnessImageRef
		run.Record.HarnessIdentityUnread = rep.Run.HarnessIdentityUnread
	}
	if run.Record.HarnessImageRef == "" {
		run.Record.HarnessCommit = ""
		run.Record.HarnessIdentityUnread = "the load-test image reference with its digest and its source commit are absent"
	}

	run.CPU, run.Search = true, true
	var cpuLines, searchLines, voidLines int
	var short, missing []string
	shortClass := voidNeighbourShort
	missed := false
	decide := func(m measure) {
		why := fmt.Sprintf("%s is %s", m.ID, m.State)
		if m.State == measureFail {
			missed = true
			run.Reasons = append(run.Reasons, why)
			return
		}
		missing = append(missing, why)
	}
	for _, m := range rep.Measures {
		if limit := opts.limits.of(m.ID); limit > 0 && m.State != measureUnmeasured {
			m = rejudged(m, limit)
		}
		if !m.Gated && m.Value != nil && slices.ContainsFunc(shapeReadingPrefixes, func(p string) bool { return strings.HasPrefix(m.ID, p) }) {
			run.Readings[m.ID] = *m.Value
			continue
		}
		switch {
		case strings.HasPrefix(m.ID, shapeVoidPrefix):
			if kind == shapeKindControl && voidLineClass(m.ID) == voidColdGraph {
				continue
			}
			voidLines++
			if m.State != measurePass {
				void(voidLineClass(m.ID), fmt.Sprintf("%s is %s", m.ID, m.State))
			}
		case m.ID == measureCopySnapshotToBuild || m.ID == measureRunReadyToStart:
			continue
		case !m.Gated:
			continue
		case strings.HasPrefix(m.ID, "run.") || strings.HasPrefix(m.ID, "load."):
			if m.State != measurePass {
				short = append(short, fmt.Sprintf("%s is %s: no run at ten times", m.ID, m.State))
				shortClass = voidShort
			}
		case m.ID == measureDBCPUP95 || m.ID == measureDBCPUMax:
			cpuLines++
			if m.State != measurePass {
				run.CPU = false
				decide(m)
			}
		case isSearchLine(m.ID):
			searchLines++
			if m.State != measurePass {
				run.Search = false
				decide(m)
			}
		default:
			continue
		}
		run.Lines = append(run.Lines, shapeLine{ID: m.ID, Value: m.Value, Limit: m.Limit, State: m.State})
	}
	if err := judgeWindow(&run, arg.Dir, rep.Measures, void); err != nil {
		return run, price, where(err)
	}
	if arg.Case == shapeShared && neighbours && load.ScheduleLowestMinuteShare < neighbourMinuteSentFloor {
		short = append(short, fmt.Sprintf("the neighbour load sent %.3f of its calibrated schedule in its lowest measured minute, under %.2f",
			load.ScheduleLowestMinuteShare, neighbourMinuteSentFloor))
	}
	if s := run.Schedule; s != nil {
		var low *mixScheduleMinute
		under := 0
		for _, m := range s.Minutes {
			m.Offered -= m.TopUpOffered
			m.Sent -= m.TopUpSent
			if m.Offered <= 0 || float64(m.Sent) >= scheduleMinuteSentFloor*float64(m.Offered) {
				continue
			}
			under++
			if low == nil || float64(m.Sent)/float64(m.Offered) < float64(low.Sent)/float64(low.Offered) {
				low = &m
			}
		}
		if low != nil {
			short = append(short, fmt.Sprintf("the replay sent under %.2f of what its schedule offered in %d of its %d minutes, the lowest source minute %d with %d sent of %d offered",
				scheduleMinuteSentFloor, under, len(s.Minutes), low.Minute, low.Sent, low.Offered))
			shortClass = voidShort
		}
	}
	if voidLines == 0 {
		void(voidNoVoidLines, "the report holds no "+shapeVoidPrefix+"* line, so nothing shows its stand-ins and servers were sound")
	}
	if cpuLines < 2 {
		run.CPU = false
		missing = append(missing, "the report holds no gated database CPU lines")
	}
	if searchLines == 0 {
		run.Search = false
		missing = append(missing, "the report holds no gated search line")
	}
	if arg.Case == shapeShared && !neighbours {
		missing = append(missing, "a shared shape's run recorded no neighbour load ("+shapeNeighbourFile+")")
	}
	if missed {
		run.Reasons = append(append(run.Reasons, missing...), short...)
	} else {
		for _, s := range short {
			void(shortClass, s)
		}
		for _, m := range missing {
			void(voidNoReading, m)
		}
	}
	caseHolds := neighbours == (arg.Case == shapeShared)
	if arg.Case == shapeAlone && neighbours {
		run.Reasons = append(run.Reasons, "a shape alone holds a neighbour load ("+shapeNeighbourFile+")")
	}
	if arg.Case == shapeShared {
		if run.NeighbourHours, err = readShapeNeighbourHours(arg.Dir, run.neighbourCPU); err != nil {
			return run, price, where(err)
		}
		if why := run.NeighbourHours.void(run.Record.ReplayStart, load.ProfileSHA256); why != "" && !opts.rehearsal {
			void(voidNeighbourHour, why)
		}
	}
	run.Void = len(run.VoidReasons) > 0
	run.Passes = !run.Void && len(short) == 0 && run.CPU && run.Search && caseHolds
	if run.NeighbourHours != nil && !run.Void && !opts.rehearsal {
		run.Undecided = run.NeighbourHours.undecided(run, !run.Search || len(short) > 0)
	}
	return run, price, nil
}

const shapeJudgeStartTolerance = 60 * time.Second

const (
	shapeWindowFromJudge  = "the judge's copy.snapshot_to_build_hours and run.ready_to_start_hours"
	shapeWindowNoJudge    = ": the judge left copy.snapshot_to_build_hours and run.ready_to_start_hours unmeasured"
	shapeWindowFromRecord = shapeTimes + " alone" + shapeWindowNoJudge
	shapeTimes            = "shape.json's times"
)

const shapeSeedCopyBound = "no copy-build bound from a dump's snapshot: its copy is of the replay seed (copy_source_kind seed), which only its own window from its copy's ready time bounds"

// startTimes fills the copy's ready time and the replay's start where shape.json does not give them, and
// says what gave them. A run writes shape.json at its very end, and a campaign judges it once its measured
// step has ended. A run that lacks a time is void only where its record is whole: until then its log may
// still give it, so the run is pending.
func (run *shapeRun) startTimes(dir string, void func(class, reason string)) (string, error) {
	if run.CopyReadyAt != nil && run.RunStartedAt != nil {
		return shapeTimes, nil
	}
	copied, found, err := readStepFile[struct {
		ReadyAt *time.Time `json:"ready_at"`
		Source  struct {
			Kind string `json:"kind"`
		} `json:"source"`
	}](filepath.Join(dir, copyRecordFile), "copy", "a copy's "+copyRecordFile, true)
	if err != nil {
		return "", err
	}
	run.CopySourceKind = cmp.Or(run.CopySourceKind, copied.Source.Kind)
	ready, start := shapeRecordFile+"'s copy_ready_at", shapeRecordFile+"'s run_started_at"
	var lacks []string
	if run.CopyReadyAt == nil {
		if run.CopyReadyAt, ready = copied.ReadyAt, copyRecordFile+"'s ready_at"; run.CopyReadyAt == nil {
			lacks = append(lacks, "its copy's ready time (shape.json's copy_ready_at, copy.json's ready_at)")
		}
	}
	if run.RunStartedAt == nil {
		if run.RunStartedAt, start = run.Record.ReplayStart, shapeRunRecordFile+"'s replay_start"; run.RunStartedAt == nil {
			lacks = append(lacks, "its replay's start (shape.json's run_started_at, run.json's replay_start)")
		}
	}
	if len(lacks) == 0 {
		return ready + " and " + start, nil
	}
	why := "no file gives " + strings.Join(lacks, " or ") + ", so nothing shows that it started within 24 hours of its copy's ready time"
	if run.JobRunning && !found {
		run.Pending = "pending: its Job had not ended when its files were last read, copy.json is not among them, and " + why
	} else {
		void(voidNoReading, why)
	}
	return "nothing, as " + why, nil
}

func judgeWindow(run *shapeRun, dir string, measures []measure, void func(class, reason string)) error {
	line := func(id string) *shapeLine {
		i := slices.IndexFunc(measures, func(m measure) bool { return m.ID == id })
		if i < 0 {
			return nil
		}
		m := measures[i]
		return &shapeLine{ID: m.ID, Value: m.Value, Limit: m.Limit, State: m.State}
	}
	run.JudgeCopyBuild, run.JudgeRunStart = line(measureCopySnapshotToBuild), line(measureRunReadyToStart)
	times := shapeTimes
	if !run.JudgeRunStart.measured() {
		var err error
		if times, err = run.startTimes(dir, void); err != nil {
			return err
		}
	}
	start, ready := run.RunStartedAt, run.CopyReadyAt
	switch j := run.JudgeRunStart; {
	case !j.measured():
		if start != nil && ready != nil {
			if _, end := runWindow(*ready); start.After(end) {
				void(voidRunStart, fmt.Sprintf("it started at %s, %s after its copy was ready at %s, past 24 hours (%s: the judge left %s unmeasured)",
					start.UTC().Format(time.RFC3339), start.Sub(*ready), ready.UTC().Format(time.RFC3339), times, measureRunReadyToStart))
			}
		}
	case start != nil && ready != nil && (time.Duration(*j.Value*float64(time.Hour))-start.Sub(*ready)).Abs() > shapeJudgeStartTolerance:
		run.HarnessFault = fmt.Sprintf("the judge's %s is %.4f h, but shape.json's run_started_at %s is %.4f h after its copy_ready_at %s, more than %s apart: the run's start is recorded twice and the records disagree",
			measureRunReadyToStart, *j.Value, start.UTC().Format(time.RFC3339), start.Sub(*ready).Hours(), ready.UTC().Format(time.RFC3339), shapeJudgeStartTolerance)
		run.Pending = "pending: a harness fault posted for the architect: " + run.HarnessFault
	case j.State == measureFail:
		void(voidRunStart, fmt.Sprintf("the judge's %s is %.2f h, past 24 hours", measureRunReadyToStart, *j.Value))
	}
	switch build, begin := run.JudgeCopyBuild.measured(), run.JudgeRunStart.measured(); {
	case build && begin:
		run.WindowFrom = shapeWindowFromJudge
	case !build && !begin && times == shapeTimes:
		run.WindowFrom = shapeWindowFromRecord
	case !build && !begin:
		run.WindowFrom = times + shapeWindowNoJudge
	case build:
		run.WindowFrom = "the judge's " + measureCopySnapshotToBuild + " for its copy's build, " + times + " for its start: the judge left " + measureRunReadyToStart + " unmeasured"
	default:
		run.WindowFrom = "shape.json's times for its copy's build, the judge's " + measureRunReadyToStart + " for its start: the judge left " + measureCopySnapshotToBuild + " unmeasured"
	}
	if run.CopySourceKind == copySourceSeed {
		run.WindowFrom += "; " + shapeSeedCopyBound
	}
	return nil
}

func (l *shapeLine) measured() bool { return l != nil && l.Value != nil }

func (r shapeRun) copyVoid() string {
	if r.CopySourceKind == copySourceSeed {
		return ""
	}
	if j := r.JudgeCopyBuild; j.measured() {
		if j.State == measureFail {
			return fmt.Sprintf("the judge's %s is %.2f h, past 24 hours", measureCopySnapshotToBuild, *j.Value)
		}
		return ""
	}
	if b := r.CopyBuildStartedAt; b != nil {
		if _, end := copyWindow(r.Record.DumpSnapshot); b.After(end) {
			return fmt.Sprintf("its build started at %s, past its dump's snapshot plus 24 hours", b.UTC().Format(time.RFC3339))
		}
	}
	return ""
}

func readWrittenFile[T any](path, parseNoun string) (v T, found bool, err error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return v, false, nil
	}
	if err != nil {
		return v, false, err
	}
	if err := strictJSON(b, &v); err != nil {
		return v, false, fmt.Errorf("%s is not %s: %w", path, parseNoun, err)
	}
	return v, true, nil
}

func readShapePrice(path string) (shapePrice, error) {
	var price shapePrice
	b, err := os.ReadFile(path)
	if err != nil {
		return price, fmt.Errorf("the run's price: %w", err)
	}
	if err := json.Unmarshal(b, &price); err != nil {
		return price, fmt.Errorf("%s is not a shape-price output: %w", path, err)
	}
	if price.MonthlyUSD.Regional.Total <= 0 || price.MonthlyUSD.Zonal.Total <= 0 {
		return price, fmt.Errorf("%s holds no regional and zonal monthly total", path)
	}
	price.record = b
	return price, nil
}

func readRunRows(dir string, run *shapeRun) error {
	cpu, read, err := readWrittenFile[neighbourCPUFile](filepath.Join(dir, neighbourCPUFileName), "a neighbour-cpu output")
	if err != nil {
		return err
	}
	var groups []neighbourCPUGroup
	if read {
		groups = append([]neighbourCPUGroup{cpu.Load}, cpu.Groups...)
		run.neighbourCPU = &cpu
	}
	for i, g := range groups {
		run.Neighbour = append(run.Neighbour, shapeNeighbourReached{Group: g.Name, Judged: i == 0, CPUHourOfTarget: g.CPUHourOfTarget, CPUHourWithin: g.CPUHourWithin,
			CPUP95MinuteAt: g.CPUP95MinuteAt, CPUP95ReplayedAt: g.CPUP95ReplayedAt, CPUP95OfTarget: g.CPUP95OfTarget, CPUP95Within: g.CPUP95Within,
			CPUPeakMinuteAt: g.CPUPeakMinuteAt, CPUPeakReplayedAt: g.CPUPeakReplayedAt, CPUPeakOfTarget: g.CPUPeakOfTarget, CPUPeakWithin: g.CPUPeakWithin,
			BlocksHourOfTarget: g.BlocksHourOfTarget})
	}
	steps, err := filepath.Glob(filepath.Join(dir, "prewarm-*.json"))
	if err != nil {
		return err
	}
	for _, path := range steps {
		m := shapePrewarmStepFile.FindStringSubmatch(filepath.Base(path))
		if m == nil {
			continue
		}
		step := m[1]
		p, _, err := readStepFile[struct {
			RestartToReadyS         float64           `json:"restart_to_ready_s"`
			ReadyToBackWithinLimitS *float64          `json:"ready_to_back_within_limit_s"`
			GraphsStillCold         []json.RawMessage `json:"graphs_still_cold"`
			prewarmStarts
		}](path, "prewarm step", "a prewarm-report output", false)
		if err != nil {
			return err
		}
		run.Prewarm = append(run.Prewarm, shapePrewarmRow{Step: step, RestartToReadyS: p.RestartToReadyS,
			ReadyToBackWithinLimitS: p.ReadyToBackWithinLimitS, GraphsStillCold: len(p.GraphsStillCold), prewarmStarts: p.prewarmStarts})
	}
	return nil
}

func voidLineClass(id string) string {
	if strings.HasSuffix(id, ".request_lines") || id == "void.search.request_lines" {
		return "request_lines"
	}
	kind, _, _ := strings.Cut(strings.TrimPrefix(id, shapeVoidPrefix), ".")
	switch kind {
	case "dispatch":
		return voidServerCPU
	case "embed":
		return voidEmbedder
	case "search":
		return voidColdGraph
	}
	return kind
}

type shapesInputs struct {
	aloneExtras, asked, prepared, derived, plans []string
	recalls                                      shapeRecallArgs
	hostLost                                     shapeHostLosts
	recallNotGating                              bool
	sqlProxyVersion                              string
	spread                                       *replaySpread
	rehearsal                                    bool
	cloneOf                                      map[string]string
	stopped, stopResolutions, jobEnded, planned  map[string]string
	running                                      []string
	caseNone                                     map[shapeCase]string
	table                                        *shapeTable
	limits                                       shapeLimits
	taken                                        string
	heldRulings, windowRulings                   map[string][]shapeHeldRuling
	copyDied                                     shapeCopyDieds
	awaited                                      map[string]string
}

func summarizeShapes(args shapeRunArgs, in shapesInputs) (shapesSummary, error) {
	sum := shapesSummary{Rule: shapesRule, NextDump: []shapeNextDumpRun{}, NextDumpRoutes: []shapeNextDumpRoute{},
		CopiesStopped: []shapeCopyStop{}, CopiesHeldCheck: []shapeCopyStop{},
		NearMisses: []shapeNearMiss{}, Limits: in.limits.given()}
	var extras shapePrice
	for _, file := range in.aloneExtras {
		p, _, err := readStepFile[shapePrice](file, "neighbour instance's price", "a shape-price output", false)
		if err != nil {
			return sum, err
		}
		if p.MonthlyUSD.Regional.Total <= 0 || p.MonthlyUSD.Zonal.Total <= 0 {
			return sum, fmt.Errorf("-alone-extra %s holds no regional and zonal monthly total", file)
		}
		extras.MonthlyUSD.Regional.Total += p.MonthlyUSD.Regional.Total
		extras.MonthlyUSD.Zonal.Total += p.MonthlyUSD.Zonal.Total
	}
	var preps []shapePrepared
	for _, file := range in.prepared {
		p, _, err := readStepFile[shapePrepared](file, "prepare record", "a prepare record", false)
		if err != nil {
			return sum, fmt.Errorf("-prepared %s: %w", file, err)
		}
		if p.Snapshot.IsZero() || p.Instance.Name == "" || p.FrozenAt.IsZero() {
			return sum, fmt.Errorf("-prepared %s needs snapshot, instance.name and frozen_at, prepare's record of its copy", file)
		}
		if i := slices.IndexFunc(preps, func(o shapePrepared) bool { return o.Snapshot.Equal(p.Snapshot) }); i >= 0 {
			return sum, fmt.Errorf("-prepared gives copies %s and %s of dump %s: give the prepared copy's record alone, the one copy the window concerns",
				preps[i].Instance.Name, p.Instance.Name, p.Snapshot.UTC().Format(time.RFC3339))
		}
		preps = append(preps, p)
	}
	var derives []shapeDerive
	for _, file := range in.derived {
		d, _, err := readStepFile[shapeDerive](file, "derive record", "a derive record", false)
		if err != nil {
			return sum, fmt.Errorf("-derived %s: %w", file, err)
		}
		if d.DumpSnapshot.IsZero() || d.FinishedAt.IsZero() || d.DiskType == "" || len(d.Shapes) == 0 {
			return sum, fmt.Errorf("-derived %s needs dump_snapshot, finished_at, disk_type and shapes, derive's record of its move", file)
		}
		derives = append(derives, d)
	}
	var planned []campaignPlan
	for _, file := range in.plans {
		p, _, err := readStepFile[campaignPlan](file, "plan", "a campaign-plan output", false)
		if err != nil {
			return sum, fmt.Errorf("-plan %s: %w", file, err)
		}
		if p.DumpSnapshot.IsZero() {
			return sum, fmt.Errorf("-plan %s names no dump_snapshot: give campaign-plan's output", file)
		}
		planned = append(planned, p)
	}
	judged := make([]judgedRun, 0, len(args))
	for _, arg := range args {
		run, price, err := judgeShapeRun(arg, judgeOptions{table: in.table, limits: in.limits, sqlProxyVersion: in.sqlProxyVersion, spread: in.spread, rehearsal: in.rehearsal, running: slices.Contains(in.running, arg.Dir)})
		if err != nil {
			return sum, err
		}
		if run.Void || run.Late {
			if run.StillCold, err = readStillCold(arg.Dir); err != nil {
				return sum, fmt.Errorf("shape %s, run %s: %w", arg.Name, arg.Dir, err)
			}
		}
		if why, ok := in.jobEnded[arg.Dir]; ok {
			if in.table == nil {
				return sum, fmt.Errorf("-job-ended %s needs -table, whose restarts name the steps the run would have read", arg.Dir)
			}
			run.JobEnded = why
		}
		if in.recallNotGating {
			run.holdPlan(arg, in.planned[arg.Dir], in.table)
		}
		run.Record.CloneOf = in.cloneOf[run.Record.Copy]
		judged = append(judged, judgedRun{arg: arg, run: run, price: price})
		if run.HarnessFault != "" {
			sum.HarnessFaults = append(sum.HarnessFaults, fmt.Sprintf("%s, run %s: %s", arg.Name, arg.Dir, run.HarnessFault))
		}
	}
	for flag, dirs := range map[string][]string{"job-ended": sortedKeys(in.jobEnded), "planned-records": sortedKeys(in.planned), "running": in.running} {
		for _, dir := range dirs {
			if !slices.ContainsFunc(judged, func(j judgedRun) bool { return j.arg.Dir == dir }) {
				return sum, fmt.Errorf("-%s names %s, which no -run gives", flag, dir)
			}
		}
	}
	recalls, err := readRecalls(in.recalls, judged, in.recallNotGating)
	if err != nil {
		return sum, err
	}
	sum.Recalls = recalls
	if len(recalls)+len(in.hostLost) == 0 {
		sum.RecallCheck = noRecallCheckRan
	} else {
		sum.Rule += shapesRecallRule
	}
	gating := recalls
	if in.recallNotGating {
		if len(in.hostLost) > 0 {
			return sum, errors.New("-host-lost moves the runs of a check that gates their verdicts, and with -recall-not-gating no check does")
		}
		sum.Rule, sum.RecallNotGating, gating = shapesDryRunRule, true, nil
	}
	noResult := slices.Clone(in.hostLost)
	for _, h := range in.hostLost {
		switch {
		case slices.ContainsFunc(recalls, func(c shapeRecall) bool { return c.Copy == h.copy && c.DumpSnapshot.Equal(h.dump) }):
			return sum, fmt.Errorf("-host-lost %s: -recall gives that check's record, whose outcome says how it ended", recallKey(h.copy, h.dump))
		case !slices.ContainsFunc(judged, func(j judgedRun) bool { return j.run.Record.Copy == h.copy && j.run.Record.DumpSnapshot.Equal(h.dump) }):
			return sum, fmt.Errorf("-host-lost %s: no -run is of copy %s on that dump", recallKey(h.copy, h.dump), h.copy)
		}
	}
	for _, c := range gating {
		if c.Outcome == shapeRecallNoResult && c.Fault == "" {
			noResult = append(noResult, shapeHostLost{copy: c.Copy, dump: c.DumpSnapshot})
		}
	}
	commit := ""
	for _, j := range judged {
		if j.run.Record.Kind != shapeKindControl {
			commit = j.run.Record.ServerCommit
		}
	}
	for i := range judged {
		r := &judged[i].run
		r.NotCounted = r.Record.versionPassUnknown()
		if !r.Record.Kind.control() && r.Record.ServerCommit != commit {
			r.NotCounted = fmt.Sprintf("its server commit %s is not the campaign's, %s, so it no longer counts",
				cmp.Or(r.Record.ServerCommit, "none"), cmp.Or(commit, "none"))
		}
	}
	stamp := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	var unplaced []owedRun
	var plannedDumps []time.Time
	for _, p := range planned {
		plannedDumps = append(plannedDumps, p.DumpSnapshot)
		for _, w := range p.Waves {
			for _, r := range w.Runs {
				if slices.ContainsFunc(judged, func(j judgedRun) bool {
					return j.arg.Name == r.Name && j.run.Record.Wave == w.Wave && j.run.Record.DumpSnapshot.Equal(p.DumpSnapshot)
				}) {
					continue
				}
				copyName, moved := "prepared", false
				if i := slices.IndexFunc(p.Copies, func(c campaignPlanCopy) bool { return slices.Contains(c.Runs, r.Name) }); i >= 0 {
					copyName, moved = p.Copies[i].Copy, p.Copies[i].Moved
				}
				gone := slices.ContainsFunc(in.copyDied, func(c shapeHostLost) bool { return c.copy == copyName && c.dump.Equal(p.DumpSnapshot) })
				if r.CloneFits && !gone {
					continue
				}
				died := gone && !moved
				o := owedRun{shape: r.Name, kind: r.Kind, dump: p.DumpSnapshot, ownSteps: ((!r.CopyFits && r.LateCause != runLateForLoadRuling && r.LateCause != runLateForSearchIndexFix && r.LateCause != runLateForWalkDepth && r.LateCause != runLateForHold) || gone) && !r.RecallWait, died: died,
					reason: fmt.Sprintf("goes to the next dump: late for want of a place: every place it could take was held by runs ahead of it in the order until too late to make and patch its clone, planned in wave %d for %s, by its start_by %s", w.Wave, stamp(r.CloneStart), stamp(r.StartBy))}
				switch {
				case died:
					o.reason = fmt.Sprintf("goes to the next dump: its copy %s died before its clone, planned in wave %d for %s; it counts toward no stop and no hold", copyName, w.Wave, stamp(r.CloneStart))
				case gone:
					o.reason = fmt.Sprintf("goes to the next dump: late from its own steps: n4-48's Hyperdisk copy %s died before its clone, planned in wave %d for %s", copyName, w.Wave, stamp(r.CloneStart))
				case r.LateCause == runLateForLoadRuling:
					o.reason = fmt.Sprintf("goes to the next dump: late for INFRA-7170's architect's ruling on a neighbour database that holds the counted runs, either one not idle at the first dump's hour with no series in the replayed hour or one the neighbour profile holds because the catalog snapshot cannot read it, its clone planned in wave %d for %s, past its start_by %s; it counts toward no stop and no hold", w.Wave, stamp(r.CloneStart), stamp(r.StartBy))
				case r.LateCause == runLateForSearchIndexFix:
					o.reason = fmt.Sprintf("goes to the next dump: late for INFRA-7302's fix of its copy's search index build, until which its copy makes no clone, its clone planned in wave %d for %s, past its start_by %s; it counts toward no stop and no hold", w.Wave, stamp(r.CloneStart), stamp(r.StartBy))
				case r.LateCause == runLateForWalkDepth:
					o.reason = fmt.Sprintf("goes to the next dump: late for the word on how deep the campaign's runs walk the meaning graphs, until which no run is made, its clone planned in wave %d for %s, past its start_by %s; it counts toward no stop and no hold", w.Wave, stamp(r.CloneStart), stamp(r.StartBy))
				case r.LateCause == runLateForHold:
					o.reason = fmt.Sprintf("goes to the next dump: the word on the first run held it, and no word to start came by its start_by %s, its clone planned in wave %d for %s; it counts toward no stop and no hold", stamp(r.StartBy), w.Wave, stamp(r.CloneStart))
				case r.RecallWait:
					o.reason = fmt.Sprintf("goes to the next dump: late from its own steps only because its case's verdicts waited on a recall check that counts toward no hold, its clone planned in wave %d for %s, past its start_by %s; it counts toward no hold", w.Wave, stamp(r.CloneStart), stamp(r.StartBy))
				case o.ownSteps:
					o.reason = fmt.Sprintf("goes to the next dump: late from its own steps: its clone, planned in wave %d for %s, could not be made and patched by its start_by %s", w.Wave, stamp(r.CloneStart), stamp(r.StartBy))
				}
				unplaced = append(unplaced, o)
			}
		}
	}
	rule := ruleLateRuns(judged, unplaced, derives, plannedDumps, noResult)
	var recallVoided []int
	if !sum.RecallNotGating {
		recallVoided = ruleRecalls(judged, recalls)
	}
	copyStops, copyCampaign := ruleCopyStops(judged, gating, rule.dumps, preps)
	rule.campaign = append(rule.campaign, copyCampaign...)
	for _, more := range []map[string][]shapeHold{ruleLostReadings(judged, in.table), ruleUndecided(judged)} {
		for shape, holds := range more {
			rule.holds[shape] = append(rule.holds[shape], holds...)
			slices.SortStableFunc(rule.holds[shape], func(a, b shapeHold) int { return a.dump.Compare(b.dump) })
		}
	}
	sum.CopiesStopped, sum.CopiesHeldCheck = copyStops, heldChecks(judged, gating)
	copyStopped := map[string]bool{}
	for _, c := range append(slices.Clone(copyStops), sum.CopiesHeldCheck...) {
		for _, name := range c.Shapes {
			copyStopped[name] = true
		}
	}
	index := map[string]int{}
	first := map[string]shapeRun{}
	for _, j := range judged {
		arg, run, price := j.arg, j.run, j.price
		if run.Record.Kind.control() {
			sum.Controls = append(sum.Controls, shapeControl{Name: arg.Name, shapeRun: run})
			continue
		}
		i, seen := index[arg.Name]
		if !seen {
			i = len(sum.Shapes)
			index[arg.Name] = i
			s := shapeResult{Name: arg.Name, Case: arg.Case, Tier: run.Instance.Tier, Layout: run.Record.Layout, PriceRecord: price.record,
				PriceRegionalUSD: price.MonthlyUSD.Regional.Total, PriceZonalUSD: price.MonthlyUSD.Zonal.Total}
			if arg.Case == shapeAlone {
				if len(in.aloneExtras) == 0 {
					return sum, fmt.Errorf("shape %s runs alone, so its price holds the instances its neighbours would take: give each as -alone-extra", arg.Name)
				}
				s.ExtrasRegionalUSD, s.ExtrasZonalUSD = extras.MonthlyUSD.Regional.Total, extras.MonthlyUSD.Zonal.Total
				s.PriceRegionalUSD += s.ExtrasRegionalUSD
				s.PriceZonalUSD += s.ExtrasZonalUSD
			}
			if in.table != nil {
				if shape, ok := tableShapeOf(*in.table, arg, run.Record.Kind); ok {
					s.Notes = shapeNotes(shape)
				}
			}
			sum.Shapes = append(sum.Shapes, s)
		}
		s := &sum.Shapes[i]
		if run.VoidClass != voidInstanceDiffers {
			if ref, ok := first[arg.Name]; !ok {
				first[arg.Name] = run
			} else if diff := settingsDifferences(ref, run); len(diff) > 0 {
				return sum, fmt.Errorf("shape %s: run %s differs from its first run %s (%s): one shape's runs share a tier and every other setting, so a setting changed during a campaign makes a new shape, which runs in full under a NAME of its own",
					arg.Name, arg.Dir, ref.Dir, strings.Join(diff, "; "))
			}
		}
		run.Counted = run.counted()
		s.Runs = append(s.Runs, run)
		switch {
		case !run.counted():
		case run.Passes:
			s.CountedPasses++
		default:
			s.CountedFails++
		}
		if v := run.line(measureDBCPUP95); run.counted() && v != nil && (s.CPUP95 == nil || *v > *s.CPUP95) {
			s.CPUP95 = v
		}
		for _, l := range run.Lines {
			if run.counted() && l.State == measureFail && l.Value != nil && l.Limit != nil && *l.Value > *l.Limit && *l.Value <= *l.Limit*shapeNearMissShare {
				sum.NearMisses = append(sum.NearMisses, shapeNearMiss{Shape: arg.Name, Dir: run.Dir, Line: l.ID, Value: *l.Value, Limit: *l.Limit})
			}
		}
	}
	ruled := map[string]bool{}
	for _, by := range []map[string][]shapeHeldRuling{in.heldRulings, in.windowRulings} {
		for name := range by {
			ruled[name] = true
		}
	}
	for name := range ruled {
		i, ok := index[name]
		holds := len(rule.holds[name])
		if !ok || in.stopped[name] != "" || holds == 0 {
			flag := "-held-ruling"
			if len(in.heldRulings[name]) == 0 {
				flag = "-window-ruling"
			}
			return sum, fmt.Errorf("%s names %s, which neither the late-run rule, nor a second loss of its readings, nor an undecided run holds", flag, name)
		}
		owner, window, err := lastHoldRuling(in.heldRulings[name], in.windowRulings[name], holds)
		if err != nil {
			return sum, fmt.Errorf("the rulings on %s: %w", name, err)
		}
		sum.Shapes[i].HeldRuling, sum.Shapes[i].WindowRuling = owner, window
	}
	for _, flag := range []struct {
		name   string
		shapes map[string]string
	}{{"-stopped", in.stopped}, {"-stop-resolution", in.stopResolutions}} {
		for name := range flag.shapes {
			if _, ok := index[name]; ok {
				continue
			}
			var shape tableShape
			found := false
			if in.table != nil && flag.name == "-stopped" {
				shape, found = in.table.shape(name)
			}
			if !found {
				return sum, fmt.Errorf("%s names %s, which no -run gives and, for -stopped, no -table shape is", flag.name, name)
			}
			index[name] = len(sum.Shapes)
			sum.Shapes = append(sum.Shapes, shapeResult{Name: name, Case: shape.Case, Tier: shape.Tier, Layout: shape.Layout, Runs: []shapeRun{}, Notes: shapeNotes(shape)})
		}
	}
	for _, name := range in.asked {
		if _, ok := index[name]; !ok {
			return sum, fmt.Errorf("-second-run names %s, which no -run gives", name)
		}
	}
	for i := range sum.Shapes {
		s := &sum.Shapes[i]
		voided, rerun := voidStop(s.Runs)
		hold := ""
		if holds := rule.holds[s.Name]; len(holds) > 0 {
			hold = holds[len(holds)-1].why
		}
		s.Stopped = cmp.Or(in.stopped[s.Name], hold, voided)
		s.Held = in.stopped[s.Name] == "" && hold != ""
		r := s.ruling()
		switch {
		case r != nil && r.Ruling == shapeHeldFirst && in.stopResolutions[s.Name] == "":
			s.Stopped = ""
		case s.HeldRuling != nil:
			s.Stopped += "; " + s.rulingWords()
		}
		switch {
		case s.Stopped == "":
			s.StopResolution = rerun
		case s.HeldRuling != nil && r == nil:
		case in.stopResolutions[s.Name] != "":
			s.StopResolution = "the database owner's spec text or ruling: " + in.stopResolutions[s.Name]
		case r != nil && r.Ruling == shapeHeldStop:
			who := "the database owner's"
			if s.HeldRuling.Ruling == shapeHeldWindow {
				who = "the window's"
			}
			s.StopResolution = fmt.Sprintf("%s ruling on the hold, stop: %s", who, r.Reference)
		}
		s.Out = s.CountedFails > 0 || s.Stopped != ""
		s.Eligible = !s.Out && s.CountedPasses >= shapePassingRuns
	}
	if len(rule.campaign) > 0 {
		why := strings.Join(rule.campaign, "; ")
		sum.CampaignStopped = &why
	}
	var candidates []owedRun
	for _, i := range rule.moved {
		j := judged[i]
		candidates = append(candidates, owedRun{shape: j.arg.Name, kind: j.run.Record.Kind, dir: j.arg.Dir, dump: j.run.Record.DumpSnapshot, reason: j.run.LateRule})
	}
	for _, i := range recallVoided {
		j := judged[i]
		candidates = append(candidates, owedRun{shape: j.arg.Name, kind: j.run.Record.Kind, dir: j.arg.Dir, dump: j.run.Record.DumpSnapshot,
			reason: "goes to the next dump: " + j.run.VoidReasons[0]})
	}
	candidates = append(candidates, unplaced...)
	owed := map[string]bool{}
	for _, c := range candidates {
		control := c.kind.control()
		if i, ok := index[c.shape]; copyStopped[c.shape] || ok && !control && sum.Shapes[i].Stopped != "" {
			continue
		}
		takes := func(shape string, kind shapeRunKind, dump time.Time) bool {
			return shape == c.shape && (kind == c.kind || kind == "" || c.kind == "") && dump.After(c.dump)
		}
		if slices.ContainsFunc(judged, func(o judgedRun) bool { return takes(o.arg.Name, o.run.Record.Kind, o.run.Record.DumpSnapshot) }) ||
			slices.ContainsFunc(unplaced, func(o owedRun) bool { return takes(o.shape, o.kind, o.dump) }) {
			continue
		}
		sum.NextDump = append(sum.NextDump, shapeNextDumpRun{Shape: c.shape, Kind: c.kind, Dir: c.dir, DumpSnapshot: c.dump,
			WaitingSince: waitingSince(c, candidates, judged), Reason: c.reason})
		owed[c.shape] = owed[c.shape] || !control
	}
	for _, s := range sum.Shapes {
		if s.HeldRuling == nil || s.Stopped != "" {
			continue
		}
		for i := range sum.NextDump {
			if sum.NextDump[i].Shape == s.Name {
				sum.NextDump[i].HeldRuling = s.ruling().Ruling
			}
		}
	}
	for _, d := range derives {
		ready, room, err := moveWindow(d, judged, preps, planned)
		if err != nil {
			return sum, err
		}
		_, startBy := runWindow(ready)
		for _, name := range d.Shapes {
			why := ""
			switch {
			case d.late(ready, room):
				why = fmt.Sprintf("the move of its copy onto %s finished at %s, too late for a clone of it, made and patched and prewarmed in %s after it, to start a replay by %s, 24 hours after the prepared copy was ready at %s",
					d.DiskType, stamp(d.FinishedAt), room, stamp(startBy), stamp(ready))
			case slices.ContainsFunc(judged, func(o judgedRun) bool {
				return o.arg.Name == name && o.run.Late && o.run.Record.DumpSnapshot.Equal(d.DumpSnapshot)
			}):
				why = fmt.Sprintf("its run on its copy moved onto %s was late on dump %s", d.DiskType, stamp(d.DumpSnapshot))
			default:
				continue
			}
			if i, ok := index[name]; ok && sum.Shapes[i].Stopped != "" {
				continue
			}
			if slices.ContainsFunc(judged, func(o judgedRun) bool {
				return o.arg.Name == name && o.run.Record.DumpSnapshot.After(d.DumpSnapshot)
			}) || slices.ContainsFunc(sum.NextDumpRoutes, func(r shapeNextDumpRoute) bool { return r.Shape == name && r.DiskType == d.DiskType }) {
				continue
			}
			sum.NextDumpRoutes = append(sum.NextDumpRoutes, shapeNextDumpRoute{Shape: name, Route: shapeRouteRestore, DiskType: d.DiskType,
				Reason: why + ", so the next dump restores straight onto " + d.DiskType})
			owed[name] = true
		}
	}
	slices.SortStableFunc(sum.Shapes, compareShapePrice)
	for i := range sum.Shapes {
		sum.Shapes[i].State = shapeState(sum.Shapes[i], owed[sum.Shapes[i].Name])
	}
	sum.RecallMissed = standingMiss(gating, commit)
	if sum.CampaignStopped != nil {
		return sum, nil
	}
	for _, c := range []shapeCase{shapeShared, shapeAlone} {
		if slices.ContainsFunc(sum.Shapes, func(s shapeResult) bool { return s.Case == c }) {
			res := decideCase(&sum, c, owed, in.table, in.caseNone[c], in.awaited)
			if sum.RecallMissed != nil {
				res.Named, res.PriceRegionalUSD = nil, nil
			}
			sum.Cases = append(sum.Cases, res)
		}
	}
	for _, s := range sum.Shapes {
		if slices.Contains(in.asked, s.Name) && !s.Out {
			sum.SecondRunAsked = append(sum.SecondRunAsked, s.Name)
		}
	}
	decided, none := len(sum.Cases) > 0, []string{}
	for _, c := range sum.Cases {
		decided = decided && (c.Named != nil || c.WhyNone != nil)
		if c.WhyNone != nil {
			none = append(none, fmt.Sprintf("the %s case names none: %s", c.Case, *c.WhyNone))
		}
	}
	switch {
	case len(sum.Cases) > 0 && len(none) == len(sum.Cases):
		why := strings.Join(none, "; ")
		sum.CampaignStopped = &why
	case decided:
		for i, s := range sum.Shapes {
			if slices.ContainsFunc(sum.Cases, func(c shapeCaseResult) bool { return c.Named != nil && *c.Named == s.Name }) {
				sum.Named, sum.NamedLayout = &sum.Shapes[i].Name, &sum.Shapes[i].Layout
				break
			}
		}
	}
	if sum.Named != nil {
		sum.Provisional = provisionalRecall(gating, commit)
	}
	taken := in.taken
	if taken == "" && sum.Named != nil {
		taken = *sum.Named
	}
	if taken != "" {
		i := slices.IndexFunc(sum.Shapes, func(s shapeResult) bool { return s.Name == taken })
		if i < 0 {
			return sum, fmt.Errorf("-taken names %s, which no -run gives", taken)
		}
		s := &sum.Shapes[i]
		s.Taken, sum.Taken = true, &s.Name
		runs := slices.Clone(s.Runs)
		for _, c := range sum.Controls {
			if c.Name == s.Name {
				runs = append(runs, c.shapeRun)
			}
		}
		var why []string
		for _, r := range runs {
			switch {
			case !r.counted() || r.Passes:
			case r.ForLost != "":
				why = append(why, fmt.Sprintf("its %s run %s, owed for the readings its run %s lost, failed (%s)", r.Record.Kind, r.Dir, r.ForLost, strings.Join(r.Reasons, "; ")))
			case r.Record.Kind == shapeKindSecond:
				why = append(why, fmt.Sprintf("its second run %s failed (%s)", r.Dir, strings.Join(r.Reasons, "; ")))
			}
		}
		if s.Stopped != "" {
			why = append(why, "it is stopped: "+s.Stopped)
		}
		if len(why) > 0 {
			again := fmt.Sprintf("%s, the shape the database owner took, %s, so the owner takes a shape again", s.Name, strings.Join(why, "; and "))
			sum.TakeAgain = &again
		}
		for _, r := range runs {
			if !r.owesLost || s.Stopped != "" || copyStopped[s.Name] {
				continue
			}
			steps := []string{"1", "2"}
			for _, f := range r.Lost {
				if m := shapePrewarmStepFile.FindStringSubmatch(f); m != nil {
					steps = append(steps, m[1])
				}
			}
			reason := fmt.Sprintf("the shape the database owner takes runs its %s run again for the readings its run %s lost when its Job ended (%s): %s, on steps %s alone",
				r.Record.Kind, r.Dir, r.JobEnded, strings.Join(r.Lost, ", "), strings.Join(steps, ", "))
			if k := slices.IndexFunc(sum.NextDump, func(n shapeNextDumpRun) bool { return n.Shape == s.Name && n.Kind == r.Record.Kind }); k >= 0 {
				sum.NextDump[k].Steps, sum.NextDump[k].Reason = steps, sum.NextDump[k].Reason+"; "+reason
				continue
			}
			n := shapeNextDumpRun{Shape: s.Name, Kind: r.Record.Kind, Dir: r.Dir, DumpSnapshot: r.Record.DumpSnapshot, WaitingSince: r.Record.DumpSnapshot,
				Reason: reason, Steps: steps}
			if r := s.ruling(); r != nil {
				n.HeldRuling = r.Ruling
			}
			sum.NextDump = append(sum.NextDump, n)
		}
	}
	return sum, nil
}

func decideCase(sum *shapesSummary, c shapeCase, owed map[string]bool, table *shapeTable, specNone string, awaited map[string]string) shapeCaseResult {
	res := shapeCaseResult{Case: c}
	var shapes []*shapeResult
	for i := range sum.Shapes {
		if sum.Shapes[i].Case == c {
			shapes = append(shapes, &sum.Shapes[i])
		}
	}
	for _, s := range shapes {
		res.Shapes = append(res.Shapes, s.Name)
	}
	var cheapestEligible *shapeResult
	if i := slices.IndexFunc(shapes, func(s *shapeResult) bool { return s.Eligible }); i >= 0 {
		cheapestEligible = shapes[i]
	}
	var holder *shapeResult
	if i := slices.IndexFunc(shapes, func(s *shapeResult) bool { return !s.Out && !s.Eligible && s.CountedPasses > 0 }); i >= 0 {
		holder = shapes[i]
	}
	hosts := map[string]shapeVerdictWave{}
	if !sum.RecallNotGating {
		hosts = recallHostWaves(*sum)
	}
	var earliest *shapeVerdictWave
	for _, s := range shapes {
		if w, ok := firstPassWave(*s, hosts); ok && (earliest == nil || w.compare(*earliest) < 0) {
			earliest = &w
		}
	}
	secondRun := func(s *shapeResult) bool {
		if s == holder {
			return true
		}
		w, _ := firstPassWave(*s, hosts)
		return w.compare(*earliest) > 0 && s.PriceRegionalUSD <= holder.PriceRegionalUSD
	}
	stoppedCopy := map[string]string{}
	for _, cs := range append(slices.Clone(sum.CopiesStopped), sum.CopiesHeldCheck...) {
		for _, name := range cs.Shapes {
			stoppedCopy[name] = cs.Copy
		}
	}
	for _, s := range shapes {
		if s.Out || s.Eligible {
			continue
		}
		costsNoMore := cheapestEligible == nil || s.PriceRegionalUSD <= cheapestEligible.PriceRegionalUSD
		if costsNoMore {
			res.Waiting = append(res.Waiting, s.Name)
			sum.Waiting = append(sum.Waiting, s.Name)
		}
		switch {
		case stoppedCopy[s.Name] != "":
		case owed[s.Name]:
		case slices.ContainsFunc(s.Runs, func(r shapeRun) bool { return r.Pending != "" }):
			sum.Pending = append(sum.Pending, s.Name)
		case s.CountedPasses == 0:
			sum.Rerun = append(sum.Rerun, s.Name)
		case costsNoMore && secondRun(s):
			sum.SecondRuns = append(sum.SecondRuns, s.Name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(awaited)) {
		if shapeCase(awaited[name]) == c && !slices.Contains(res.Shapes, name) {
			res.Waiting = append(res.Waiting, name)
			sum.Waiting = append(sum.Waiting, name)
		}
	}
	var copyWaits []string
	for _, s := range shapes {
		if s.Stopped != "" && s.StopResolution == "" {
			res.StoppedOut = append(res.StoppedOut, s.Name)
		}
		if cp := stoppedCopy[s.Name]; cp != "" && slices.Contains(res.Waiting, s.Name) {
			copyWaits = append(copyWaits, fmt.Sprintf("%s (copy %s)", s.Name, cp))
		}
	}
	switch {
	case len(res.StoppedOut) > 0:
		why := fmt.Sprintf("%s, stopped or held with no posted resolution, makes the case wait for the architect", strings.Join(res.StoppedOut, ", "))
		res.Blocked = &why
	case len(copyWaits) > 0:
		why := fmt.Sprintf("%s, whose copy's runs are stopped or held for its recall check, makes the case wait for the architect", strings.Join(copyWaits, ", "))
		res.Blocked = &why
	case cheapestEligible != nil && len(res.Waiting) == 0:
		price := cheapestEligible.PriceRegionalUSD
		res.Named, res.PriceRegionalUSD = &cheapestEligible.Name, &price
	case cheapestEligible != nil || len(res.Waiting) > 0:
	default:
		if specNone != "" {
			why := "the database owner's spec says the case names none: " + specNone
			res.WhyNone = &why
			break
		}
		res.LadderNext = true
		if table == nil {
			break
		}
		ladder := table.Ladders[c]
		if i := slices.IndexFunc(ladder, func(tier string) bool {
			return !slices.ContainsFunc(shapes, func(s *shapeResult) bool { return s.Tier == tier })
		}); i >= 0 {
			shape, _ := table.ladderShape(c, ladder[i])
			res.LadderTier, res.LadderName = &ladder[i], &shape.Name
			break
		}
		why := "every shape of the case failed a counted run, its ladder's last tier included, so no candidate of the case meets the database CPU and search limits"
		res.LadderNext, res.NoCandidate, res.WhyNone = false, true, &why
	}
	return res
}

const shapeNearMissShare = 1.10

func (r shapeRun) counted() bool {
	return r.Undecided == "" && r.countsOnceDecided()
}

func (r shapeRun) countsOnceDecided() bool {
	return !r.Late && !r.NextDump && !r.Void && r.NotCounted == "" && r.Pending == ""
}

func (r shapeRun) line(id string) *float64 {
	if i := slices.IndexFunc(r.Lines, func(l shapeLine) bool { return l.ID == id }); i >= 0 {
		return r.Lines[i].Value
	}
	return nil
}

func settingsDifferences(ref, run shapeRun) []string {
	var diff []string
	differs := func(what string, got, want any) {
		diff = append(diff, fmt.Sprintf("%s %v, not %v", what, got, want))
	}
	a, b := ref.Instance, run.Instance
	for _, f := range []struct {
		what      string
		got, want any
	}{
		{"tier", b.Tier, a.Tier}, {"edition", b.Edition, a.Edition}, {"availability", b.AvailabilityType, a.AvailabilityType},
		{"disk type", b.DataDiskType, a.DataDiskType}, {"disk of GB", b.DataDiskSizeGb, a.DataDiskSizeGb},
		{"provisioned IOPS", b.DataDiskProvisionedIops, a.DataDiskProvisionedIops},
		{"provisioned MiB/s", b.DataDiskProvisionedThroughput, a.DataDiskProvisionedThroughput},
		{"data cache enabled", b.DataCacheEnabled, a.DataCacheEnabled}, {"layout", run.Record.Layout, ref.Record.Layout},
	} {
		if f.got != f.want {
			differs(f.what, f.got, f.want)
		}
	}
	if ref.env != nil && run.env != nil && !maps.Equal(ref.env, run.env) {
		differs("server settings", run.env, ref.env)
	}
	return diff
}

func tableShapeOf(t shapeTable, arg shapeRunArg, kind shapeRunKind) (tableShape, bool) {
	if tier, ok := ladderTierOf(t, arg, kind); ok {
		shape, err := t.ladderShape(arg.Case, tier)
		return shape, err == nil
	}
	return t.shape(arg.Name)
}

func shapeNotes(s tableShape) []string {
	var notes []string
	if s.DataCacheGB > 0 || strings.Contains(strings.ToUpper(s.Edition), "PLUS") {
		notes = append(notes, "edition, machine family, memory and data cache change together, so the row reads them as one bundle")
	}
	if s.Layout == "A'" || s.Layout == "A′" {
		notes = append(notes, "the full vector in the row (A′): its relations' bytes differ from A's, so its disk, hot set and prewarm bytes are its own")
	}
	if s.Scope == "rerank" {
		notes = append(notes, "its prewarm runs in the rerank scope, compared with the graphs scope")
	} else {
		notes = append(notes, "its prewarm runs in one scope, so the row holds no comparison of scopes")
	}
	return notes
}

func (l shapeLimits) given() map[string]float64 {
	out := map[string]float64{}
	for id, v := range map[string]float64{measureDBCPUP95: l.cpuP95, measureDBCPUMax: l.cpuMax,
		"search p95": l.searchP95, "search p99": l.searchP99, "search 5xx_rate": l.search5xx} {
		if v > 0 {
			out[id] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

type shapeVerdictWave struct {
	dump time.Time
	wave int
}

func (a shapeVerdictWave) compare(b shapeVerdictWave) int {
	return cmp.Or(a.dump.Compare(b.dump), cmp.Compare(a.wave, b.wave))
}

func recallKey(copyName string, dump time.Time) string {
	return copyName + "@" + dump.UTC().Format(time.RFC3339)
}

func recallHostWaves(sum shapesSummary) map[string]shapeVerdictWave {
	records := map[string]shapeRunRecord{}
	for _, s := range sum.Shapes {
		for _, r := range s.Runs {
			records[r.Dir] = r.Record
		}
	}
	for _, c := range sum.Controls {
		records[c.Dir] = c.Record
	}
	waves := map[string]shapeVerdictWave{}
	for _, rc := range sum.Recalls {
		if h, ok := records[rc.Host]; ok {
			waves[recallKey(rc.Copy, rc.DumpSnapshot)] = shapeVerdictWave{dump: h.DumpSnapshot, wave: h.Wave}
		}
	}
	return waves
}

func firstPassWave(s shapeResult, hosts map[string]shapeVerdictWave) (shapeVerdictWave, bool) {
	var first shapeVerdictWave
	found := false
	for _, r := range s.Runs {
		if !r.counted() || !r.Passes {
			continue
		}
		w := shapeVerdictWave{dump: r.Record.DumpSnapshot, wave: r.Record.Wave}
		if h, ok := hosts[recallKey(r.Record.checkedCopy(), r.Record.DumpSnapshot)]; ok && h.compare(w) > 0 {
			w = h
		}
		if !found || w.compare(first) < 0 {
			first, found = w, true
		}
	}
	return first, found
}

func tableRestarts(t shapeTable, arg shapeRunArg, kind shapeRunKind) []string {
	var want []string
	if shape, ok := tableShapeOf(t, arg, kind); ok && kind.firstSteps() {
		nth := map[string]int{}
		for _, r := range shape.Restarts {
			k, _, _ := strings.Cut(r, ":")
			id := k
			if nth[k]++; nth[k] > 1 {
				id = fmt.Sprintf("%s-%d", k, nth[k])
			}
			want = append(want, "prewarm-"+id+".json")
		}
	}
	return want
}

// holdPlan names the records that each planned step of a dry run's run leaves, from -planned-records or
// else -table's restarts, and those that the run does not hold. Its verdict stays as it is: a dry run is
// complete by its steps, and a run counts by its measured hour.
func (run *shapeRun) holdPlan(arg shapeRunArg, planned string, table *shapeTable) {
	if run.Late || !run.Record.Kind.firstSteps() {
		return
	}
	switch {
	case planned != "":
		run.Planned = strings.Split(planned, ",")
	case table != nil:
		run.Planned = append([]string{shapeRecordFile}, tableRestarts(*table, arg, run.Record.Kind)...)
	}
	for _, name := range run.Planned {
		if _, err := os.Stat(filepath.Join(arg.Dir, name)); errors.Is(err, os.ErrNotExist) {
			run.Lacks = append(run.Lacks, name)
		}
	}
}

// stepsNotShown is why no counted run of a dry run's shape is shown to have gone through every planned
// step, "" where one has. A run that does not count is named with what it lacks too: its repeat has to
// leave those records.
func (s shapeResult) stepsNotShown() string {
	var why []string
	for _, r := range s.Runs {
		if r.Late || !r.Record.Kind.firstSteps() {
			continue
		}
		run, lacks := "its run "+r.Dir, strings.Join(r.Lacks, ", ")
		if !r.counted() {
			run += ", which does not count,"
		}
		switch {
		case len(r.Planned) == 0:
			why = append(why, "for "+run+" nothing names its planned steps")
		case lacks == "" && r.counted():
			return ""
		case lacks == "":
			why = append(why, run+" holds a record of every planned step")
		case r.JobRunning && slices.ContainsFunc(r.Lacks, shapePrewarmStepFile.MatchString):
			why = append(why, run+" had not ended when its files were last read: restarts not run yet, no record yet of "+lacks)
		case r.JobRunning:
			why = append(why, run+" had not ended when its files were last read: no record yet of "+lacks)
		default:
			why = append(why, run+" holds no record of "+lacks)
		}
	}
	return cmp.Or(strings.Join(why, "; "), "it has no run that took the steps after the hour")
}

type shapeHold struct {
	dump time.Time
	why  string
}

// ruleUndecided holds the shape of each run that waits for the architect's verdict, so that no further run,
// no next tier and no name rests on it before.
func ruleUndecided(runs []judgedRun) map[string][]shapeHold {
	holds := map[string][]shapeHold{}
	for _, j := range runs {
		if r := j.run; r.Undecided != "" && r.countsOnceDecided() && !r.Record.Kind.control() {
			holds[j.arg.Name] = append(holds[j.arg.Name], shapeHold{dump: r.Record.DumpSnapshot, why: fmt.Sprintf("held: its %s run %s is %s", r.Record.Kind, j.arg.Dir, r.Undecided)})
		}
	}
	return holds
}

func ruleLostReadings(runs []judgedRun, t *shapeTable) map[string][]shapeHold {
	order := make([]int, len(runs))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		ra, rb := runs[a].run.Record, runs[b].run.Record
		return shapeVerdictWave{dump: ra.DumpSnapshot, wave: ra.Wave}.compare(shapeVerdictWave{dump: rb.DumpSnapshot, wave: rb.Wave})
	})
	type key struct {
		shape string
		kind  shapeRunKind
	}
	owing := map[key]int{}
	holds := map[string][]shapeHold{}
	for _, i := range order {
		j := &runs[i]
		k := key{j.arg.Name, j.run.Record.Kind}
		o, owed := owing[k]
		if j.run.JobEnded != "" {
			want := append(tableRestarts(*t, j.arg, k.kind), relatedChecksFile)
			if owed {
				want = runs[o].run.Lost
			}
			for _, name := range want {
				if _, err := os.Stat(filepath.Join(j.arg.Dir, name)); errors.Is(err, os.ErrNotExist) {
					j.run.Lost = append(j.run.Lost, name)
				}
			}
		}
		if j.run.Late || j.run.NextDump || j.run.Void || j.run.NotCounted != "" {
			continue
		}
		if owed {
			j.run.ForLost = runs[o].arg.Dir
			delete(owing, k)
			if len(j.run.Lost) == 0 {
				runs[o].run.ReadFrom = j.arg.Dir
			} else {
				holds[k.shape] = append(holds[k.shape], shapeHold{dump: j.run.Record.DumpSnapshot,
					why: fmt.Sprintf("held: its readings %s were lost twice, by its %s run %s and then by %s, the run owed for them; the database owner rules on it",
						strings.Join(j.run.Lost, ", "), k.kind, runs[o].arg.Dir, j.arg.Dir)})
			}
		}
		if len(j.run.Lost) > 0 {
			owing[k] = i
		}
	}
	for _, i := range owing {
		runs[i].run.owesLost = true
	}
	return holds
}

func voidStop(runs []shapeRun) (stop, resolved string) {
	serverCPU := 0
	var prev shapeRun
	for i, r := range runs {
		if r.Late || r.NextDump || r.NotCounted != "" || r.Undecided != "" || r.Pending != "" || r.VoidClass == voidRecall {
			continue
		}
		why := ""
		switch {
		case !r.Void:
		case r.VoidClass == voidServerCPU:
			if serverCPU++; serverCPU == 2 {
				why = "a second run was void for a Dispatch server's CPU, after its rerun on a larger fleet"
			}
		case prev.Void && prev.VoidClass != voidServerCPU:
			why = fmt.Sprintf("two runs in a row were void, for %s and then %s", prev.VoidClass, r.VoidClass)
		}
		prev = r
		if why == "" {
			continue
		}
		k := slices.IndexFunc(runs[i+1:], shapeRun.counted)
		if k < 0 {
			return why, ""
		}
		resolved = fmt.Sprintf("its rerun %s after its stop (%s)", runs[i+1+k].Dir, why)
		serverCPU, prev = 0, shapeRun{}
	}
	return "", resolved
}

type judgedRun struct {
	arg      shapeRunArg
	run      shapeRun
	price    shapePrice
	hostLost bool
}

type owedRun struct {
	shape    string
	kind     shapeRunKind
	dir      string
	dump     time.Time
	reason   string
	ownSteps bool
	died     bool
}

func waitingSince(c owedRun, owed []owedRun, judged []judgedRun) time.Time {
	same := func(shape string, kind shapeRunKind) bool {
		return shape == c.shape && (kind == c.kind || kind == "" || c.kind == "")
	}
	var earlier []owedRun
	for _, o := range owed {
		if same(o.shape, o.kind) && o.dump.Before(c.dump) {
			earlier = append(earlier, o)
		}
	}
	slices.SortFunc(earlier, func(a, b owedRun) int { return b.dump.Compare(a.dump) })
	since := c.dump
	for _, e := range earlier {
		if !e.dump.Before(since) {
			continue
		}
		if slices.ContainsFunc(judged, func(j judgedRun) bool {
			at := j.run.Record.DumpSnapshot
			return same(j.arg.Name, j.run.Record.Kind) && !j.run.NextDump && at.After(e.dump) && !at.After(since)
		}) {
			break
		}
		since = e.dump
	}
	return since
}

var shapePrewarmMessages = []string{prewarmStartMessage, prewarmDoneMessage, prewarmSessionMessage}

func readStillCold(dir string) (*shapeStillCold, error) {
	rec, _, err := readStepFile[shapeSettings](filepath.Join(dir, shapeRecordFile), "shape record", "a shape record", true)
	if err != nil {
		return nil, err
	}
	step := cmp.Or(rec.VoidStep, rec.LateStep)
	cold := &shapeStillCold{Graphs: []shapeColdGraph{}, Log: shapeStepFile(shapePrewarmLogFile, step), PassLines: []string{}}
	warm, _, err := readStepFile[shapeGraphsWarm](filepath.Join(dir, shapeStepFile(shapeGraphsWarmFile, step)), "graphs", "a graph-walkable output", true)
	if err != nil {
		return nil, err
	}
	for _, g := range warm.Graphs {
		if g.Large && !g.Walkable {
			cold.Graphs = append(cold.Graphs, shapeColdGraph{Partition: g.Partition, Graph: g.Graph, Kind: g.Kind, KindKey: g.KindKey, Bound: g.Bound, Why: g.Why})
		}
	}
	f, err := os.Open(filepath.Join(dir, cold.Log))
	if errors.Is(err, os.ErrNotExist) {
		cold.LogAbsent = true
		return cold, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		line := sc.Text()
		if slices.ContainsFunc(shapePrewarmMessages, func(m string) bool { return strings.Contains(line, m) }) {
			cold.PassLines = append(cold.PassLines, line)
		}
	}
	return cold, sc.Err()
}

type lateRuling struct {
	holds    map[string][]shapeHold
	moved    []int
	campaign []string
	dumps    []time.Time
}

func ruleLateRuns(runs []judgedRun, unplaced []owedRun, derives []shapeDerive, planned []time.Time, noResult []shapeHostLost) lateRuling {
	rule := lateRuling{holds: map[string][]shapeHold{}}
	stamp := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	var dumps []time.Time
	addDump := func(t time.Time) {
		if !slices.ContainsFunc(dumps, t.Equal) {
			dumps = append(dumps, t)
		}
	}
	for _, j := range runs {
		addDump(j.run.Record.DumpSnapshot)
	}
	for _, d := range derives {
		addDump(d.DumpSnapshot)
	}
	for _, t := range planned {
		addDump(t)
	}
	slices.SortFunc(dumps, time.Time.Compare)
	rule.dumps = dumps
	late := make([]map[string][]string, len(dumps))
	for d := range late {
		late[d] = map[string][]string{}
	}
	for i := range runs {
		j := &runs[i]
		rec := j.run.Record
		if why := j.run.copyVoid(); why != "" {
			j.run.NextDump = true
			j.run.LateRule = fmt.Sprintf("goes to the next dump: its copy %s is void, %s; it counts toward no stop and no hold", rec.Copy, why)
			rule.moved = append(rule.moved, i)
			continue
		}
		if !j.run.Late {
			continue
		}
		j.run.NextDump, j.run.LateRule = true, "goes to the next dump: the late-run rule's late run"
		rule.moved = append(rule.moved, i)
		if rec.Kind.control() || j.run.LateCause == runLateForPlace || j.run.LateCause == runLateForLoadRuling {
			continue
		}
		ran := "with no measured prewarm"
		if j.run.PrewarmRanS != nil {
			ran = "its prewarm running " + (time.Duration(*j.run.PrewarmRanS) * time.Second).String()
		}
		d := slices.IndexFunc(dumps, rec.DumpSnapshot.Equal)
		late[d][j.arg.Name] = append(late[d][j.arg.Name], ran)
	}
	for _, u := range unplaced {
		if u.ownSteps && !u.died && !u.kind.control() {
			d := slices.IndexFunc(dumps, u.dump.Equal)
			late[d][u.shape] = append(late[d][u.shape], "late from its own steps, with no run")
		}
	}
	for i := range runs {
		j := &runs[i]
		rec := j.run.Record
		if j.run.NextDump || rec.Kind == shapeKindControl || !slices.ContainsFunc(noResult, func(h shapeHostLost) bool { return h.copy == rec.checkedCopy() && h.dump.Equal(rec.DumpSnapshot) }) {
			continue
		}
		j.hostLost, j.run.NextDump = true, true
		j.run.LateRule = fmt.Sprintf("goes to the next dump: late for want of a place: its copy %s's recall check on dump %s has no result and no run of the copy at the head's build on that dump is left to host it; it counts toward no stop and no hold",
			rec.checkedCopy(), stamp(rec.DumpSnapshot))
		rule.moved = append(rule.moved, i)
	}
	together := func(j judgedRun) bool { return j.run.Record.Kind == shapeKindSecond || j.run.Record.Kind.control() }
	for i := range runs {
		j := &runs[i]
		if j.run.NextDump || !together(*j) {
			continue
		}
		rec := j.run.Record
		k := slices.IndexFunc(runs, func(o judgedRun) bool {
			r := o.run.Record
			return (o.run.Late || o.hostLost) && o.run.NextDump && together(o) && o.arg.Case == j.arg.Case && r.Copy == rec.Copy && r.Wave == rec.Wave && r.DumpSnapshot.Equal(rec.DumpSnapshot)
		})
		if k >= 0 {
			j.run.NextDump = true
			j.run.LateRule = fmt.Sprintf("goes to the next dump with %s, the late %s run of its wave: a second run and its two controls run together", runs[k].arg.Name, runs[k].run.Record.Kind)
			rule.moved = append(rule.moved, i)
		}
	}
	var shapes []string
	for _, l := range late {
		for shape := range l {
			if !slices.Contains(shapes, shape) {
				shapes = append(shapes, shape)
			}
		}
	}
	slices.Sort(shapes)
	for _, shape := range shapes {
		row := 0
		for d := range dumps {
			if len(late[d][shape]) == 0 {
				row = 0
				continue
			}
			if row++; row < 2 {
				continue
			}
			row = 0
			again := ""
			if len(rule.holds[shape]) > 0 {
				again = " again"
			}
			rule.holds[shape] = append(rule.holds[shape], shapeHold{dump: dumps[d], why: fmt.Sprintf("held%s: the late-run rule's two late dumps in a row: on dump %s a run of it was late, %s, and on the dump before, %s, a run of it was late, %s; its measured prewarm times are posted for the database owner",
				again, stamp(dumps[d]), strings.Join(late[d][shape], "; "), stamp(dumps[d-1]), strings.Join(late[d-1][shape], "; "))})
		}
	}
	return rule
}

func compareShapePrice(a, b shapeResult) int {
	cpu := func(s shapeResult) float64 {
		if s.CPUP95 == nil {
			return math.Inf(1)
		}
		return *s.CPUP95
	}
	return cmp.Or(cmp.Compare(a.PriceRegionalUSD, b.PriceRegionalUSD), cmp.Compare(cpu(a), cpu(b)),
		cmp.Compare(a.PriceZonalUSD, b.PriceZonalUSD), cmp.Compare(a.Name, b.Name))
}

const noRecallCheckRan = "no recall check ran, the plan asks for none, and recall was not measured at this size"

func dryRunWords(sum shapesSummary) string {
	what := "a dry run"
	if sum.Rehearsal != "" {
		what = "a rehearsal of the dry run"
	}
	if slices.ContainsFunc(sum.Shapes, func(s shapeResult) bool {
		return slices.ContainsFunc(s.Runs, func(r shapeRun) bool { return r.CopySourceKind == copySourceSeed })
	}) {
		what += " on the seed"
	}
	if sum.RecallCheck != "" {
		return "this is " + what + ", which chooses no shape; " + sum.RecallCheck
	}
	var checks []string
	ended := map[string]bool{}
	for _, c := range sum.Recalls {
		ended[recallKey(c.Copy, c.DumpSnapshot)] = true
		checks = append(checks, fmt.Sprintf("the recall check of the copy %s (dump %s%s) ended %s", c.Copy, c.DumpSnapshot.UTC().Format(time.RFC3339), ruledBy(c.Outcome == shapeRecallPass, c.DecidedBy), c.Outcome))
	}
	for _, s := range sum.Shapes {
		for _, r := range s.Runs {
			key := recallKey(r.Record.checkedCopy(), r.Record.DumpSnapshot)
			if !ended[key] && r.Record.Copy != "" {
				ended[key] = true
				checks = append(checks, fmt.Sprintf("the recall check of the copy %s (dump %s) has given no record", r.Record.checkedCopy(), r.Record.DumpSnapshot.UTC().Format(time.RFC3339)))
			}
		}
	}
	return "this is " + what + ", which chooses no shape and lets no recall check gate a verdict: " + strings.Join(checks, ", ")
}

func dryRunDecision(sum shapesSummary) string {
	ended := ""
	switch {
	case sum.CampaignStopped != nil:
		ended = "its runs stopped: " + *sum.CampaignStopped
	case sum.Named != nil:
		ended = fmt.Sprintf("its runs followed the rule until it ended at %s, layout %s, which is no choice of a shape", *sum.Named, *sum.NamedLayout)
	default:
		cases := []string{"the rule has not ended"}
		for _, c := range sum.Cases {
			outcome := caseOutcome(c)
			if c.Named != nil {
				outcome = "ends at " + *c.Named
			}
			cases = append(cases, fmt.Sprintf("the %s case %s", c.Case, outcome))
		}
		ended = strings.Join(cases, "; ")
	}
	var incomplete []string
	for _, s := range sum.Shapes {
		if len(s.Runs) == 0 {
			continue
		}
		if why := s.stepsNotShown(); why != "" {
			incomplete = append(incomplete, s.Name+": "+why)
		}
	}
	text := dryRunWords(sum)
	if len(incomplete) > 0 {
		text += "; it is not complete, since of each shape one counted run must show every planned step: " + strings.Join(incomplete, "; ")
	}
	return text + "; " + ended
}

func shapesDecision(sum shapesSummary) string {
	if sum.RecallNotGating {
		return dryRunDecision(sum)
	}
	switch {
	case sum.CampaignStopped != nil && sum.RecallMissed != nil:
		return "the campaign stopped: " + *sum.CampaignStopped + "; and " + *sum.RecallMissed
	case sum.CampaignStopped != nil:
		return "the campaign stopped: " + *sum.CampaignStopped
	case sum.RecallMissed != nil:
		return "no shape is named: " + *sum.RecallMissed
	case sum.Named != nil && sum.Provisional != nil:
		return fmt.Sprintf("the named shape is %s, layout %s, provisional, since %s", *sum.Named, *sum.NamedLayout, *sum.Provisional)
	case sum.Named != nil:
		return fmt.Sprintf("the named shape is %s, layout %s", *sum.Named, *sum.NamedLayout)
	}
	var cases []string
	for _, c := range sum.Cases {
		cases = append(cases, fmt.Sprintf("the %s case %s", c.Case, caseOutcome(c)))
	}
	if len(cases) == 0 {
		return "no shape is named yet"
	}
	return "no shape is named yet: " + strings.Join(cases, "; ")
}

func caseOutcome(c shapeCaseResult) string {
	switch {
	case c.Named != nil:
		return "names " + *c.Named
	case c.WhyNone != nil:
		return "names none: " + *c.WhyNone
	case c.Blocked != nil:
		return "waits for the architect, its next tier blocked: " + *c.Blocked
	case c.LadderNext && c.LadderTier != nil:
		return fmt.Sprintf("has every shape failed, so its next wave adds its ladder's next tier, %s, as %s", *c.LadderTier, *c.LadderName)
	case c.LadderNext:
		return "has every shape failed, so its next wave adds its ladder's next tier"
	}
	return "names no shape yet"
}

func nextShapeRuns(sum shapesSummary) string {
	if sum.CampaignStopped != nil || sum.RecallMissed != nil {
		return ""
	}
	var next []string
	ends := "is named in"
	if sum.RecallNotGating {
		ends = "ends"
	}
	for _, c := range sum.Cases {
		i := slices.IndexFunc(sum.Shapes, func(s shapeResult) bool { return s.Case == c.Case && s.Eligible })
		if i >= 0 && c.Named == nil && c.Blocked == nil {
			next = append(next, sum.Shapes[i].Name+" is eligible and "+ends+" the "+string(c.Case)+" case once "+strings.Join(c.Waiting, ", ")+", none costing more, is out")
		}
	}
	if len(sum.SecondRuns) > 0 {
		next = append(next, strings.Join(sum.SecondRuns, ", ")+" runs again for its next passing run")
	}
	if len(sum.SecondRunAsked) > 0 {
		next = append(next, strings.Join(sum.SecondRunAsked, ", ")+" runs the second run asked for")
	}
	if len(sum.Rerun) > 0 {
		next = append(next, strings.Join(sum.Rerun, ", ")+" has no counted run yet, so each runs again")
	}
	if len(sum.Pending) > 0 {
		next = append(next, strings.Join(sum.Pending, ", ")+" waits on the rest of a run's record, on the architect for a harness fault, or on a later record of a recall check that was given, before it runs again")
	}
	var owed []string
	for _, n := range sum.NextDump {
		owed = append(owed, fmt.Sprintf("%s's %s run", n.Shape, cmp.Or(string(n.Kind), "planned")))
	}
	if len(owed) > 0 {
		next = append(next, "the next dump owes "+strings.Join(owed, ", "))
	}
	var routes []string
	for _, r := range sum.NextDumpRoutes {
		routes = append(routes, fmt.Sprintf("%s on a %s straight onto %s", r.Shape, r.Route, r.DiskType))
	}
	if len(routes) > 0 {
		next = append(next, "the next dump runs "+strings.Join(routes, ", "))
	}
	return strings.Join(next, "; ")
}

func renderShapesMarkdown(sum shapesSummary) string {
	var b strings.Builder
	if sum.Rehearsal != "" {
		fmt.Fprintf(&b, "**This report is of a rehearsal (%s), which writes no counted run and whose records are not the dry run's record.**\n\n", sum.Rehearsal)
	}
	b.WriteString("# Candidate shapes at ten times\n\n")
	takes, named := ", the shape the database owner takes", "Named"
	checksRule := "A recall check's record that is given decides for its copy's runs on its dump: a check that missed voids them, and no shape is named while any copy's check that missed stands at the campaign's server commit; a check stopped at its limit with no form below its floor is no pass, and its copy's runs count, provisionally, where no check at its server commit missed; a check with no result and no run left to host it moves its copy's runs on that dump to the next dump."
	if sum.RecallNotGating {
		words := dryRunWords(sum)
		fmt.Fprintf(&b, "**%s.**\n\n", strings.ToUpper(words[:1])+words[1:])
		takes, named = "", "Rule ended at"
		checksRule = "No check gates a verdict in a dry run: a run's verdict stands whatever its copy's check gave."
	}
	if sum.RecallCheck != "" {
		checksRule = strings.ToUpper(sum.RecallCheck[:1]) + sum.RecallCheck[1:] + "."
	}
	fmt.Fprintf(&b, "Rule: %s.\n\n", sum.Rule)
	fmt.Fprintf(&b, "**Decision: %s.**\n\n", shapesDecision(sum))
	if sum.Taken != nil {
		fmt.Fprintf(&b, "The layout and search-load runs are %s's%s.\n\n", *sum.Taken, takes)
	}
	if sum.TakeAgain != nil {
		fmt.Fprintf(&b, "**The database owner takes a shape again:** %s.\n\n", *sum.TakeAgain)
	}
	if next := nextShapeRuns(sum); next != "" {
		fmt.Fprintf(&b, "Next: %s.\n\n", next)
	}
	yes := func(v bool) string {
		if v {
			return "yes"
		}
		return "no"
	}
	num := func(v *float64) string {
		if v == nil {
			return "-"
		}
		return fmt.Sprintf("%.4g", *v)
	}
	exact := func(v *float64) string {
		if v == nil {
			return "-"
		}
		return strconv.FormatFloat(*v, 'f', -1, 64)
	}
	str := func(v *string) string {
		if v == nil {
			return "-"
		}
		return *v
	}
	stamp := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	b.WriteString("| Case | Shapes | " + named + " | Regional $/month | Why none | Ladder's next tier | As run | Stopped out | Blocked |\n| --- | --- | --- | ---: | --- | --- | --- | --- | --- |\n")
	for _, c := range sum.Cases {
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s | %s | %s | %s |\n", c.Case, strings.Join(c.Shapes, ", "), str(c.Named), exact(c.PriceRegionalUSD),
			str(c.WhyNone), str(c.LadderTier), str(c.LadderName), strings.Join(c.StoppedOut, ", "), str(c.Blocked))
	}
	b.WriteString("\nRuns are zonal and priced regional: the write lines run faster on a zonal disk than on production's regional one. " +
		"A case lists its shapes by regional price, then the lower highest CPU p95 of its counted runs, and its price is its named shape's. " +
		"A shape alone's price, and so the alone case's, holds the other databases' own instance.\n\n")
	b.WriteString("| Shape | Case | Tier | Layout | Regional $/month | Zonal $/month | Of which neighbour instances (regional) | Highest CPU p95 of counted runs | Counted runs | Counted passes | Counted fails | Void runs | Late runs | State | Resolution | Stopped | Eligible | Notes |\n")
	b.WriteString("| --- | --- | --- | --- | ---: | ---: | ---: | ---: | --- | ---: | ---: | ---: | ---: | --- | --- | --- | --- | --- |\n")
	for _, s := range sum.Shapes {
		void, late := 0, 0
		for _, r := range s.Runs {
			switch {
			case r.Late:
				late++
			case r.Void:
				void++
			}
		}
		var counted []string
		for _, r := range s.Runs {
			if !r.Counted {
				continue
			}
			verdict := "fail"
			if r.Passes {
				verdict = "pass"
			}
			counted = append(counted, fmt.Sprintf("%s: %s, CPU p95 %s", r.Dir, verdict, exact(r.line(measureDBCPUP95))))
		}
		stopped := s.Stopped
		if s.HeldRuling != nil && s.Stopped == "" {
			stopped = "held, " + s.rulingWords() + ": pending again"
		}
		regional, zonal, extras := &s.PriceRegionalUSD, &s.PriceZonalUSD, &s.ExtrasRegionalUSD
		if len(s.Runs) == 0 {
			regional, zonal, extras = nil, nil, nil
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s | %s | %s | %s | %d | %d | %d | %d | %s | %s | %s | %s | %s |\n", s.Name, s.Case, s.Tier, s.Layout, exact(regional),
			exact(zonal), exact(extras), exact(s.CPUP95), cmp.Or(strings.Join(counted, "; "), "-"), s.CountedPasses, s.CountedFails, void, late,
			s.State, cmp.Or(s.StopResolution, "-"), stopped, yes(s.Eligible), strings.Join(s.Notes, "; "))
	}
	if len(sum.Limits) > 0 {
		var limits []string
		for _, id := range slices.Sorted(maps.Keys(sum.Limits)) {
			limits = append(limits, fmt.Sprintf("%s at most %g", id, sum.Limits[id]))
		}
		fmt.Fprintf(&b, "\nJudged with limits in place of the stored ones: %s.\n", strings.Join(limits, ", "))
	}
	b.WriteString("\n## Near misses\n\nEach counted run's line that missed its limit by less than 10%.\n\n| Shape | Run | Line | Value | Limit |\n| --- | --- | --- | ---: | ---: |\n")
	for _, m := range sum.NearMisses {
		fmt.Fprintf(&b, "| %s | %s | %s | %.4g | %.4g |\n", m.Shape, m.Dir, m.Line, m.Value, m.Limit)
	}
	if sum.CampaignStopped != nil {
		fmt.Fprintf(&b, "\n**Campaign stopped:** %s.\n", *sum.CampaignStopped)
	}
	b.WriteString("\n## Recall checks\n\n" + checksRule + "\n\n")
	if sum.RecallCheck == "" {
		b.WriteString("| Copy | Dump | Host run | Server commit | Depths | Took, s | Exit status | Outcome |\n| --- | --- | --- | --- | --- | ---: | ---: | --- |\n")
	}
	for _, c := range sum.Recalls {
		exit := "-"
		if c.ExitStatus != nil {
			exit = fmt.Sprint(*c.ExitStatus)
		}
		outcome := c.Outcome
		if c.DecidedBy != "" {
			outcome += fmt.Sprintf(" (%s%s)", cmp.Or(c.Verdict, "stopped at its limit"), ruledBy(c.Outcome == shapeRecallPass, c.DecidedBy))
		}
		if c.Fault != "" {
			outcome += " (fault: " + c.Fault + ")"
		}
		if c.NotReady != "" {
			outcome += " (not ready: " + c.NotReady + ")"
		}
		if c.Outcome == shapeRecallIncompleteAtLimit {
			outcome += " (provisional, no pass: the recall at ten times is not shown)"
		}
		if c.Limit != nil && c.Reason != "" {
			outcome += " (" + c.Reason + ")"
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %.0f | %s | %s |\n", c.Copy, stamp(c.DumpSnapshot), c.Host, c.ServerCommit,
			cmp.Or(string(c.Depths), "-"), c.TookS, exit, outcome)
	}
	for _, list := range []struct {
		title  string
		copies []shapeCopyStop
	}{{"Copies whose runs stop, for the architect", sum.CopiesStopped}, {"Copies whose runs are held for their check's control, for the architect", sum.CopiesHeldCheck}} {
		if len(list.copies) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n**%s:**\n\n| Copy | Shapes | Dumps | Why |\n| --- | --- | --- | --- |\n", list.title)
		for _, c := range list.copies {
			dumps := make([]string, len(c.DumpSnapshots))
			for i, d := range c.DumpSnapshots {
				dumps[i] = stamp(d)
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", c.Copy, strings.Join(c.Shapes, ", "), strings.Join(dumps, ", "), c.Reason)
		}
	}
	if len(sum.HarnessFaults) > 0 {
		b.WriteString("\n**Harness faults, for the architect** (each run stays pending until a fix's records are judged again):\n\n")
		for _, f := range sum.HarnessFaults {
			fmt.Fprintf(&b, "- %s\n", f)
		}
	}
	b.WriteString("\nThe next dump owes:\n\n| Shape | Kind | Owed on dump | Waiting since | Run | Steps | Why |\n| --- | --- | --- | --- | --- | --- | --- |\n")
	for _, n := range sum.NextDump {
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s | %s |\n", n.Shape, n.Kind, stamp(n.DumpSnapshot), stamp(n.WaitingSince), cmp.Or(n.Dir, "none: planned, no place"),
			cmp.Or(strings.Join(n.Steps, ", "), "all"), n.Reason)
	}
	b.WriteString("\nThe next dump's routes:\n\n| Shape | Route | Disk type | Why |\n| --- | --- | --- | --- |\n")
	for _, r := range sum.NextDumpRoutes {
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", r.Shape, r.Route, r.DiskType, r.Reason)
	}
	b.WriteString("\n## Runs\n\n| Shape | Run | Copy | Dump | Wave | Kind | Server commit | Harness commit | Harness image | Fleet | Version pass | Edition | Disk | Data cache | Warm-up | Late | Void | Counted | CPU | Search | Passes | Why |\n")
	b.WriteString("| --- | --- | --- | --- | ---: | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	runRow := func(name string, r shapeRun) {
		why := strings.Join(append(slices.Clone(r.VoidReasons), r.Reasons...), "; ")
		if !r.Void {
			why = cmp.Or(r.Undecided, why)
		}
		why = cmp.Or(r.LateRule, r.NotCounted, r.Pending, why)
		if r.JobEnded != "" {
			why = strings.TrimPrefix(why+"; ", "; ") + fmt.Sprintf("its Job ended after its step 2 (%s), lost: %s", r.JobEnded, cmp.Or(strings.Join(r.Lost, ", "), "none"))
		}
		if r.ReadFrom != "" {
			why += "; its lost readings are read from " + r.ReadFrom
		}
		if r.ForLost != "" {
			why = strings.TrimPrefix(why+"; ", "; ") + "owed for the readings " + r.ForLost + " lost"
		}
		if r.Record.HarnessIdentityUnread != "" {
			why += "; " + r.Record.HarnessIdentityUnread
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %d | %s | %s | %s | %s | %s | %s | %s | %s %s GB | %s | %s | %s | %s | %s | %s | %s | %s | %s |\n", name, r.Dir, r.Record.Copy,
			stamp(r.Record.DumpSnapshot), r.Record.Wave, r.Record.Kind, cmp.Or(r.Record.ServerCommit, "-"), cmp.Or(r.Record.HarnessCommit, "absent"),
			cmp.Or(r.Record.HarnessImageRef, "absent"), cmp.Or(string(r.Record.Fleet), "-"), r.Record.versionPassText(),
			r.Instance.Edition, r.Instance.DataDiskType, r.Instance.DataDiskSizeGb, r.dataCacheText(), r.warmupText(), yes(r.Late), yes(r.Void),
			yes(r.Counted), yes(r.CPU), yes(r.Search), yes(r.Passes), why)
	}
	for _, s := range sum.Shapes {
		for _, r := range s.Runs {
			runRow(s.Name, r)
		}
	}
	if len(sum.Controls) > 0 {
		b.WriteString("\n## Controls\n\nA control runs beside the shapes, judged as any run is, and counts in no shape; the base's build's (kind control) skips the void clauses of walkable graphs and degraded answers.\n\n")
		b.WriteString("| Control | Run | Copy | Dump | Wave | Kind | Server commit | Harness commit | Harness image | Fleet | Version pass | Edition | Disk | Data cache | Warm-up | Late | Void | Counted | CPU | Search | Passes | Why |\n")
		b.WriteString("| --- | --- | --- | --- | ---: | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
		for _, c := range sum.Controls {
			runRow(c.Name, c.shapeRun)
		}
	}
	writeShapePhraseLists(&b, sum)
	for _, s := range sum.Shapes {
		for _, r := range s.Runs {
			if len(r.ScheduleOver) > 0 {
				fmt.Fprintf(&b, "\n### Schedule minutes above 105%%: %s (%s)\n", s.Name, r.Dir)
				renderScheduleOverMarkdown(&b, r.ScheduleOver)
			}
		}
	}
	b.WriteString("\n## Each run's window\n\nEach run's own start and start-by (shape.json's run_started_at and start_by; run.json's replay_start where shape.json gives no start) beside the judge's two lines, measured or not, and what judged each bound.\n\n")
	b.WriteString("| Shape | Run | Copy ready | Run start | Start by | copy.snapshot_to_build_hours | run.ready_to_start_hours | Judged from |\n| --- | --- | --- | --- | --- | --- | --- | --- |\n")
	when := func(t *time.Time) string {
		if t == nil {
			return "-"
		}
		return stamp(*t)
	}
	judged := func(l *shapeLine) string {
		switch {
		case l == nil:
			return "-"
		case l.Value == nil:
			return string(l.State)
		}
		return fmt.Sprintf("%.2f h, %s", *l.Value, l.State)
	}
	windowRow := func(name string, r shapeRun) {
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s | %s | %s |\n", name, r.Dir, when(r.CopyReadyAt), when(r.RunStartedAt), when(r.StartBy),
			judged(r.JudgeCopyBuild), judged(r.JudgeRunStart), cmp.Or(r.WindowFrom, "-"))
	}
	for _, s := range sum.Shapes {
		for _, r := range s.Runs {
			windowRow(s.Name, r)
		}
	}
	for _, c := range sum.Controls {
		windowRow(c.Name, c.shapeRun)
	}
	b.WriteString("\n## Neighbour load reached against its targets\n\nThe CPU of every neighbour database together must reach at least its target and at most 10% above it, over the measured minutes and in the measured minutes where the target is at its p95 and at its highest (each minute's start in the measured window, then in the replayed hour). Each group's CPU and all block accesses are posted beside their targets and not judged: the reads run at another number of calls than the multiple of production's (each run's neighbour-cpu.md).\n\n")
	b.WriteString("| Shape | Run | Databases | CPU over measured minutes, of target | CPU in the target's p95 minute, of target | CPU in the target's highest minute, of target | Blocks over measured minutes, of target | CPU within |\n| --- | --- | --- | ---: | --- | --- | ---: | --- |\n")
	minute := func(of float64, at, replayed time.Time) string {
		return fmt.Sprintf("%.3g at %s (replayed %s)", of, stamp(at), stamp(replayed))
	}
	for _, s := range sum.Shapes {
		for _, r := range s.Runs {
			for _, n := range r.Neighbour {
				var outside []string
				for _, f := range []struct {
					what   string
					within bool
				}{{"over the measured minutes", n.CPUHourWithin}, {"in the p95 minute", n.CPUP95Within}, {"in the highest minute", n.CPUPeakWithin}} {
					if !f.within {
						outside = append(outside, f.what)
					}
				}
				within := "yes"
				if !n.Judged {
					within = "not judged"
				} else if len(outside) > 0 {
					within = "no: " + strings.Join(outside, ", ")
				}
				fmt.Fprintf(&b, "| %s | %s | %s | %.3g | %s | %s | %.3g | %s |\n", s.Name, r.Dir, n.Group, n.CPUHourOfTarget,
					minute(n.CPUP95OfTarget, n.CPUP95MinuteAt, n.CPUP95ReplayedAt), minute(n.CPUPeakOfTarget, n.CPUPeakMinuteAt, n.CPUPeakReplayedAt), n.BlocksHourOfTarget, within)
			}
		}
	}
	writeShapeDiskReads(&b, sum.Shapes)
	writeShapeNeighbourHours(&b, sum.Shapes)
	writeShapeConnectionMemory(&b, sum)
	writeShapeStartTables(&b, sum)
	b.WriteString("\n## Prewarm steps\n\n| Shape | Run | Step | Restart to first connection, s | Then back within the search limit, s | Graphs still cold | Starts of the database |\n| --- | --- | --- | ---: | ---: | ---: | ---: |\n")
	twice := ""
	for _, s := range sum.Shapes {
		for _, r := range s.Runs {
			for _, p := range r.Prewarm {
				starts := "not counted"
				if p.DatabaseStarts > 0 {
					starts = strconv.Itoa(p.DatabaseStarts)
				}
				fmt.Fprintf(&b, "| %s | %s | %s | %.0f | %s | %d | %s |\n", s.Name, r.Dir, p.Step, p.RestartToReadyS, num(p.ReadyToBackWithinLimitS), p.GraphsStillCold, starts)
				if p.DatabaseStarts > 1 {
					twice += fmt.Sprintf("\nGoogle started the database %d times within the step %s of %s's run %s: it first accepted a connection at %s and after its last start at %s, so the outage lasts until then and the %d search answers 5xx between the two belong to it.\n",
						p.DatabaseStarts, p.Step, s.Name, r.Dir, p.FirstAcceptingAt.UTC().Format(time.RFC3339), p.AcceptingAt.UTC().Format(time.RFC3339), p.BetweenStartsCount5xx)
				}
			}
		}
	}
	b.WriteString(twice)
	b.WriteString("\n## Graphs still cold and prewarm lines of each void or late run\n")
	post := func(name, dir string, cold *shapeStillCold) {
		if cold == nil {
			return
		}
		fmt.Fprintf(&b, "\n### %s, %s\n\n", name, dir)
		for _, g := range cold.Graphs {
			fmt.Fprintf(&b, "- %s still cold: %s\n", shapeColdGraphLabel(g.Partition, g.Graph, g.Kind), cmp.Or(g.Why, "no reason given"))
		}
		if len(cold.Graphs) == 0 {
			b.WriteString("- no large graph still cold\n")
		}
		if cold.LogAbsent {
			fmt.Fprintf(&b, "\n%s is absent.\n", cold.Log)
			return
		}
		fmt.Fprintf(&b, "\n%s's prewarm lines:\n\n```\n%s\n```\n", cold.Log, strings.Join(cold.PassLines, "\n"))
	}
	for _, s := range sum.Shapes {
		for _, r := range s.Runs {
			post(s.Name, r.Dir, r.StillCold)
		}
	}
	for _, c := range sum.Controls {
		post(c.Name, c.Dir, c.StillCold)
	}
	b.WriteString("\n## Lines\n\n| Shape | Run | Line | Value | Limit | State |\n| --- | --- | --- | ---: | ---: | --- |\n")
	for _, s := range sum.Shapes {
		for _, r := range s.Runs {
			for _, l := range r.Lines {
				state := string(l.State)
				if strings.HasPrefix(l.ID, "family."+string(familySearch)+".") {
					state += r.searchReadText()
				}
				fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s |\n", s.Name, r.Dir, l.ID, exact(l.Value), exact(l.Limit), state)
			}
		}
	}
	writeShapeLateJobs(&b, sum)
	writeShapeKeywordIndex(&b, sum)
	writeShapeKeywordParts(&b, sum)
	b.WriteString("\n## Index upkeep in each measured hour\n\nUngated: no line, limit, verdict or price reads it. " +
		"Each rebuild the server's index upkeep started in a run's measured hour, the judge's window of the lines above, is named with its end where that pod logged one, " +
		"so it can be judged against the run's response-time lines; shape.json's index_upkeep holds every statement and rebuild of the whole run.\n\n" +
		"| Shape | Run | Measured hour | Index upkeep |\n| --- | --- | --- | --- |\n")
	upkeepRow := func(name string, r shapeRun) {
		u := r.IndexUpkeep
		if u == nil {
			return
		}
		hour := "-"
		if w := u.MeasuredHour; w != nil {
			hour = stamp(w.From) + " to " + stamp(w.To)
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", name, r.Dir, hour, u.Says)
	}
	for _, s := range sum.Shapes {
		for _, r := range s.Runs {
			upkeepRow(s.Name, r)
		}
	}
	for _, c := range sum.Controls {
		upkeepRow(c.Name, c.shapeRun)
	}
	renderProductionFlags(&b, sum)
	b.WriteString("\n## Readings\n\n| Shape | Run | Reading | Value |\n| --- | --- | --- | ---: |\n")
	for _, s := range sum.Shapes {
		for _, r := range s.Runs {
			for _, id := range slices.Sorted(maps.Keys(r.Readings)) {
				fmt.Fprintf(&b, "| %s | %s | %s | %.4g |\n", s.Name, r.Dir, id, r.Readings[id])
			}
		}
	}
	for _, shape := range sum.Shapes {
		for _, run := range shape.Runs {
			if run.TopUp != nil {
				fmt.Fprintf(&b, "\n### %s, %s\n", shape.Name, run.Dir)
				renderTopUpMarkdown(&b, run.TopUp)
			}
		}
	}
	for _, control := range sum.Controls {
		if control.TopUp != nil {
			fmt.Fprintf(&b, "\n### Control %s, %s\n", control.Name, control.Dir)
			renderTopUpMarkdown(&b, control.TopUp)
		}
	}
	return b.String()
}

func runShapesReport(args []string) error {
	fs := newCommandFlagSet("shapes-report", "-out <dir> -run NAME:shared|alone:DIR [-run ...] [-recall COPY=FILE ...] [-host-lost COPY@SNAPSHOT ...] [-clone-of CLONE=COPY ...] [-recall-not-gating | -sql-proxy-version <version>] [-schedule <schedule.json> [-schedule-start-minute N] | -rehearsal WHY] [-table <shape table>] [-alone-extra <price.json> ...] [-stopped NAME=REASON ...] [-stop-resolution NAME=REFERENCE ...] [-case-none CASE=REFERENCE ...] [-job-ended DIR=REASON ...] [-second-run NAME ...] [-prepared <prepare.json> ...] [-copy-died COPY@SNAPSHOT ...] [-derived <derive.json> ...] [-plan <plan.json> ...] [-held-ruling SHAPE=RULING:REFERENCE ...] [-window-ruling SHAPE=RULING:REFERENCE ...] [-taken NAME] [-cpu-p95-limit F] [-cpu-max-limit F] [-search-p95-limit S] [-search-p99-limit S] [-search-5xx-limit F]",
		`Names the candidate Cloud SQL shape production should take, from each judged run of each shape.
A run's directory holds cluster.sh shape's run.json (dump_snapshot, copy, wave, kind: first, second,
control, control-delay, rerun or ladder, layout: A or A', replay_start, server_commit,
	harness_commit, harness_image_ref, fleet and warmup) and shape.json (its
server settings, and index_upkeep, upkeep-lines' record
of the server's index upkeep over the run), the judge's report.json, the
measured replay's summary.json (its mix's mix_sha256 and schedule, the replay's count of each
minute of the schedule: none where the run replayed nothing or its replay ran no schedule; and its
warmup, which says how every shape's warm-up ended where run.json does not), the
scratch instance's instance.json (the scratch tool's instance line), shape-price's price.json (none
for a control), graph-walkable's graphs-warm.json, the prewarm's prewarm-log.txt, each
prewarm-<step>.json, and, for a shared shape, the neighbour load's neighbour.json (neighbour-drive's)
and neighbour-cpu.json (neighbour-cpu's), each refused, naming it, where it holds a field its writer
does not write; a run without a run.json, or with another kind or layout, is refused, naming
it. Its connection-memory.json (connection-memory's), where it holds one, gates nothing, and one that
does not read is posted with why.
A shape's case is its -run's: shared, beside the other databases under their neighbour load,
or alone. A ladder run's NAME is its case and its tier's vCPUs (shared-96, alone-64).
A run is void, and counts for nothing, when:
  - it started (its replay's warm-up) more than 24 hours after its copy was ready: by the judge's
    run.ready_to_start_hours (its copy.json's ready time to the run's start) where shape.json's
    run_started_at less copy_ready_at lies within 60 s of it, the 60 s holding the run's start
    alone as shape.json copies its ready time from copy.json; further apart is a harness fault
    (harness_fault, and harness_faults posted for the architect) and the run stays pending (its
    shape in pending) with no verdict on its start until the records, judged again after the
    fix, agree; where the judge left the line unmeasured (a seed's dry run), by shape.json's
    times alone, or, for a run that has not written it yet, by copy.json's ready_at and run.json's
    replay_start. A run whose record is whole and gives no such time is void; one whose Job still
    runs (-running) and that holds no copy.json yet is pending
    (window_from says which judged each bound; judge_copy_build and judge_run_start
    post the judge's lines, measured or unmeasured, beside the run's own run_started_at and
    start_by from shape.json, all of which SHAPES.md's window table posts too);
  - its graphs-warm.json says the wait gave up (a graph above the bound not walkable, so nothing
    was replayed and it holds no report.json);
  - a void.* line does not pass or the report holds none; the base's build (kind control) is held
    to none of void.search.*, as it serves no meaning graph;
  - with -table, its instance differs from its shape's: tier, edition, disk type and size, on
    Hyperdisk its provisioned IOPS and MiB/s, its data cache, and each server setting and the
    prewarm scope the table names, against shape.json;
  - it did not connect as production does (void class sql_proxy): run.json's sql_proxy records no
    Auth Proxy for Dispatch's servers, or none for the driver of a shared run's neighbour load, or an
    image of another version than -sql-proxy-version. It is void whatever its lines say, since its
    database's CPU lacks the proxy's part; a dry run's report (-recall-not-gating) holds no run to it;
  - its replay was not spread over the minutes of the hour as -schedule is from -schedule-start-minute
    on (void class replay_not_spread): summary.json's mix.schedule is missing or counts less than the measured
    window, is another file's by its SHA-256 or starts at another minute, or a minute of it planned
    over 5% more or fewer requests than its factor in -schedule gives of all that the minutes planned
    (over five standard deviations of random arrivals, where that is more). It is void whatever its
    lines say, since the limit on the CPU's highest minute then tests almost nothing. A -rehearsal without -schedule holds no run on a
    copy of the replay seed to it, since that trial sends no hour, and voids a run on a dump's copy;
  - it is short: a gated run.* or load.* line does not pass (no run at ten times), a shared
    run's neighbour load sent under 0.95 of its calibrated schedule in any measured minute
    (neighbour.json's schedule_lowest_minute_share, a file that holds no such field read as 0), or
    any minute of its replay's schedule (summary.json's mix.schedule minutes, by source minute)
    sent under 0.95 of what that minute offered; a short run that already misses a CPU or search
    limit fails instead;
  - it lacks a deciding reading: a gated database CPU or search line, or, for a shared shape,
    neighbour.json; one that already misses a CPU or search limit fails instead.
A counted run passes when both database CPU lines pass, every gated search line passes (the search
family's lines and the route lines of search routes) and its case holds: a shared shape's run
recorded its neighbour load and a shape alone's recorded none. An unmeasured line never passes.
The -cpu-*-limit and -search-*-limit flags judge the stored readings again under other limits.
A shape alone is priced with the instances its neighbours would then take (-alone-extra). One
shape's runs share a tier and every other setting of their instance and shape.json: a run that
differs is refused, since a setting changed during a campaign makes a new shape under a NAME of
its own. A shape's runs count together only on the campaign's server commit, the last run's on the
head's build (any but kind control): a run of another commit counts for nothing (not_counted).
So does a run whose run.json holds no value of DISPATCH_VERSION_PASS in production_settings, or one
that shape.json says its build did not take: its versions may have been written otherwise than the
campaign's -version-pass asks. A
control (kind control or control-delay) is judged as any run is and counts in no shape.
The recall check: no campaign runs one, no run waits for one, and none gates a verdict. Without -recall
and -host-lost, shapes.json (recall_check) and SHAPES.md say that none ran. A record given by hand
decides for its copy's runs as follows: each -recall is cluster.sh recall's recall.json for one copy (as run.json's copy
names it) on one dump, with the server_commit it ran on and that commit's depths; the run at the
head's build (any kind but control: a first, second, rerun or ladder run, or the control-delay)
whose instance.json name is its instance, of that copy, hosted it and gives its dump, so give that
run's directory as a -run. A copy restored on a later dump builds its own graphs, so it has a check of
its own; a clone of a copy (-clone-of) has none, and that copy's check decides its runs. A run of the head's build (any kind but control) whose copy has no record
on its dump stands as it is. A check's outcome is
recall.json's own (outcome): pass, miss, incomplete_at_limit, no_result (a non-zero exit with no readings among them),
control_never_falls or invalid, and on a recall-part dry run setup_stop (a check that stopped at
its setup, not_ready naming what was not ready), refused on a counted copy's record, where that
stop ends no_result; its readings, controls and output_tail are posted as written. A
copy's latest record on a dump, by its ended_at, is its check there, so a check run again replaces
the one before. A check
that missed voids every run of its copy on its dump (void class recall): each goes to the next dump
and counts toward no shape's stop, while the runs of a copy whose own check passed count. While a
copy's check that missed stands at the campaign's server commit, no shape is named and no case names
one (recall_missed says which copies missed there and which passed): the architect and the check's
owner decide by hand which of the two stands, and a miss ruled a pass is one. A check stopped at its limit with no form below its floor
(incomplete_at_limit) is no pass: its copy's runs count, unless the check of any copy at the same
server commit missed, on that dump or another, which voids them as that miss voids its own copy's;
the named shape is then provisional, the recall at ten times not shown, and the two-dumps stop
passes over the check's dump, which neither counts nor breaks the row. A check with no result, given once no run is left to host it (or
-host-lost where it left no record), moves its copy's runs on that dump at the head's build, with
the second run and controls of their wave, to the next dump as late runs for want of a place,
counting toward no stop and no hold. A shape whose copy's check had no pass, whatever its end (a
miss, no result, an invalid check or a control that never fell) in
any mix, on two dumps in a row has that copy's runs stopped (copies_stopped: the copy, its shapes,
the dumps), posted for the architect: no shape stop and no hold, its shapes run no more and their
case waits (blocked); where that copy is the dump's prepared copy (-prepared), the campaign stops
(campaign_stopped). A check whose control never fell below the floor, or that was invalid, holds
its copy's runs on its dump at once (copies_held_check: the copy, its shapes, the dump, and a
reason naming which), with no rerun, either counting toward the two-dumps stop, posted for
the architect or, where invalid, with its output for the check's owner, and their case waits
(blocked). With -recall-not-gating (a dry run's report) every check given is posted and
none gates a verdict (recall_not_gating): no shape is chosen, SHAPES.md and its decision open with
that and with how each check ended, and named is only the shape at which the rule ended. A record
whose fault is campaign_input (the campaign's mark of an exit naming one of its own inputs) holds
its copy's runs on its dump for the architect (copies_held_check) until a later record replaces it;
one whose fault is awaiting_dry_run (a fix with a new input waiting for its dry run) holds nothing,
its copy's runs pending. Either counts toward no stop, and the two-dumps stop passes over its dump,
which neither counts nor breaks the row. A pass whose verdict is no_proof or miss, or that was
stopped at its limit, ruled a pass by the check owner (decided_by, posted), counts as a pass and
toward no stop.
Each void or late run posts (still_cold), from the files of the step that was void or late
(shape.json's void_step or late_step; a step after the measured one ships graphs-warm-<step>.json
and prewarm-log-<step>.txt, a prewarm step's <step> its id), its graphs-warm's large graphs not
walkable, with why, and the lines of its prewarm log (log) that prewarm-rate reads, as written,
or says the file is absent.
A late run (graphs-warm.json's gave_up "late", or shape.json's late, whose cause, late.cause, is
own_steps unless the campaign recorded for_place or for_load_ruling: it could not start within
24 hours of its copy's ready time) replayed nothing and counts for nothing; no rule blames its
shape for it. The late-run rule orders the dumps by snapshot, the campaign's first the earliest
that a run, a -derived move or a -plan names:
  - a run whose copy's build started more than 24 hours after its dump's snapshot (the judge's
    copy.snapshot_to_build_hours where it measured it, else shape.json's copy_build_started_at)
    goes to the next dump with its copy void, counting toward no stop and no hold; a copy of the
    replay seed (shape.json's copy_source_kind seed) takes no such bound, only its runs' own
    windows from its ready time, and window_from says so;
  - a planned run (-plan, campaign-plan's output for a dump) whose clone_fits is false and that has
    no run directory of its shape, dump and wave goes to the next dump: late from its own steps
    where its copy_fits is false (its copy, n4-48's move, its verdicts' wait, or a place a run
    behind it in the order took while its own copy was not ready), and else late for want of a
    place (every place it could take held by runs ahead of it in the order until too late to make
    and patch its clone); a planned run with no run directory of a copy that died (-copy-died) goes
    there too, counting toward no stop and no hold, but one of n4-48's Hyperdisk copy (a -plan copy
    that is moved) late from its own steps; one the campaign marked late_cause for_load_ruling
    is late for INFRA-7170's architect's ruling on a database not idle at the first dump's hour with no replayed series, or one the neighbour profile holds because the catalog snapshot cannot read it,
    one it marked for_search_index_fix late for INFRA-7302's fix of its copy's search index
    build, one it marked for_walk_depth late for the word on how deep the campaign's runs walk
    the meaning graphs, and one it marked for_hold late for the word that held it after the
    first run, each counting toward no stop and no hold;
  - every other late run, of any kind and for any cause, goes to the next dump; a second run and
    its two controls, which start in one wave of their case on clones of one copy, go there
    together where any of the three is late;
  - a shape late on two dumps in a row, each time not for want of a place, is held (held), a late
    run counting unless its late.cause is for_place or for_load_ruling, and a planned run late
    from its own steps unless the campaign marked it recall_wait (late only because its case's
    verdicts waited on a recall check that counts toward no hold): it runs no
    more and counts as stopped, every other shape goes on, and its stop posts each late run's
    measured prewarm (graphs-warm.json's read_at less server_started, each run's prewarm_ran_s).
    -held-ruling gives the database owner's ruling on it (held_ruling, posted), each hold taking the
    next ruling given for the shape: stop keeps it out; first makes it pending again, its owed runs
    first on the next dump (next_dump's held_ruling) and no dearer shape of its case named before
    its own counted runs judge it, and late on two more dumps in a row it is held again and takes a
    new ruling; window sends its window to the window's ruling, which keeps it out, on no dump,
    until -window-ruling gives that ruling (window_ruling, posted), each such hold of the shape
    taking the next: first, as the owner's first, or stop, as the owner's stop; -stop-resolution
    does not answer it.
A run that goes to the next dump is owed (next_dump, with the dump it has waited since) until a
run of its shape and kind, or a planned one with no place, is given on a later dump. Each shape of
a -derived move gets next_dump_routes' restore straight onto the move's disk type on the next dump
where the move ended too late for its runs to start within 24 hours of the prepared copy's ready
time (shape.json's copy_ready_at of a run of the move's shapes on its dump, else -prepared's
frozen_at for that dump; a move with neither is refused) with room after it for their clone and
patch and prewarm (that dump's -plan's clone_s and the longest graph_wait_s of the move's shapes
there; none without a -plan), or where the shape's run on that dump was late. A run whose Job
ended after its step 2 (-job-ended), before its verdict or after it, keeps
its step-2 readings and its verdict, taken once its copy's check is done, counts toward no stop,
and posts the readings it lost (lost: related-checks.json, and on a first, rerun or ladder run its
table shape's restart steps' prewarm-<id>.json, that its directory lacks). A run of the taken shape
that lost some is owed once more (next_dump), of its kind, whatever its price, on steps 1, 2 and
the lost prewarm steps alone (steps: the ids cluster.sh gives them, KIND or KIND-N for the Nth of a
kind); that owed run counts as any run of the shape (for_lost), and the lost run's readings are
read from it (read_from). Where it loses some of the same readings again, the shape is held as a
late hold is, and takes -held-ruling.
A shape is out with a failing counted run, or when it is stopped: by -stopped (with -table, a
table shape with no run too, posted with no price, as a copy below its growth floor makes no
clone), by the late-run
rule's hold, by a second run void for a Dispatch server's CPU (the first reruns on a larger
fleet), or by two runs in a row void for reasons other than a server's CPU, a late run, one that
goes to the next dump, one of another commit, one void for a recall miss and one pending between
them passed over. A stop needs its posted resolution (stop_resolution): a counted run after a void
stop is the rerun that resolves it (and the shape is judged on its runs again), a stop ruling
resolves a hold (-held-ruling's, or -window-ruling's on a window the owner sent there), and
-stop-resolution names the database owner's spec text or ruling for any stop but a window that
waits for the window's ruling.
A shape is eligible when it is not out and has two passing counted runs. A shape not out with no
counted run always runs again, on the next dump where the next dump owes it a run. Each case,
shared and alone, decides within itself (cases): its second run goes to its cheapest shape not out
whose first run passed, a shape still pending, late or held holding none back, a failed second run
giving its place to the next cheapest; a shape whose own first counted pass came in a later wave
than the case's earliest pass (or, waiting on its copy's check, with a later wave's host run) gets
its own second run where it costs no more than the shape holding the case's second run; either
only where
that shape costs no more than every eligible shape of the case; -second-run names a shape that
gets one at any price. A case names its cheapest eligible shape by regional monthly price (a shape
alone's price holding the other databases' own instance, -alone-extra), of two at one price the one
with the lower highest CPU p95 over its counted runs, once none of its shapes that costs no
more can still be named and it has a judged run of each shape that -awaited names. Where a case names nothing and none of its shapes can still be named, its
next wave adds its ladder's next tier only when every shape of the case has failed (its first or
second run failed) or has a resolved stop: with -table, the first of the case's ladder no run of
the case has used (ladder_tier, run as ladder_name), and once its ladder is spent no candidate of
the case meets the limits and the case names none (no_candidate, why_none); -case-none names a
case the database owner's spec says names none, which it does once every shape of the case is
out, in place of its next tier (why_none). Any stopped or held
shape of a case with no posted resolution (stopped_out) makes it name nothing and add no tier
(blocked), so no dearer shape is named past it: the case waits for the architect while the other
case goes on, and its second run still goes to its cheapest first-run pass not out. The named
shape (named) is the cheaper of the cases' named shapes
once every case has named one or none, with the layout its runs ran (named_layout), and
provisional says why it is so where a check at the campaign's server commit was stopped at its
limit, else null; every case
naming none stops the campaign (campaign_stopped). A shape's runs of two layouts are refused as a
changed setting. The layout and search-load runs are those of the shape the database owner takes
(taken, and that shape's taken): -taken, or else the named shape; where that shape has a counted
second run, or a run owed for its lost readings, that failed, or is stopped, the result says so
and that the owner takes a shape again
(take_again). A campaign the late-run rule or the recall check stopped names nothing, and neither
does one whose server commit a missed recall check stands on (recall_missed).
Each judged run's index_upkeep, which changes no verdict, limit or price, names each rebuild
shape.json's index_upkeep started in the run's measured hour (measured_hour, report.json's
run.window, in which the judge read its lines): rebuilds, each with the end its pod logged before
it started that graph again (ended, else null); says puts the same in words, or why it names none
(no rebuild started in that hour, a build with no index upkeep, a run that set no upkeep tables, a
lost record, or no record), and where the run set the tables says that the check does not show
R20's "at a chosen multiple of today's" for the index upkeep. Writes
shapes.json (beside the shapes: cases, each with its shapes in the order the choice reads them
and price_regional_usd_month, its named shape's, the alone case's with the other databases' own
instance; controls, near_misses, the counted runs' lines that missed
their limit by less than 10%, pending, harness_faults, recalls, next_dump, next_dump_routes,
copies_stopped, copies_held_check, limits, taken, take_again, recall_missed, campaign_stopped and, with
-rehearsal, rehearsal; each shape's layout, its
price_record, its first run's price.json as written, its cpu_p95, the highest of its counted
runs, its state (pending, late, passed, failed, stopped or held), and each run's counted, its
neighbour load reached against its targets, its disk's reads by minute with those the neighbours
left out (disk_reads) and its database sessions' memory (connection_memory), which change no verdict,
a shared run's two readings of the hours of the other databases' load and its CPU with the busiest of them (neighbour_hours), why it is undecided (undecided), its prewarm steps, its schedule, summary.json's
mix.schedule as written (null where the replay wrote none), its mix_sha256, its index_upkeep and its
production_flags, shape.json's reading of production's database flags and the admitted differences)
and SHAPES.md,
which a rehearsal's report opens with a line saying so, whose row for
each shape also posts each counted run's verdict and CPU p95, its state and its stop's posted
resolution, with the prices, the CPU p95s and the lines as stored and each run's index upkeep
beside its lines, and for every run the database flags its instance was held to, with each admitted
difference, and when its warm-up ended, settled or at its limit, with the
disk-read and CPU minute readings, their means and the highest disk-read minute (run.warmup in
shapes.json), and exits 0
when a shape is named and 1 when
none is.`)
	out := fs.String("out", "", "the directory shapes.json and SHAPES.md are written to (required)")
	var runs shapeRunArgs
	fs.Var(&runs, "run", "one judged run of a shape as NAME:shared|alone:DIR, repeated for each run in the order they ran; a shape's runs share its NAME and case (at least one)")
	tablePath := fs.String("table", "", "the campaign's shape table, which each run's instance must match and whose ladders, one for each case, name the next tiers (default: none, no instance check and no tier named)")
	var extras repeatedValues
	fs.Var(&extras, "alone-extra", "shape-price's output for one instance the neighbour databases would take were Dispatch alone, repeated for each; required with a shape alone, added to its price")
	stopped := shapeTexts{flag: "stopped", key: "NAME", text: "REASON", by: map[string]string{}}
	fs.Var(&stopped, "stopped", "a shape that runs no more, as NAME=REASON (for example a copy that was ready too late for its first run, or one below its graphs' growth floor, which makes no clone: with -table, a table shape with no run is posted with no price), repeated for each")
	resolutions := shapeTexts{flag: "stop-resolution", key: "NAME", text: "REFERENCE", by: map[string]string{}}
	fs.Var(&resolutions, "stop-resolution", "a stopped shape's resolution, the database owner's spec text or ruling (on a held shape ruled first, its stop), as NAME=REFERENCE, where it is posted; a window that waits for the window's ruling takes -window-ruling alone; without it the shape's case waits for the architect; repeated for each")
	caseNone := shapeTexts{flag: "case-none", key: "CASE", text: "REFERENCE", by: map[string]string{}}
	fs.Var(&caseNone, "case-none", "a case, shared or alone, that the database owner's spec says names none, as CASE=REFERENCE, where the spec is posted; it takes effect once every shape of the case is out, in place of the case's next ladder tier (default: a case names none only once its ladder's last tier, 96 vCPUs, failed)")
	awaited := shapeTexts{flag: "awaited", key: "NAME", text: "CASE", by: map[string]string{}}
	fs.Var(&awaited, "awaited", "a shape of which no run is judged yet and one is still to come, as NAME=shared|alone: its case names no shape, adds no ladder tier and names none until then (repeated)")
	jobEnded := shapeTexts{flag: "job-ended", key: "DIR", text: "REASON", by: map[string]string{}}
	fs.Var(&jobEnded, "job-ended", "a -run's directory whose Job ended after its step 2, before its verdict or after it, as DIR=REASON: the run keeps its verdict, taken once its copy's recall check is done, counts toward no stop and posts the readings it lost (lost; needs -table), and a run of the taken shape that lost some is owed once more on the next dump, of its kind, on steps 1, 2 and the lost steps; repeated for each")
	taken := fs.String("taken", "", "the shape the database owner took for the layout and search-load runs, where it took another than the named one (default: the named shape); where that shape failed a counted second run or a run owed for its lost readings, or is stopped, take_again says the owner takes a shape again")
	planned := shapeTexts{flag: "planned-records", key: "DIR", text: "FILE,FILE", by: map[string]string{}}
	fs.Var(&planned, "planned-records", "the files that the planned steps of a -run leave in its directory, as DIR=FILE,FILE: a dry run's report (-recall-not-gating) names those that the run does not hold (planned_records_lacking) and says that the dry run is not complete without them (default: shape.json and the restarts that -table gives the shape)")
	var running repeatedValues
	fs.Var(&running, "running", "a -run's directory whose Job's files are not all read, since it still runs: a run whose start no file gives yet is pending, not void, and a dry run's report (-recall-not-gating) says that the steps with no record have not run yet; repeated for each (default: every run's record is whole)")
	var rehearsal string
	fs.Func("rehearsal", "why the report is of a rehearsal (`WHY`), which writes no counted run and whose records are not the dry run's record: shapes.json carries it as rehearsal and SHAPES.md opens with a line saying so (default: none, a report of counted runs)", func(v string) error {
		if strings.TrimSpace(v) == "" || strings.ContainsAny(v, "\r\n") {
			return errors.New("WHY is blank or holds a line break: give one line saying why the report is of a rehearsal")
		}
		rehearsal = v
		return nil
	})
	heldRulings := shapeRulings{flag: "held-ruling", rulings: []string{shapeHeldStop, shapeHeldFirst, shapeHeldWindow}, by: map[string][]shapeHeldRuling{}}
	fs.Var(&heldRulings, "held-ruling", "the database owner's ruling on a held shape as SHAPE=RULING:REFERENCE, RULING stop (it stays out), first (it runs first on the next dump, pending again) or window (its window goes to the window's ruling, -window-ruling, and it runs on no dump until that ruling), REFERENCE the ruling's; repeated, each of a shape's holds taking the next")
	windowRulings := shapeRulings{flag: "window-ruling", rulings: []string{shapeHeldFirst, shapeHeldStop}, by: map[string][]shapeHeldRuling{}}
	fs.Var(&windowRulings, "window-ruling", "the window's ruling on a held shape whose window the database owner sent to it (-held-ruling SHAPE=window:REFERENCE), as SHAPE=RULING:REFERENCE, RULING first (it runs first on the next dump, pending again) or stop (it stays out, failed for its case's ladder), REFERENCE the ruling's; repeated, each such hold of a shape taking the next")
	var copyDied shapeCopyDieds
	fs.Var(&copyDied, "copy-died", "a copy that died before it was ready or before a planned run's clone, as COPY@SNAPSHOT, COPY as -plan's copies name it (prepared for the prepared copy) and SNAPSHOT its dump's RFC 3339 snapshot: its planned runs with no run directory go to the next dump, counting toward no stop and no hold, but those of n4-48's Hyperdisk copy (moved in -plan's copies) late from their own steps; repeated for each")
	var asked repeatedValues
	fs.Var(&asked, "second-run", "a shape whose second run was asked for outside the price rule, which it gets at any price, repeated for each")
	var prepared repeatedValues
	fs.Var(&prepared, "prepared", "cluster.sh prepare's prepare.json for one dump's prepared copy, the one the neighbour databases are made on, of which it reads snapshot, instance.name and frozen_at; one for each dump, no other copy's")
	var derived repeatedValues
	fs.Var(&derived, "derived", "cluster.sh derive's record of one move of a prepared copy onto another disk type, {dump_snapshot, finished_at, disk_type, shapes}, judged on its runs' 24 hours from the prepared copy's ready time (a run of its shapes' copy_ready_at, else -prepared's frozen_at, one of which it needs), repeated for each")
	var plans repeatedValues
	fs.Var(&plans, "plan", "campaign-plan's output for one dump, whose runs with clone_fits false and no run directory were late, from their copy where copy_fits is false and else for want of a place, repeated for each")
	var recalls shapeRecallArgs
	fs.Var(&recalls, "recall", "one copy's recall check on one dump as COPY=FILE: recall.json with its outcome (pass, miss, incomplete_at_limit, no_result, control_never_falls, invalid, or setup_stop, taken only with -recall-not-gating), readings, controls, output_tail and ended_at, and the server_commit it ran on, its host a -run of that copy at the head's build (any kind but control) whose instance it names, given once no run is left to host the check again; a copy's latest record on a dump is its check there; repeated for each (default: none, and no run waits for one: no campaign runs a recall check)")
	var hostLost shapeHostLosts
	fs.Var(&hostLost, "host-lost", "a copy's recall check on one dump that left no record and no run of the copy at the head's build to host it, as COPY@SNAPSHOT, the copy as run.json names it and the dump's RFC 3339 snapshot: a check with no result, whose copy's runs on that dump go to the next dump; repeated for each")
	cloneOf := shapeTexts{flag: "clone-of", key: "CLONE", text: "COPY", by: map[string]string{}}
	fs.Var(&cloneOf, "clone-of", "a copy that is a clone of another with the same rows and graphs, as CLONE=COPY, each as run.json names it: it has no -recall of its own, and COPY's check on a dump decides CLONE's runs there (repeated)")
	recallNotGating := fs.Bool("recall-not-gating", false, "this is a dry run's report (recall_not_gating): it chooses no shape, takes -planned-records, needs no -sql-proxy-version, and posts each -recall given without letting it gate a verdict. No check gates a verdict without this flag either, unless a -recall is given by hand: no campaign runs a recall check. Refused with -host-lost")
	fs.Bool("no-recall-check", false, "accepted, and changes nothing: no campaign runs a recall check, no check gates a verdict, and the report says that none ran where no -recall is given")
	sqlProxyVersion := fs.String("sql-proxy-version", "", "the version of Google's Cloud SQL Auth Proxy that production runs, as 2.26.2: a run whose run.json records no proxy for its servers, or for its driver beside a neighbour load, or an image of another version, is void (required without -recall-not-gating: a dry run may connect directly)")
	schedule := fs.String("schedule", "", "the schedule that the campaign gives every run's replay, loadgen mix-fetch -schedule-hours's: a run whose replay was not spread over the minutes as it is counts for nothing (required, but with -rehearsal)")
	scheduleStart := fs.Int("schedule-start-minute", 0, "the source minute of -schedule, 0 to 59, at which each run's measured window starts")
	var limits shapeLimits
	fs.Float64Var(&limits.cpuP95, "cpu-p95-limit", 0, "judge db.cpu.p95_1m against this share of the instance's CPU in place of the stored limit (default: the stored one)")
	fs.Float64Var(&limits.cpuMax, "cpu-max-limit", 0, "judge db.cpu.max_1m against this share in place of the stored limit (default: the stored one)")
	fs.Float64Var(&limits.searchP95, "search-p95-limit", 0, "judge every search p95 line against these seconds in place of the stored limit (default: the stored one)")
	fs.Float64Var(&limits.searchP99, "search-p99-limit", 0, "judge every search p99 line against these seconds in place of the stored limit (default: the stored one)")
	fs.Float64Var(&limits.search5xx, "search-5xx-limit", 0, "judge every search 5xx_rate line against this share in place of the stored limit (default: the stored one)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *out == "":
		return errors.New("-out is required: the directory shapes.json and SHAPES.md are written to")
	case len(runs) == 0:
		return errors.New("-run is required: give each judged run as NAME:shared|alone:DIR")
	case limits.cpuP95 < 0 || limits.cpuMax < 0 || limits.searchP95 < 0 || limits.searchP99 < 0 || limits.search5xx < 0:
		return errors.New("a -*-limit flag must not be below 0")
	case *sqlProxyVersion == "" && !*recallNotGating:
		return errors.New("-sql-proxy-version is required: production's version of the Cloud SQL Auth Proxy, which each run must have connected through for its CPU lines to count; only a dry run's report (-recall-not-gating) goes without it")
	case *schedule == "" && rehearsal == "":
		return errors.New("-schedule is required: the schedule that the campaign gives every run's replay, over whose minutes each run's requests must be spread to count; only a rehearsal's report (-rehearsal WHY) goes without it")
	case *scheduleStart < 0 || *scheduleStart > 59:
		return fmt.Errorf("-schedule-start-minute %d is no minute of -schedule's hour: give 0 to 59", *scheduleStart)
	}
	if *recallNotGating {
		*sqlProxyVersion = ""
	} else if len(planned.by) > 0 {
		return errors.New("-planned-records belongs to a dry run's report (-recall-not-gating): a campaign's run counts before its later steps have run")
	}
	specNone := map[shapeCase]string{}
	for c, ref := range caseNone.by {
		if shapeCase(c) != shapeShared && shapeCase(c) != shapeAlone {
			return fmt.Errorf("-case-none names %s, which is no case: give shared or alone", c)
		}
		specNone[shapeCase(c)] = ref
	}
	spread, err := readReplaySpread(*schedule, *scheduleStart)
	if err != nil {
		return err
	}
	in := shapesInputs{spread: spread, aloneExtras: extras, asked: asked, prepared: prepared, derived: derived, plans: plans, recalls: recalls, hostLost: hostLost,
		recallNotGating: *recallNotGating, sqlProxyVersion: *sqlProxyVersion, cloneOf: cloneOf.by, stopped: stopped.by, stopResolutions: resolutions.by, jobEnded: jobEnded.by, planned: planned.by, running: running, caseNone: specNone, limits: limits, awaited: awaited.by,
		taken: *taken, heldRulings: heldRulings.by, windowRulings: windowRulings.by, copyDied: copyDied, rehearsal: rehearsal != ""}
	if *tablePath != "" {
		table, err := readShapeTable(*tablePath)
		if err != nil {
			return fmt.Errorf("-table: %w", err)
		}
		in.table = &table
	}
	sum, err := summarizeShapes(runs, in)
	if err != nil {
		return err
	}
	sum.Rehearsal = rehearsal
	sum.checkConnectionMemory()
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	if err := writeIndentedJSON(filepath.Join(*out, shapesReportFile), sum); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*out, shapesReportMarkdownFile), []byte(renderShapesMarkdown(sum)), 0o644); err != nil {
		return err
	}
	again := ""
	if sum.TakeAgain != nil {
		again = "; " + *sum.TakeAgain
	}
	if sum.Named == nil {
		why := shapesDecision(sum)
		if next := nextShapeRuns(sum); next != "" {
			why += "; " + next
		}
		return exitStatusError{status: 1, err: fmt.Errorf("%s%s (see %s)", why, again, filepath.Join(*out, shapesReportMarkdownFile))}
	}
	newLogger("shapes-report").Printf("%s%s; wrote %s", shapesDecision(sum), again, filepath.Join(*out, shapesReportFile))
	return nil
}

type repeatedValues []string

func (r *repeatedValues) String() string { return strings.Join(*r, ",") }

func (r *repeatedValues) Set(v string) error {
	if v == "" {
		return errors.New("the value is empty")
	}
	*r = append(*r, v)
	return nil
}

type shapeTexts struct {
	flag, key, text string
	by              map[string]string
}

func (s *shapeTexts) String() string {
	var parts []string
	for name, text := range s.by {
		parts = append(parts, name+"="+text)
	}
	slices.Sort(parts)
	return strings.Join(parts, ",")
}

func (s *shapeTexts) Set(v string) error {
	name, text, ok := strings.Cut(v, "=")
	switch {
	case !ok || name == "" || strings.TrimSpace(text) == "":
		return fmt.Errorf("-%s %q is not %s=%s", s.flag, v, s.key, s.text)
	case s.by[name] != "":
		return fmt.Errorf("-%s names %s twice", s.flag, name)
	}
	s.by[name] = text
	return nil
}

const (
	shapeHeldStop   = "stop"
	shapeHeldFirst  = "first"
	shapeHeldWindow = "window"
)

type shapeHeldRuling struct {
	Ruling    string `json:"ruling"`
	Reference string `json:"reference"`
}

type shapeRulings struct {
	flag    string
	rulings []string
	by      map[string][]shapeHeldRuling
}

func (s *shapeRulings) String() string {
	var parts []string
	for name, rs := range s.by {
		for _, r := range rs {
			parts = append(parts, name+"="+r.Ruling+":"+r.Reference)
		}
	}
	slices.Sort(parts)
	return strings.Join(parts, ",")
}

func (s *shapeRulings) Set(v string) error {
	name, rest, _ := strings.Cut(v, "=")
	ruling, ref, _ := strings.Cut(rest, ":")
	if name == "" || !slices.Contains(s.rulings, ruling) || strings.TrimSpace(ref) == "" {
		last := len(s.rulings) - 1
		return fmt.Errorf("-%s %q is not SHAPE=RULING:REFERENCE with RULING %s or %s", s.flag, v, strings.Join(s.rulings[:last], ", "), s.rulings[last])
	}
	s.by[name] = append(s.by[name], shapeHeldRuling{Ruling: ruling, Reference: ref})
	return nil
}

func lastHoldRuling(held, window []shapeHeldRuling, holds int) (owner, answer *shapeHeldRuling, err error) {
	if len(held) > holds {
		r := held[holds]
		return nil, nil, fmt.Errorf("a ruling, %s (%s), for a hold the late-run rule has not made: it held the shape %d times", r.Ruling, r.Reference, holds)
	}
	next := 0
	for i := range held {
		owner, answer = &held[i], nil
		if owner.Ruling == shapeHeldWindow && next < len(window) {
			answer = &window[next]
			next++
		}
	}
	if next < len(window) {
		r := window[next]
		return nil, nil, fmt.Errorf("a window ruling, %s (%s), for no hold whose window the database owner sent to the window's ruling", r.Ruling, r.Reference)
	}
	if len(held) < holds {
		return nil, nil, nil
	}
	return owner, answer, nil
}

func (s shapeResult) ruling() *shapeHeldRuling {
	if s.HeldRuling != nil && s.HeldRuling.Ruling == shapeHeldWindow {
		return s.WindowRuling
	}
	return s.HeldRuling
}

func (s shapeResult) rulingWords() string {
	h := s.HeldRuling
	switch {
	case h.Ruling != shapeHeldWindow:
		return fmt.Sprintf("the database owner ruled %s (%s)", h.Ruling, h.Reference)
	case s.WindowRuling == nil:
		return fmt.Sprintf("the database owner sent its window to the window's ruling (%s), which has not ruled", h.Reference)
	}
	return fmt.Sprintf("the database owner sent its window to the window's ruling (%s), which ruled %s (%s)", h.Reference, s.WindowRuling.Ruling, s.WindowRuling.Reference)
}

const (
	shapeStatePending = "pending"
	shapeStateLate    = "late"
	shapeStatePassed  = "passed"
	shapeStateFailed  = "failed"
	shapeStateStopped = "stopped"
	shapeStateHeld    = "held"
)

func shapeState(s shapeResult, owed bool) string {
	switch {
	case s.Stopped != "" && s.Held:
		return shapeStateHeld
	case s.Stopped != "":
		return shapeStateStopped
	case s.CountedFails > 0:
		return shapeStateFailed
	case s.Eligible:
		return shapeStatePassed
	case owed:
		return shapeStateLate
	}
	return shapeStatePending
}

type shapeCopyDieds []shapeHostLost

func (s *shapeCopyDieds) String() string {
	parts := make([]string, len(*s))
	for i, c := range *s {
		parts[i] = recallKey(c.copy, c.dump)
	}
	return strings.Join(parts, ",")
}

func (s *shapeCopyDieds) Set(v string) error {
	copyName, dump, ok := strings.Cut(v, "@")
	at, err := time.Parse(time.RFC3339, dump)
	if !ok || copyName == "" || err != nil {
		return fmt.Errorf("-copy-died %q is not COPY@SNAPSHOT, the copy as -plan's copies name it and its dump's RFC 3339 snapshot", v)
	}
	*s = append(*s, shapeHostLost{copy: copyName, dump: at})
	return nil
}
