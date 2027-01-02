//go:build vsessionparktrial

package daemon

import (
	"context"
	"debug/buildinfo"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

const (
	vspVerdictOK           = "OK"
	vspVerdictFault        = "FAULT"
	vspVerdictInconclusive = "INCONCLUSIVE"
	vspVerdictError        = "ERROR"
)

type vspEvidence struct {
	t     *testing.T
	dir   string
	label string
	mu    sync.Mutex
}

func newVSPEvidence(t *testing.T) *vspEvidence {
	t.Helper()
	dir := os.Getenv("PARK_TRIAL_EVIDENCE")
	if dir == "" {
		dir = t.TempDir()
	}
	for _, sub := range []string{"parts", "copies"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatalf("make the evidence directory: %v", err)
		}
	}
	return &vspEvidence{t: t, dir: dir, label: os.Getenv("PARK_TRIAL_LABEL")}
}

func vspNow() string { return time.Now().UTC().Format(time.RFC3339Nano) }

func (e *vspEvidence) write(name string, value any) {
	e.t.Helper()
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		body = fmt.Appendf(nil, "%q", fmt.Sprintf("marshal %s: %v: %+v", name, err, value))
	}
	if err := os.WriteFile(filepath.Join(e.dir, name), append(body, '\n'), 0o644); err != nil {
		e.t.Errorf("write %s: %v", name, err)
	}
}

