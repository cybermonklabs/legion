package evals

import (
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliveryseed"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
)

type keptRig struct {
	*refresherRig
	fixture deliveryseed.Fixture
	hold    keptDayReads
	day     time.Time
	checkID int64
	issue   string
}

func newKeptRig(t *testing.T, days int) *keptRig {
	t.Helper()
	r := newRefresherRig(t)
	fixture := deliverytest.Seed(t, r.database.Pool, deliveryseed.Spec{Days: days})
	k := &keptRig{refresherRig: r, fixture: fixture}
	// A PR with checks on the same day lets a later checks-job change exercise an input the
	// complete held read actually contains. The production windows come from the same seed.
	if err := r.database.Pool.QueryRow(t.Context(), `select r.run_id, date_trunc('day', r.started_at), pr.issue_key
		from delivery_runs r join delivery_pull_requests pr on pr.repo = r.repo and pr.number = r.pr_number
		where r.repo = $1 and r.kind = 'pr_checks' and pr.issue_key is not null and pr.merged_at is not null
		and date_trunc('day', r.started_at) = date_trunc('day', pr.merged_at)
		and exists (select 1 from delivery_run_jobs j where j.repo = r.repo and j.run_id = r.run_id)
		order by r.started_at desc, r.run_id limit 1`, fixture.DeployRepo).Scan(&k.checkID, &k.day, &k.issue); err != nil {
		t.Fatalf("find a seeded pull request and its check: %v", err)
	}
	// This run is excluded from deploy reads, but shares the held day's start window (K6).
	// Its later head commit puts the change-log timestamp outside the window.
	r.exec(t, "add a deploy run on another branch", `insert into delivery_runs
		(repo, run_id, kind, head_sha, head_commit_at, started_at, created_at, url, head_branch, event)
		values ($1, 987654321, 'deploy', 'branch-head', $2::timestamptz + interval '3 days', $2, $2, '', 'branch', 'push')`, fixture.DeployRepo, k.day.Add(time.Hour))
	r.settle(t)
	k.run(t, false)
	return k
}

func (k *keptRig) run(t *testing.T, keep bool) refreshed {
	t.Helper()
	ctx := t.Context()
	if _, err := k.horizon.Await(ctx); err != nil {
		t.Fatal(err)
	}
	var hold *keptDayReads
	if keep {
		hold = &k.hold
	}
	report, _, err := k.registry.refreshKeeping(ctx, RefresherDeps{Horizon: k.horizon, Build: k.build},
		refresherSchedule{page: refresherPage, now: func() time.Time { return k.now }, slowPage: time.Nanosecond}, k.seeds, nil, hold)
	if err != nil {
		t.Fatalf("read the refresher page: %v", err)
	}
	if report.parts.pages != 1 {
		t.Fatalf("test step read %d pages, want one", report.parts.pages)
	}
	return report
}

func (k *keptRig) harmless(t *testing.T, kind string) {
	t.Helper()
	k.exec(t, "append a change that moves no delivery day",
		`select delivery_change_log_pending($1, $2, $3, null, null, null)`, kind, delivery.EvalDaysWrittenByPage, k.fixture.Project)
}

func (k *keptRig) prime(t *testing.T, checkJobs bool) {
	t.Helper()
	if checkJobs {
		k.owe(t, k.fixture.Project, KindCI, k.day)
		k.harmless(t, delivery.ChangeKindEvalDays)
	} else {
		k.flipDeploy(t, k.day, *k.fixture.Settings.StagingE2EJobName)
	}
}

func (k *keptRig) flipDeploy(t *testing.T, day time.Time, name string) {
	t.Helper()
	k.exec(t, "flip a named deploy job on the day", `update delivery_run_jobs j
		set conclusion = case when j.conclusion = 'success' then 'failure' else 'success' end
		where j.repo = $1 and j.name = $3 and j.run_id in (select r.run_id from delivery_runs r
		where r.repo = $1 and r.started_at >= $2 and r.started_at < $2::timestamptz + interval '1 day'
		and r.head_branch = 'main' and r.kind = 'deploy')`, k.fixture.DeployRepo, day, name)
}

