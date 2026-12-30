#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
T=TestTheDaemonStopsItsTaskConfirmationBeforeClosingItsStore; W=$(mktemp -d); 
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
for i in 0 1 2 3; do mkdir -p $W/js$i; $W/nats-server -js -a 127.0.0.1 -p $((4300+i)) -m $((8300+i)) -sd $W/js$i > $W/js$i.log 2>&1 & done
cd packages/daemon/internal/daemon
cp owner_steps_rig_test.go $W/real.go; cp boot_relaunch.go $W/keep.go; cp workflow_supervision.go $W/keepw.go
R=owner_steps_rig_test.go
cat > $W/word.go <<'WORDRIG'
package daemon

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

type ownerStepsRig struct {
	*stepRecordsRig
	specs     map[string]string
	roleFiles map[claim.Role]func() string
}

type stepAnswer string

const (
	answerPass stepAnswer = "pass"
	answerFail stepAnswer = "fail"
)

func newOwnerStepsRig(t *testing.T, proof liveProof, dispatch *scratchDispatch, issues int, project config.Project, configure ...func(*ownerStepsRig)) *ownerStepsRig {
	t.Helper()
	r := seededOwnerStepsRig(t, proof, dispatch, issues, project, newStepRecordsGitHub(t))
	for _, setup := range configure {
		setup(r)
	}
	r.boot()
	r.registerArchitects()
	return r
}

func seededOwnerStepsRig(t *testing.T, proof liveProof, dispatch *scratchDispatch, issues int, project config.Project, github *stepRecordsGitHub) *ownerStepsRig {
	t.Helper()
	proof.cfg.Project = "OS" + randomSuffix(t)[:6]
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: project}
	proof.cfg.AdmissionCap = 8
	var err error
	if proof.project, err = claim.ProjectToken(proof.cfg.Project); err != nil {
		t.Fatal(err)
	}
	number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	r := &ownerStepsRig{stepRecordsRig: &stepRecordsRig{liveProof: proof, dispatch: dispatch, github: github,
		claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16)}, specs: map[string]string{}}
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.cfg.DispatchURL = r.dispatch.base
	r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Owner steps"}, http.StatusCreated, nil)
	r.person(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": liveRepo}, http.StatusOK, nil)
	for place := range issues {
		var spec struct {
			createdIssue
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}
		r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": ownerStepsTitle(t, place),
			"spec": "The issue's change, as its owner states it.\n"}, http.StatusCreated, &spec)
		if spec.PrimaryArtifactID == "" {
			t.Fatalf("Dispatch created %s with no primary document", spec.Key)
		}
		created := spec.createdIssue
		r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, &created)
		r.specs[created.Key] = spec.PrimaryArtifactID
		r.issues = append(r.issues, walkIssue{key: created.Key, title: ownerStepsTitle(t, place), number: int(number) + 1 + place})
		r.on(created.Key)
		r.seedAdmitted(created.Rank, created.LastSeq)
	}
	return r
}

var ownerStepsTitles = []string{"Sixth ticket completes with its report", "Seventh entry idles until CI settles", "Eighth change retests a moved head"}

func ownerStepsTitle(t *testing.T, place int) string {
	t.Helper()
	if place < len(walkTitles) {
		return walkTitles[place]
	}
	if beyond := place - len(walkTitles); beyond < len(ownerStepsTitles) {
		return ownerStepsTitles[beyond]
	}
	t.Fatalf("the rig has no title for the issue at place %d: walkTitles holds %d and ownerStepsTitles %d", place, len(walkTitles), len(ownerStepsTitles))
	return ""
}

func (r *ownerStepsRig) registerArchitects() {
	r.t.Helper()
	for _, issue := range r.issues {
		r.on(issue.key)
		r.worker(claim.RoleArchitect)
	}
	r.on(r.issues[0].key)
}

func (r *ownerStepsRig) seedAdmitted(rank string, seq int64) {
	t := r.t
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, r.records, record.Issue{
			Key: r.key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: r.key, Project: r.cfg.Project,
			Title: r.title(), Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
			Rank: rank, LastDispatchSeq: seq, HandedOver: true,
		}); err != nil {
			return err
		}
		// Admission writes an admitted issue's slot with it, and checkArchitectProcessStart starts the first
		// architect of a natively admitted issue only while the issue holds that slot.
		_, err := tx.Exec(ctx, `insert into slots (issue, index, admitted_at)
			select $1, coalesce(max(index), -1) + 1, now() from slots`, r.key)
		return err
	}); err != nil {
		t.Fatalf("seed %s: %v", r.key, err)
	}
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, r.key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", r.key, err)
	}
	architect := r.token(claim.RoleArchitect)
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: architect, Project: r.project, Tree: r.key, Issue: r.key, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateQueued, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
	}); err != nil {
		t.Fatalf("record the architect's unfinished launch on %s: %v", r.key, err)
	}
	writePrompt(t, r.cfg, architect)
}

