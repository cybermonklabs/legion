package main

import (
	"flag"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
)

func judgeRestoreRestart(args []string) (v verdict, err error) {
	flags := flag.NewFlagSet("judge restore-restart", flag.ContinueOnError)
	dir := flags.String("dir", "", "scenario evidence directory")
	control := false
	defer func() {
		if control {
			v = v.asControl()
		}
	}()
	if err := flags.Parse(args); err != nil {
		return v, err
	}
	var trial struct {
		Seeded  int64  `json:"seeded"`
		Control string `json:"control"`
		Count   int    `json:"count"`
	}
	if err := readJSON(filepath.Join(*dir, "trial.json"), &trial); err != nil {
		return v, err
	}
	control = trial.Control == "keep-old-process"
	if trial.Control != "" && !control {
		return v.setInvalid("unknown restore control"), nil
	}
	var old, caught map[string]streamEvidence
	if err := readJSON(filepath.Join(*dir, "old-state.json"), &old); err != nil {
		return v, err
	}
	if err := readJSON(filepath.Join(*dir, "caught-state.json"), &caught); err != nil {
		return v, err
	}
	events, err := readEvents(*dir)
	if err != nil {
		return v, err
	}
	var restoreStart, confirmed int64
	for _, kind := range []string{"sessions", "interests"} {
		var capture snapshotEvidence
		archive := filepath.Join(*dir, "snapshots", kind)
		if err := readJSON(filepath.Join(archive, "capture.json"), &capture); err != nil {
			return v, err
		}
		_, digest, err := testnats.ReadSnapshotDir(archive)
		if err != nil {
			return v, err
		}
		if capture.Version != "2.14.10" || digest != capture.SHA256 || len(capture.Command) == 0 {
			return v.setInvalid("archive was not an unmodified real 2.14.10 capture"), nil
		}
		if capture.Original.Info.State.Msgs != 2 || capture.Original.Info.State.LastSeq != 2 || raftGroup(capture.Original.Info) != "" {
			return v.setInvalid("legacy producer did not capture the required standalone two-record bucket"), nil
		}
		if old[kind].Info.State.LastSeq <= capture.Original.Info.State.LastSeq {
			return v.setInvalid("old listener resume point is not beyond the restored records"), nil
		}
		for _, round := range []string{"first", "second"} {
			var restored restoreEvidence
			if err := readJSON(filepath.Join(*dir, round+"-"+kind+".json"), &restored); err != nil {
				return v, err
			}
			if restored.Started <= 0 || restored.Confirmed <= restored.Started || restored.SHA256 != digest || !restored.State.Info.Created.Equal(capture.Original.Info.Created) || raftGroup(restored.State.Info) != "" || restored.State.Info.State.LastSeq != capture.Original.Info.State.LastSeq || restored.State.Info.State.Msgs != 2 {
				return v.setInvalid(round + " restore did not preserve archive, Created, empty Raft identity and complete state"), nil
			}
			if round == "second" {
				if restoreStart == 0 || restored.Started < restoreStart {
					restoreStart = restored.Started
				}
				confirmed = max(confirmed, restored.Confirmed)
			}
		}
		if caught[kind].At <= confirmed || caught[kind].Info.State.LastSeq <= old[kind].Info.State.LastSeq || !caught[kind].Info.Created.Equal(capture.Original.Info.Created) || raftGroup(caught[kind].Info) != "" {
			return v.setInvalid("catch-up did not pass the old sequence under the unchanged standalone identity"), nil
		}
	}
	for _, name := range []string{"old-a", "old-b"} {
		start, ok := eventNamed(events, "start", name)
		if !ok || start.PID <= 0 {
			return v.setInvalid("missing old process identity " + name), nil
		}
		before, err := readSurface(filepath.Join(*dir, name+"-before.jsonl"))
		if err != nil {
			return v, err
		}
		if problem := surfaceProblem(before, "restore-before", 0); problem != "" {
			return v.setInvalid(name + " never showed changed values and surplus keys: " + problem), nil
		}
		if !sessionStillLive(trial.Seeded, before.Sessions.End) {
			return v.setInvalid("legacy records expired before the pre-stop observation"), nil
		}
		lines, err := readProofLog(filepath.Join(*dir, name+".log"))
		if err != nil {
			return v, err
		}
		for _, watcher := range []string{"session registry", "interest registry"} {
			reads := warmReads(lines, watcher, 0, restoreStart)
			if len(reads) == 0 || reads[0].outcome != "completed" || reads[0].entries != 2 {
				return v.setInvalid(name + " did not initially warm from the first restore"), nil
			}
		}
		if control && name == "old-a" {
			pause, ok := eventNamed(events, "pause", name)
			if !ok || pause.PID != start.PID || pause.At <= before.Interests.End || pause.At >= restoreStart {
				return v.setInvalid("old-a was not kept paused across restore"), nil
			}
			cont, ok := eventNamed(events, "continue", name)
			if !ok || cont.PID != start.PID || cont.At <= confirmed || cont.At <= caught["sessions"].At || cont.At <= caught["interests"].At {
				return v.setInvalid("kept process resumed before confirmed restore/catch-up"), nil
			}
			if cont.At-pause.At >= int64(markerAge-10*time.Second) {
				return v.setInvalid("kept-process pause exceeded the interest resume window"), nil
			}
			dropped, ok := eventNamed(events, "disconnected", name)
			if !ok || dropped.At >= cont.At {
				return v.setInvalid("kept process was not dropped by the server before continuing"), nil
			}
			if err := checkDisconnected(*dir, name, "refill-old-a", pause, dropped, []int{0}); err != nil {
				return v.setInvalid(err.Error()), nil
			}
			if err := samePausedProcess(*dir, name, name, start.PID); err != nil {
				return v.setInvalid(err.Error()), nil
			}
			if exit, ok := eventNamed(events, "exit", name); ok && exit.At < cont.At {
				return v.setInvalid("kept process died during restore"), nil
			}
		} else {
			exit, ok := eventNamed(events, "exit", name)
			if !ok || exit.PID != start.PID || exit.At <= before.Interests.End || exit.At >= restoreStart {
				return v.setInvalid(name + " did not exit and get waited before restore"), nil
			}
		}
	}
	for _, side := range []string{"a", "b"} {
		name := "new-" + side
		if control && side == "a" {
			name = "old-a"
		}
		frame, err := readSurface(filepath.Join(*dir, name+"-after.jsonl"))
		if err != nil {
			return v.setInvalid(err.Error()), nil
		}
		if !sessionStillLive(trial.Seeded, max(frame.Sessions.End, frame.Interests.End)) {
			return v.setInvalid("legacy restored records expired before final HTTP assertions"), nil
		}
		lines, err := readProofLog(filepath.Join(*dir, name+".log"))
		if err != nil {
			return v.setInvalid(err.Error()), nil
		}
		start, ok := eventNamed(events, "start", name)
		if !ok {
			return v.setInvalid("missing new process start"), nil
		}
		from := start.At
		if name == "old-a" {
			cont, _ := eventNamed(events, "continue", name)
			from = cont.At
		} else if start.At <= confirmed || start.At <= caught["sessions"].At || start.At <= caught["interests"].At {
			return v.setInvalid("new process started before restore/catch-up confirmation"), nil
		}
		for _, watcher := range []string{"session registry", "interest registry"} {
			reads := warmReads(lines, watcher, from, frame.Sessions.End)
			if len(reads) == 0 {
				return v.setInvalid(name + " has no first post-restore warm-up for " + watcher), nil
			}
			first := reads[0]
			if first.at >= min(frame.Sessions.Start, frame.Interests.Start) {
				return v.setInvalid("HTTP assertion preceded first warm-up completion"), nil
			}
			if name == "old-a" {
				for _, read := range reads {
					if read.outcome != "resumed" {
						return v.setInvalid("kept old process read whole instead of resuming inside its window"), nil
					}
				}
				kind := "sessions"
				if strings.HasPrefix(watcher, "interest") {
					kind = "interests"
				}
				pause, _ := eventNamed(events, "pause", name)
				if first.From != old[kind].Info.State.LastSeq+1 || first.at-pause.At >= int64(markerAge-10*time.Second) {
					return v.setInvalid("kept listener did not resume from its actual old sequence within the interest window"), nil
				}
			} else if first.outcome != "completed" {
				if control {
					return v.setInvalid("the control's fresh listener did not prove an initial full read"), nil
				}
				v.fail("%s first %s read was %s, want completed", name, watcher, first.outcome)
			}
		}
		problem := surfaceProblem(frame, "restore-after", trial.Count)
		if name == "old-a" {
			if frame.Sessions.Status != 200 || frame.Interests.Status != 200 || frame.Sessions.Transport != "" || frame.Interests.Transport != "" {
				return v.setInvalid("kept listener did not serve usable HTTP lists"), nil
			}
			stale := false
			for _, o := range []observation{frame.Sessions, frame.Interests} {
				if err := decodeObservation(&o); err != nil {
					return v.setInvalid(err.Error()), nil
				}
				for _, c := range o.decoded["restored"] {
					if c == '2' {
						stale = true
					}
				}
				for _, c := range o.decoded["surplus"] {
					if c != '.' {
						stale = true
					}
				}
			}
			if stale {
				v.fail("kept old process serves stale changed values or surplus keys that the confirmed restore removed")
			} else if problem != "" {
				return v.setInvalid("kept process missed an unrelated HTTP condition: " + problem), nil
			}
		} else if problem != "" {
			if control {
				return v.setInvalid("the control's fresh listener failed its restored-state HTTP assertion: " + problem), nil
			}
			v.fail("%s restored-state HTTP assertion: %s", name, problem)
		}
	}
	v.notes = append(v.notes, fmt.Sprintf("two real listeners; unmodified 2.14.10 archives; unchanged Created/empty Raft; old last sequences sessions=%d interests=%d; exit < restore(%d) < confirmation(%d) < catch-up < fresh start < full completion < HTTP assertions", old["sessions"].Info.State.LastSeq, old["interests"].Info.State.LastSeq, restoreStart, confirmed))
	return v, nil
}
