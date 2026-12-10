package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type processEvent struct {
	At           int64
	Action, Name string
	PID          int
	Detail       string
}

func readEvents(dir string) ([]processEvent, error) {
	file, err := os.Open(filepath.Join(dir, "process.tsv"))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var events []processEvent
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.SplitN(scanner.Text(), "\t", 5)
		if len(fields) != 5 {
			return nil, fmt.Errorf("invalid process event %q", scanner.Text())
		}
		at, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			return nil, err
		}
		pid, err := strconv.Atoi(fields[3])
		if err != nil {
			return nil, err
		}
		events = append(events, processEvent{at, fields[1], fields[2], pid, fields[4]})
	}
	return events, scanner.Err()
}

func eventNamed(events []processEvent, action, name string) (processEvent, bool) {
	for _, event := range events {
		if event.Action == action && event.Name == name {
			return event, true
		}
	}
	return processEvent{}, false
}

func warmReads(lines []proofLine, name string, from, to int64) []proofLine {
	var found []proofLine
	for _, line := range lines {
		if line.msg == name+" cache warm-up" && line.at >= from && (to == 0 || line.at < to) {
			found = append(found, line)
		}
	}
	return found
}

func judgeResume(args []string) (verdict, error) {
	flags := flag.NewFlagSet("judge resume", flag.ContinueOnError)
	dir := flags.String("dir", "", "scenario evidence directory")
	var v verdict
	if err := flags.Parse(args); err != nil {
		return v, err
	}
	load := func(name string, value any) error { return readJSON(filepath.Join(*dir, name), value) }
	var seeded, before, after map[string]streamEvidence
	var outage, gap changeEvidence
	var trial struct {
		Seeded int64 `json:"seeded"`
	}
	for _, row := range []struct {
		name  string
		value any
	}{{"trial.json", &trial}, {"seed-state.json", &seeded}, {"before-failover.json", &before}, {"after-failover.json", &after}, {"outage.json", &outage}, {"gap.json", &gap}} {
		if err := load(row.name, row.value); err != nil {
			return v, err
		}
	}
	var claims []claimEvidence
	if err := load("claims.json", &claims); err != nil {
		return v, err
	}
	if len(claims) != 1000 {
		return verdict{invalid: "not 1,000 acknowledged listener route claims"}, nil
	}
	for _, claim := range claims {
		if claim.Error != "" || claim.Claim.Sequence == 0 || claim.Claim.Claim.HolderSessionID != claim.Session {
			return verdict{invalid: "a seeded role claim was not actually acknowledged"}, nil
		}
	}
	lines, err := readProofLog(filepath.Join(*dir, "listener.log"))
	if err != nil {
		return v, err
	}
	events, err := readEvents(*dir)
	if err != nil {
		return v, err
	}
	failover, ok := eventNamed(events, "failover", "resume")
	if !ok {
		return verdict{invalid: "no stopped-member event"}, nil
	}
	pause, ok := eventNamed(events, "pause", "outage")
	if !ok {
		return verdict{invalid: "no outage pause"}, nil
	}
	resume, ok := eventNamed(events, "continue", "outage")
	if !ok {
		return verdict{invalid: "no outage continue"}, nil
	}
	gapPause, ok := eventNamed(events, "pause", "gap")
	if !ok {
		return verdict{invalid: "no gap pause"}, nil
	}
	gapResume, ok := eventNamed(events, "continue", "gap")
	if !ok {
		return verdict{invalid: "no gap continue"}, nil
	}
	if !(failover.At < pause.At && pause.At < outage.Started && outage.Ended < resume.At && resume.At < gapPause.At && gapPause.At < gap.Started && gap.Ended < gapResume.At) {
		return verdict{invalid: "signals and acknowledged writes are out of order"}, nil
	}
	for _, window := range []struct{ start, end processEvent }{{pause, resume}, {gapPause, gapResume}} {
		if window.end.At-window.start.At < int64(6*time.Second) || window.end.At-window.start.At >= int64(markerAge-10*time.Second) {
			return verdict{invalid: "disconnect did not fit the actual ping/resume window"}, nil
		}
	}
	stopped, err := strconv.Atoi(failover.Detail)
	if err != nil || stopped < 1 || stopped > 3 {
		return verdict{invalid: "the stopped-member event names no member of the three"}, nil
	}
	reconnected, err := checkFailover(*dir, events, lines, "refill-resume", failover, pause, stopped)
	if err != nil {
		return verdict{invalid: err.Error()}, nil
	}
	members := make([]int, 0, 2)
	for index := range 3 {
		if index+1 != stopped {
			members = append(members, index)
		}
	}
	for _, window := range []struct {
		phase  string
		pause  processEvent
		writes int64
	}{{"outage", pause, outage.Started}, {"gap", gapPause, gap.Started}} {
		dropped, ok := eventNamed(events, "disconnected", window.phase)
		if !ok || dropped.At >= window.writes {
			return verdict{invalid: "writes began before actual server-side disconnect evidence"}, nil
		}
		if err := checkDisconnected(*dir, window.phase, "refill-resume", window.pause, dropped, members); err != nil {
			return verdict{invalid: err.Error()}, nil
		}
		if err := samePausedProcess(*dir, "listener", window.phase, failover.PID); err != nil {
			return verdict{invalid: err.Error()}, nil
		}
	}
	setInvalid := func(reason string) {
		if v.invalid == "" {
			v.invalid = reason
		}
	}
	for _, kind := range liveWatcherOrder {
		name := liveWatchers[kind]
		initial := warmReads(lines, name, 0, failover.At)
		if len(initial) == 0 || initial[0].outcome != "completed" {
			setInvalid("initial full warm-up missing for " + name)
			continue
		}
		want := 20000
		if kind == "roles" {
			want = 0
		}
		if initial[0].entries != want {
			setInvalid(fmt.Sprintf("initial %s read %d entries, want %d", name, initial[0].entries, want))
			continue
		}
		seededLast := seeded[kind].Info.State.LastSeq
		if kind != "roles" && (seeded[kind].Info.State.Msgs != 20000 || seededLast != 20000) {
			setInvalid("seeded stream did not hold 20,000 real records: " + kind)
			continue
		}
		claimWrites := uint64(len(claims))
		if kind == "known" {
			claimWrites = 0
		}
		if before[kind].Info.State.LastSeq != seededLast+claimWrites {
			setInvalid("unexplained pre-failover writes in " + kind)
			continue
		}
		if before[kind].Info.Config.Replicas != 3 || raftGroup(before[kind].Info) == "" || raftGroup(before[kind].Info) != raftGroup(after[kind].Info) {
			setInvalid("not one stable three-replica stream for " + kind)
			continue
		}
		initialLast := seededLast
		if kind == "roles" {
			// seed-state.json excludes roles because the listener creates the role bucket; the
			// resume-before surface proves all 1,000 pre-failover claims reached the role copy.
			initialLast = before[kind].Info.State.LastSeq
		}
		for _, phase := range []struct {
			name          string
			from, to      int64
			before, after streamEvidence
			writes        []writeEvidence
			full          bool
			exactFrom     bool
		}{
			{"member failover", failover.At, pause.At, before[kind], after[kind], nil, false, false},
			{"outage", resume.At, gapPause.At, outage.Before[kind], outage.After[kind], outage.Writes, false, true},
			{"gap", gapResume.At, 0, gap.Before[kind], gap.After[kind], gap.Writes, kind == "sessions", true},
		} {
			writes := uint64(0)
			for _, write := range phase.writes {
				if write.Bucket == kind {
					writes++
				}
			}
			if phase.after.Info.State.LastSeq != phase.before.Info.State.LastSeq+writes {
				setInvalid(phase.name + ": unacknowledged or unexplained stream writes in " + kind)
				continue
			}
			reads := warmReads(lines, name, phase.from, phase.to)
			if len(reads) == 0 {
				setInvalid(phase.name + ": no warm-up of " + name)
				continue
			}
			if phase.full {
				if len(reads) != 1 || reads[0].outcome != "completed" {
					v.fail("planted gap: %s reads = %v, want exactly one completed full read", name, readOutcomes(reads))
				}
				continue
			}
			for _, read := range reads {
				if read.outcome != "resumed" {
					v.fail("%s: %s read %s (%d entries), want resumed and no whole read", phase.name, name, read.outcome, read.entries)
					continue
				}
				var bound uint64
				if phase.exactFrom {
					wantFrom := phase.before.Info.State.LastSeq + 1
					if read.From != wantFrom {
						v.fail("%s: %s from_revision %d, want observed last+1 (%d)", phase.name, name, read.From, wantFrom)
						continue
					}
					bound = phase.after.Info.State.LastSeq + 1 - wantFrom
				} else {
					if read.From < initialLast+1 || read.From > phase.after.Info.State.LastSeq+1 {
						v.fail("%s: %s from_revision %d is outside observed complete sequence %d and acknowledged last %d", phase.name, name, read.From, initialLast, phase.after.Info.State.LastSeq)
						continue
					}
					// Earlier route writes can still be queued at disconnect. Their HTTP acknowledgements
					// and the two stream states account for every sequence in this suffix.
					bound = phase.after.Info.State.LastSeq + 1 - read.From
				}
				if uint64(read.entries+read.Markers) > bound {
					v.fail("%s: %s replay delivered %d entries+markers, only %d acknowledged writes after %d", phase.name, name, read.entries+read.Markers, bound, read.From)
				}
			}
		}
	}
	if gap.Floor <= gap.Before["sessions"].Info.State.LastSeq+1 || gap.After["sessions"].Info.State.FirstSeq != gap.Floor {
		setInvalid("the planted purge did not move FirstSeq beyond the saved point")
	}
	refused := false
	for _, line := range lines {
		if line.at >= gapResume.At && strings.HasPrefix(line.msg, "session registry rewatch reads its bucket whole:") && line.Cause == "messages past the resume point were removed" && line.First > line.Through+1 {
			refused = true
		}
	}
	if !refused {
		v.fail("planted gap had no sequence-gap resume refusal")
	}
	for _, phase := range []struct{ file, name string }{{"before-surface.jsonl", "resume-before"}, {"outage-surface.jsonl", "resume-after"}, {"gap-surface.jsonl", "gap"}} {
		frame, err := readSurface(filepath.Join(*dir, phase.file))
		if err != nil {
			return v, err
		}
		if !sessionStillLive(trial.Seeded, frame.Sessions.End) {
			setInvalid("seeded session records expired before the HTTP assertion")
			continue
		}
		if problem := surfaceProblem(frame, phase.name, 0); problem != "" {
			if phase.name == "resume-before" {
				setInvalid("initial HTTP state was not established: " + problem)
				continue
			}
			v.fail("%s: %s", phase.name, problem)
		}
	}
	if len(v.problems) == 0 && v.invalid == "" {
		v.notes = append(v.notes, fmt.Sprintf("20,000 session/interest/known records and 1,000 claims; the main client's member %d stopped and it moved to member %d; four bounded resumed reads exposed exact outage values and roles; planted gap gave exactly one session full read", stopped, reconnected))
	}
	return v, nil
}