func (r *ownerStepsRig) title() string {
	for _, issue := range r.issues {
		if issue.key == r.key {
			return issue.title
		}
	}
	return ""
}

func planOf(steps ...string) string {
	return ":::plan_task{#a steps=\"" + strings.Join(steps, " ") + "\"}\nMake the change the issue asks for.\n:::\n"
}

func (r *ownerStepsRig) document(name, markdown string) string {
	r.t.Helper()
	return r.documentOf(r.key, name, markdown)
}

func (r *ownerStepsRig) documentOf(issue, name, markdown string) string {
	r.t.Helper()
	var created struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	r.person(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": name, "content": markdown}, http.StatusCreated, &created)
	if created.Artifact.ID == "" {
		r.t.Fatalf("Dispatch answered the upload of %s on %s with no artifact id", name, issue)
	}
	return created.Artifact.ID
}

func (r *ownerStepsRig) registerPlan(artifact string, version int) (int, string) {
	r.t.Helper()
	return r.registerPlanOf(r.key, artifact, version)
}

func (r *ownerStepsRig) registerPlanOf(issue, artifact string, version int) (int, string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: r.worker(claim.RoleArchitect).grant(), Issue: issue, ArtifactID: artifact, Version: version}, false)
	return status, string(body)
}

func (r *ownerStepsRig) givePlan(steps ...string) string {
	r.t.Helper()
	artifact := r.document("plan.md", planOf(steps...))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		r.t.Fatalf("register_plan of %s's plan %q = %d %s, want 200", r.key, strings.Join(steps, " "), status, body)
	}
	return artifact
}

func (r *ownerStepsRig) openGate(first phase.Phase) {
	r.t.Helper()
	if got := r.firstStep(); got != first {
		r.t.Fatalf("%s's gate opened and its first step is %s, want %s", r.key, got, first)
	}
}

func (r *ownerStepsRig) firstStep() phase.Phase {
	r.t.Helper()
	spec := r.specs[r.key]
	r.person(http.MethodPost, "/api/v1/artifacts/"+spec+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
	status, body := r.d.request(http.MethodPost, "/legion/v1/gates/register", map[string]any{
		"grantId": r.worker(claim.RoleArchitect).grant(), "issue": r.key, "artifactId": spec, "version": 1}, false)
	if status != http.StatusOK {
		r.t.Fatalf("register_gate of %s = %d %s, want 200", r.key, status, body)
	}
	var stands string
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, r.key+" to leave admitted once its gate opened", r.d.stateMeets(func(s api.State) bool {
		stands = string(s.Issues[r.key].Phase)
		return stands != "" && stands != string(phase.Admitted)
	}))
	return phase.Phase(stands)
}

func stepPhase(t *testing.T, step string) phase.Phase {
	t.Helper()
	switch step {
	case "planner":
		return phase.Planning
	case "implementer":
		return phase.Implementing
	case "tester":
		return phase.Testing
	case "reviewer":
		return phase.Reviewing
	case "acceptance:owner":
		return phase.Accepting
	}
	t.Fatalf("the step %q runs as no phase of this release", step)
	return ""
}

func (r *ownerStepsRig) launchesOfRole(role claim.Role) []string {
	token := r.token(role)
	var methods []string
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			methods = append(methods, call.Method)
		}
	}
	return methods
}

func (r *ownerStepsRig) stepStarts() []string {
	r.t.Helper()
	return r.stepStartsOf(r.key)
}

func (r *ownerStepsRig) stepStartsOf(key string) []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select task, kind, place, starts, run from retained_runs where issue = $1
		order by task, kind, place, starts`, key)
	if err != nil {
		r.t.Fatalf("read the step starts of %s: %v", key, err)
	}
	defer rows.Close()
	var all []string
	for rows.Next() {
		var task, kind, run string
		var place int
		var starts int64
		if err := rows.Scan(&task, &kind, &place, &starts, &run); err != nil {
			r.t.Fatal(err)
		}
		all = append(all, fmt.Sprintf("%s %s %d starts %d run %s", task, kind, place, starts, run))
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return all
}

func (r *ownerStepsRig) stepStartsOfGeneration(key string, generation uint64) []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select task, kind, place, starts, run from retained_runs
		where issue = $1 and generation = $2 order by task, kind, place, starts`, key, generation)
	if err != nil {
		r.t.Fatalf("read the step starts of %s at generation %d: %v", key, generation, err)
	}
	defer rows.Close()
	var all []string
	for rows.Next() {
		var task, kind, run string
		var place int
		var starts int64
		if err := rows.Scan(&task, &kind, &place, &starts, &run); err != nil {
			r.t.Fatal(err)
		}
		all = append(all, fmt.Sprintf("%s %s %d starts %d run %s", task, kind, place, starts, run))
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return all
}

