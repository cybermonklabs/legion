package main

import (
	"strings"
	"testing"
)

// These planted cases are synthetic. Their jobs use the original run_id/run_attempt field
// shape captured under testdata/captured/job-rounds; aliases and copied artifacts are not runs.
func TestTwoResultsOfOneCIRunAreNotTwoRuns(t *testing.T) {
	owned := func(id int64, results ...fakeResult) fakeRun {
		return daemonRun(id, 600, 0, moved(pgTarget), results, nil)
	}
	first, retry := pg(160), pg(170)
	first.status, retry.attempt = "FAILED", 2
	twoInvocations := fakeRun{id: 2,
		jobs: []fakeJob{{id: 21, name: "daemon-go / daemon-go-race (rest and merge-order)", seconds: 600}},
		artifacts: []fakeArtifact{
			{name: "bazel-bep-daemon-go-race-1", kinds: moved(pgTarget), results: []fakeResult{pg(160)}},
			{name: "bazel-bep-daemon-go-merge-order-1", kinds: moved(pgTarget), results: []fakeResult{pg(170)}},
		}}
	twoJobs := owned(2, pg(160))
	twoJobs.jobs = append(twoJobs.jobs, fakeJob{id: 22, name: "daemon-go / daemon-go (leg 2)", seconds: 600})
	twoJobs.artifacts = append(twoJobs.artifacts, fakeArtifact{name: "bazel-bep-daemon-go-legs-2", kinds: moved(pgTarget), results: []fakeResult{pg(170)}})
	original := owned(2, pg(160))
	original.artifacts[0].uuid = "synthetic-original-invocation"
	alias := owned(2, pg(160))
	alias.attempt, alias.artifacts[0].uuid = 1, original.artifacts[0].uuid
	carried := fakeRun{id: 2, attempt: 2,
		jobs: []fakeJob{
			{id: 22, name: "daemon-go / daemon-go (leg 2)", seconds: 600, attempt: 1},
			{id: 23, name: "daemon-go / daemon-go-race (daemon 1)", seconds: 600, offset: 3600},
		},
		artifacts: []fakeArtifact{{name: "bazel-bep-daemon-go-legs-2", kinds: moved(pgTarget), results: []fakeResult{pg(170)}, uuid: "synthetic-carried-attempt-1"}},
	}
	saved := owned(7, pg(160))
	saved.attempt = 1
	rerun := owned(7, pg(170))
	rerun.attempt, rerun.jobs[0].id, rerun.jobs[0].offset, rerun.artifacts[0].offset = 2, 73, 3600, 3600
	shard := func(n int, seconds float64, attempt int) fakeResult {
		r := pg(seconds)
		r.shard, r.shards, r.attempt = n, 2, attempt
		return r
	}
	plain := []fakeResult{shard(1, 20, 1), shard(2, 20, 1)}
	partialRace := daemonRun(2, 600, 600, moved(pgTarget), plain,
		[]fakeResult{shard(1, 160, 1), shard(2, 160, 1), shard(2, 170, 2)})
	secondRace := daemonRun(3, 600, 600, moved(pgTarget), plain, []fakeResult{shard(1, 170, 1)})
	missingFirst, missingSecond := owned(2, pg(160)), owned(3, pg(170))
	missingFirst.jobs[0].missingIdentity, missingSecond.jobs[0].missingIdentity = true, true
	unmapped := owned(2, pg(160), retry)
	unmapped.jobs = nil
	for _, row := range []struct {
		name, status, reason, counts string
		runs                         []fakeRun
		kept                         []string
	}{
		{"two Bazel attempts in one invocation", "not measured", "1 qualifying CI round", "| plain@x86-64 | 2 | 1 | 2@1 |", []fakeRun{owned(2, first, retry)}, nil},
		{"two invocations in one job", "not measured", "1 qualifying CI round", "| plain@x86-64 | 2 | 1 | 2@1 |", []fakeRun{twoInvocations}, nil},
		{"two jobs in one run attempt", "not measured", "1 qualifying CI round", "| plain@x86-64 | 2 | 1 | 2@1 |", []fakeRun{twoJobs}, nil},
		{"alias or copy of one invocation", "not measured", "1 result with its start", "| plain@x86-64 | 1 | 1 | 2@1 |", []fakeRun{original, alias}, nil},
		{"carried job in a later snapshot", "not measured", "1 qualifying CI round", "| plain@x86-64 | 2 | 1 | 2@1 |", []fakeRun{original, carried}, nil},
		{"genuine job-only rerun", "waits", "165.000 s", "| plain@x86-64 | 2 | 2 | 7@1, 7@2 |", []fakeRun{saved, rerun}, []string{pgTarget + "\tpostgres\thalf-limit plain@x86-64 165.0s/300s"}},
		{"race shard lacks its second round while plain has both", "not measured", "race@x86-64 (shard 2 of 2) has 1 qualifying CI round", "| race@x86-64 | 2 | 1 | 2@1 |", []fakeRun{partialRace, secondRace}, nil},
		{"missing original job identity", "not measured", "0 qualifying CI rounds", "| plain@x86-64 | 2 | 0 | — |", []fakeRun{missingFirst, missingSecond}, nil},
		{"unmapped artifact", "not measured", "no job mapping", "| plain@x86-64 | 2 | 0 | — |", []fakeRun{unmapped}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := read(t, append([]fakeRun{beforeRun()}, row.runs...), pgMembers, row.kept)
			r.wantCode(t, 0)
			got := r.decision(t, pgTarget)
			if !strings.Contains(got, "| "+row.status+" |") || !strings.Contains(got, row.reason) {
				t.Errorf("decision %s, want %s and %q", got, row.status, row.reason)
			}
			if row.status == "not measured" && !strings.Contains(got, "| not measured | — |") {
				t.Errorf("an unqualified target received a bar: %s", got)
			}
			if rounds := r.section(t, "## Qualifying owned CI rounds"); !strings.Contains(rounds, row.counts) {
				t.Errorf("rounds hold no %q:\n%s", row.counts, rounds)
			}
		})
	}
	t.Run("FAILED and PASSED retries both remain in the median", func(t *testing.T) {
		failed, passed := pg(10), pg(170)
		failed.status, passed.attempt = "FAILED", 2
		r := read(t, []fakeRun{beforeRun(), owned(2, failed, passed), owned(3, pg(20))}, pgMembers, nil)
		r.wantCode(t, 0)
		r.wantDecision(t, pgTarget, "| `"+pgTarget+"` | postgres | moves | — |")
		// All three owned durations give 20, not the 95 obtained by dropping the failed 10.
		r.wantRecord(t, "| daemon-go | 1, 2, 3 | 4 | 3 | 15.000 | 20.000 |")
		if rounds := r.section(t, "## Qualifying owned CI rounds"); !strings.Contains(rounds, "| plain@x86-64 | 3 | 2 | 2@1, 3@1 |") {
			t.Errorf("retry attempts changed the rounds:\n%s", rounds)
		}
	})
}

