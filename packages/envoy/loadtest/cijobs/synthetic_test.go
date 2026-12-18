package cijobs

import (
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

var updateSynthetic = flag.Bool("update", false, "rewrite testdata/synthetic-collection from the collector's own run over the synthetic world")

// The synthetic world: one installation of four repositories, whose records exercise every
// counting rule. Times are in the window 2026-12-01T00:00Z to 2026-12-08T00:00Z.
type synthJob struct {
	id, attempt                 int64
	created, started, completed string
	conclusion                  string
}
type synthRun struct {
	id, attempt               int64
	created, started, updated string
	status, sha               string
	jobs                      []synthJob
	attempts                  map[int]synthAttempt
	approvals                 []string
	// conclusion, when set, is the run record's; the record has no conclusion field otherwise.
	conclusion string
}
type synthAttempt struct{ started, updated, status string }
type synthRepo struct {
	name         string
	environments map[string]string
	runs         []synthRun
	deployments  map[string][]map[string]any
	statuses     map[string][]map[string]any
	refuse       string
	heads        []string
	checks       map[string][]map[string]any
	// jobsGone answers a run's jobs read 404; runGone also answers the run's own read 404.
	jobsGone, runGone map[int64]bool
	unreadable        bool
}

const synthInstallation = "0000000042"

func synthWorld() []synthRepo {
	t := func(s string) string { return s }
	return []synthRepo{{
		name:         "owner-a/repo-0001",
		environments: map[string]string{"environment-review": "required_reviewers", "environment-branch": "branch_policy"},
		runs: []synthRun{
			{id: 101, attempt: 2, created: t("2026-12-02T10:00:00Z"), started: t("2026-12-02T11:00:00Z"), updated: t("2026-12-02T12:00:00Z"), status: "completed", sha: "sha-101",
				jobs: []synthJob{
					{1001, 1, "2026-12-02T10:00:10Z", "2026-12-02T10:01:00Z", "2026-12-02T10:20:00Z", "success"},
					{1002, 1, "2026-12-02T10:00:10Z", "2026-12-02T10:00:15Z", "2026-12-02T10:00:15Z", "skipped"},
					{1003, 2, "2026-12-02T11:00:05Z", "2026-12-02T11:02:00Z", "2026-12-02T11:30:00Z", "failure"},
					{1004, 2, "2026-12-02T11:00:05Z", "", "2026-12-02T11:05:00Z", "cancelled"},
				},
				attempts:  map[int]synthAttempt{1: {"2026-12-02T10:00:30Z", "2026-12-02T10:30:00Z", "completed"}},
				approvals: []string{"environment-review", "environment-other"}},
			{id: 102, attempt: 1, created: "2026-11-30T23:00:00Z", started: "2026-11-30T23:00:00Z", updated: "2026-12-01T00:30:00Z", status: "completed", sha: "sha-102",
				jobs:      []synthJob{{1005, 1, "2026-11-30T23:50:00Z", "2026-11-30T23:55:00Z", "2026-12-01T00:20:00Z", "success"}},
				approvals: []string{"environment-review"}},
			{id: 103, attempt: 2, created: "2026-10-20T01:00:00Z", started: "2026-12-03T09:00:00Z", updated: "2026-12-03T09:30:00Z", status: "completed", sha: "sha-103",
				jobs: []synthJob{
					{1006, 1, "2026-10-20T01:00:05Z", "2026-10-20T01:01:00Z", "2026-10-20T01:30:00Z", "success"},
					{1007, 2, "2026-12-03T09:00:05Z", "2026-12-03T09:01:00Z", "2026-12-03T09:20:00Z", "success"},
				},
				attempts:  map[int]synthAttempt{1: {"2026-10-20T01:00:30Z", "2026-10-20T02:00:00Z", "completed"}},
				approvals: []string{"environment-review"}},
			{id: 104, attempt: 1, created: "2026-12-07T23:59:00Z", started: "2026-12-07T23:59:30Z", updated: "2026-12-07T23:59:40Z", status: "in_progress", sha: "sha-104",
				jobs: []synthJob{{1008, 1, "2026-12-07T23:59:10Z", "2026-12-07T23:59:50Z", "", ""}}},
			{id: 105, attempt: 1, created: "2026-11-01T00:00:00Z", started: "2026-11-01T00:00:00Z", updated: "2026-11-02T00:00:00Z", status: "completed", sha: "sha-105"},
		},
		deployments: map[string][]map[string]any{"environment-review": {
			{"id": 501, "created_at": "2026-12-02T10:00:20Z", "environment": "environment-review"},
			{"id": 502, "created_at": "2026-12-03T08:59:00Z", "environment": "environment-review"},
		}},
		statuses: map[string][]map[string]any{
			"501": {{"state": "success", "log_url": "https://github.com/owner-a/repo-0001/actions/runs/101/job/1001", "target_url": "https://github.com/owner-a/repo-0001/actions/runs/101/job/1001"}},
			"502": {{"state": "waiting", "log_url": "https://github.com/owner-a/repo-0001/actions/runs/103/job/999999", "target_url": ""}},
		},
		heads: []string{"sha-201"},
		checks: map[string][]map[string]any{"sha-101": {
			{"id": 9001, "name": "lint", "app": map[string]any{"slug": "github-actions"}, "started_at": "2026-12-02T10:01:00Z", "completed_at": "2026-12-02T10:20:00Z"},
			{"id": 9002, "name": "scan", "app": map[string]any{"slug": "app-other"}, "started_at": "2026-12-02T10:05:00Z", "completed_at": "2026-12-02T10:06:00Z"},
			{"id": 9003, "name": "scan", "app": map[string]any{"slug": "app-other"}, "started_at": "2026-12-02T09:00:00Z", "completed_at": "2026-12-02T09:01:00Z"},
		}},
	}, {
		name:         "owner-a/repo-0002",
		environments: map[string]string{"environment-review": "required_reviewers"},
		runs: []synthRun{{id: 201, attempt: 1, created: "2026-12-04T08:00:00Z", started: "2026-12-04T08:00:30Z", updated: "2026-12-04T08:10:00Z", status: "completed", sha: "sha-202",
			jobs:      []synthJob{{2001, 1, "2026-12-04T08:00:10Z", "2026-12-04T08:01:00Z", "2026-12-04T08:09:00Z", "success"}},
			approvals: []string{"environment-review"}}},
		refuse: "deployments",
	}, {
		name:  "owner-a/repo-0003",
		heads: []string{"sha-301"},
		checks: map[string][]map[string]any{"sha-301": {
			{"id": 9301, "name": "scan", "app": map[string]any{"slug": "app-other"}, "started_at": "2026-12-05T01:00:00Z", "completed_at": "2026-12-05T01:02:00Z"},
		}},
	}, {
		name: "owner-a/repo-excluded",
	}}
}

func synthTime(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (r synthRepo) runRecord(run synthRun) map[string]any {
	owner, name, _ := strings.Cut(r.name, "/")
	record := map[string]any{"id": run.id, "run_attempt": run.attempt, "created_at": run.created, "run_started_at": run.started, "updated_at": run.updated, "status": run.status, "head_sha": run.sha, "name": "ci", "event": "push",
		"repository": map[string]any{"id": 7, "name": name, "full_name": r.name, "private": true, "owner": map[string]any{"login": owner, "type": "Organization"}}}
	if run.conclusion != "" {
		record["conclusion"] = run.conclusion
	}
	return record
}

// synthReply answers each collector read of the synthetic world as GitHub's REST API does.
func synthReply(repos []synthRepo, call string) Answer {
	u, _ := url.Parse("/" + call)
	q := u.Query()
	if strings.HasPrefix(call, "installation/repositories?") {
		var list []any
		for _, r := range repos {
			list = append(list, map[string]any{"full_name": r.name})
		}
		return answerJSON(map[string]any{"total_count": len(list), "repositories": list})
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	name := parts[1] + "/" + parts[2]
	i := slices.IndexFunc(repos, func(r synthRepo) bool { return r.name == name })
	if i < 0 {
		return Answer{Status: 404, Body: json.RawMessage(`{"message":"Not Found"}`)}
	}
	r := repos[i]
	rest := strings.Join(parts[3:], "/")
	findRun := func(id string) *synthRun {
		n, _ := strconv.ParseInt(id, 10, 64)
		for i := range r.runs {
			if r.runs[i].id == n {
				return &r.runs[i]
			}
		}
		return nil
	}
	switch {
	case rest == "environments":
		var envs []any
		for _, env := range slices.Sorted(maps.Keys(r.environments)) {
			envs = append(envs, map[string]any{"id": len(env), "name": env, "protection_rules": []any{map[string]any{"type": r.environments[env]}}})
		}
		return answerJSON(map[string]any{"total_count": len(envs), "environments": envs})
	case rest == "actions/runs" && r.unreadable:
		return Answer{Status: 404, Body: json.RawMessage(`{"message":"Not Found"}`)}
	case len(parts) == 6 && parts[3] == "actions" && parts[4] == "runs":
		run := findRun(parts[5])
		if run == nil || r.runGone[run.id] {
			return Answer{Status: 404, Body: json.RawMessage(`{"message":"Not Found"}`)}
		}
		return answerJSON(r.runRecord(*run))
	case rest == "actions/runs":
		bounds := strings.Split(q.Get("created"), "..")
		from, _ := time.Parse(time.RFC3339, bounds[0])
		to, _ := time.Parse(time.RFC3339, bounds[1])
		runs := []any{}
		for _, run := range r.runs {
			created, _ := time.Parse(time.RFC3339, run.created)
			if !created.Before(from) && !created.After(to) {
				runs = append(runs, r.runRecord(run))
			}
		}
		return answerJSON(map[string]any{"total_count": len(runs), "workflow_runs": runs})
	case len(parts) == 7 && parts[3] == "actions" && parts[6] == "jobs", len(parts) == 9 && parts[6] == "attempts" && parts[8] == "jobs":
		run := findRun(parts[5])
		if r.jobsGone[run.id] {
			return Answer{Status: 404, Body: json.RawMessage(`{"message":"Not Found"}`)}
		}
		attempt := int64(0)
		if len(parts) == 9 {
			attempt, _ = strconv.ParseInt(parts[7], 10, 64)
		}
		jobs := []any{}
		for _, job := range run.jobs {
			if attempt != 0 && job.attempt != attempt {
				continue
			}
			jobs = append(jobs, map[string]any{"id": job.id, "run_id": run.id, "run_attempt": job.attempt, "created_at": job.created, "started_at": synthTime(job.started), "completed_at": synthTime(job.completed), "conclusion": synthTime(job.conclusion), "status": "completed", "name": fmt.Sprint("job-", job.id), "check_run_url": fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%d", r.name, job.id),
				"steps": []any{map[string]any{"name": "Set up job", "status": "completed", "conclusion": "success", "number": 1}, map[string]any{"name": "Run tests", "status": "completed", "conclusion": "success", "number": 2}}})
		}
		return answerJSON(map[string]any{"total_count": len(jobs), "jobs": jobs})
	case len(parts) == 8 && parts[6] == "attempts":
		run := findRun(parts[5])
		n, _ := strconv.Atoi(parts[7])
		a := run.attempts[n]
		record := r.runRecord(*run)
		record["run_attempt"], record["run_started_at"], record["updated_at"], record["status"] = n, a.started, a.updated, a.status
		return answerJSON(record)
	case len(parts) == 7 && parts[6] == "approvals":
		run := findRun(parts[5])
		rows := []any{}
		for _, env := range run.approvals {
			rows = append(rows, map[string]any{"state": "approved", "environments": []any{map[string]any{"id": len(env), "name": env}}, "user": map[string]any{"login": "user-a"}})
		}
		return answerJSON(rows)
	case rest == "deployments":
		if r.refuse == "deployments" {
			a, _ := ParseHTTP([]byte("HTTP/1.1 403 Forbidden\r\nContent-Type: application/json\r\nX-Accepted-Github-Permissions: deployments=read\r\n\r\n{\"message\":\"Resource not accessible by integration\",\"status\":\"403\"}"))
			return a
		}
		rows := r.deployments[q.Get("environment")]
		if rows == nil {
			rows = []map[string]any{}
		}
		return answerJSON(rows)
	case len(parts) == 6 && parts[3] == "deployments" && parts[5] == "statuses":
		rows := r.statuses[parts[4]]
		if rows == nil {
			rows = []map[string]any{}
		}
		return answerJSON(rows)
	case rest == "commits" && q.Get("sha") != "":
		return answerJSON([]any{map[string]any{"sha": q.Get("sha")}})
	case rest == "commits":
		return answerJSON([]any{})
	case rest == "pulls":
		return answerJSON([]any{})
	case rest == "branches":
		var rows []any
		for _, sha := range r.heads {
			rows = append(rows, map[string]any{"name": "branch", "commit": map[string]any{"sha": sha}})
		}
		if rows == nil {
			rows = []any{}
		}
		return answerJSON(rows)
	case len(parts) == 6 && parts[3] == "commits" && parts[5] == "check-suites":
		return answerJSON(map[string]any{"total_count": 1, "check_suites": []any{map[string]any{"id": 1 + len(parts[4])*1000 + int(parts[4][len(parts[4])-1])}}})
	case len(parts) == 6 && parts[3] == "check-suites":
		id, _ := strconv.Atoi(parts[4])
		for sha, checks := range r.checks {
			if 1+len(sha)*1000+int(sha[len(sha)-1]) == id {
				return answerJSON(map[string]any{"total_count": len(checks), "check_runs": checks})
			}
		}
		return answerJSON(map[string]any{"total_count": 0, "check_runs": []any{}})
	}
	return Answer{Status: 404, Body: json.RawMessage(`{"message":"Not Found"}`)}
}

// synthSnapshot is one complete github_installation_list line of the given id/owner pairs.
func synthSnapshot(pairs ...string) []byte {
	var list []string
	for i := 0; i+1 < len(pairs); i += 2 {
		list = append(list, fmt.Sprintf(`{"id":%q,"owner":%q}`, pairs[i], pairs[i+1]))
	}
	return fmt.Appendf(nil, `{"time":"2026-12-07T23:00:00Z","level":"INFO","msg":"github_installation_list","app_id":"0000000001","app_slug":"app-1","installations":%d,"installation_list":[%s]}`+"\n", len(list), strings.Join(list, ","))
}

// newSynthRig is a rig over the synthetic world whose population is still to be read.
func newSynthRig(t *testing.T, world []synthRepo) *engineRig {
	t.Helper()
	r := newEngineRig(t)
	r.options.Installation = synthInstallation
	if err := os.Remove(filepath.Join(r.dir, "population.json")); err != nil {
		t.Fatal(err)
	}
	r.reply = func(call string) Answer { return synthReply(world, call) }
	return r
}
func (r *engineRig) synthPopulation() {
	r.t.Helper()
	if _, err := r.engine.Population(r.t.Context(), r.dir, synthInstallation, synthSnapshot(synthInstallation, "owner-a"), "0000000001", []string{"owner-a/repo-excluded"}); err != nil {
		r.t.Fatal(err)
	}
}

// synthCollection runs the collector over the synthetic world to its end and uploads every part.
func synthCollection(t *testing.T) *engineRig {
	t.Helper()
	r := newSynthRig(t, synthWorld())
	r.synthPopulation()
	r.finish()
	if err := r.engine.Upload(t.Context(), UploadOptions{Dir: r.dir, Installation: synthInstallation, Flush: true}); err != nil {
		t.Fatal(err)
	}
	writeSynthSweep(t, r.dir, "sweep-readings.json", ReadingWindow{From: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)})
	writeTestJSON(t, filepath.Join(r.dir, "producer-proof.json"), ProducerProof{ProducerCheck: "il-v-producer", MergeCommit: strings.Repeat("a", 40), PassHead: strings.Repeat("a", 40), ImageRef: "registry.example.invalid/daemon@sha256:" + strings.Repeat("b", 64), ImageSource: "https://github.com/cybermonklabs/legion", ImageRevision: strings.Repeat("c", 40), CompareStatus: "ahead", ReadAt: time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)})
	return r
}

func writeSynthSweep(t *testing.T, dir, name string, w ReadingWindow) {
	t.Helper()
	in := SweepInputs{Window: w, StartSequences: map[string]float64{"server-0": 100, "server-1": 100, "server-2": 100}, EndSequences: map[string]float64{"server-0": 160, "server-1": 160, "server-2": 160}, RelayDeliveries: 1000, RelayPoints: 10, Sources: []string{"sweep-raw-00001.json"}, Command: `["ci-jobs","sweep-readings","-from","` + w.From.Format(time.RFC3339) + `","-to","` + w.To.Format(time.RFC3339) + `","-project","project-example","-dir","/scratch/private","-relay-service","relay-example"]`}
	for i := range 6 {
		message := "webhook redelivery sweep"
		if i == 3 {
			message = "webhook redelivery sweep failed"
		}
		in.Logs = append(in.Logs, sweepTestLine(w.From.Add(time.Duration(i)*5*time.Minute+time.Minute), message, i, 1))
	}
	readings, err := SummarizeSweep(in)
	if err != nil {
		t.Fatal(err)
	}
	writeTestJSON(t, filepath.Join(dir, name), readings)
}

func synthOptions(dir string) SummaryOptions {
	return SummaryOptions{Dir: dir, Sweep: filepath.Join(dir, "sweep-readings.json"), ProducerProof: filepath.Join(dir, "producer-proof.json"), Key: make([]byte, 32), Command: []string{"ci-jobs", "summarize", "-dir", dir}}
}

func synthInventory(t *testing.T) (*engineRig, *Summary) {
	t.Helper()
	r := synthCollection(t)
	s, err := BuildInventory(synthOptions(r.dir))
	if err != nil {
		t.Fatal(err)
	}
	return r, s
}

func repoOf(t *testing.T, s *Summary, name string) RepositoryInventory {
	t.Helper()
	id := s.ids.id("repository", name)
	for _, r := range s.Inventory.Repositories {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("no repository %s", name)
	return RepositoryInventory{}
}

func componentOf(t *testing.T, a Axis, name string) Component {
	t.Helper()
	for _, c := range a.Components {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("axis %s/%s has no component %s", a.Kind, a.Action, name)
	return Component{}
}

// synthUseWorld isolates applied zero models from skipped and never-started jobs, and gives
// worlds with no joined waiting job (an empty approval history) or no placed check time.
func synthUseWorld(kind string) []synthRepo {
	repo := synthRepo{name: "owner-a/repo-0001"}
	run := synthRun{id: 101, attempt: 1, created: "2026-12-02T10:00:00Z", started: "2026-12-02T10:01:00Z", updated: "2026-12-02T10:20:00Z", status: "completed", sha: "sha-101",
		jobs: []synthJob{{1001, 1, "2026-12-02T10:00:10Z", "2026-12-02T10:01:00Z", "2026-12-02T10:20:00Z", "success"}}}
	switch kind {
	case "empty-frame":
	case "sampled-none":
		repo.heads = []string{"sha-empty"}
	case "positive-time-zero", "all-time-zero":
		repo.heads = []string{"sha-check"}
		repo.checks = map[string][]map[string]any{"sha-check": {{"id": 9001, "app": map[string]any{"slug": "app-other"}, "started_at": "2026-11-30T23:00:00Z", "completed_at": "2026-11-30T23:30:00Z"}}}
		if kind == "positive-time-zero" {
			repo.runs = []synthRun{run}
		}
	case "waiting-zero", "waiting-positive-zero":
		repo.environments = map[string]string{"environment-review": "required_reviewers"}
		run.created, run.started = "2026-11-30T23:00:00Z", "2026-11-30T23:01:00Z"
		run.approvals = []string{"environment-review"}
		repo.runs = []synthRun{run}
		if kind == "waiting-positive-zero" {
			positive := run
			positive.id, positive.created, positive.started = 102, "2026-12-02T10:00:00Z", "2026-12-02T10:01:00Z"
			positive.jobs = []synthJob{{1002, 1, "2026-12-02T10:00:10Z", "2026-12-02T10:01:00Z", "2026-12-02T10:20:00Z", "success"}}
			repo.runs = append(repo.runs, positive)
			repo.deployments = map[string][]map[string]any{"environment-review": {{"id": 501, "created_at": "2026-12-02T10:00:20Z", "environment": "environment-review"}}}
			repo.statuses = map[string][]map[string]any{"501": {{"log_url": "https://github.com/owner-a/repo-0001/actions/runs/102/job/1002"}}}
		}
	case "waiting-time-zero":
		run.approvals = []string{"environment-review"}
		repo.environments = map[string]string{"environment-review": "required_reviewers"}
		repo.runs = []synthRun{run}
		repo.deployments = map[string][]map[string]any{"environment-review": {{"id": 501, "created_at": "2026-11-30T23:59:00Z", "environment": "environment-review"}}}
		repo.statuses = map[string][]map[string]any{"501": {{"log_url": "https://github.com/owner-a/repo-0001/actions/runs/101/job/1001"}}}
	case "empty-history":
		repo.environments = map[string]string{"environment-review": "required_reviewers"}
		repo.runs = []synthRun{run}
	case "unplaced-check":
		repo.heads = []string{"sha-check"}
		repo.checks = map[string][]map[string]any{"sha-check": {{"id": 9001, "app": map[string]any{"slug": "app-other"}}}}
	default:
		if kind == "never-started" {
			run.jobs[0].started = ""
		}
		if kind == "skipped" {
			run.jobs[0].conclusion = "skipped"
		}
		repo.runs = []synthRun{run}
	}
	return []synthRepo{repo}
}

// syntheticFixture is the synthetic collection the command-line proofs run on: the collector's
// own population, state and parts over the synthetic world, with its sweep reading and proof.
const syntheticFixture = "testdata/synthetic-collection"

func syntheticFixtureFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		name := e.Name()
		if name == "population.json" || name == "sweep-readings.json" || name == "producer-proof.json" || name == StateName(synthInstallation) || strings.HasSuffix(name, ".tar.gz") {
			names = append(names, name)
		}
	}
	return names, nil
}

func TestTheSyntheticCollectionFixtureIsTheCollectorsOwnRun(t *testing.T) {
	t.Parallel()
	r := synthCollection(t)
	if *updateSynthetic {
		names, err := syntheticFixtureFiles(r.dir)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.MkdirAll(syntheticFixture, 0755); err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			b, err := os.ReadFile(filepath.Join(r.dir, name))
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(syntheticFixture, name), b, 0644); err != nil {
				t.Fatal(err)
			}
		}
	}
	fresh, err := BuildInventory(synthOptions(r.dir))
	if err != nil {
		t.Fatal(err)
	}
	committed, err := BuildInventory(synthOptions(syntheticFixture))
	if err != nil {
		t.Fatal(err)
	}
	if committed.Inventory.Status != StatusComplete {
		t.Fatalf("the committed fixture's inventory is incomplete: %+v", committed.Inventory.Causes)
	}
	a, b := fresh.Inventory, committed.Inventory
	a.Evidence, b.Evidence, a.Command, b.Command = InventoryEvidence{}, InventoryEvidence{}, nil, nil
	for i := range a.Axes {
		x, y := a.Axes[i], b.Axes[i]
		x.Command, y.Command = "", ""
		a.Axes[i], b.Axes[i] = x, y
	}
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	if string(x) != string(y) {
		t.Fatal("the committed synthetic collection is not what the collector writes over the synthetic world; run this test with -update")
	}
}
