package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type upgradeFacts struct {
	Project, Issue, Title, Role, Token, Session string
	Artifact                                    string
	Number                                      int
	Tokens                                      []string
	Live                                        []liveWorker
	State, Attempt                              string
	Generation                                  uint64
	Process                                     bool
	Old                                         upgradeMessage
}

type upgradeMessage struct {
	ID, Text, Where                                  string
	Delivered, Confirmed, Prompted, ReachedOldWorker bool
}

type liveWorker struct {
	Token, Role, Tree, Session, Secret, BootToken, Model, SetModel string
	Open                                                           []string
	Counts                                                         map[string]uint64
	Read, OutsideForm                                              uint64
	Overflowed                                                     bool
}

func TestUpgradeLeave(t *testing.T) {
	for _, row := range []struct {
		name  string
		role  claim.Role
		early bool
		busy  bool
	}{{"builtin", claim.RoleTester, false, false}, {"role", planProber, false, false}, {"early", claim.RoleTester, true, false},
		{"busy", claim.RoleTester, false, true}, {"busyrole", planProber, false, true}} {
		t.Run(row.name, func(t *testing.T) { leaveForTheUpgrade(t, row.name, row.role, row.early, row.busy) })
	}
}

func leaveForTheUpgrade(t *testing.T, name string, role claim.Role, early, busy bool) {
	ctx := context.Background()
	left := filepath.Join(os.Getenv("UPGRADE_OUT"), name+".json")
	if err := os.Remove(left); err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	proof := newLiveProofOn(t, workflowNATS(t))
	proof.cfg.Models = []string{planProberModel}
	r := &planRolesRig{ownerStepsRig: newOwnerStepsRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{binary: os.Getenv("UPGRADE_DISPATCH")}), 1, config.Project{})}
	plan, next := deploymentPlanOf("implementer", "tester"), phase.Testing
	if role == planProber {
		plan, next = planWithProber(planProberModel, true), phase.Step
	}
	artifact := r.document("plan.md", plan)
	if status, body := r.registerPlan(artifact, 1); status != 200 {
		t.Fatalf("register_plan = %d %s", status, body)
	}
	if first := r.firstStep(); first != phase.Implementing {
		t.Fatalf("first step %s", first)
	}
	fails := api.HandoffCompleteRequest{Summary: "a probe fails", Commit: stepRecordsHead, Verdict: "fail"}
	word := ""
	if role == claim.RoleTester {
		word = "test"
	}
	r.runStep("implementer", answerPass, next)
	var c *stepClaimant
	if busy {
		c = r.worker(role)
		c.take()
		if word != "" {
			fails.Report = handoffReport(r.key, c.session, word)
		}
		if status, body := r.complete(c, fails); status != 200 {
			t.Fatalf("the completion in a turn that goes on = %d %s", status, body)
		}
		r.waitPhaseOf(r.key, phase.Implementing)
	} else {
		r.work(role, word, fails, phase.Implementing)
		c = r.worker(role)
	}
	time.Sleep(time.Second)
	before := r.d.claim(c.token)
	fmt.Printf("OLD %s %s after its first run: state %s generation %d session %s\n", name, c.token, before.State, before.Generation, before.Session)
	lose := func() {
		r.holdResumes(0)
		r.rt.ScriptProbeOf(c.token, fake.ProbeResult{Kind: runtime.Gone})
		c.exited.Store(true)
		c.closeConn()
	}
	stands := func(what string, want func(waiting int, launching bool) bool) {
		var waiting int
		var launching bool
		reached := testwait.Holds(45*time.Second, 50*time.Millisecond, func() bool {
			if err := r.st.Pool().QueryRow(ctx, `select (select count(*) from pending_task_deliveries where claim_token = $1 and confirmed_at is null),
				(select state = 'launching' and locator is null from claims where token = $1)`, string(c.token)).Scan(&waiting, &launching); err != nil {
				t.Fatal(err)
			}
			return want(waiting, launching)
		})
		held := r.d.claim(c.token)
		fmt.Printf("OLD %s %s: reached %t; %d unconfirmed messages on the claim, launching with no process %t; state %s generation %d process %t\n",
			name, what, reached, waiting, launching, held.State, held.Generation, held.Locator != nil)
		if !reached {
			t.Fatalf("the old daemon never stood with %s", what)
		}
	}
	received := ""
	switch {
	case busy:
		r.runStep("implementer", answerPass, next)
		stands("one unconfirmed message beside a worker in its turn", func(waiting int, launching bool) bool { return waiting == 1 && !launching })
		if testwait.Holds(4*time.Second, 50*time.Millisecond, func() bool { return len(c.prompts) > 0 }) {
			t.Fatalf("the old daemon delivered a message to %s in the turn that goes on", c.token)
		}
		if held := r.d.claim(c.token); held.State != string(supervise.StateWorking) || held.Locator == nil {
			t.Fatalf("the old worker %s is %s with a process %t, want working with a process", c.token, held.State, held.Locator != nil)
		}
	case early:
		lose()
		stands("a launch with no process", func(_ int, launching bool) bool { return launching })
		r.runStep("implementer", answerPass, next)
		time.Sleep(3 * time.Second)
		stands("a launch with no process and no message on the claim", func(waiting int, launching bool) bool { return waiting == 0 && launching })
	default:
		r.runStep("implementer", answerPass, next)
		prompt := c.receive()
		received = prompt.DeliveryID
		fmt.Printf("OLD %s the old worker received the second message as %s and never confirmed it: %.160q\n", name, prompt.DeliveryID, prompt.Message)
		lose()
		stands("a launch with no process and one unconfirmed message", func(waiting int, launching bool) bool { return waiting == 1 && launching })
	}
	var live []*stepClaimant
	for _, token := range slices.Sorted(maps.Keys(r.claims)) {
		worker := r.claims[token]
		if held := r.d.claim(token); (held.Locator != nil) == worker.exited.Load() {
			t.Fatalf("%s is %s: the old daemon holds a process %t, and its stand-in ended %t", token, held.State, held.Locator != nil, worker.exited.Load())
		}
		if worker.exited.Load() {
			continue
		}
		live = append(live, worker)
		if busy && worker == c {
			continue
		}
		if !testwait.Holds(20*time.Second, 50*time.Millisecond, func() bool {
			worker.mu.Lock()
			open := worker.inTurn || len(worker.open) > 0 || worker.aloneTurns.open() != nil
			worker.mu.Unlock()
			return !open && r.d.claim(token).State == string(supervise.StateIdle)
		}) {
			t.Fatalf("the live worker %s is %s, want idle with no open turn", token, r.d.claim(token).State)
		}
	}
	r.d.stop()
	facts := upgradeFacts{Project: r.cfg.Project, Issue: r.key, Title: r.title(), Role: string(role), Token: string(c.token), Session: c.session, Number: r.number, Artifact: artifact}
	for _, worker := range live {
		worker.mu.Lock()
		facts.Live = append(facts.Live, liveWorker{Token: string(worker.token), Role: string(worker.role), Tree: worker.tree, Session: worker.session,
			Secret: worker.secret, BootToken: worker.bootToken, Model: worker.model, SetModel: worker.setModel, Open: slices.Clone(worker.open), Counts: maps.Clone(worker.counts),
			Read: worker.read, OutsideForm: worker.outsideForm, Overflowed: worker.overflowed})
		worker.mu.Unlock()
		fmt.Printf("OLD %s live worker %s in %s: %d open prompts, model totals read %d times\n", name, worker.token, worker.session, len(worker.open), worker.read)
	}
	texts := func(query string, args ...any) []string {
		rows, err := r.st.Pool().Query(ctx, query, args...)
		if err != nil {
			t.Fatalf("run %q: %v", query, err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read %q: %v", query, err)
		}
		return lines
	}
	for _, query := range []string{
		`select 'claim ' || (jsonb_strip_nulls(to_jsonb(c)))::text from claims c order by token`,
		`select 'pending ' || (jsonb_strip_nulls(to_jsonb(d)))::text from pending_task_deliveries d`,
		`select 'start ' || (jsonb_strip_nulls(to_jsonb(s)))::text from step_starts s order by started_at`,
		`select 'outbox ' || id || ' ' || kind || ' ' || payload::text from outbox order by id`,
		`select 'schema ' || count(*)::text || ' ' || max(version)::text from schema_version`,
		`select 'fields run ' || jsonb_build_object('id', record->>'id', 'record type', record->>'type', 'record role', record->>'role', 'record generation', record->>'generation', 'record has a session', record ? 'session', 'record keys', (select jsonb_agg(k order by k) from jsonb_object_keys(record) k), 'role', role, 'claim', claim, 'issue generation', generation, 'entry', entry, 'starts', starts, 'run', run, 'plan version', plan_version, 'plan artifact set', plan_artifact <> '', 'started', started_at)::text from step_starts where kind = 'step' order by started_at`,
		`select 'fields message ' || jsonb_build_object('delivery', to_jsonb(d)->'delivery_id', 'claim', to_jsonb(d)->'claim', 'entry', to_jsonb(d)->'entry', 'generation', to_jsonb(d)->'generation', 'prompted', to_jsonb(d)->'prompted', 'marked by set', coalesce(to_jsonb(d)->>'marked_by', '') <> '', 'shim record set', to_jsonb(d)->'shim_record' is not null and to_jsonb(d)->'shim_record' <> 'null'::jsonb)::text from pending_task_deliveries d`,
		`select 'fields plan ' || jsonb_build_object('version', version, 'generation', generation, 'source', source)::text from issue_plans order by version`,
		`select 'fields planrole ' || jsonb_build_object('role', role, 'type', type, 'model', model, 'plan version', plan_version, 'generation', generation)::text from plan_roles order by role`,
		`select 'fields planstep ' || jsonb_build_object('role', role, 'type', type, 'position', position, 'generation', generation, 'task', task)::text from plan_steps order by position`,
		`select 'fields claim ' || jsonb_build_object('claim', token, 'state', state, 'session', to_jsonb(c)->'session', 'generation', to_jsonb(c)->'generation', 'serving generation', to_jsonb(c)->'serving_generation', 'served entry', to_jsonb(c)->'served_entry', 'given entry', to_jsonb(c)->'given_entry', 'session run role', to_jsonb(c)->'session_run'->'role', 'session run type', to_jsonb(c)->'session_run'->'type', 'session run model', to_jsonb(c)->'session_run'->'workerModel')::text from claims c order by token`,
	} {
		for _, line := range texts(query) {
			fmt.Printf("OLD %s ROW %.1800s\n", name, line)
		}
	}
	facts.Tokens = texts(`select token from claims order by token`)
	processes, served := texts(`select token from claims where locator is not null`), make([]string, 0, len(facts.Live))
	for _, worker := range facts.Live {
		served = append(served, worker.Token)
	}
	slices.Sort(processes)
	if !slices.Equal(processes, served) {
		t.Fatalf("the old daemon left processes for %q, and the saved live workers are %q", processes, served)
	}
	if err := r.st.Pool().QueryRow(ctx, `select state, generation, locator is not null from claims where token = $1 and session = $2`, facts.Token, facts.Session).
		Scan(&facts.State, &facts.Generation, &facts.Process); err != nil {
		t.Fatalf("read the claim %s in %s as the old daemon left it: %v", facts.Token, facts.Session, err)
	}
	if want := map[bool]string{true: string(supervise.StateWorking), false: string(supervise.StateLaunching)}[busy]; facts.State != want || facts.Process != busy {
		t.Fatalf("the old daemon left %s %s with a process %t, want %s with a process %t", facts.Token, facts.State, facts.Process, want, busy)
	}
	attempts := texts(`select coalesce(record->>'id', '') from step_starts where issue = $1 and role = $2 and run = 'open'`, facts.Issue, facts.Role)
	if len(attempts) != 1 || attempts[0] == "" {
		t.Fatalf("the old daemon left the open runs %q of %s, want one with an ID", attempts, facts.Role)
	}
	facts.Attempt = attempts[0]
	message := &facts.Old
	if early {
		message.Where = "outbox"
		kept := texts(`select 'outbox:' || id || ' ' || (payload->>'task') from outbox where kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = $1`, facts.Role)
		if len(kept) != 1 {
			t.Fatalf("the outbox holds %d starts of %s, want one", len(kept), facts.Role)
		}
		message.ID, message.Text, _ = strings.Cut(kept[0], " ")
		if waiting := texts(`select delivery_id from pending_task_deliveries where claim_token = $1`, facts.Token); len(waiting) != 0 {
			t.Fatalf("the claim %s holds the messages %q, want none before its task came", facts.Token, waiting)
		}
	} else {
		message.Where = "pending"
		if err := r.st.Pool().QueryRow(ctx, `select delivery_id, task, delivered_at is not null, confirmed_at is not null, prompted from pending_task_deliveries where claim_token = $1`, facts.Token).
			Scan(&message.ID, &message.Text, &message.Delivered, &message.Confirmed, &message.Prompted); err != nil {
			t.Fatalf("read the message the old daemon left on %s: %v", facts.Token, err)
		}
		message.ReachedOldWorker = received != "" && received == message.ID
	}
	switch {
	case message.ID == "" || !strings.Contains(message.Text, deploymentTaskText) || message.Confirmed:
		t.Fatalf("the old message is %q, confirmed %t, with the text %.200q, want an unconfirmed one with the task's text", message.ID, message.Confirmed, message.Text)
	case busy && (message.Delivered || message.Prompted || len(c.prompts) != 0 || len(c.open) != 1):
		t.Fatalf("the busy worker's message is delivered %t, prompted %t, %d prompts reached it, and it holds %d open prompts, want an unsent message beside the one open prompt of its turn",
			message.Delivered, message.Prompted, len(c.prompts), len(c.open))
	case !busy && !early && !message.ReachedOldWorker:
		t.Fatalf("the old worker received %q, and the claim holds %q, want the same message", received, message.ID)
	}
	fmt.Printf("OLD %s MESSAGE %s in %s for attempt %s: delivered %t, confirmed %t, prompted %t, received by the old worker %t\n",
		name, message.ID, message.Where, facts.Attempt, message.Delivered, message.Confirmed, message.Prompted, message.ReachedOldWorker)
	r.dispatch.stop()
	r.st.Close()
	keepDatabase(t, r.cfg.PostgresDSN, "upg_"+name+"_daemon")
	keepDatabase(t, r.dispatch.database, "upg_"+name+"_dispatch")
	text, err := json.Marshal(facts)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(left, text, 0o644); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("OLD %s LEFT %s\n", name, text)
}

func keepDatabase(t *testing.T, dsn, as string) {
	ctx := context.Background()
	from, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.Connect(ctx, os.Getenv("LEGION_TEST_PG_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	for _, statement := range []string{
		`select pg_terminate_backend(pid) from pg_stat_activity where datname = '` + from.Database + `' and pid <> pg_backend_pid()`,
		`drop database if exists ` + as + ` with (force)`,
		`create database ` + as + ` template "` + from.Database + `"`,
	} {
		if _, err := admin.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}