func TestNoServiceProofUsesOnlyTaggedConfigurations(t *testing.T) {
	passed := fakeResult{seconds: 0.061, xml: capturedXML}
	arm := func(id int64) fakeRun {
		run := noServiceRun(id, true, passed)
		run.jobs[0].label, run.artifacts[0].cpu = "ubuntu-24.04-arm", "aarch64"
		return run
	}
	missing := arm(2)
	// Synthetic selection: the tagged target configured in race but its build failed.
	missing = withRace(missing, "", fakeUnrun{label: noServiceTarget, how: "build"})
	missing.artifacts[1].cpu = "aarch64"
	missing.artifacts[1].tags = map[string][]string{noServiceTarget: {noTestServices}}
	started := fakeResult{seconds: 0.5, xml: capturedXML, timing: "nats.jsonl"}
	for _, row := range []struct {
		name, status, reason string
		runs                 []fakeRun
		refuse               bool
	}{
		{"historical x86 and current tagged arm64", "needs no service", "", []fakeRun{noServiceRun(1, false, passed), arm(2), arm(3)}, false},
		{"tagged configuration without results", "not measured", "race@arm64 has 0 results that ran tagged", []fakeRun{noServiceRun(1, false, passed), missing, arm(3)}, false},
		{"no tagged result", "not measured", "0 results that ran tagged", []fakeRun{noServiceRun(1, false, passed), noServiceRun(2, false, passed)}, false},
		{"untagged NATS-starting action falsely relabelled no-service", "", "nats-start at line 1", []fakeRun{noServiceRun(1, false, started), arm(2), arm(3)}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := readNoService(t, row.runs...)
			if row.refuse {
				r.wantCode(t, 1)
				r.wantStderr(t, noServiceTarget, "run 1", row.reason)
				if r.record != "" {
					t.Fatal("a contradictory no-service result wrote a record")
				}
				return
			}
			r.wantCode(t, 0)
			got := r.decision(t, noServiceTarget)
			if !strings.Contains(got, "| "+row.status+" |") || !strings.Contains(got, row.reason) {
				t.Errorf("decision %s, want %s and %q", got, row.status, row.reason)
			}
			if row.status == "needs no service" {
				// The old untagged configuration remains visible but supplies no proof or demand.
				r.wantRecord(t, "| plain@x86-64 | daemon-go | 1 | 1 | 0 | 0.061 |", "| plain@arm64 | daemon-go | 2, 3 | 2 | 0 | 0.061 |")
			}
		})
	}
	t.Run("two results in one round keep the separate no-service minimum", func(t *testing.T) {
		run := noServiceRun(2, true, passed)
		retry := passed
		retry.label, retry.attempt = noServiceTarget, 2
		run.artifacts[0].results = append(run.artifacts[0].results, retry)
		r := readNoService(t, run)
		r.wantCode(t, 0)
		r.wantDecision(t, noServiceTarget, "| `"+noServiceTarget+"` | postgres, nats, no-service | needs no service | — |")
	})
}