func readOutcomes(reads []proofLine) []string {
	out := make([]string, 0, len(reads))
	for _, read := range reads {
		out = append(out, read.outcome)
	}
	return out
}

// serverConnections is one member's /connz answer as live_disconnected and live_connected keep it:
// the server's own time when it answered and the client connections it listed.
type serverConnections struct {
	Now         time.Time `json:"now"`
	Connections []struct {
		Name string `json:"name"`
	} `json:"connections"`
}

// readConnections reads the /connz answer kept for phase from member (0-based), and whether it
// lists the listener's main client (envoy-listener <instance>, with or without a legion@<build>
// suffix).
func readConnections(dir, phase string, member int, instance string) (serverConnections, bool, error) {
	var monitor serverConnections
	if err := readJSON(filepath.Join(dir, fmt.Sprintf("connections-%s-%d.json", phase, member)), &monitor); err != nil {
		return monitor, false, err
	}
	for _, connection := range monitor.Connections {
		if matchesListenerConnection(connection.Name, instance) {
			return monitor, true, nil
		}
	}
	return monitor, false, nil
}

func checkDisconnected(dir, phase, instance string, pause, dropped processEvent, members []int) error {
	if pause.PID != dropped.PID || pause.At >= dropped.At {
		return fmt.Errorf("%s: disconnect is not ordered after this child's pause", phase)
	}
	for _, member := range members {
		monitor, held, err := readConnections(dir, phase, member, instance)
		if err != nil {
			return err
		}
		if monitor.Connections == nil || monitor.Now.UnixNano() < pause.At || monitor.Now.UnixNano() > dropped.At {
			return fmt.Errorf("%s: missing or out-of-window server connection observation", phase)
		}
		if held {
			return fmt.Errorf("%s: paused listener was still connected", phase)
		}
	}
	return nil
}