func (k *keptRig) flipChecks(t *testing.T) {
	t.Helper()
	k.exec(t, "change the PR-check's measured job duration", `update delivery_run_jobs j
		set completed_at = j.completed_at + interval '1 minute' where j.repo = $1 and j.run_id = $2 and j.completed_at is not null`, k.fixture.DeployRepo, k.checkID)
}

func (k *keptRig) compareKeptInputs(t *testing.T, step string) {
	t.Helper()
	ctx := t.Context()
	for day, held := range k.hold.days {
		fresh, err := k.registry.readDeliveryDayInputs(ctx, k.hold.repos, []time.Time{day}, nil, nil, held.input.checkJobs)
		if err != nil {
			t.Fatalf("%s: read day %v whole: %v", step, day, err)
		}
		want := fresh[0].forKeeping()
		if !reflect.DeepEqual(want, held.input) {
			for i, repo := range want.repos {
				actual := held.input.repos[i]
				if !reflect.DeepEqual(repo, actual) {
					t.Fatalf("%s: kept inputs differ on %s for %s: deploys=%t, applies=%t, PR-checks=%t, push CI=%t", step,
						day.Format(time.DateOnly), repo.settings.DeployRepo, reflect.DeepEqual(repo.deploys, actual.deploys),
						reflect.DeepEqual(repo.applies, actual.applies), reflect.DeepEqual(repo.ci.Checks, actual.ci.Checks), reflect.DeepEqual(repo.ci.Deploys, actual.ci.Deploys))
				}
			}
			t.Fatalf("%s: kept inputs differ on %s (pull requests, refusals or attribution)", step, day.Format(time.DateOnly))
		}
	}
}

func checkKeptStep(t *testing.T, kept, full *keptRig, step string) refreshed {
	t.Helper()
	want, got := full.run(t, false), kept.run(t, true)
	if !slices.Equal(got.sorted(), want.sorted()) {
		t.Fatalf("%s: wrote %v with keeping, want %v", step, got.sorted(), want.sorted())
	}
	if a, b := kept.storedDayRows(t), full.storedDayRows(t); !slices.Equal(a, b) {
		t.Fatalf("%s: stored day rows differ from a full read: %s", step, differing(a, b, "with keeping", "with a full read"))
	}
	kept.compareKeptInputs(t, step)
	return got
}

func keptPageLine(t *testing.T, log *logtest.Recorder) (kind, fallback string, bytes int64) {
	t.Helper()
	rows := log.Records()
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].Message != "dispatch: the eval day-row refresher read a page of changes" {
			continue
		}
		rows[i].Attrs(func(a slog.Attr) bool {
			switch a.Key {
			case "day_reads":
				kind = a.Value.String()
			case "fallback":
				fallback = a.Value.String()
			case "kept_bytes":
				bytes = a.Value.Int64()
			}
			return true
		})
		return kind, fallback, bytes
	}
	t.Fatal("no refresher page line")
	return "", "", 0
}