// A version harness of the no-service class is judged on the class's proof alone, never as a NATS
// owner that measured no start. The result is captured: forced_order_offline_v2_15_1_test of run
// 48025611261's envoy-go-checks job, which builds each selection of its version with forced-order.sh
// -build-only and starts no server (testdata/captured/forced-order-offline.header), with its
// test.xml, its kind, its size and its duration as that run gives them. Synthetic, as that header
// says: the tag no-test-services (the run predates it), the two run envelopes and their jobs API,
// and the second result, which repeats the capture in the second run because the class needs two.
// No start line is written for either result.
func TestANoServiceVersionHarnessIsJudgedOnTheClassProof(t *testing.T) {
	const harness = "//packages/envoy/scripts:forced_order_offline_v2_15_1_test"
	captured := fakeResult{label: harness, seconds: 402.681, xml: "testdata/captured/forced-order-offline/test.xml"}
	checks := func(id int64, tagged bool) fakeRun {
		tags := []string{"block-network"}
		if tagged {
			tags = append(tags, noTestServices) // synthetic: the captured run gives it block-network alone
		}
		return fakeRun{
			id:   id,
			jobs: []fakeJob{{id: id*10 + 1, name: "envoy-go-checks / envoy-go-checks", seconds: 1085}},
			artifacts: []fakeArtifact{{
				name:    "bazel-bep-envoy-go-checks-envoy-go-checks-1",
				kinds:   map[string]string{harness: "sh_test rule"},
				tags:    map[string][]string{harness: tags},
				results: []fakeResult{captured},
			}},
		}
	}
	t.Run("tagged, it needs no service", func(t *testing.T) {
		r := readWith(t, "testdata/workflows", []fakeRun{checks(2, true), checks(3, true)}, []string{harness + "\tversion-harness,no-service"}, nil)
		r.wantCode(t, 0)
		r.wantDecision(t, harness, "| `"+harness+"` | version-harness, no-service | needs no service | — |")
	})
	t.Run("in the version-harness class alone, the same results measured no NATS start", func(t *testing.T) {
		r := readWith(t, "testdata/workflows", []fakeRun{checks(2, false), checks(3, false)}, []string{harness + "\tversion-harness"}, nil)
		r.wantCode(t, 0)
		got := r.decision(t, harness)
		if !strings.Contains(got, "| not measured |") || !strings.Contains(got, "plain@x86-64 has 0 results with its start, of 2 executed") {
			t.Errorf("decision %s, want it not measured for want of a start", got)
		}
	})
	t.Run("a no-service member is no NATS owner", func(t *testing.T) {
		for _, classes := range [][]string{{"version-harness", "no-service"}, {"nats", "no-service"}, {"postgres", "nats", "no-service"}} {
			if (member{Label: harness, Classes: classes}).natsLike() {
				t.Errorf("a member of %v is NATS-owning", classes)
			}
		}
		if !(member{Label: harness, Classes: []string{"version-harness"}}).natsLike() {
			t.Error("a version harness outside the no-service class owns no NATS start")
		}
	})
}

