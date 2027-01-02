package scripts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	holdBoundScript     = "hold-bound.sh"
	holdBoundCommitTest = "TestAHoldStopsEveryPathWithinTheBoundOfItsCommit"
	holdBoundRenewTest  = "TestTheLastAdmissionIsUnderOneHourThreeMinutesAfterTheLastConfirmation"
	holdBoundRelayTest  = "TestARelaySocketOfAHeldPersonStopsWithinTenSecondsOfTheCommit"
	holdBoundDispatchOK = "ok\tgithub.com/sjawhar/envoy/cmd/dispatch\t1.000s\n"
	holdBoundListenerOK = "ok\tgithub.com/sjawhar/envoy/cmd/listener\t1.000s\n"
	holdBoundBadRows    = "a bound row failed, or its verdict line is missing or repeated\n"
	holdBoundUnseen     = "c-bound is INCONCLUSIVE: a bound row could not see its bound, and that is not a pass\n"
)

const holdBoundGo = `#!/bin/bash
expected=(test -C packages/envoy -tags testhooks ./cmd/dispatch ./cmd/listener -run '^TestAHoldStopsEveryPathWithinTheBoundOfItsCommit$|^TestTheLastAdmissionIsUnderOneHourThreeMinutesAfterTheLastConfirmation$|^TestARelaySocketOfAHeldPersonStopsWithinTenSecondsOfTheCommit$' -count=1 -timeout 20m -v)
reject() { printf 'unexpected go invocation (%s): %s\n' "$PWD" "$*" >&2; exit 99; }
[[ ! -e $HOLD_BOUND_CALL ]] || reject "$@"
printf 'go\n' > "$HOLD_BOUND_CALL"
[[ . -ef $HOLD_BOUND_ROOT && -d packages/envoy && $# -eq ${#expected[@]} ]] || reject "$@"
for arg in "${expected[@]}"; do
    [[ $1 == "$arg" ]] || reject "$@"
    shift
done
printf '%s' "$HOLD_BOUND_OUTPUT"
exit "$HOLD_BOUND_EXIT"
`

func TestHoldBoundMatchesVerificationV66(t *testing.T) {
	t.Parallel()
	script, err := os.ReadFile(holdBoundScript)
	if err != nil {
		t.Fatalf("read %s: %v", holdBoundScript, err)
	}
	shebang, body, ok := bytes.Cut(script, []byte("\n"))
	if !ok || string(shebang) != "#!/usr/bin/env bash" {
		t.Fatalf("%s starts with %q, want Bash shebang", holdBoundScript, shebang)
	}
	const want = "541569ff7089b0f281b874de4723c1aec82b4612a0202f0decedb6d6c3151ecb"
	got := fmt.Sprintf("%x", sha256.Sum256(body))
	if got != want {
		t.Fatalf("verification v66 body SHA-256 = %s, want %s", got, want)
	}
	t.Logf("verification v66 body SHA-256 = %s", got)
}