func TestKeptDayReadsMatchFullReadsOverARandomSequence(t *testing.T) {
	// Not parallel: it captures the process default logger.
	seed := uint64(2918)
	if text := os.Getenv("KEPT_DAY_READS_SEED"); text != "" {
		var err error
		seed, err = strconv.ParseUint(text, 10, 64)
		if err != nil {
			t.Fatalf("KEPT_DAY_READS_SEED=%q: %v", text, err)
		}
	}
	t.Logf("seed %d (KEPT_DAY_READS_SEED=%d to repeat)", seed, seed)
	log := &logtest.Recorder{}
	logtest.SetDefault(t, log)
	a, b := newKeptRig(t, 28), newKeptRig(t, 28)
	both := func(change func(*keptRig)) { change(a); change(b) }
	both(func(k *keptRig) { k.prime(t, true) })
	checkKeptStep(t, a, b, fmt.Sprintf("seed %d: prime complete day", seed))
	both(func(k *keptRig) { k.flipChecks(t) })
	checkKeptStep(t, a, b, fmt.Sprintf("seed %d: change a kept PR-checks job", seed))

	random := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	var mixedKept int
	harmless := []string{delivery.ChangeKindEvalReadings, delivery.ChangeKindEvalVersions, delivery.ChangeKindIssueFacts, delivery.ChangeKindIssueFilings, delivery.ChangeKindEvalDays}
	for step, drop := range random.Perm(len(keptDropCases)) {
		for burst := range 3 {
			offset := 0
			if burst == 1 {
				offset = random.IntN(27)
			}
			kind := harmless[random.IntN(len(harmless))]
			production := burst == 1 && random.IntN(2) == 0
			day := a.day.AddDate(0, 0, -offset)
			_, wasKept := a.hold.days[day]
			both(func(k *keptRig) {
				job := *k.fixture.Settings.StagingE2EJobName
				if production {
					job = k.fixture.Settings.ProductionJobNames[0]
				}
				k.flipDeploy(t, day, job)
				k.harmless(t, kind)
			})
			report := checkKeptStep(t, a, b, fmt.Sprintf("seed %d step %d burst %d", seed, step, burst))
			if read, _, _ := keptPageLine(t, log); read == "kept" && wasKept {
				for written := range report.days {
					if written.family == walkDelivery && written.day.Equal(day) {
						mixedKept++
						break
					}
				}
			}
		}
		row := keptDropCases[drop]
		both(func(k *keptRig) {
			row.change(t, k)
			k.harmless(t, delivery.ChangeKindEvalDays)
		})
		checkKeptStep(t, a, b, fmt.Sprintf("seed %d step %d %s", seed, step, row.name))
	}
	if mixedKept == 0 {
		t.Fatalf("seed %d: no page used kept inputs alongside a change that moves no delivery day", seed)
	}
}

var keptDropCases = []struct {
	code, name string
	change     func(*testing.T, *keptRig)
}{
	{"K1", "nothing kept", func(t *testing.T, k *keptRig) { k.prime(t, true) }},
	{"K2", "displaced cursor", func(t *testing.T, k *keptRig) {
		k.exec(t, "move the delivery cursor back one change", `update eval_days_cursor set position = greatest(0, position - 1) where name = $1`, changesCursor)
	}},
	{"K3", "pull request", func(t *testing.T, k *keptRig) {
		k.exec(t, "move the PR title", `update delivery_pull_requests pr set title = title || ' changed'
			from delivery_runs r where r.repo = pr.repo and r.pr_number = pr.number and r.repo = $1 and r.run_id = $2`, k.fixture.DeployRepo, k.checkID)
	}},
	{"K4", "run", func(t *testing.T, k *keptRig) {
		k.exec(t, "move the check run's completion", `update delivery_runs set completed_at = completed_at + interval '2 minutes' where repo = $1 and run_id = $2`, k.fixture.DeployRepo, k.checkID)
	}},
	{"K5", "checks job", func(t *testing.T, k *keptRig) { k.flipChecks(t) }},
	{"K6", "unlisted run inside the window", func(t *testing.T, k *keptRig) {
		k.exec(t, "change a job of the unlisted run", `insert into delivery_run_jobs (repo, run_id, name, conclusion)
			values ($1, 987654321, 'build', 'failure') on conflict (repo, run_id, name) do update set conclusion = 'success'`, k.fixture.DeployRepo)
	}},
	{"K7", "settings", func(t *testing.T, k *keptRig) {
		settings := k.fixture.Settings
		settings.StagingE2EJobName = new("staging read test")
		k.putSettings(t, settings, model.Actor{Kind: "user", ID: "alice"})
	}},
	{"K8", "defaults", func(t *testing.T, k *keptRig) {
		k.exec(t, "move a default", `update projects set default_repo = $2 where key = $1`, k.fixture.SecondProject, k.fixture.Repos[1])
	}},
	{"K9", "production event", func(t *testing.T, k *keptRig) {
		k.exec(t, "append a production change", `select delivery_change_log_pending('production_events', null, $1, '1', null, $2)`, k.fixture.Project, k.day)
	}},
	{"K10", "issue repository", func(t *testing.T, k *keptRig) {
		k.exec(t, "move the issue repository", `update issues set repo = $2 where key = $1`, k.issue, k.fixture.Repos[1])
		k.writeIssueEvent(t, k.issue, "issue.updated", `{"changed":["repo"]}`)
	}},
	{"K10", "issue parent", func(t *testing.T, k *keptRig) {
		k.exec(t, "move the issue to another parent", `update issues set parent_key =
			(select key from issues where key <> $1 and project_key = (select project_key from issues where key = $1) order by key limit 1) where key = $1`, k.issue)
		k.writeIssueEvent(t, k.issue, "issue.updated", `{"changed":["parent"]}`)
	}},
	{"K11", "UTC day", func(t *testing.T, k *keptRig) { k.now = k.now.AddDate(0, 0, 1) }},
	{"K12", "earlier window", func(t *testing.T, k *keptRig) {
		k.exec(t, "make every production job fail on the day", `update delivery_run_jobs j set conclusion = 'failure'
			from delivery_runs r where r.repo = j.repo and r.run_id = j.run_id and r.repo = $1 and j.name = $3
			and r.started_at >= $2 and r.started_at < $2::timestamptz + interval '1 day'`, k.fixture.DeployRepo, k.day, k.fixture.Settings.ProductionJobNames[0])
	}},
	{"K13", "owed pr-ci needs jobs", func(t *testing.T, k *keptRig) { k.owe(t, k.fixture.Project, KindCI, k.day) }},
}