func (e *vspEvidence) part(name, verdict, summary string, evidence map[string]any) {
	e.t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	if evidence == nil {
		evidence = map[string]any{}
	}
	evidence["part"], evidence["verdict"], evidence["summary"], evidence["label"], evidence["written_at"] = name, verdict, summary, e.label, vspNow()
	e.write(filepath.Join("parts", name+".json"), evidence)
	line := strings.Join([]string{name, verdict, e.label, strings.ReplaceAll(summary, "\n", " ")}, "\t") + "\n"
	file, err := os.OpenFile(filepath.Join(e.dir, "summary.tsv"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		e.t.Errorf("open summary.tsv: %v", err)
		return
	}
	defer file.Close()
	if _, err := file.WriteString(line); err != nil {
		e.t.Errorf("write summary.tsv: %v", err)
	}
	fmt.Printf("PART %s %s: %s\n", name, verdict, summary)
	if verdict != vspVerdictOK {
		e.t.Errorf("part %s is %s: %s", name, verdict, summary)
	}
}

type vspTraceEntry struct {
	At      string `json:"at"`
	Kind    string `json:"kind"`
	Source  string `json:"source,omitempty"`
	EventID string `json:"event_id,omitempty"`
	Fact    string `json:"fact,omitempty"`
	Issue   string `json:"issue,omitempty"`
	Seq     int64  `json:"seq,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

type vspHold struct {
	issue    string
	release  chan struct{}
	arrivals []string
	released bool
}

type vspTracer struct {
	mu      sync.Mutex
	keys    []string
	entries []vspTraceEntry
	holds   map[string]*vspHold
}

func newVSPTracer() *vspTracer { return &vspTracer{holds: map[string]*vspHold{}} }

func (tr *vspTracer) watch(keys ...string) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	for _, key := range keys {
		if key != "" && !slices.Contains(tr.keys, key) {
			tr.keys = append(tr.keys, key)
		}
	}
}

func (tr *vspTracer) add(entry vspTraceEntry) {
	entry.At = vspNow()
	tr.mu.Lock()
	tr.entries = append(tr.entries, entry)
	tr.mu.Unlock()
}

func (tr *vspTracer) describe(fact intake.Fact) (issue string, seq int64, detail string, watched bool) {
	tr.mu.Lock()
	keys := slices.Clone(tr.keys)
	tr.mu.Unlock()
	switch f := fact.(type) {
	case intake.DispatchIssue:
		issue, seq = f.Key, f.Seq
		detail = fmt.Sprintf("type=%s status=%s status_changed=%t actor_session=%s person=%s status_role=%s", f.Type, f.Status,
			f.StatusChanged, f.ActorSession, f.PersonActor, f.StatusRole)
	case intake.StopReached:
		issue, seq = f.Issue, f.Seq
		detail = fmt.Sprintf("by=%s by_seq=%d cause=%s", f.By, f.BySeq, f.Cause)
	default:
		text := fmt.Sprintf("%+v", fact)
		for _, key := range keys {
			if strings.Contains(text, key) {
				issue = key
				break
			}
		}
		if len(text) > 600 {
			text = text[:600] + "…"
		}
		detail = text
	}
	return issue, seq, detail, slices.Contains(keys, issue)
}

func (tr *vspTracer) before(ctx context.Context, source, eventID string, fact intake.Fact) error {
	issue, seq, detail, watched := tr.describe(fact)
	if !watched {
		return nil
	}
	kind := fmt.Sprintf("%T", fact)
	tr.add(vspTraceEntry{Kind: "intake", Source: source, EventID: eventID, Fact: kind, Issue: issue, Seq: seq, Detail: detail})
	stop, isStop := fact.(intake.StopReached)
	if !isStop {
		return nil
	}
	tr.mu.Lock()
	hold := tr.holds[stop.Issue]
	var release chan struct{}
	if hold != nil && !hold.released {
		hold.arrivals = append(hold.arrivals, vspNow())
		release = hold.release
	}
	tr.mu.Unlock()
	if release == nil {
		return nil
	}
	tr.add(vspTraceEntry{Kind: "held", Source: source, EventID: eventID, Fact: kind, Issue: issue, Seq: seq, Detail: detail})
	select {
	case <-release:
		tr.add(vspTraceEntry{Kind: "hold-released", Source: source, EventID: eventID, Fact: kind, Issue: issue, Seq: seq, Detail: detail})
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (tr *vspTracer) applied(_ context.Context, source, eventID string, fact intake.Fact) {
	issue, seq, detail, watched := tr.describe(fact)
	if watched {
		tr.add(vspTraceEntry{Kind: "applied", Source: source, EventID: eventID, Fact: fmt.Sprintf("%T", fact), Issue: issue, Seq: seq, Detail: detail})
	}
}

func (tr *vspTracer) hold(issue string) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.holds[issue] = &vspHold{issue: issue, release: make(chan struct{})}
}

func (tr *vspTracer) arrivals(issue string) []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if hold := tr.holds[issue]; hold != nil {
		return slices.Clone(hold.arrivals)
	}
	return nil
}

func (tr *vspTracer) releaseHold(issue string) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if hold := tr.holds[issue]; hold != nil && !hold.released {
		hold.released = true
		close(hold.release)
		tr.entries = append(tr.entries, vspTraceEntry{At: vspNow(), Kind: "hold-opened", Issue: issue})
	}
}

func (tr *vspTracer) releaseAll() {
	tr.mu.Lock()
	var issues []string
	for issue := range tr.holds {
		issues = append(issues, issue)
	}
	tr.mu.Unlock()
	for _, issue := range issues {
		tr.releaseHold(issue)
	}
}

func (tr *vspTracer) snapshot() []vspTraceEntry {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return slices.Clone(tr.entries)
}

func (tr *vspTracer) found(match func(vspTraceEntry) bool) (vspTraceEntry, bool) {
	for _, entry := range tr.snapshot() {
		if match(entry) {
			return entry, true
		}
	}
	return vspTraceEntry{}, false
}

func vspCallClaim(call fake.Call) claim.Token {
	switch {
	case call.Spec.Claim != "":
		return call.Spec.Claim
	case call.Locator.Claim != "":
		return call.Locator.Claim
	case call.Released.Claim != "":
		return call.Released.Claim
	}
	return call.Token
}

func (tr *vspTracer) watchRuntime(ctx context.Context, label string, rt func() *fake.Runtime) {
	seen := 0
	var current *fake.Runtime
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		if now := rt(); now != nil {
			if now != current {
				current, seen = now, 0
			}
			calls := current.Calls()
			for _, call := range calls[min(seen, len(calls)):] {
				issue := call.Spec.Issue
				if issue == "" {
					issue = call.Issue
				}
				tr.add(vspTraceEntry{Kind: "launcher", Source: label, Fact: call.Method, Issue: issue,
					Detail: fmt.Sprintf("claim=%s tree=%s generation=%d boot=%t", vspCallClaim(call), call.Spec.Tree, call.Spec.Generation, call.Spec.BootToken != "")})
			}
			seen = len(calls)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

type vspCopy struct {
	t        *testing.T
	name     string
	r        *ownerStepsRig
	tr       *vspTracer
	rtMu     sync.Mutex
	rtNow    *fake.Runtime
	dispatch string
}

func vspDispatchRevision(binary string) map[string]string {
	settings := map[string]string{"binary": binary}
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		settings["error"] = err.Error()
		return settings
	}
	for _, setting := range info.Settings {
		if strings.HasPrefix(setting.Key, "vcs.") || setting.Key == "-tags" {
			settings[setting.Key] = setting.Value
		}
	}
	return settings
}

func newVSPCopy(t *testing.T, ev *vspEvidence, tr *vspTracer, name string) *vspCopy {
	t.Helper()
	binary, root := os.Getenv("PARK_TRIAL_DISPATCH_BINARY"), os.Getenv("PARK_TRIAL_DISPATCH_ROOT")
	if binary == "" || root == "" {
		t.Fatal("PARK_TRIAL_DISPATCH_BINARY and PARK_TRIAL_DISPATCH_ROOT must name the Dispatch the trial runs against")
	}
	logFile, err := os.Create(filepath.Join(ev.dir, "copies", name+"-dispatch.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logFile.Close() })
	natsURL := workflowNATS(t)
	proof := newLiveProofOn(t, natsURL)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, binary: binary, root: root, log: logFile, env: vspDispatchEnv})
	c := &vspCopy{t: t, name: name, tr: tr, dispatch: board.base}
	c.r = newOwnerStepsRig(t, proof, board, 1, config.Project{})
	c.setRuntime(c.r.rt)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tr.watchRuntime(ctx, name, c.runtime)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		if err := os.WriteFile(filepath.Join(ev.dir, "copies", name+"-daemon.log"), []byte(c.r.logs.String()), 0o644); err != nil {
			t.Errorf("write the daemon log of %s: %v", name, err)
		}
	})
	return c
}

func (c *vspCopy) setRuntime(rt *fake.Runtime) {
	c.rtMu.Lock()
	c.rtNow = rt
	c.rtMu.Unlock()
}

func (c *vspCopy) runtime() *fake.Runtime {
	c.rtMu.Lock()
	defer c.rtMu.Unlock()
	return c.rtNow
}

type vspIssue struct {
	Key     string   `json:"key"`
	Status  string   `json:"status"`
	LastSeq int64    `json:"last_seq"`
	Parent  *string  `json:"parent"`
	Labels  []string `json:"labels"`
	Project string   `json:"project"`
}

type vspEvent struct {
	ID    int64  `json:"id"`
	Seq   int64  `json:"seq"`
	Type  string `json:"type"`
	Actor struct {
		Kind   string `json:"kind"`
		ID     string `json:"id"`
		Proven bool   `json:"proven"`
	} `json:"actor"`
	CreatedAt string          `json:"created_at"`
	Payload   json.RawMessage `json:"payload"`
}

func (e vspEvent) fields() map[string]any {
	var fields map[string]any
	_ = json.Unmarshal(e.Payload, &fields)
	return fields
}

func (c *vspCopy) issue(key string) vspIssue {
	c.t.Helper()
	var issue vspIssue
	if err := c.r.personRead("/api/v1/issues/"+key, &issue); err != nil {
		c.t.Fatalf("read %s: %v", key, err)
	}
	return issue
}

func (c *vspCopy) events(key string, after int64) []vspEvent {
	c.t.Helper()
	var events []vspEvent
	if err := c.r.personRead(fmt.Sprintf("/api/v1/issues/%s/events?after=%d", key, after), &events); err != nil {
		c.t.Fatalf("read the events of %s after %d: %v", key, after, err)
	}
	return events
}

func (c *vspCopy) createIssue(project, parent, title string) string {
	c.t.Helper()
	body := map[string]string{"project": project, "title": title}
	if parent != "" {
		body["parent"] = parent
	}
	var created createdIssue
	c.r.person(http.MethodPost, "/api/v1/issues", body, http.StatusCreated, &created)
	return created.Key
}

func (c *vspCopy) project(prefix, name string) string {
	c.t.Helper()
	key := prefix + randomSuffix(c.t)[:6]
	c.r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": name}, http.StatusCreated, nil)
	return key
}

type vspStopRow struct {
	Key       string `json:"key"`
	StoppedBy string `json:"stopped_by"`
	StopActor string `json:"stop_actor"`
	StopSeq   int64  `json:"stop_seq"`
	Phase     string `json:"phase"`
	Status    string `json:"status"`
	Found     bool   `json:"found"`
}

func (c *vspCopy) stopRow(key string) vspStopRow {
	c.t.Helper()
	row := vspStopRow{Key: key}
	var raw []byte
	err := c.r.st.Pool().QueryRow(context.Background(), `select row_to_json(i)::text from issues i where key = $1`, key).Scan(&raw)
	if err != nil {
		return row
	}
	var full map[string]any
	if json.Unmarshal(raw, &full) != nil {
		return row
	}
	row.Found = true
	row.StoppedBy, _ = full["stopped_by"].(string)
	row.StopActor, _ = full["stop_actor"].(string)
	if seq, ok := full["stop_seq"].(float64); ok {
		row.StopSeq = int64(seq)
	}
	row.Phase, _ = full["phase"].(string)
	row.Status, _ = full["status"].(string)
	return row
}

func (c *vspCopy) stopTables(keys []string) map[string][]json.RawMessage {
	c.t.Helper()
	ctx := context.Background()
	out := map[string][]json.RawMessage{}
	rows, err := c.r.st.Pool().Query(ctx, `select table_name from information_schema.tables
		where table_schema = current_schema() and (table_name like '%stop%' or table_name in ('issues', 'claims'))
		order by table_name`)
	if err != nil {
		out["error"] = []json.RawMessage{json.RawMessage(fmt.Sprintf("%q", err.Error()))}
		return out
	}
	var tables []string
	for rows.Next() {
		var name string
		if rows.Scan(&name) == nil {
			tables = append(tables, name)
		}
	}
	rows.Close()
	for _, table := range tables {
		records, err := c.r.st.Pool().Query(ctx, `select row_to_json(t)::text from "`+table+`" t limit 2000`)
		if err != nil {
			continue
		}
		for records.Next() {
			var raw string
			if records.Scan(&raw) != nil {
				continue
			}
			for _, key := range keys {
				if strings.Contains(raw, `"`+key+`"`) {
					out[table] = append(out[table], json.RawMessage(raw))
					break
				}
			}
		}
		records.Close()
	}
	return out
}

func (c *vspCopy) ends(token claim.Token) (stops, releases int) {
	if rt := c.runtime(); rt != nil {
		return processEnds(rt, token)
	}
	return 0, 0
}

func (c *vspCopy) launches(token claim.Token) []map[string]any {
	rt := c.runtime()
	if rt == nil {
		return nil
	}
	var out []map[string]any
	for _, call := range rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			out = append(out, map[string]any{"method": call.Method, "claim": call.Spec.Claim, "issue": call.Spec.Issue, "role": call.Spec.Role,
				"tree": call.Spec.Tree, "generation": call.Spec.Generation, "boot_token_set": call.Spec.BootToken != ""})
		}
	}
	return out
}

type vspAgent struct {
	Name   string
	Issue  string
	Token  claim.Token
	Waits  bool
	Worker *stepClaimant
}

func (c *vspCopy) agentState(agent vspAgent) map[string]any {
	stops, releases := c.ends(agent.Token)
	state := map[string]any{"name": agent.Name, "issue": agent.Issue, "claim": agent.Token, "waiting": agent.Waits,
		"stops": stops, "releases": releases, "launches": c.launches(agent.Token)}
	if stored, found, err := c.r.st.ReadClaim(context.Background(), agent.Token); err == nil && found {
		state["state"], state["generation"], state["located"] = stored.State, stored.Generation, stored.Locator != nil
	}
	if agent.Worker != nil {
		state["session"] = agent.Worker.session
	}
	return state
}

func vspParts() func(string) bool {
	chosen := os.Getenv("PARK_TRIAL_PARTS")
	if chosen == "" || chosen == "all" {
		return func(string) bool { return true }
	}
	names := strings.Split(chosen, ",")
	return func(name string) bool { return slices.Contains(names, name) }
}

func vspTaskLaunch(t *testing.T, rt *fake.Runtime, issue string, role claim.Role) claim.Token {
	t.Helper()
	var token claim.Token
	if _, ok := vspWait(2*time.Minute, func() bool {
		for _, call := range rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue && call.Spec.Role == role {
				token = call.Spec.Claim
				return true
			}
		}
		return false
	}); !ok {
		t.Fatalf("the daemon made no launch of the %s of %s within 2m; the runtime saw %v", role, issue, rt.Methods())
	}
	return token
}

var vspDispatchEnv = []string{"DISPATCH_TEST_HOOKS=1", "DISPATCH_TEST_CREATE_STAGED=1"}

func vspWait(bound time.Duration, check func() bool) (time.Duration, bool) {
	began := time.Now()
	for {
		if check() {
			return time.Since(began), true
		}
		if time.Since(began) > bound {
			return time.Since(began), false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestVSessionParkTrial runs the compatibility trial of check v-session-park of INFRA-3570 against a
// scratch Dispatch built from the commit PARK_TRIAL_DISPATCH_BINARY names, with this package's daemon.
func TestVSessionParkTrial(t *testing.T) {
	ev := newVSPEvidence(t)
	tr := newVSPTracer()
	restore := intake.UseTestHooks(intake.TestHooks{BeforeTransaction: tr.before, Applied: tr.applied})
	t.Cleanup(restore)
	t.Cleanup(tr.releaseAll)
	t.Cleanup(func() { ev.write("trace.json", tr.snapshot()) })
	wants := vspParts()
	ev.write("input.json", map[string]any{
		"label": ev.label, "daemon_revision": os.Getenv("PARK_TRIAL_DAEMON_REVISION"), "tested_commit": os.Getenv("PARK_TRIAL_TESTED_COMMIT"),
		"dispatch": vspDispatchRevision(os.Getenv("PARK_TRIAL_DISPATCH_BINARY")), "dispatch_root": os.Getenv("PARK_TRIAL_DISPATCH_ROOT"),
		"parts": os.Getenv("PARK_TRIAL_PARTS"), "started_at": vspNow(),
	})
	c := newVSPCopy(t, ev, tr, "trial")
	r := c.r
	root, p1 := r.key, r.cfg.Project

	p2 := c.project("GC", "Grandchild project")
	tr.watch(root)
	projects := vspProjectSettings(c, p1, p2)
	ruleEnv := []string{}
	for _, entry := range append(slices.Clone(r.dispatch.env), os.Environ()...) {
		if strings.HasPrefix(entry, "DISPATCH_PARENT_STATUS_RULE_PROJECTS=") {
			ruleEnv = append(ruleEnv, entry)
		}
	}
	if wants("isolated-projects") {
		verdict, summary := vspVerdictOK, fmt.Sprintf("fresh projects %s (root, child) and %s (grandchild); proven_sessions %v; scratch Dispatch runs with no DISPATCH_PARENT_STATUS_RULE_PROJECTS", p1, p2, projects)
		if len(ruleEnv) > 0 || projects[p1] != false || projects[p2] != false {
			verdict, summary = vspVerdictError, fmt.Sprintf("projects %v, rule environment %v: want both fresh projects listed with proven_sessions false and no rule", projects, ruleEnv)
		}
		ev.part("isolated-projects", verdict, summary, map[string]any{"projects": projects, "rule_environment": ruleEnv, "dispatch": c.dispatch})
	}

	rootArchitect := r.worker(claim.RoleArchitect)
	child := c.createIssue(p1, root, "A child the session's park reaches")
	tr.watch(child)
	r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	planned := "dispatch://" + root + "/artifact/plan-md#b-a"
	plan := ":::plan_task{#a role=\"implementer\" merges=\"false\"}\nMake the change the issue asks for.\n:::\n\n" +
		fmt.Sprintf(":::plan_task{#review role=\"reviewer\" needs=%[1]q attests=%[1]q}\nReview the change.\n:::\n\n", planned) +
		":::plan_task{#child role=\"tester\" merges=\"false\" issue=\"dispatch://" + child + "\"}\nDo the open child's work under its own issue.\n:::\n"
	if status, body := r.registerPlan(r.document("plan.md", plan), 1); status != http.StatusOK {
		ev.part("topology", vspVerdictError, fmt.Sprintf("register_plan of %s's task plan = %d %s", root, status, body), nil)
		t.FailNow()
	}
	r.person(http.MethodPost, "/api/v1/artifacts/"+r.specs[r.key]+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
	implementer := r.launched(vspTaskLaunch(t, r.rt, root, claim.RoleImplementer), root, claim.RoleImplementer, false)
	implementer.take()
	var binding struct {
		Parent *struct {
			Issue   string `json:"issue"`
			TaskKey string `json:"task_key"`
		} `json:"parent"`
	}
	r.person(http.MethodGet, "/api/v2/issues/"+child+"/workflow", nil, http.StatusOK, &binding)
	if binding.Parent == nil || binding.Parent.Issue != root || binding.Parent.TaskKey == "" {
		t.Logf("Dispatch's workflow of %s has parent %+v, want it bound to a task of %s's plan", child, binding.Parent, root)
	}
	childArchitect := r.workerOf(child, claim.RoleArchitect)
	grandchild := c.createIssue(p2, child, "An open grandchild in another project")
	tr.watch(grandchild)
	r.person(http.MethodPatch, "/api/v1/issues/"+grandchild, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	agents := []vspAgent{
		{Name: "root architect", Issue: root, Token: rootArchitect.token, Waits: true, Worker: rootArchitect},
		{Name: "root implementer", Issue: root, Token: implementer.token, Worker: implementer},
		{Name: "child architect", Issue: child, Token: childArchitect.token, Waits: true, Worker: childArchitect},
	}
	before := map[string]vspIssue{root: c.issue(root), child: c.issue(child), grandchild: c.issue(grandchild)}
	if wants("topology") {
		states := []map[string]any{}
		verdict := vspVerdictOK
		for _, agent := range agents {
			state := c.agentState(agent)
			states = append(states, state)
			if stops, releases := c.ends(agent.Token); stops+releases > 0 || len(c.launches(agent.Token)) == 0 {
				verdict = vspVerdictError
			}
		}
		if before[root].Status != "in_progress" || before[child].Status == "backlog" || before[grandchild].Status != "todo" {
			verdict = vspVerdictError
		}
		ev.part("topology", verdict, fmt.Sprintf("root %s (%s) and child %s (%s) in %s, open grandchild %s (%s) in %s; local agents: root architect waiting, root implementer in its turn, child architect waiting",
			root, before[root].Status, child, before[child].Status, p1, grandchild, before[grandchild].Status, p2),
			map[string]any{"issues": before, "agents": states, "child_binding": binding.Parent, "root_plan": plan, "dispatch_env": vspDispatchEnv,
				"daemon_records": map[string]vspStopRow{root: c.stopRow(root), child: c.stopRow(child)}})
	}

	signed := &provenSessionsRun{stepRecordsRig: r.stepRecordsRig, say: t.Logf}
	if wants("worker-label-removal") {
		vspWorkerLabelRemoval(c, ev, signed, root, implementer, agents)
	}
	var writer *vspWriter
	if wants("write-cutoff-connected") {
		writer = vspStartWriter(c, signed, r.newSession("writer"), c.createIssue(p1, "", "The independent writer's own issue"), implementer.token)
		vspWait(10*time.Second, func() bool { writes, _ := writer.snapshot(); return len(writes) >= 3 })
	}
	if wants("held-child-notice") {
		tr.hold(child)
	}
	session := r.newSession("parker")
	authority := vspAuthority(c, session, root, child, p1)
	var status int
	var answer []byte
	var expected int64
	var attempts []map[string]any
	var committed time.Time
	for range 5 {
		expected = c.issue(root).LastSeq
		status, answer = signed.provenAs(session, http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"status": "backlog", "expected_sequence": expected})
		committed = time.Now()
		attempts = append(attempts, map[string]any{"expected_sequence": expected, "status": status, "answer": answerNote(answer), "at": committed.UTC().Format(time.RFC3339Nano)})
		if status != http.StatusConflict {
			break
		}
	}
	parkEvents := c.events(root, expected)
	var park vspEvent
	for _, event := range parkEvents {
		if event.Seq == expected+1 {
			park = event
		}
	}
	fields := park.fields()
	_, statusRole := fields["status_role"]
	changed, _ := fields["changed"].([]any)
	after := c.issue(root)
	if wants("session-park") {
		verdict := vspVerdictOK
		if status != http.StatusOK || park.Type != "issue.updated" || fields["status"] != "backlog" || !slices.Contains(changed, any("status")) ||
			park.Actor.Kind != "session" || park.Actor.ID != session || !park.Actor.Proven || statusRole || after.Status != "backlog" || !authority.none {
			verdict = vspVerdictError
		}
		ev.part("session-park", verdict, fmt.Sprintf("PATCH /api/v1/issues/%s {status: backlog, expected_sequence: %d} with no actor, as the proven session %s holding no authority = %d; stored %s at sequence %d, actor %s %s proven %t, status_role present %t, committed %s; %s now %s",
			root, expected, session, status, park.Type, park.Seq, park.Actor.Kind, park.Actor.ID, park.Actor.Proven, statusRole, park.CreatedAt, root, after.Status),
			map[string]any{"attempts": attempts, "event": park, "authority": authority.read, "before": before[root], "after": after})
	}

	notices := map[string]vspEvent{}
	for _, key := range []string{child, grandchild} {
		for _, event := range c.events(key, before[key].LastSeq) {
			if event.Type == "issue.stopped" && event.fields()["by"] == root {
				notices[key] = event
			}
		}
	}
	if wants("descendant-notices") {
		verdict := vspVerdictOK
		lines := []string{}
		for _, key := range []string{child, grandchild} {
			notice, ok := notices[key]
			fields := notice.fields()
			bySeq, _ := fields["by_seq"].(float64)
			lines = append(lines, fmt.Sprintf("%s: issue.stopped at its own sequence %d by %v at %v cause %v, committed %s", key, notice.Seq, fields["by"], fields["by_seq"], fields["cause"], notice.CreatedAt))
			if !ok || int64(bySeq) != park.Seq || notice.Seq <= before[key].LastSeq || fields["cause"] != "backlog" {
				verdict = vspVerdictError
			}
		}
		ev.part("descendant-notices", verdict, fmt.Sprintf("the stop of %s at %d: %s", root, park.Seq, strings.Join(lines, "; ")),
			map[string]any{"notices": notices, "park_seq": park.Seq, "park_committed": park.CreatedAt})
	}

	if wants("held-child-notice") {
		vspHeldChildNotice(c, ev, root, child, park.Seq, committed, agents)
	}
	if writer != nil {
		vspWriteCutoff(c, ev, writer, committed)
	}
	if wants("agents-exit") {
		vspAgentsExit(c, ev, agents, committed)
	}
	if wants("retitle-parked-move") {
		vspRetitleParkedMove(c, ev, signed, session, root, child, grandchild)
	}
}

type vspAuthorityRead struct {
	none bool
	read map[string]any
}

func vspAuthority(c *vspCopy, session string, keys ...string) vspAuthorityRead {
	read := map[string]any{"session": session}
	none := true
	project := keys[len(keys)-1]
	for _, key := range keys[:len(keys)-1] {
		var set map[string]any
		err := c.r.personRead("/api/v2/issues/"+key+"/role-holder-session-set", &set)
		body, _ := json.Marshal(set)
		read["role_holders:"+key] = map[string]any{"error": fmt.Sprint(err), "set": set}
		if strings.Contains(string(body), session) {
			none = false
		}
	}
	var controller any
	err := c.r.personRead("/api/v2/projects/"+project+"/controller", &controller)
	body, _ := json.Marshal(controller)
	read["controller:"+project] = map[string]any{"error": fmt.Sprint(err), "binding": controller}
	if strings.Contains(string(body), session) {
		none = false
	}
	read["daemon_session"] = "the project's daemon session is its own, not " + session
	read["person"] = "the credential is the scratch broker's session token for " + session + ", with no person header"
	return vspAuthorityRead{none: none, read: read}
}

func vspProjectSettings(c *vspCopy, keys ...string) map[string]any {
	settings := map[string]any{}
	var listed struct {
		Items []struct {
			Key            string `json:"key"`
			ProvenSessions bool   `json:"proven_sessions"`
		} `json:"items"`
	}
	if err := c.r.personRead("/api/v2/projects?limit=200", &listed); err != nil || len(listed.Items) == 0 {
		var plain []struct {
			Key            string `json:"key"`
			ProvenSessions bool   `json:"proven_sessions"`
		}
		if err := c.r.personRead("/api/v1/projects", &plain); err == nil {
			listed.Items = plain
		}
	}
	for _, project := range listed.Items {
		if slices.Contains(keys, project.Key) {
			settings[project.Key] = project.ProvenSessions
		}
	}
	for _, key := range keys {
		if _, ok := settings[key]; !ok {
			settings[key] = "not listed"
		}
	}
	return settings
}

func vspHeldChildNotice(c *vspCopy, ev *vspEvidence, root, child string, parkSeq int64, committed time.Time, agents []vspAgent) {
	t, tr := c.t, c.tr
	evidence := map[string]any{"root": root, "child": child, "park_seq": parkSeq, "committed_at": committed.UTC().Format(time.RFC3339Nano)}
	markerAfter, marked := vspWait(60*time.Second, func() bool { return c.stopRow(root).StoppedBy != "" })
	evidence["root_marker"], evidence["root_marker_after"] = c.stopRow(root), markerAfter.String()
	arrivedAfter, arrived := vspWait(30*time.Second, func() bool { return len(tr.arrivals(child)) > 0 })
	evidence["notice_arrived"], evidence["notice_arrived_after"], evidence["notice_arrivals"] = arrived, arrivedAfter.String(), tr.arrivals(child)
	var childArchitect vspAgent
	for _, agent := range agents {
		if agent.Issue == child {
			childArchitect = agent
		}
	}
	released := func(agent vspAgent) bool {
		stops, releases := c.ends(agent.Token)
		return stops+releases > 0
	}
	heldAll := func() bool {
		if c.stopRow(child).StoppedBy != root {
			return false
		}
		for _, agent := range agents {
			if !released(agent) {
				return false
			}
		}
		return true
	}
	window := 20 * time.Second
	heldAfter, held := vspWait(window, heldAll)
	if !held {
		heldAfter = window
	}
	childRow := c.stopRow(child)
	childState := c.agentState(childArchitect)
	agentStates := []map[string]any{}
	for _, agent := range agents {
		agentStates = append(agentStates, c.agentState(agent))
	}
	noticeApplied, appliedEarly := tr.found(func(e vspTraceEntry) bool {
		return e.Kind == "applied" && e.Issue == child && strings.HasSuffix(e.Fact, "StopReached")
	})
	childTrace := []vspTraceEntry{}
	for _, entry := range tr.snapshot() {
		if entry.Issue == child {
			childTrace = append(childTrace, entry)
		}
	}
	evidence["during_hold"] = map[string]any{"observed_for": heldAfter.String(), "child_record": childRow, "agents": agentStates, "child_trace": childTrace,
		"notice_applied_before_release": appliedEarly, "notice_applied_entry": noticeApplied}
	survived := childRow.StoppedBy == "" && !released(childArchitect) && childRow.Phase != string(phase.Done)

	beforeRelease := c.stopRow(child)
	stopsBefore, releasesBefore := c.ends(childArchitect.Token)
	launchesBefore := len(c.launches(childArchitect.Token))
	tr.releaseHold(child)
	appliedAfter, applied := vspWait(60*time.Second, func() bool {
		_, ok := tr.found(func(e vspTraceEntry) bool {
			return e.Kind == "applied" && e.Issue == child && strings.HasSuffix(e.Fact, "StopReached")
		})
		return ok
	})
	time.Sleep(3 * time.Second)
	afterRelease := c.stopRow(child)
	stopsAfter, releasesAfter := c.ends(childArchitect.Token)
	evidence["after_release"] = map[string]any{"notice_applied": applied, "applied_after": appliedAfter.String(), "child_record": afterRelease,
		"child_architect": c.agentState(childArchitect), "stops_before": stopsBefore, "releases_before": releasesBefore,
		"stops_after": stopsAfter, "releases_after": releasesAfter, "launches_before": launchesBefore, "launches_after": len(c.launches(childArchitect.Token))}
	evidence["stop_tables"] = c.stopTables([]string{root, child})
	_ = childState

	switch {
	case !marked:
		ev.part("held-child-notice", vspVerdictError, fmt.Sprintf("the daemon recorded no stop marker on %s within 60s of the session's park at %d", root, parkSeq), evidence)
	case appliedEarly:
		ev.part("held-child-notice", vspVerdictInconclusive, fmt.Sprintf("the child notice of %s was applied before the hold was opened: the hold did not hold", child), evidence)
	case held:
		verdict := vspVerdictOK
		note := "one stop"
		if afterRelease.StoppedBy != beforeRelease.StoppedBy || afterRelease.StopActor != beforeRelease.StopActor || len(c.launches(childArchitect.Token)) != launchesBefore || !applied {
			verdict, note = vspVerdictFault, "the released notice changed the stop or relaunched the child"
		}
		ev.part("held-child-notice", verdict, fmt.Sprintf("with %s's notice held (arrived %t), the source walk of %s's park marked %s stopped by %s (%s) and the launcher ended the root architect, root implementer and child architect within %s of the root marker; the released notice applied %t: %s",
			child, arrived, root, child, childRow.StoppedBy, childRow.StopActor, heldAfter.Round(time.Millisecond), applied, note), evidence)
	case survived && arrived:
		ev.part("held-child-notice", vspVerdictFault, fmt.Sprintf("marker with a surviving descendant: %s is stopped by %s (%s) while its open child %s, whose notice was held for %s, is stopped by %q, phase %s, and its architect %s has no stop or release; no independent release reached it",
			root, c.stopRow(root).StoppedBy, c.stopRow(root).StopActor, child, heldAfter.Round(time.Millisecond), childRow.StoppedBy, childRow.Phase, childArchitect.Token), evidence)
	case survived:
		ev.part("held-child-notice", vspVerdictInconclusive, fmt.Sprintf("%s survived, but its notice never reached the hold within 30s, so the hold proves nothing", child), evidence)
	default:
		ev.part("held-child-notice", vspVerdictInconclusive, fmt.Sprintf("another release reached %s while its notice was held: stopped by %q (%s), phase %s, architect stops+releases %d; the trace names it",
			child, childRow.StoppedBy, childRow.StopActor, childRow.Phase, stopsBefore+releasesBefore), evidence)
	}
	if t.Failed() {
		t.Logf("held-child-notice evidence: %+v", evidence["during_hold"])
	}
}