func TestHoldBound(t *testing.T) {
	t.Parallel()
	repo, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(repo, "packages", "envoy", "scripts", holdBoundScript)
	if _, err := os.Stat(script); err != nil {
		t.Fatalf("locate %s: %v", holdBoundScript, err)
	}

	bin := t.TempDir()
	for _, name := range []string{"bash", "awk", "grep", "tr"} {
		tool, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		tool, err = filepath.Abs(tool)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(tool, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(holdBoundGo), 0o755); err != nil {
		t.Fatal(err)
	}

	passLine := func(name string) string { return "--- PASS: " + name + " (1.00s)\n" }
	failLine := func(name string) string { return "--- FAIL: " + name + " (1.00s)\n" }
	verdict := func(status, name string) string { return "BOUND ROW VERDICT: " + status + " " + name + "\n" }

	var passing strings.Builder
	for _, group := range []struct {
		name string
		rows []string
	}{
		{holdBoundCommitTest, []string{
			"Dispatch_dsp_token", "Dispatch_Cipher_token", "Cipher_session_route", "Cipher_token_exchange",
			"Envoy_listener", "NATS_connection", "Dispatch_socket_with_a_check_in_flight",
			"airlock_call_with_the_read_at_its_deadline", "Envoy_listener_relay_socket",
		}},
		{holdBoundRenewTest, []string{"slow", "fast"}},
	} {
		for _, row := range group.rows {
			passing.WriteString(verdict("PASS", group.name+"/"+row))
		}
		passing.WriteString(passLine(group.name))
		for _, row := range group.rows {
			passing.WriteString("    " + passLine(group.name+"/"+row))
		}
	}
	passing.WriteString("PASS\n" + holdBoundDispatchOK + passLine(holdBoundRelayTest) + "PASS\n" + holdBoundListenerOK)
	allPass := passing.String()

	const dispatchFail = "FAIL\nFAIL\tgithub.com/sjawhar/envoy/cmd/dispatch\t1.000s\n"
	rowFailure := func(parent, row, status, detail string) string {
		name := parent + "/" + row
		return strings.NewReplacer(
			verdict("PASS", name), detail+verdict(status, name),
			passLine(parent), failLine(parent),
			passLine(name), failLine(name),
			"PASS\n"+holdBoundDispatchOK, dispatchFail,
		).Replace(allPass)
	}
	cipher := holdBoundCommitTest + "/Cipher_token_exchange"
	inconclusive := rowFailure(holdBoundCommitTest, "Cipher_token_exchange", "INCONCLUSIVE", "")
	listenerFail := "FAIL\nFAIL\tgithub.com/sjawhar/envoy/cmd/listener\t1.000s\n"
	noOK := "no ok line for github.com/sjawhar/envoy/cmd/listener\n"
	outsideRows := "go test failed outside the bound rows\n"
	skipped := "a test skipped\n"
	cipherLate := "    Cipher_token_exchange: last admission commit+60s exceeds 10s\n"
	listenerLate := "    Envoy_listener: last admission commit+9s exceeds 8s\n"
	relayLate := "    relay socket still admitted at commit+10s with a 60s check interval\n"
	renewLate := "    slow: last admission confirmation+3746s exceeds 3745s\n"
	noTests := "testing: warning: no tests to run\nPASS\nok\tgithub.com/sjawhar/envoy/cmd/dispatch\t0.001s [no tests to run]\n" +
		"testing: warning: no tests to run\nPASS\nok\tgithub.com/sjawhar/envoy/cmd/listener\t0.001s [no tests to run]\n"
	cases := []struct {
		name       string
		goOutput   string
		goExit     int
		unsetDB    string
		wantExit   int
		wantSuffix string
		decisive   string
	}{
		{name: "all_pass", goOutput: allPass},
		{
			name:     "cipher_exchange_reuses_answer_for_60_seconds",
			goOutput: rowFailure(holdBoundCommitTest, "Cipher_token_exchange", "FAIL", cipherLate),
			goExit:   1, wantExit: 1, wantSuffix: holdBoundBadRows,
			decisive: cipherLate + verdict("FAIL", cipher),
		},
		{
			name:     "envoy_listener_reuses_expired_answer",
			goOutput: rowFailure(holdBoundCommitTest, "Envoy_listener", "FAIL", listenerLate),
			goExit:   1, wantExit: 1, wantSuffix: holdBoundBadRows,
			decisive: listenerLate + verdict("FAIL", holdBoundCommitTest+"/Envoy_listener"),
		},
		{
			name: "relay_socket_checks_every_60_seconds",
			goOutput: strings.NewReplacer(
				passLine(holdBoundRelayTest), relayLate+failLine(holdBoundRelayTest),
				"PASS\n"+holdBoundListenerOK, listenerFail,
			).Replace(allPass),
			goExit: 1, wantExit: 1, wantSuffix: outsideRows,
			decisive: relayLate + failLine(holdBoundRelayTest),
		},
		{
			name:     "signin_renews_only_after_two_hours",
			goOutput: rowFailure(holdBoundRenewTest, "slow", "FAIL", renewLate),
			goExit:   1, wantExit: 1, wantSuffix: holdBoundBadRows,
			decisive: renewLate + verdict("FAIL", holdBoundRenewTest+"/slow"),
		},
		{
			name: "probe_skips_its_first_200",
			goOutput: rowFailure(holdBoundCommitTest, "Dispatch_dsp_token", "FAIL",
				"    Dispatch_dsp_token: no admission before the commit\n"),
			goExit: 1, wantExit: 1, wantSuffix: holdBoundBadRows,
			decisive: "Dispatch_dsp_token: no admission before the commit",
		},
		{
			name: "fatal_right_after_rig_starts",
			goOutput: "    rig: fatal immediately after startup\n" + failLine(holdBoundCommitTest) +
				dispatchFail + passLine(holdBoundRelayTest) + "PASS\n" + holdBoundListenerOK,
			goExit: 1, wantExit: 1, wantSuffix: holdBoundBadRows,
			decisive: "rig: fatal immediately after startup",
		},
		{name: "missing_test_name", goOutput: strings.Replace(allPass, passLine(holdBoundRelayTest), "", 1), wantExit: 1, wantSuffix: "no pass: " + holdBoundRelayTest + "\n"},
		{name: "missing_subtest_pass", goOutput: strings.Replace(allPass, "    "+passLine(cipher), "", 1), wantExit: 1, wantSuffix: "no pass: " + cipher + "\n"},
		{name: "missing_verdict", goOutput: strings.Replace(allPass, verdict("PASS", cipher), "", 1), wantExit: 1, wantSuffix: holdBoundBadRows},
		{name: "duplicate_verdict", goOutput: allPass + verdict("PASS", cipher), wantExit: 1, wantSuffix: holdBoundBadRows},
		{name: "failing_verdict_with_go_exit_zero", goOutput: strings.Replace(allPass, verdict("PASS", cipher), verdict("FAIL", cipher), 1), wantExit: 1, wantSuffix: holdBoundBadRows},
		{name: "unlisted_verdict", goOutput: allPass + verdict("PASS", "TestUnlisted/extra"), wantExit: 1, wantSuffix: holdBoundBadRows},
		{name: "skipped", goOutput: strings.Replace(allPass, passLine(holdBoundRelayTest), "--- SKIP: "+holdBoundRelayTest+" (0.00s)\n", 1), wantExit: 1, wantSuffix: skipped},
		{name: "no_tests", goOutput: noTests, wantExit: 1, wantSuffix: holdBoundBadRows, decisive: "[no tests to run]"},
		{name: "dispatch_database_unset", unsetDB: "DISPATCH_TEST_DATABASE_URL", wantExit: 1, wantSuffix: "DISPATCH_TEST_DATABASE_URL is unset\n"},
		{name: "broker_database_unset", unsetDB: "BROKER_TEST_DATABASE_URL", wantExit: 1, wantSuffix: "BROKER_TEST_DATABASE_URL is unset\n"},
		{name: "inconclusive_alone", goOutput: inconclusive, goExit: 1, wantExit: 2, wantSuffix: verdict("INCONCLUSIVE", cipher) + holdBoundUnseen},
		{name: "inconclusive_with_failed_listener_package", goOutput: strings.Replace(inconclusive, "PASS\n"+holdBoundListenerOK, listenerFail, 1), goExit: 1, wantExit: 1, wantSuffix: noOK, decisive: "FAIL\tgithub.com/sjawhar/envoy/cmd/listener"},
		{name: "inconclusive_with_unrelated_failed_parent", goOutput: strings.Replace(inconclusive, dispatchFail, failLine("TestUnrelatedParent")+dispatchFail, 1), goExit: 1, wantExit: 1, wantSuffix: "a test failed outside the INCONCLUSIVE rows: TestUnrelatedParent\n"},
		{name: "inconclusive_with_go_exit_zero", goOutput: inconclusive, wantExit: 1, wantSuffix: "go test passed though a row is INCONCLUSIVE\n"},
		{name: "inconclusive_with_skip", goOutput: strings.Replace(inconclusive, dispatchFail, "--- SKIP: TestUnrelated (0.00s)\n"+dispatchFail, 1), goExit: 1, wantExit: 1, wantSuffix: skipped},
		{name: "inconclusive_without_other_parent_pass", goOutput: strings.Replace(inconclusive, passLine(holdBoundRelayTest), "", 1), goExit: 1, wantExit: 1, wantSuffix: "no pass: " + holdBoundRelayTest + "\n"},
		{name: "inconclusive_without_other_row_pass", goOutput: strings.Replace(inconclusive, "    "+passLine(holdBoundCommitTest+"/Envoy_listener"), "", 1), goExit: 1, wantExit: 1, wantSuffix: "no pass: " + holdBoundCommitTest + "/Envoy_listener\n"},
		{name: "inconclusive_without_dispatch_failure_footer", goOutput: strings.Replace(inconclusive, dispatchFail, "FAIL\n", 1), goExit: 1, wantExit: 1, wantSuffix: "cmd/dispatch did not end with a normal FAIL line\n"},
		{name: "inconclusive_without_row_failure", goOutput: strings.Replace(inconclusive, "    "+failLine(cipher), "", 1), goExit: 1, wantExit: 1, wantSuffix: "no failure record for " + cipher + "\n"},
		{name: "inconclusive_without_parent_failure", goOutput: strings.Replace(inconclusive, failLine(holdBoundCommitTest), "", 1), goExit: 1, wantExit: 1, wantSuffix: "no failure record for " + holdBoundCommitTest + "\n"},
		{name: "inconclusive_with_panic", goOutput: inconclusive + "panic: fixture panic\n", goExit: 1, wantExit: 1, wantSuffix: "a test panicked\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := t.TempDir()
			calls := filepath.Join(fixture, "go.calls")
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, script)
			cmd.Dir = repo
			cmd.Env = []string{
				"PATH=" + bin, "HOME=" + fixture, "LC_ALL=C",
				"HOLD_BOUND_CALL=" + calls, "HOLD_BOUND_ROOT=" + repo,
				"HOLD_BOUND_OUTPUT=" + tc.goOutput, "HOLD_BOUND_EXIT=" + strconv.Itoa(tc.goExit),
			}
			for _, db := range []string{"DISPATCH_TEST_DATABASE_URL", "BROKER_TEST_DATABASE_URL"} {
				if db != tc.unsetDB {
					cmd.Env = append(cmd.Env, db+"=fixture")
				}
			}

			out, err := cmd.CombinedOutput()
			if err != nil && (cmd.ProcessState == nil || cmd.ProcessState.ExitCode() == -1) {
				t.Fatalf("run %s: %v\n%s", holdBoundScript, err, out)
			}
			gotExit := cmd.ProcessState.ExitCode()
			if want := tc.goOutput + tc.wantSuffix; gotExit != tc.wantExit || string(out) != want {
				t.Errorf("exit = %d, want %d\noutput:\n%swant:\n%s", gotExit, tc.wantExit, out, want)
			}
			if gotExit == 0 {
				t.Logf("script exit 0, %d PASS lines and %d PASS row verdicts",
					strings.Count(string(out), "--- PASS: "), strings.Count(string(out), "BOUND ROW VERDICT: PASS "))
			} else {
				extra, _ := strings.CutPrefix(string(out), tc.goOutput)
				if tc.decisive != "" && strings.Contains(string(out), tc.decisive) {
					extra = strings.TrimSpace(tc.decisive) + "\n" + extra
				}
				t.Logf("script exit %d, output evidence %q", gotExit, strings.TrimSpace(extra))
			}

			called, err := os.ReadFile(calls)
			if tc.unsetDB != "" {
				if !os.IsNotExist(err) {
					t.Errorf("go called with %s unset: call log %q, error %v", tc.unsetDB, called, err)
				}
			} else if err != nil || string(called) != "go\n" {
				t.Errorf("expected one go invocation: call log %q, error %v", called, err)
			}
		})
	}
}