// connectionHolder is the 1-based member whose server listed the listener's main client in the
// /connz answers live_connected kept for phase, one from each member of members (0-based), each
// answered after from and no later than to on that server's clock. An answer out of that window,
// and a phase in which not exactly one member listed the client, are errors.
func connectionHolder(dir, phase, instance string, members []int, from, to int64) (int, error) {
	holder := 0
	for _, member := range members {
		monitor, held, err := readConnections(dir, phase, member, instance)
		if err != nil {
			return 0, err
		}
		if monitor.Connections == nil || monitor.Now.UnixNano() <= from || monitor.Now.UnixNano() > to {
			return 0, fmt.Errorf("%s: missing or out-of-window server connection observation of member %d", phase, member+1)
		}
		if !held {
			continue
		}
		if holder != 0 {
			return 0, fmt.Errorf("%s: members %d and %d both listed the listener's main client", phase, holder, member+1)
		}
		holder = member + 1
	}
	if holder == 0 {
		return 0, fmt.Errorf("%s: no member's server listed the listener's main client", phase)
	}
	return holder, nil
}

// checkFailover proves that the rig stopped the member the listener's main client was on and that
// the client moved to another, and returns the member it moved to. Before the stop, the one member
// whose server listed envoy-listener <instance> (with or without its legion@<build> suffix, from
// each member's own /connz, which live_connected kept and recorded as the connected event of phase
// failover) is the member the failover event stopped. After it, the main client's reconnect line
// names another member, and the one live member whose server lists the client (phase reconnected)
// is that member.
func checkFailover(dir string, events []processEvent, lines []proofLine, instance string, failover, pause processEvent, stopped int) (int, error) {
	held, ok := eventNamed(events, "connected", "failover")
	if !ok || held.PID != failover.PID || held.At >= failover.At || held.Detail != failover.Detail {
		return 0, errors.New("no server-side reading of the main client's connection named the stopped member before the stop")
	}
	before, err := connectionHolder(dir, "failover", instance, []int{0, 1, 2}, 0, held.At)
	if err != nil {
		return 0, err
	}
	if before != stopped {
		return 0, fmt.Errorf("the servers listed the main client on member %d, but member %d was stopped", before, stopped)
	}
	logged := 0
	for _, line := range lines {
		if line.at >= failover.At-int64(time.Second) && line.at < pause.At {
			if member := reconnectedMember(line, instance); member != 0 {
				logged = member
			}
		}
	}
	if logged == 0 || logged == stopped {
		return 0, fmt.Errorf("the main client's reconnect after member %d stopped names member %d", stopped, logged)
	}
	moved, ok := eventNamed(events, "connected", "reconnected")
	if !ok || moved.PID != failover.PID || moved.At <= failover.At || moved.At >= pause.At {
		return 0, errors.New("no server-side reading of the main client's connection after its reconnect")
	}
	live := make([]int, 0, 2)
	for index := range 3 {
		if index+1 != stopped {
			live = append(live, index)
		}
	}
	after, err := connectionHolder(dir, "reconnected", instance, live, failover.At, moved.At)
	if err != nil {
		return 0, err
	}
	if after != logged || moved.Detail != strconv.Itoa(after) {
		return 0, fmt.Errorf("the reconnect line names member %d, but the servers list the main client on member %d", logged, after)
	}
	return after, nil
}

func samePausedProcess(dir, startName, phase string, pid int) error {
	var identity string
	for index, name := range []string{startName + ".proc-start", phase + "-pause.proc-stat", phase + "-continue.proc-stat"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		text := string(data)
		close := strings.LastIndexByte(text, ')')
		open := strings.IndexByte(text, '(')
		if open < 1 || close < open {
			return fmt.Errorf("invalid process identity in %s", name)
		}
		actual, err := strconv.Atoi(strings.TrimSpace(text[:open]))
		if err != nil || actual != pid {
			return fmt.Errorf("%s names another PID", name)
		}
		fields := strings.Fields(text[close+1:])
		if len(fields) <= 19 {
			return fmt.Errorf("incomplete process identity in %s", name)
		}
		if index == 0 {
			identity = fields[19]
		} else if fields[19] != identity {
			return fmt.Errorf("%s restarted rather than retaining the old process", phase)
		}
		if index == 1 && fields[0] != "T" {
			return fmt.Errorf("%s was not actually stopped", phase)
		}
	}
	return nil
}
