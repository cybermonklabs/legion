//go:build vsessionparktrial

package daemon

import (
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func vspWorkerLabelRemoval(c *vspCopy, ev *vspEvidence, signed *provenSessionsRun, root string, worker *stepClaimant, agents []vspAgent) {
	before := c.issue(root)
	rowBefore := c.stopRow(root)
	status, answer := signed.provenAs(worker.session, http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"labels": []string{}})
	time.Sleep(2 * time.Second)
	after := c.issue(root)
	rowAfter := c.stopRow(root)
	var ended []string
	states := []map[string]any{}
	for _, agent := range agents {
		states = append(states, c.agentState(agent))
		if stops, releases := c.ends(agent.Token); stops+releases > 0 {
			ended = append(ended, agent.Name)
		}
	}
	verdict := vspVerdictOK
	if status != http.StatusForbidden || after.Status != before.Status || after.LastSeq != before.LastSeq ||
		!slices.Equal(after.Labels, before.Labels) || rowAfter.StoppedBy != "" || len(ended) != 0 {
		verdict = vspVerdictError
	}
	ev.part("worker-label-removal", verdict, fmt.Sprintf("the worker session %s (the %s of %s, claim %s)'s PATCH /api/v1/issues/%s {labels: []} = %d %s; %s stays %s at sequence %d with labels %v (before: %s at %d, %v); daemon stop mark %q; agents ended by it: %d %v",
		worker.session, worker.role, worker.issue, worker.token, root, status, answerNote(answer), root, after.Status, after.LastSeq, after.Labels,
		before.Status, before.LastSeq, before.Labels, rowAfter.StoppedBy, len(ended), ended),
		map[string]any{"answer": string(answer), "before": before, "after": after, "daemon_before": rowBefore, "daemon_after": rowAfter, "agents": states})
}

type vspWrite struct {
	Start    time.Time `json:"start"`
	Status   int       `json:"status"`
	Detached bool      `json:"detached,omitempty"`
}

type vspWriter struct {
	session string
	issue   string
	token   claim.Token
	planted bool
	mu      sync.Mutex
	writes  []vspWrite
	exit    time.Time
	done    chan struct{}
	quit    chan struct{}
	once    sync.Once
}