func TestTheDecidingCohortNeedsItsBeforeMoveRuns(t *testing.T) {
	const bar = "half-limit plain@x86-64 165.0s/300s"
	members := []string{pgTarget + "\tpostgres", bothTarget + "\tpostgres"}
	before := func(id int64) fakeRun {
		return daemonRun(id, 400, 0, nil, []fakeResult{{label: pgTarget, seconds: 15}, {label: bothTarget, seconds: 16}}, nil)
	}
	owned := func(id int64, low, high float64) fakeRun {
		return daemonRun(id, 450, 0, moved(pgTarget, bothTarget), []fakeResult{pg(low), {label: bothTarget, seconds: high, timing: "postgres.jsonl"}}, nil)
	}
	oneRound := owned(2, 20, 160)
	for _, result := range owned(2, 22, 170).artifacts[0].results {
		result.attempt = 2
		oneRound.artifacts[0].results = append(oneRound.artifacts[0].results, result)
	}
	for _, row := range []struct {
		name, low, high, why string
		runs                 []fakeRun
		kept                 []string
	}{
		{"Before and two owned rounds", "moves", "waits", "", []fakeRun{before(1), before(4), owned(2, 20, 160), owned(3, 22, 170)}, []string{bothTarget + "\tpostgres\t" + bar}},
		{"owned rounds without Before", "not measured", "waits", "suite daemon-go: no work path before the move", []fakeRun{owned(2, 20, 160), owned(3, 22, 170)}, []string{bothTarget + "\tpostgres\t" + bar}},
		{"Before and two attempts in only one owned round", "not measured", "not measured", "1 qualifying CI round", []fakeRun{before(1), before(4), oneRound}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := readWith(t, "testdata/workflows", row.runs, members, row.kept)
			r.wantCode(t, 0) // Diagnostic incomplete records still succeed when the kept file agrees.
			for _, want := range []struct{ label, status string }{{pgTarget, row.low}, {bothTarget, row.high}} {
				got := r.decision(t, want.label)
				if !strings.Contains(got, "| "+want.status+" |") {
					t.Errorf("decision %s, want %s", got, want.status)
				}
				if want.status == "not measured" && (!strings.Contains(got, "| — |") || !strings.Contains(got, row.why)) {
					t.Errorf("decision %s, want no bar and %q", got, row.why)
				}
			}
			if row.high == "waits" {
				r.wantDecision(t, bothTarget, "| `"+bothTarget+"` | postgres | waits | "+bar+" |")
				r.wantRecord(t, bothTarget+"\tpostgres\t"+bar)
			}
			r.wantRecord(t, "| 21.000 |", "| 165.000 |")
		})
	}
}

func TestAnImageSubjectActionIsNotRankedAsAPostgresClient(t *testing.T) {
	const image = "//packages/envoy/infra/core:core_image_health_test"
	for _, seconds := range []float64{0.001, 500} {
		t.Run(oneDecimal(seconds), func(t *testing.T) {
			run := daemonRun(2, 600, 0, nil, []fakeResult{{label: pgTarget, seconds: 15}, {label: image, seconds: seconds}}, nil)
			r := readExcepting(t, "testdata/workflows", []fakeRun{run}, []string{pgTarget + "\tpostgres", image + "\tpostgres,nats"}, nil, []string{image + " docker-subject " + approvedSpec})
			r.wantCode(t, 0)
			r.wantDecision(t, image, "| `"+image+"` | postgres, nats | excepted | — |")
			ranking := r.section(t, "## Postgres targets by median testAttemptDurationMillis")
			if strings.Contains(ranking, image) {
				t.Errorf("an excepted action entered the Postgres ranking:\n%s", ranking)
			}
			for _, kind := range []string{"Slowest", "Smallest"} {
				if !strings.Contains(ranking, kind+" Postgres target: `"+pgTarget+"`, median 15.000 s") {
					t.Errorf("the %s client changed:\n%s", kind, ranking)
				}
			}
		})
	}
}