func (r *ownerStepsRig) deletePlanRows() {
	r.t.Helper()
	for _, table := range []string{"retained_task_roles", "plan_tasks", "issue_plans"} {
		r.exec("delete from "+table+" where issue = $1", r.key)
	}
}

func (r *ownerStepsRig) planRows() int {
	r.t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(context.Background(), `select (select count(*) from retained_roles where issue = $1)
		+ (select count(*) from plan_tasks where issue = $1) + (select count(*) from issue_plans where issue = $1)`, r.key).Scan(&count); err != nil {
		r.t.Fatalf("count the plan rows of %s: %v", r.key, err)
	}
	return count
}
WORDRIG
sed "s/State: supervise.StateQueued,/State: supervise.StateLaunching,/" $W/word.go > $W/base.go; grep -c StateLaunching $W/base.go
force() { python3 - <<'P'
import re
p='boot_relaunch.go'; s=open(p).read()
m=re.search(r'func \(s \*supervision\) releaseUnfinishedClaim\([^\n]*\{\n',s); assert m
s=s[:m.end()]+'\ttime.Sleep(700 * time.Millisecond)\n'+s[m.end():]
if '\t"time"\n' not in s: s=s.replace('import (\n','import (\n\t"time"\n',1)
open(p,'w').write(s)
P
}
mk() { cp $W/$1.go $R; go test -c -o $W/$2 . || { echo "NOBUILD $2"; exit 9; }; }
go vet . ; echo "vet $?"
mk real real; mk word word; mk base base
force; mk real real-forced; mk word word-forced; mk base base-forced; cp $W/keep.go boot_relaunch.go
python3 - <<'P'
p='boot_relaunch.go'; s=open(p).read(); a='\t\t\tdefer launching.Done()\n'; assert s.count(a)==1
s=s.replace(a,a+'\t\t\ttime.Sleep(700 * time.Millisecond)\n')
if '\t"time"\n' not in s: s=s.replace('import (\n','import (\n\t"time"\n',1)
open(p,'w').write(s)
P
mk real real-window; cp $W/keep.go boot_relaunch.go
python3 - <<'P'
p='workflow_supervision.go'; s=open(p).read(); a='context.WithTimeout(pg.Worker(ctx, pg.ClassSupervise), readyReleaseTimeout)\n\tdefer cancel()\n\tfact := intake.TaskConfirmed{'
assert s.count(a)==1; open(p,'w').write(s.replace(a,a.replace('pg.Worker(ctx,','pg.Worker(context.WithoutCancel(ctx),')))
P
mk real real-planted; mk word word-planted; cp $W/keepw.go workflow_supervision.go; cp $W/real.go $R; echo "== built"
one() { i=${SLOT:-0}; export LEGION_TEST_NATS_URL=nats://127.0.0.1:$((4300+i)) LEGION_TEST_NATS_MONITOR_URL=http://127.0.0.1:$((8300+i)); timeout 420 $W/$1 -test.run "^$2\$" -test.timeout 400s -test.v > $W/o.$1.$2.$3 2>&1; r=$?; echo "RF $1 $2 try $3 exit $r $(grep -aoE 'took [0-9]+ tasks to work alone' $W/o.$1.$2.$3 | head -1)"; [ $r = 0 ] || grep -aE '^\s+[a-z_]+_test\.go:[0-9]+: ' $W/o.$1.$2.$3 | grep -avE 'answered|the prompts|daemon.s log|rig saw' | head -3 | cut -c1-330 | sed "s/^/   WHY $1 /"; }
export -f one; export W T
X() { xargs --process-slot-var=SLOT -P 4 -L1 bash -c 'one $0 $1 $2'; }
echo "== trial"; one real $T trial; grep -aE "no NATS server|unset" $W/o.real.$T.trial && { echo "SETUP WRONG"; exit 8; }
echo "== forced"; { for n in 1 2 3; do echo "real-forced $T $n"; echo "word-forced $T $n"; done; echo "base-forced $T 1"; echo "base-forced $T 2"; } | X
echo "== a pass inside the window"; for n in 1 2 3 4; do echo "real-window $T $n"; done | X
echo "== planted"; for n in 1 2; do echo "real-planted $T $n"; echo "word-planted $T $n"; done | X
echo "== free"; { for n in $(seq 12); do echo "real $T $n"; done; for n in 1 2 3 4; do echo "word $T $n"; done; } | X
echo "== the rig's other tests"; L=$(grep -lE 'seededOwnerStepsRig\(|newOwnerStepsRig[A-Za-z]*\(|newTypedPlanRig\(|newTasksRig[A-Za-z]*\(' *_test.go | xargs grep -hoE '^func (Test[A-Za-z0-9_]+)' | sed 's/func //' | grep -v "^$T$" | sort -u); echo "$L" | wc -l
for t in $L; do for b in base word real; do echo "$b $t 1"; done; done | X
echo "== end"