func vspStartWriter(c *vspCopy, signed *provenSessionsRun, session, issue string, token claim.Token) *vspWriter {
	w := &vspWriter{session: session, issue: issue, token: token, planted: os.Getenv("PARK_TRIAL_PLANT_LATE_WRITE") == "1",
		done: make(chan struct{}), quit: make(chan struct{})}
	c.t.Cleanup(w.stop)
	go func() {
		defer close(w.done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		var detachedUntil time.Time
		for n := 1; ; n++ {
			detached := false
			if stops, releases := c.ends(token); stops+releases > 0 {
				w.mu.Lock()
				if w.exit.IsZero() {
					w.exit = time.Now()
					detachedUntil = w.exit.Add(12 * time.Second)
				}
				w.mu.Unlock()
				if !w.planted || time.Now().After(detachedUntil) {
					return
				}
				detached = true
			}
			start := time.Now()
			status, _ := signed.provenAs(session, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": fmt.Sprintf("independent write %d", n)})
			w.mu.Lock()
			w.writes = append(w.writes, vspWrite{Start: start, Status: status, Detached: detached})
			w.mu.Unlock()
			select {
			case <-w.quit:
				return
			case <-ticker.C:
			}
		}
	}()
	return w
}

func (w *vspWriter) stop() {
	w.once.Do(func() { close(w.quit) })
	<-w.done
}

func (w *vspWriter) snapshot() ([]vspWrite, time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.writes), w.exit
}

func vspWriteCutoff(c *vspCopy, ev *vspEvidence, w *vspWriter, committed time.Time) {
	select {
	case <-w.done:
	case <-time.After(time.Until(committed.Add(30 * time.Second))):
	}
	w.stop()
	writes, exit := w.snapshot()
	const limit = 10 * time.Second
	var before, after, late []string
	var lastBefore time.Duration
	for _, write := range writes {
		offset := write.Start.Sub(committed)
		note := fmt.Sprintf("%+dms=%d", offset.Milliseconds(), write.Status)
		switch {
		case offset <= 0:
			before = append(before, note)
			lastBefore = offset
		case offset > limit:
			late = append(late, note)
		default:
			after = append(after, note)
		}
	}
	exitAfter := "never"
	if !exit.IsZero() {
		exitAfter = fmt.Sprintf("%+dms", exit.Sub(committed).Milliseconds())
	}
	evidence := map[string]any{"writer_session": w.session, "writer_issue": w.issue, "bound_to_process": w.token, "committed_at": committed.UTC().Format(time.RFC3339Nano),
		"writes": writes, "process_exit_seen": exit, "planted_detached_writer": w.planted, "limit_ms": limit.Milliseconds()}
	switch {
	case len(late) != 0:
		ev.part("write-cutoff-connected", vspVerdictFault, fmt.Sprintf("a connected writer started a write more than 10s after commitment: %s's writes on %s at %s (process %s's exit seen at %s; planted detached writer %t)",
			w.session, w.issue, strings.Join(late, ", "), w.token, exitAfter, w.planted), evidence)
	case len(before) == 0:
		ev.part("write-cutoff-connected", vspVerdictError, fmt.Sprintf("no independent write started before the commit: %d writes, exit at %s", len(writes), exitAfter), evidence)
	default:
		ev.part("write-cutoff-connected", vspVerdictOK, fmt.Sprintf("the independent writer %s, a job of the root implementer's process %s, wrote to %s once per second: %d write starts before the commit at %s (the last at %+dms), %d after it (%s), none more than 10s after commitment; it saw its process end at %s",
			w.session, w.token, w.issue, len(before), committed.UTC().Format(time.RFC3339Nano), lastBefore.Milliseconds(), len(after), strings.Join(after, ", "), exitAfter), evidence)
	}
}

func vspAgentsExit(c *vspCopy, ev *vspEvidence, agents []vspAgent, committed time.Time) {
	ended := func(agent vspAgent) bool {
		stops, releases := c.ends(agent.Token)
		return stops+releases > 0
	}
	vspWait(60*time.Second, func() bool {
		for _, agent := range agents {
			if !ended(agent) {
				return false
			}
		}
		return true
	})
	var lines, survivors []string
	states := []map[string]any{}
	for _, agent := range agents {
		states = append(states, c.agentState(agent))
		first := ""
		for _, entry := range c.tr.snapshot() {
			if entry.Kind == "launcher" && (entry.Fact == "Stop" || entry.Fact == "Release") && strings.Contains(entry.Detail, "claim="+string(agent.Token)+" ") {
				if at, err := time.Parse(time.RFC3339Nano, entry.At); err == nil {
					first = fmt.Sprintf("%s at %+dms", entry.Fact, at.Sub(committed).Milliseconds())
				}
				break
			}
		}
		waiting := "in its turn"
		if agent.Waits {
			waiting = "waiting"
		}
		if !ended(agent) {
			survivors = append(survivors, fmt.Sprintf("%s (%s, %s)", agent.Name, waiting, agent.Token))
			continue
		}
		lines = append(lines, fmt.Sprintf("%s (%s) %s", agent.Name, waiting, first))
	}
	evidence := map[string]any{"committed_at": committed.UTC().Format(time.RFC3339Nano), "agents": states}
	if len(survivors) != 0 {
		ev.part("agents-exit", vspVerdictFault, fmt.Sprintf("the original process survives: %s had no stop or release 60s after commitment; ended: %s",
			strings.Join(survivors, ", "), strings.Join(lines, "; ")), evidence)
		return
	}
	ev.part("agents-exit", vspVerdictOK, fmt.Sprintf("each original agent of the affected local team ended after the commit at %s: %s",
		committed.UTC().Format(time.RFC3339Nano), strings.Join(lines, "; ")), evidence)
}

type vspParkedState struct {
	Rows     map[string]vspStopRow `json:"rows"`
	Receipts map[string][]string   `json:"receipts"`
	Issues   map[string]vspIssue   `json:"issues"`
}

func vspParked(c *vspCopy, keys ...string) vspParkedState {
	state := vspParkedState{Rows: map[string]vspStopRow{}, Receipts: map[string][]string{}, Issues: map[string]vspIssue{}}
	for _, key := range keys {
		state.Rows[key] = c.stopRow(key)
		state.Issues[key] = c.issue(key)
		receipts := []string{}
		for _, event := range c.events(key, 0) {
			if event.Type == "issue.stopped" {
				fields := event.fields()
				receipts = append(receipts, fmt.Sprintf("%v@%v seq %d cause %v", fields["by"], fields["by_seq"], event.Seq, fields["cause"]))
			}
		}
		state.Receipts[key] = receipts
	}
	return state
}

func vspParkedChanges(base, now vspParkedState) []string {
	var changes []string
	for key, row := range base.Rows {
		got := now.Rows[key]
		if got.StoppedBy != row.StoppedBy || got.StopActor != row.StopActor || got.StopSeq != row.StopSeq {
			changes = append(changes, fmt.Sprintf("%s's stop from by %s actor %s seq %d to by %s actor %s seq %d",
				key, row.StoppedBy, row.StopActor, row.StopSeq, got.StoppedBy, got.StopActor, got.StopSeq))
		}
	}
	for key, receipts := range base.Receipts {
		if got := now.Receipts[key]; !slices.Equal(got, receipts) {
			changes = append(changes, fmt.Sprintf("%s's receipts from %v to %v", key, receipts, got))
		}
	}
	slices.Sort(changes)
	return changes
}

func vspRetitleParkedMove(c *vspCopy, ev *vspEvidence, signed *provenSessionsRun, parker, root, child, grandchild string) {
	keys := []string{root, child, grandchild}
	settledAfter, settled := vspWait(30*time.Second, func() bool {
		return c.stopRow(root).StoppedBy != "" && c.stopRow(child).StoppedBy != ""
	})
	base := vspParked(c, keys...)
	if !settled {
		ev.part("retitle-parked-move", vspVerdictError, fmt.Sprintf("the daemon's stop records of %s and %s were not in place %s after the park, before the retitles: %+v, %+v",
			root, child, settledAfter, base.Rows[root], base.Rows[child]), map[string]any{"base": base})
		return
	}
	retitler := c.r.newSession("retitler")
	type step struct {
		name  string
		issue string
		write func() (int, string)
		taken bool
	}
	sessionWrite := func(key, title string) func() (int, string) {
		return func() (int, string) {
			status, answer := signed.provenAs(retitler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"title": title})
			if status != http.StatusOK {
				retried, retriedAnswer := signed.provenAs(parker, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"title": title})
				return retried, fmt.Sprintf("as %s: %d %s; as the parker %s: %s", retitler, status, answerNote(answer), parker, answerNote(retriedAnswer))
			}
			return status, "as " + retitler
		}
	}
	steps := []step{
		{"a person's retitle of " + root, root, func() (int, string) {
			c.r.person(http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"title": "The parked root, retitled by a person"}, http.StatusOK, nil)
			return http.StatusOK, "as a person"
		}, false},
		{"a session's retitle of " + root, root, sessionWrite(root, "The parked root, retitled by a session"), false},
		{"a session's retitle of " + child, child, sessionWrite(child, "The held child, retitled by a session"), false},
		{"a person's move of " + root + " from backlog to icebox", root, func() (int, string) {
			c.r.person(http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"status": "icebox"}, http.StatusOK, nil)
			return http.StatusOK, "as a person"
		}, true},
	}
	var lines, changes []string
	records := []map[string]any{}
	verdict := vspVerdictOK
	for _, s := range steps {
		status, note := s.write()
		seq := c.issue(s.issue).LastSeq
		took, applied := vspWait(30*time.Second, func() bool {
			_, ok := c.tr.found(func(e vspTraceEntry) bool { return e.Kind == "applied" && e.Issue == s.issue && e.Seq >= seq })
			return ok
		})
		time.Sleep(time.Second)
		now := vspParked(c, keys...)
		changed := vspParkedChanges(base, now)
		records = append(records, map[string]any{"step": s.name, "status": status, "note": note, "seq": seq, "applied": applied, "applied_after": took.String(), "state": now, "changes": changed})
		lines = append(lines, fmt.Sprintf("%s (%d, sequence %d, a fact the daemon applied %t)", s.name, status, seq, applied))
		for _, change := range changed {
			changes = append(changes, s.name+" changed "+change)
		}
		if s.taken && status == http.StatusOK && !applied && verdict == vspVerdictOK {
			verdict = vspVerdictError
		}
		base = now
	}
	evidence := map[string]any{"steps": records}
	if len(changes) != 0 {
		ev.part("retitle-parked-move", vspVerdictFault, "a retitle or a move within parked states changed the stop: "+strings.Join(changes, "; "), evidence)
		return
	}
	first := records[0]["state"].(vspParkedState)
	ev.part("retitle-parked-move", verdict, fmt.Sprintf("after %s, the stops stand as they were: %s by %s, actor %s, sequence %d; %s by %s at %d; receipts %s %v, %s %v",
		strings.Join(lines, ", "), root, first.Rows[root].StoppedBy, first.Rows[root].StopActor, first.Rows[root].StopSeq,
		child, first.Rows[child].StoppedBy, first.Rows[child].StopSeq, child, first.Receipts[child], grandchild, first.Receipts[grandchild]), evidence)
}