func TestKeptDayReadsFallBackOnEachDropCase(t *testing.T) {
	// Not parallel: it captures the process default logger.
	log := &logtest.Recorder{}
	logtest.SetDefault(t, log)
	for _, row := range keptDropCases {
		t.Run(row.code+" "+row.name, func(t *testing.T) {
			// Not parallel: it reads the page line from the parent's default logger.
			a, b := newKeptRig(t, 5), newKeptRig(t, 5)
			if row.code != "K1" {
				a.prime(t, row.code != "K13")
				b.prime(t, row.code != "K13")
				checkKeptStep(t, a, b, "prime")
				if len(a.hold.days) == 0 {
					t.Fatal("prime left no kept day")
				}
			}
			for _, k := range []*keptRig{a, b} {
				row.change(t, k)
				k.harmless(t, delivery.ChangeKindEvalDays)
			}
			checkKeptStep(t, a, b, row.name)
			if read, fallback, _ := keptPageLine(t, log); read != "full" || fallback != row.code {
				t.Fatalf("page said day_reads=%s fallback=%s, want day_reads=full fallback=%s", read, fallback, row.code)
			}
		})
	}
}

func TestKeptDayReadsReleaseOnAnEmptyPassAndAtTheCap(t *testing.T) {
	// Not parallel: it changes the package's cap and captures the process default logger.
	log := &logtest.Recorder{}
	logtest.SetDefault(t, log)
	a, b := newKeptRig(t, 5), newKeptRig(t, 5)
	a.prime(t, true)
	a.run(t, true)
	if a.hold.bytes <= 0 {
		t.Fatal("prime held no bytes")
	}
	a.run(t, true)
	if a.hold.bytes != 0 || len(a.hold.days) != 0 {
		t.Fatalf("an empty pass left %d bytes of %d days", a.hold.bytes, len(a.hold.days))
	}
	cap := keptDayReadsCap
	t.Cleanup(func() { keptDayReadsCap = cap })
	keptDayReadsCap = 1
	for _, k := range []*keptRig{a, b} {
		k.prime(t, true)
	}
	a.run(t, true)
	if read, fallback, bytes := keptPageLine(t, log); read != "full" || fallback != "cap" || bytes != 0 || a.hold.bytes != 0 {
		t.Fatalf("cap page said day_reads=%s fallback=%s kept_bytes=%d, holds %d bytes", read, fallback, bytes, a.hold.bytes)
	}
	b.run(t, false)
	if got, want := a.storedDayRows(t), b.storedDayRows(t); !slices.Equal(got, want) {
		t.Fatalf("cap fallback differs from a full read: %s", differing(got, want, "with the cap", "with a full read"))
	}
}
