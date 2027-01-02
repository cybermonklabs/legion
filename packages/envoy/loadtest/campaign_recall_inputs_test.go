package main

import (
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCampaignStopsOnAPreparedCopyWithNoPassOnTwoDumps(t *testing.T) {
	t.Parallel()
	for _, second := range []string{"recall-miss", "recall-invalid"} {
		t.Run(second, func(t *testing.T) {
			tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-miss", second}})
			if err := tc.run(tc.start...); !testStoppedOnAMiss(err, tc.stateNow()) {
				t.Fatalf("the campaign ended with %v, want it stopped on dump 1's miss; it printed:\n%s", err, &tc.out)
			}
			var exit exitStatusError
			snapshot := tc.clock.now().Truncate(time.Second)
			const head = "fedcba9876543210fedcba9876543210fedcba98"
			tc.tools.depths[head] = 4000
			err := tc.run("-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/"+snapshot.Format(time.RFC3339)+"/",
				"-dump-snapshot", snapshot.Format(time.RFC3339), "-title-check-accept", testTitleColumns, "-server-commit", head, "-base-commit", testBaseCommit, "-dispatch-image", "example.invalid/envoy-next"+testDigest)
			st := tc.stateNow()
			if !errors.As(err, &exit) || exit.status != campaignExitStopped || st.Outcome == nil ||
				!slices.ContainsFunc(st.Stops, func(s campaignStop) bool {
					return s.Copy != "" && strings.Contains(s.Reason, "passed on neither of two dumps")
				}) {
				t.Errorf("dump 2 ended with %v, the outcome %+v and the stops %+v, want the campaign stopped on the prepared copy's two checks with no pass; it printed:\n%s", err, st.Outcome, st.Stops, &tc.out)
			}
		})
	}
}

func TestCampaignGivesTheLauncherItsFilesEnvAndVariables(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	inputs := filepath.Join(tc.state, "inputs", "recall", st.RecallVersions[0].Hash)
	source, err := filepath.EvalSymlinks(inputs)
	if err != nil {
		t.Fatal(err)
	}
	prepared := st.Dumps[0].Copies[slices.IndexFunc(st.Dumps[0].Copies, func(cp *campaignCopy) bool { return cp.Key == tableCopyPrepared })]
	derived := 0
	for _, cp := range st.Dumps[0].Copies {
		if cp.Role == campaignRoleDerive {
			derived++
			if cp.FrozenAt == nil || !cp.FrozenAt.Equal(*prepared.FrozenAt) {
				t.Errorf("the derived copy %s keeps frozen_at %v, want its prepared copy's %v", cp.Key, cp.FrozenAt, prepared.FrozenAt)
			}
		}
		if cp.Role == campaignRolePrepare {
			args := tc.cluster.jobs[cp.Job].args
			if argAfter(args, "--mark-sql") != filepath.Join(tc.state, "inputs", "mark.sql") || argAfter(args, "--guard-sql") != filepath.Join(tc.state, "inputs", "guard.sql") ||
				argAfter(args, "--neighbour-prefix") != "example_neighbour_" {
				t.Errorf("the copy %s's prepare takes --mark-sql %q, --guard-sql %q and --neighbour-prefix %q, want the kept files and the prefix", cp.Key,
					argAfter(args, "--mark-sql"), argAfter(args, "--guard-sql"), argAfter(args, "--neighbour-prefix"))
			}
		}
		args := tc.cluster.jobs[cp.Recall.Attempts[0].Job].args
		if argAfter(args, "--command-file") != filepath.Join(inputs, "meaning-recall-check.sh") ||
			!slices.Equal(checkArgs(args, "--check-input"), []string{filepath.Join(inputs, "meaning-recall-check.md"),
				filepath.Join(inputs, "api__meaning_recall_check_test.go"), filepath.Join(inputs, "meaning_recall_contract_test.go.txt")}) {
			t.Errorf("the copy %s's check runs %q beside %q, want the kept files under their own names", cp.Key, argAfter(args, "--command-file"), checkArgs(args, "--check-input"))
		}
		env := map[string]string{}
		for _, kv := range checkArgs(args, "--check-env") {
			name, value, _ := strings.Cut(kv, "=")
			env[name] = value
		}
		want := map[string]string{"CB_RECALL_COPY_HOST": "10.1.0.7", "CB_RECALL_PROD_ADDRESS": "10.0.0.9",
			"CB_RECALL_HEAD_SHA": testFullServerCommit, "CB_RECALL_MAIN_SHA": testBaseCommit, "CB_RECALL_COPY_MULTIPLE": "10",
			"CB_RECALL_OUT": "/work/recall-private/output", "CB_RECALL_FILES": source,
			"CB_RECALL_BINARY_SHA256": recallRetentionHash([]byte("synthetic retained executable\n"))}
		if argAfter(args, "--check-dsn-env") != "CB_RECALL_COPY_DSN" || len(checkArgs(args, "--check-arg")) != 0 {
			t.Errorf("the copy %s's check takes DSN env %q and arguments %q, want CB_RECALL_COPY_DSN and environment-only inputs", cp.Key, argAfter(args, "--check-dsn-env"), checkArgs(args, "--check-arg"))
		}
		for _, name := range testCheckNames {
			want[campaignRecallEnv+strings.ToUpper(name)] = "3000"
		}
		want["CB_RECALL_NEIGHBOUR_PREFIX"], want["CB_RECALL_INSTANCE_PREFIX"] = "example_neighbour_", "example-scratch-"
		want["CB_RECALL_FROZEN_AT"] = cp.FrozenAt.UTC().Format(time.RFC3339Nano)
		if !maps.Equal(env, want) {
			t.Errorf("the copy %s's check takes environment %v, want its identities, depths, bounds, prefixes and freeze time %v", cp.Key, env, want)
		}
	}
	if derived == 0 {
		t.Fatalf("the campaign made no derived copy, whose check takes its prepared copy's frozen_at")
	}
}

func TestCampaignRerunsAnExitThreeThatRefusedNoInputItPassed(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, outcome string
	}{
		{"psql's error stop", "recall-error-stop"},
		{"psql's error stop once its readings began", "recall-error-after-readings"},
		{"the command's refusal of a name it was not passed", "recall-refused-unpassed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tc := newTestCampaign(t, map[string][]string{"recall/prepared": {c.outcome}})
			if err := tc.run(tc.start...); err != nil {
				t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
			}
			rc := copyOfState(tc.stateNow(), 1, tableCopyPrepared).Recall
			if len(rc.Attempts) != 2 || rc.Attempts[1].Host != rc.Attempts[0].Host || strings.Contains(rc.Attempts[0].Failure, "a fault of the campaign's inputs") ||
				!strings.Contains(tc.out.String(), "post its E and ERROR lines (post in "+rc.Attempts[0].Record+") for the check's owner") || rc.Passed == nil || !*rc.Passed {
				t.Errorf("the check is %+v, want no result posted for the check's owner, then one rerun on its host that passed; it printed:\n%s", rc, &tc.out)
			}
		})
	}
}

func TestCampaignTakesAServerCodeFixAsANewServerCommit(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-invalid"}})
	const head = "fedcba9876543210fedcba9876543210fedcba98"
	_ = tc.run(tc.start...)
	cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
	key := cp.Instance + "@" + stampUTC(testCampaignSnapshot)
	tc.tools.depths[head] = 3000
	newHead := []string{"-server-commit", head, "-base-commit", testBaseCommit, "-dispatch-image", "example.invalid/envoy-fix" + testDigest}
	if err := tc.run(append([]string{"-state", tc.state, "-resume", "-recall-fix", "example-scratch-none@" + stampUTC(testCampaignSnapshot) + "=dispatch://example/comment/x"}, newHead...)...); err == nil {
		t.Errorf("a server-code fix of no copy of the campaign was taken")
	}
	var exit exitStatusError
	err := tc.run(append([]string{"-state", tc.state, "-resume", "-recall-fix", key + "=dispatch://example/comment/graph-build-fix"}, newHead...)...)
	st := tc.stateNow()
	rc := copyOfState(st, 1, tableCopyPrepared).Recall
	switch {
	case !errors.As(err, &exit) || exit.status != campaignExitNextDump || st.Config.ServerCommit != head || st.Dumps[0].Done == "":
		t.Fatalf("the server-code fix ended with %v, server commit %s and dump 1 done %q, want the dump ended and the next at %s; it printed:\n%s",
			err, st.Config.ServerCommit, st.Dumps[0].Done, head, &tc.out)
	case rc.File != "" || rc.Held != "" || rc.HostLost == "":
		t.Errorf("the fixed copy's check is %+v, want its runs moved to the next dump, no longer held", rc)
	}
	if last := tc.tools.reports[len(tc.tools.reports)-1]; !slices.Contains(last, cp.Instance+"@"+stampUTC(testCampaignSnapshot)) ||
		slices.ContainsFunc(last, func(a string) bool { return strings.HasPrefix(a, cp.Instance+"=") }) {
		t.Errorf("the last shapes-report took %v, want the fixed copy's runs moved with -host-lost and its invalid record gone", last)
	}
	snapshot := tc.clock.now().Truncate(time.Second)
	err = tc.run("-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/"+snapshot.Format(time.RFC3339)+"/",
		"-dump-snapshot", snapshot.Format(time.RFC3339), "-title-check-accept", testTitleColumns)
	st = tc.stateNow()
	if len(st.Dumps) != 2 || st.Dumps[1].ServerCommit != head {
		t.Fatalf("the next dump is %+v, want it at the fix's server commit %s; the campaign ended with %v and printed:\n%s", st.Dumps, head, err, &tc.out)
	}
	for _, cp := range st.Dumps[1].Copies {
		rc := cp.Recall
		if rc == nil || rc.Passed == nil || !*rc.Passed || rc.ServerCommit != head {
			t.Errorf("dump 2's copy %s's check is %+v, want one that passed at %s", cp.Key, cp.Recall, head)
			continue
		}
	}
	for _, shape := range cp.Shapes {
		if !slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool {
			return j.Role == campaignRoleShape && j.Dump == 2 && j.Shape == shape && j.Kind == shapeKindFirst && j.Judged
		}) {
			t.Errorf("no first run of %s, which the fixed copy serves, was judged on dump 2, at the fix's server commit", shape)
		}
	}
	if err != nil || st.Outcome == nil || st.Outcome.Named == "" {
		t.Errorf("the campaign at the fix's server commit ended with %v and the outcome %+v, want a named shape; it printed:\n%s", err, st.Outcome, &tc.out)
	}
}
