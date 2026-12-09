package prtitle

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// standInServer names the fake GitHub a stand-in `gh` forwards to. The test binary is that
// stand-in when its environment names one (TestMain), so the gh transport runs the same
// selector against the same fake as the HTTP transport.
const standInServer = "PRTITLE_TEST_GH_SERVER"

func TestMain(m *testing.M) {
	if server := os.Getenv(standInServer); server != "" {
		os.Exit(standInGH(server, os.Args[1:]))
	}
	os.Exit(m.Run())
}

// standInGH answers `gh api --include --method M -H h ... <path> [--input -]` as gh does: the
// status line, each header line ending in CRLF, a blank line and the body on stdout, and exit
// status 1 with a line on stderr for an HTTP error. It refuses any other argument, so a change of
// the transport's command line fails the row that uses it.
func standInGH(server string, args []string) int {
	if len(args) == 0 || args[0] != "api" {
		fmt.Fprintln(os.Stderr, "stand-in gh: only `gh api` is served")
		return 2
	}
	var method, path string
	var input bool
	header := http.Header{}
	include := false
	for i := 1; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "--include":
			include = true
		case arg == "--method" && i+1 < len(args):
			i++
			method = args[i]
		case arg == "-H" && i+1 < len(args):
			i++
			key, value, _ := strings.Cut(args[i], ":")
			header.Set(key, strings.TrimSpace(value))
		case arg == "--input" && i+1 < len(args) && args[i+1] == "-":
			i++
			input = true
		case !strings.HasPrefix(arg, "-") && path == "":
			path = arg
		default:
			fmt.Fprintf(os.Stderr, "stand-in gh: unexpected argument %q\n", arg)
			return 2
		}
	}
	if !include || method == "" || path == "" {
		fmt.Fprintln(os.Stderr, "stand-in gh: --include, --method and a path are required")
		return 2
	}
	var body io.Reader = http.NoBody
	if input {
		data, _ := io.ReadAll(os.Stdin)
		body = bytes.NewReader(data)
	}
	request, err := http.NewRequest(method, server+"/"+strings.TrimPrefix(path, "/"), body)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	request.Header = header
	request.Header.Set("Authorization", "Bearer "+testToken)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer response.Body.Close()
	data, _ := io.ReadAll(response.Body)
	fmt.Printf("HTTP/2.0 %s\n", response.Status)
	for _, key := range slices.Sorted(maps.Keys(response.Header)) {
		fmt.Printf("%s: %s\r\n", key, strings.Join(response.Header[key], ", "))
	}
	fmt.Print("\r\n")
	_, _ = os.Stdout.Write(data)
	if response.StatusCode >= 400 {
		fmt.Fprintf(os.Stderr, "gh: %s (HTTP %d)\n", http.StatusText(response.StatusCode), response.StatusCode)
		return 1
	}
	return 0
}

func TestRepairSelection(t *testing.T) {
	t.Run("a stale failure is re-run once, for an edit after its job started", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		got := f.repairer(true, -1).Edit(t.Context(), EditRequest{PullRequest: pull4843, Head: head4843, EditedAt: at(t, "2026-11-25T22:10:33Z")})
		expect(t, got, want{result: Repaired, pull: pull4843, run: run4843, attempt: 1, newAttempt: 2, editedAt: "2026-11-25T22:10:33Z", source: "flag"})
		if stamp(got.AttemptStartedAt) != "2026-11-22T02:15:47Z" || stamp(got.JobStartedAt) != "2026-11-22T02:16:38Z" {
			t.Errorf("attempt started %s and its job %s, want the run's 02:15:47 and the row's 02:16:38", stamp(got.AttemptStartedAt), stamp(got.JobStartedAt))
		}
		if posts := f.count("POST /repos/"); posts != 1 || f.count(rerunRequest(run4843)) != 1 {
			t.Errorf("requests %v: want the one native re-run of %d", f.recorded(), run4843)
		}
		if got.Error != nil {
			t.Errorf("error %+v on a repair", got.Error)
		}
	})

	t.Run("without --edited-at the edit is the newest body edit read live", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		got := f.repairer(true, -1).Edit(t.Context(), EditRequest{PullRequest: pull4843, Head: head4843})
		expect(t, got, want{result: Repaired, run: run4843, attempt: 1, newAttempt: 2, editedAt: "2026-11-25T22:10:33Z", source: "body"})
		if f.count("POST /graphql") != 1 {
			t.Errorf("requests %v: want one read of the edit history", f.recorded())
		}
	})

	t.Run("a title rename newer than the body edit is the edit, and skipped runs carry no row", func(t *testing.T) {
		f := newFake(t)
		title7358(f, false)
		got := f.repairer(true, -1).Edit(t.Context(), EditRequest{PullRequest: pull7358, Head: head7358})
		expect(t, got, want{result: Repaired, run: failed7358, attempt: 1, newAttempt: 2, editedAt: "2026-12-05T22:26:47Z", source: "title"})
		if got.Base != "scratch/infra-7988/r1-main" {
			t.Errorf("base %q, want the stacked base", got.Base)
		}
		if f.count(rerunRequest(failed7358)) != 1 || f.count("POST /repos/") != 1 {
			t.Errorf("requests %v: want only the re-run of %d", f.recorded(), failed7358)
		}
	})

	t.Run("a dry run reports the re-run it would request and makes none", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		got := f.repairer(false, -1).Edit(t.Context(), EditRequest{PullRequest: pull4843, Head: head4843, EditedAt: at(t, "2026-11-25T22:10:33Z")})
		expect(t, got, want{result: WouldRepair, run: run4843, attempt: 1})
		if f.count("POST /repos/") != 0 {
			t.Errorf("requests %v: a dry run wrote", f.recorded())
		}
	})

	t.Run("a cancellation is re-run for an edit after it", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		f.run(run4843)["conclusion"] = "cancelled"
		f.row(head4843, row4843)["conclusion"] = "cancelled"
		got := f.repairer(true, -1).Edit(t.Context(), EditRequest{PullRequest: pull4843, Head: head4843, EditedAt: at(t, "2026-11-25T22:10:33Z")})
		expect(t, got, want{result: Repaired, run: run4843, attempt: 1, newAttempt: 2})
		if got.Conclusion != "cancelled" {
			t.Errorf("conclusion %q, want cancelled", got.Conclusion)
		}
	})

	t.Run("timed_out counts as failure", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		f.run(run4843)["conclusion"] = "timed_out"
		got := f.repairer(true, -1).Edit(t.Context(), EditRequest{PullRequest: pull4843, Head: head4843, EditedAt: at(t, "2026-11-25T22:10:33Z")})
		expect(t, got, want{result: Repaired, run: run4843, attempt: 1, newAttempt: 2})
	})

	t.Run("a successful legacy row is left alone, with no check-run read", func(t *testing.T) {
		f := newFake(t)
		passed7313(f)
		got := f.repairer(true, -1).Edit(t.Context(), EditRequest{PullRequest: pull7313, Head: head7313, EditedAt: at(t, "2026-12-05T21:16:47Z")})
		expect(t, got, want{result: LegacyPassed, run: 47566103275, attempt: 1})
		if f.count("POST ") != 0 || f.count("GET /repos/"+testRepo+"/commits/") != 0 {
			t.Errorf("requests %v: want neither a write nor a check-run read", f.recorded())
		}
	})

	t.Run("cancelled runs that never started their job are no rows", func(t *testing.T) {
		f := newFake(t)
		passed7313(f)
		f.dropRun(47566103275)
		got := f.repairer(true, -1).Edit(t.Context(), EditRequest{PullRequest: pull7313, Head: head7313, EditedAt: at(t, "2026-12-05T21:16:47Z")})
		expect(t, got, want{result: LegacyPassed, run: 47565577634, attempt: 1})
		if f.count("POST ") != 0 || f.count("GET /repos/"+testRepo+"/commits/"+head7313+"/check-runs") != 1 {
			t.Errorf("requests %v: want one check-run read and no write", f.recorded())
		}
	})

	t.Run("a failed run that made no check run is no legacy row", func(t *testing.T) {
		f := newFake(t)
		fork2653(f)
		got := f.repairer(true, -1).Edit(t.Context(), EditRequest{PullRequest: pull2653, Head: head2653, EditedAt: at(t, "2026-12-01T00:00:00Z")})
		expect(t, got, want{result: NoLegacyRun})
		if f.count("POST ") != 0 {
			t.Errorf("requests %v: a run with no row was re-run", f.recorded())
		}
	})

	t.Run("a run of another workflow, event or pull request at the head is not the legacy run", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		newer := loadObject(t, "run-44975262467.json")
		newer["id"] = json.Number("44975262999")
		newer["path"] = ".github/workflows/ci.yaml"
		f.runs = append(f.runs, newer)
		review := loadObject(t, "run-44975262467.json")
		review["id"] = json.Number("44975263000")
		review["event"] = "pull_request_review"
		f.runs = append(f.runs, review)
		other := loadObject(t, "run-44975262467.json")
		other["id"] = json.Number("44975263001")
		other["pull_requests"].([]any)[0].(object)["number"] = json.Number("9999")
		f.runs = append(f.runs, other)
		got := f.repairer(true, -1).Edit(t.Context(), EditRequest{PullRequest: pull4843, Head: head4843, EditedAt: at(t, "2026-11-25T22:10:33Z")})
		expect(t, got, want{result: Repaired, run: run4843, attempt: 1, newAttempt: 2})
	})

	t.Run("every page of the head's runs is read", func(t *testing.T) {
		f := newFake(t)
		title7358(f, false)
		f.runsPage = 2
		got := f.repairer(false, -1).Edit(t.Context(), EditRequest{PullRequest: pull7358, Head: head7358})
		expect(t, got, want{result: WouldRepair, run: failed7358, attempt: 1})
		if f.count("GET /repositories/"+repositoryID+"/actions/workflows/pr-title.yaml/runs?") != 2 {
			t.Errorf("requests %v: want the two next pages from the Link header", f.recorded())
		}
	})

	t.Run("a run's run_started_at is its newest attempt's", func(t *testing.T) {
		var run, first, second workflowRun
		for name, into := range map[string]*workflowRun{"run-44975093685.json": &run, "run-44975093685-attempt-1.json": &first, "run-44975093685-attempt-2.json": &second} {
			if err := json.Unmarshal(load(t, name), into); err != nil {
				t.Fatal(err)
			}
		}
		if run.RunAttempt != 2 || !run.RunStartedAt.Equal(second.RunStartedAt) || run.RunStartedAt.Equal(first.RunStartedAt) {
			t.Errorf("run attempt %d started %s; attempt 1 %s, attempt 2 %s", run.RunAttempt, run.RunStartedAt, first.RunStartedAt, second.RunStartedAt)
		}
		if run.CheckSuiteID != first.CheckSuiteID || run.CheckSuiteID != second.CheckSuiteID {
			t.Errorf("check suites %d, %d, %d: a re-run attempt keeps its run's suite", run.CheckSuiteID, first.CheckSuiteID, second.CheckSuiteID)
		}
	})

	t.Run("the gh transport runs the same selection", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		program, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(standInServer, f.server.URL)
		repairer := &Repairer{Client: NewClient(GHTransport(program), GitHubAPI, -1), Repository: testRepo, Apply: true}
		got := repairer.Edit(t.Context(), EditRequest{PullRequest: pull4843, Head: head4843})
		expect(t, got, want{result: Repaired, run: run4843, attempt: 1, newAttempt: 2, editedAt: "2026-11-25T22:10:33Z", source: "body"})
		if got.Rate == nil || got.Rate.Limit != 15000 || got.Rate.Resource != "core" {
			t.Errorf("rate %+v: want the REST budget gh's headers carried", got.Rate)
		}
	})
}

// These cases exercise Edit, not the run-list helper: a truncated history must not become
// no-legacy-run, and a splittable history must still repair the failed row behind skipped runs.
func TestRepairRunHistoryCompleteness(t *testing.T) {
	for _, shape := range []string{"splittable", "short", "duplicate", "exact-second", "budget", "refused"} {
		t.Run(shape, func(t *testing.T) {
			f := newFake(t)
			titleRunHistory(f, shape)
			floor := -1
			if shape == "budget" {
				floor = 100
			}
			got := f.repairer(true, floor).Edit(t.Context(), EditRequest{PullRequest: pull7358, Head: head7358})
			switch shape {
			case "splittable":
				expect(t, got, want{result: Repaired, pull: pull7358, run: failed7358, attempt: 1, newAttempt: 2})
				if accepted := f.accepted(); !slices.Equal(accepted, []int64{failed7358}) {
					t.Errorf("accepted re-runs %v: want the failed title row behind 1000 skipped base-only runs", accepted)
				}
			default:
				result := Error
				if shape == "budget" {
					result = Budget
				}
				expect(t, got, want{result: result, pull: pull7358})
				if !got.Unanswered() {
					t.Errorf("outcome %+v: incomplete history was reported as an answered selection", got)
				}
				if len(f.accepted()) != 0 || f.count("POST /repos/") != 0 {
					t.Errorf("requests %v: an incomplete history requested a re-run", f.recorded())
				}
			}
		})
	}
}

func TestCutoverRunHistoryCompleteness(t *testing.T) {
	for _, shape := range []string{"splittable", "short", "duplicate", "exact-second", "budget", "refused"} {
		t.Run(shape, func(t *testing.T) {
			f := newFake(t)
			titleRunHistory(f, shape)
			f.open = []object{openNode(pull7358, "scratch/infra-7988/r1-main", head7358)}
			floor := -1
			if shape == "budget" {
				floor = 100
			}
			repairer := f.repairer(false, floor)
			inventory := repairer.Inventory(t.Context(), *at(t, "2026-12-06T00:00:00Z"))
			if inventory.PullRequests != 1 || len(inventory.Outcomes) != 1 {
				t.Fatalf("inventory %+v: want the one stacked-base pull request's outcome", inventory)
			}
			if shape == "splittable" {
				expect(t, inventory.Outcomes[0], want{result: WouldRepair, pull: pull7358, run: failed7358, attempt: 1})
				if !inventory.Complete || len(inventory.Incomplete) != 0 {
					t.Errorf("inventory %+v: a splittable history omitted the failed title row", inventory)
				}
			} else {
				result := Error
				if shape == "budget" {
					result = Budget
				}
				expect(t, inventory.Outcomes[0], want{result: result, pull: pull7358})
				if inventory.Complete || len(inventory.Incomplete) == 0 {
					t.Errorf("inventory complete %v (%v): incomplete run history was accepted as complete", inventory.Complete, inventory.Incomplete)
				}
				if _, err := repairer.ApplyInventory(t.Context(), inventory); err == nil {
					t.Error("an inventory with incomplete run history was accepted for apply")
				}
			}
			if f.count("POST /repos/") != 0 {
				t.Errorf("requests %v: inventory or its refused apply requested a re-run", f.recorded())
			}
		})
	}
}

func TestRepairHeadChanged(t *testing.T) {
	t.Run("an edit for a head the pull request has left", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		f.pulls[pull4843]["head"].(object)["sha"] = head7313
		got := f.repairer(true, -1).Edit(t.Context(), EditRequest{PullRequest: pull4843, Head: head4843, EditedAt: at(t, "2026-11-25T22:10:33Z")})
		expect(t, got, want{result: ChangedHead, pull: pull4843})
		if requests := f.recorded(); len(requests) != 1 || requests[0] != "GET /repos/"+testRepo+"/pulls/4843" {
			t.Errorf("requests %v: want only the pull request's read", requests)
		}
	})

	t.Run("a closed pull request", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		f.pulls[pull4843]["state"] = "closed"
		got := f.repairer(true, -1).Edit(t.Context(), EditRequest{PullRequest: pull4843, Head: head4843, EditedAt: at(t, "2026-11-25T22:10:33Z")})
		expect(t, got, want{result: Closed, pull: pull4843})
		if f.count("POST ") != 0 {
			t.Errorf("requests %v: a closed pull request's run was re-run", f.recorded())
		}
	})

	t.Run("a pull request that cannot be read is an error, never a success", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		delete(f.pulls, pull4843)
		got := f.repairer(true, -1).Edit(t.Context(), EditRequest{PullRequest: pull4843, Head: head4843, EditedAt: at(t, "2026-11-25T22:10:33Z")})
		expect(t, got, want{result: Error, pull: pull4843})
		if got.Error == nil || got.Error.Status != http.StatusNotFound || got.Error.Message != "Not Found" {
			t.Errorf("error %+v, want GitHub's 404 and its message", got.Error)
		}
	})

	t.Run("a completed run whose pull request has moved on", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		f.pulls[pull4843]["head"].(object)["sha"] = head7313
		got := f.repairer(true, -1).Completion(t.Context(), run4843)
		expect(t, got, want{result: ChangedHead, pull: pull4843})
		if got.Head != head4843 || got.TriggerRun != run4843 {
			t.Errorf("head %s, trigger %d: want the run's own", got.Head, got.TriggerRun)
		}
		if f.count("POST /repos/") != 0 {
			t.Errorf("requests %v: re-ran for a changed head", f.recorded())
		}
	})

	t.Run("an inventory tuple whose head moved before the apply", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		f.open = []object{openNode(pull4843, "main", head4843)}
		inventory := f.repairer(false, -1).Inventory(t.Context(), *at(t, "2026-12-06T00:00:00Z"))
		f.pulls[pull4843]["head"].(object)["sha"] = head7313
		applied, err := f.repairer(true, -1).ApplyInventory(t.Context(), inventory)
		if err != nil {
			t.Fatal(err)
		}
		if len(applied.Outcomes) != 1 {
			t.Fatalf("outcomes %+v: want the one frozen tuple", applied.Outcomes)
		}
		expect(t, applied.Outcomes[0], want{result: ChangedHead, pull: pull4843})
		if f.count("POST /repos/") != 0 {
			t.Errorf("requests %v: re-ran for a changed head", f.recorded())
		}
	})
}

func TestRepairLateCompletion(t *testing.T) {
	t.Run("an attempt still running at the edit is deferred, then repaired when it completes", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		run := f.run(run4843)
		run["status"], run["conclusion"] = "in_progress", nil
		row := f.row(head4843, row4843)
		row["status"], row["conclusion"] = "in_progress", nil

		edit := f.repairer(true, -1).Edit(t.Context(), EditRequest{PullRequest: pull4843, Head: head4843, EditedAt: at(t, "2026-11-25T22:10:33Z")})
		expect(t, edit, want{result: Deferred, run: run4843, attempt: 1})
		if f.count("POST /repos/") != 0 {
			t.Fatalf("requests %v: the edit job requested a re-run of a running attempt", f.recorded())
		}

		run["status"], run["conclusion"] = "completed", "failure"
		row["status"], row["conclusion"] = "completed", "failure"
		late := f.repairer(true, -1).Completion(t.Context(), run4843)
		expect(t, late, want{result: Repaired, pull: pull4843, run: run4843, attempt: 1, newAttempt: 2, editedAt: "2026-11-25T22:10:33Z", source: "body"})
		if late.TriggerRun != run4843 || late.Head != head4843 {
			t.Errorf("trigger %d head %s: want the completed run's", late.TriggerRun, late.Head)
		}
		if f.count(rerunRequest(run4843)) != 1 || f.count("GET /repos/"+testRepo+"/pulls?state=open&head=cybermonklabs%3Afix%2Ftestnats-growth-reload-race") != 1 {
			t.Errorf("requests %v: want the head branch's open pull requests read and one re-run", f.recorded())
		}
	})

	t.Run("a fork's completed run maps by its head branch, and its run made no row", func(t *testing.T) {
		f := newFake(t)
		fork2653(f)
		got := f.repairer(true, -1).Completion(t.Context(), run2653)
		expect(t, got, want{result: NoLegacyRun, pull: pull2653})
		if f.count("GET /repos/"+testRepo+"/pulls?state=open&head=example-fork-owner%3Adispatch%2Fartifact-comments") != 1 || f.count("POST ") != 0 {
			t.Errorf("requests %v: want the fork branch's pull request read and no write", f.recorded())
		}
	})

	t.Run("no open pull request at the run's head is ambiguous", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		f.pulls[pull4843]["state"] = "closed"
		got := f.repairer(true, -1).Completion(t.Context(), run4843)
		expect(t, got, want{result: Ambiguous})
		if f.count("POST ") != 0 {
			t.Errorf("requests %v: re-ran with no pull request", f.recorded())
		}
	})

	t.Run("two open pull requests at the run's head are ambiguous", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		second := loadObject(t, "pull-4843.include.txt")
		second["number"] = json.Number("4844")
		second["base"].(object)["ref"] = "legion/ACME-1-base"
		f.pulls[4844] = second
		got := f.repairer(true, -1).Completion(t.Context(), run4843)
		expect(t, got, want{result: Ambiguous})
		if f.count("POST ") != 0 {
			t.Errorf("requests %v: re-ran for an ambiguous mapping", f.recorded())
		}
	})

	t.Run("a run of another workflow file or event is refused before any other read", func(t *testing.T) {
		for field, value := range map[string]string{"path": ".github/workflows/pr-title-copy.yaml", "event": "pull_request_target"} {
			f := newFake(t)
			stale4843(f)
			f.run(run4843)[field] = value
			got := f.repairer(true, -1).Completion(t.Context(), run4843)
			expect(t, got, want{result: NoLegacyRun})
			if requests := f.recorded(); len(requests) != 1 {
				t.Errorf("%s %s: requests %v, want only the run's read", field, value, requests)
			}
		}
	})

	t.Run("a run of another repository is refused", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		f.run(run4843)["repository"].(object)["full_name"] = "example-fork-owner/legion"
		got := f.repairer(true, -1).Completion(t.Context(), run4843)
		expect(t, got, want{result: NoLegacyRun})
		if f.count("POST ") != 0 {
			t.Errorf("requests %v: re-ran another repository's run", f.recorded())
		}
	})
}

func TestRepairDoesNotRetryCurrentText(t *testing.T) {
	cases := []struct {
		name, editedAt string
		result         Result
	}{
		{"the edit that started the run", "2026-11-22T02:15:44Z", CurrentText},
		{"an edit after the run was queued but before its job read the text", "2026-11-22T02:16:00Z", CurrentText},
		{"an edit in the second its job started", "2026-11-22T02:16:38Z", CurrentText},
		{"an edit one second after its job started", "2026-11-22T02:16:39Z", Repaired},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			stale4843(f)
			got := f.repairer(true, -1).Edit(t.Context(), EditRequest{PullRequest: pull4843, Head: head4843, EditedAt: at(t, c.editedAt)})
			newAttempt := 0
			if c.result == Repaired {
				newAttempt = 2
			}
			expect(t, got, want{result: c.result, run: run4843, attempt: 1, newAttempt: newAttempt, editedAt: c.editedAt, source: "flag"})
			if posts := f.count("POST /repos/"); (c.result == CurrentText) != (posts == 0) {
				t.Errorf("requests %v: %d re-runs for %s", f.recorded(), posts, c.result)
			}
		})
	}

	t.Run("a queued run whose job starts long after the run is judged by its job's start", func(t *testing.T) {
		f := newFake(t)
		title7358(f, false)
		// The failed title run was queued at 22:13:46 and its job started at 22:25:13.
		got := f.repairer(true, -1).Edit(t.Context(), EditRequest{PullRequest: pull7358, Head: head7358, EditedAt: at(t, "2026-12-05T22:20:00Z")})
		expect(t, got, want{result: CurrentText, run: failed7358, attempt: 1})
		if f.count("POST /repos/") != 0 {
			t.Errorf("requests %v: re-ran a failure the text after the edit produced", f.recorded())
		}
	})

	t.Run("no title or body edit at all is no newer edit", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		f.setEdits(pull4843, "", "")
		got := f.repairer(true, -1).Edit(t.Context(), EditRequest{PullRequest: pull4843, Head: head4843})
		expect(t, got, want{result: CurrentText, run: run4843, attempt: 1})
		if got.EditedAt != nil || got.EditSource != "" {
			t.Errorf("edit %s from %q: want none", stamp(got.EditedAt), got.EditSource)
		}
		if f.count("POST /repos/") != 0 {
			t.Errorf("requests %v: re-ran with no edit", f.recorded())
		}
	})

	t.Run("a base change's updated_at is no text edit", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		// The captured pull request's updated_at, 2026-12-01T00:51:30Z, is after the failed
		// attempt; its newest text edit here is the one that started that run.
		if updated := f.pulls[pull4843]["updated_at"]; updated != "2026-12-01T00:51:30Z" {
			t.Fatalf("updated_at %v: the capture changed", updated)
		}
		f.setEdits(pull4843, "2026-11-22T02:15:44Z", "")
		got := f.repairer(true, -1).Edit(t.Context(), EditRequest{PullRequest: pull4843, Head: head4843})
		expect(t, got, want{result: CurrentText, run: run4843, attempt: 1, editedAt: "2026-11-22T02:15:44Z", source: "body"})
		if f.count("POST /repos/") != 0 {
			t.Errorf("requests %v: re-ran on a base change", f.recorded())
		}
	})

	t.Run("the late completion of an attempt that started after the edit", func(t *testing.T) {
		f := newFake(t)
		title7358(f, true)
		// The queued title run started at 22:26:49, after the rename at 22:26:47 it checks.
		run := f.run(queued7358)
		run["status"], run["conclusion"] = "completed", "failure"
		row := f.row(head7358, queuedRow)
		row["status"], row["conclusion"] = "completed", "failure"
		got := f.repairer(true, -1).Completion(t.Context(), queued7358)
		expect(t, got, want{result: CurrentText, pull: pull7358, run: queued7358, attempt: 1, editedAt: "2026-12-05T22:26:47Z", source: "title"})
		if f.count("POST /repos/") != 0 {
			t.Errorf("requests %v: re-ran a failure the current text produced", f.recorded())
		}
	})

	t.Run("the cutover needs a newer edit for a failed row", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		f.setEdits(pull4843, "2026-11-22T02:15:44Z", "")
		f.open = []object{openNode(pull4843, "main", head4843)}
		inventory := f.repairer(false, -1).Inventory(t.Context(), *at(t, "2026-12-06T00:00:00Z"))
		if len(inventory.Outcomes) != 1 {
			t.Fatalf("outcomes %+v", inventory.Outcomes)
		}
		expect(t, inventory.Outcomes[0], want{result: CurrentText, run: run4843, attempt: 1})
	})
}

func TestRepairConcurrentRequests(t *testing.T) {
	t.Run("two edit jobs that select one run make one re-run between them", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		arrived := make(chan struct{}, 2)
		release := make(chan struct{})
		f.beforeRerun = func() {
			arrived <- struct{}{}
			select {
			case <-release:
			case <-time.After(30 * time.Second):
				t.Error("the second re-run request never came")
			}
		}
		go func() {
			for range 2 {
				select {
				case <-arrived:
				case <-time.After(30 * time.Second):
					t.Error("a re-run request never came")
				}
			}
			close(release)
		}()
		outcomes := make([]Outcome, 2)
		var wg sync.WaitGroup
		for i := range outcomes {
			wg.Go(func() {
				outcomes[i] = f.repairer(true, -1).Edit(t.Context(), EditRequest{PullRequest: pull4843, Head: head4843, EditedAt: at(t, "2026-11-25T22:10:33Z")})
			})
		}
		wg.Wait()
		results := []Result{outcomes[0].Result, outcomes[1].Result}
		slices.Sort(results)
		if !slices.Equal(results, []Result{AlreadyHandled, Repaired}) {
			t.Errorf("results %v (%s; %s), want one repaired and one already-handled", results, outcomes[0].Reason, outcomes[1].Reason)
		}
		for _, o := range outcomes {
			if o.Run != run4843 || o.Attempt != 1 || o.NewAttempt != 2 {
				t.Errorf("outcome %+v: want run %d attempt 1, now attempt 2", o, run4843)
			}
		}
		if accepted := f.accepted(); !slices.Equal(accepted, []int64{run4843}) {
			t.Errorf("accepted re-runs %v, want one of %d", accepted, run4843)
		}
		if f.count(rerunRequest(run4843)) != 2 {
			t.Errorf("requests %v: want both jobs' requests, of the one run", f.recorded())
		}
	})

	t.Run("an edit after the re-run started finds it running and defers", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		first := f.repairer(true, -1).Edit(t.Context(), EditRequest{PullRequest: pull4843, Head: head4843, EditedAt: at(t, "2026-11-25T22:10:33Z")})
		expect(t, first, want{result: Repaired, run: run4843, attempt: 1, newAttempt: 2})
		second := f.repairer(true, -1).Edit(t.Context(), EditRequest{PullRequest: pull4843, Head: head4843, EditedAt: at(t, "2026-11-25T22:11:00Z")})
		expect(t, second, want{result: Deferred, run: run4843, attempt: 2})
		if f.count(rerunRequest(run4843)) != 1 {
			t.Errorf("requests %v: want one re-run request", f.recorded())
		}
	})

	t.Run("a refusal whose run did not advance is an error, never a success", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		f.beforeRerun = func() {
			f.mu.Lock()
			f.run(run4843)["status"] = "in_progress" // refused, and the attempt stays 1
			f.mu.Unlock()
		}
		got := f.repairer(true, -1).Edit(t.Context(), EditRequest{PullRequest: pull4843, Head: head4843, EditedAt: at(t, "2026-11-25T22:10:33Z")})
		expect(t, got, want{result: Error, run: run4843, attempt: 1})
		if got.Error == nil || got.Error.Status != http.StatusForbidden || got.Error.Message == "" {
			t.Errorf("error %+v, want GitHub's 403 and its message", got.Error)
		}
	})

	t.Run("a resumed cutover makes no second request for a tuple", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		f.open = []object{openNode(pull4843, "main", head4843)}
		inventory := f.repairer(false, -1).Inventory(t.Context(), *at(t, "2026-12-06T00:00:00Z"))
		for round, wanted := range []Result{Repaired, AlreadyHandled, AlreadyHandled} {
			if round == 2 {
				run := f.run(run4843)
				run["status"], run["conclusion"] = "completed", "failure" // the re-run failed too
			}
			applied, err := f.repairer(true, -1).ApplyInventory(t.Context(), inventory)
			if err != nil {
				t.Fatal(err)
			}
			expect(t, applied.Outcomes[0], want{result: wanted, run: run4843, attempt: 1, newAttempt: 2})
		}
		if f.count(rerunRequest(run4843)) != 1 {
			t.Errorf("requests %v: want one re-run request over three applies", f.recorded())
		}
	})
}

func TestRepairBudgetFloor(t *testing.T) {
	t.Run("gh's headers: the REST budget, the next page, and a refusal", func(t *testing.T) {
		data, err := os.ReadFile("testdata/runs-6a2a9a90-page-1.include.txt")
		if err != nil {
			t.Fatal(err)
		}
		response, err := parseIncluded(data)
		if err != nil {
			t.Fatal(err)
		}
		client := NewClient(nil, GitHubAPI, 13216)
		client.observe(response.Header)
		if rate := client.Rate(); rate == nil || *rate != (Rate{Remaining: 13216, Limit: 15000, Resource: "core"}) {
			t.Errorf("rate %+v, want 13216 of 15000 core", rate)
		}
		next, err := client.next(response.Header)
		if want := "repositories/" + repositoryID + "/actions/workflows/pr-title.yaml/runs?head_sha=" + head7358 + "&per_page=2&page=2"; err != nil || next != want {
			t.Errorf("next page %q (%v), want %q", next, err, want)
		}
		var page runList
		if err := json.Unmarshal(response.Body, &page); err != nil || page.TotalCount == nil || *page.TotalCount != 7 || len(page.WorkflowRuns) != 2 {
			t.Errorf("page %d of %d runs (%v)", len(page.WorkflowRuns), page.TotalCount, err)
		}
		if _, err := client.rest(t.Context(), "GET", "repos/"+testRepo+"/pulls/1"); !isBudget(err) {
			t.Errorf("a REST request at the floor: %v, want a budget stop before it is sent", err)
		}

		data, err = os.ReadFile("testdata/run-1-missing.include.txt")
		if err != nil {
			t.Fatal(err)
		}
		missing, err := parseIncluded(data)
		if err != nil || missing.Status != http.StatusNotFound {
			t.Fatalf("status %d (%v), want 404", missing.Status, err)
		}
		if refusal := apiError("GET", "repos/"+testRepo+"/actions/runs/1", missing); refusal.Status != 404 || refusal.Message != "Not Found" {
			t.Errorf("refusal %+v, want 404 Not Found", refusal)
		}

		data, err = os.ReadFile("testdata/edits-7358.include.txt")
		if err != nil {
			t.Fatal(err)
		}
		graphql, err := parseIncluded(data)
		if err != nil {
			t.Fatal(err)
		}
		fresh := NewClient(nil, GitHubAPI, 100)
		fresh.observe(graphql.Header)
		if fresh.Rate() != nil {
			t.Errorf("rate %+v: a GraphQL answer's budget is not the REST budget", fresh.Rate())
		}
	})

	// The fake reports 102, 101, 100, ... remaining on its REST answers in order: the pull
	// request, the runs, the check runs, the re-run, the run read after it.
	cases := []struct {
		name          string
		remaining     int
		editedAt      string
		result        Result
		posts, reruns int
		rate          int
	}{
		{"the re-run would cross the floor", 102, "2026-11-25T22:10:33Z", Budget, 0, 0, 100},
		{"one call above the floor still re-runs", 103, "2026-11-25T22:10:33Z", Repaired, 1, 1, 100},
		{"a GraphQL read is no REST request", 102, "", Budget, 0, 0, 100},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			stale4843(f)
			f.remaining = c.remaining
			request := EditRequest{PullRequest: pull4843, Head: head4843}
			if c.editedAt != "" {
				request.EditedAt = at(t, c.editedAt)
			}
			got := f.repairer(true, 100).Edit(t.Context(), request)
			if got.Result != c.result {
				t.Errorf("result %s (%s), want %s", got.Result, got.Reason, c.result)
			}
			if got.Rate == nil || got.Rate.Remaining != c.rate || got.Rate.Limit != 15000 {
				t.Errorf("rate %+v, want %d of 15000", got.Rate, c.rate)
			}
			if posts := f.count("POST /repos/"); posts != c.posts || len(f.accepted()) != c.reruns {
				t.Errorf("requests %v: want %d re-run requests", f.recorded(), c.posts)
			}
			if c.editedAt == "" && f.count("POST /graphql") != 1 {
				t.Errorf("requests %v: the edit history was not read at the floor", f.recorded())
			}
		})
	}

	t.Run("the cutover stops at the floor and records the rest as budget", func(t *testing.T) {
		f := newFake(t)
		stale4843(f)
		passed7313(f)
		f.open = []object{
			openNode(pull4843, "main", head4843),
			openNode(pull7313, "main", head7313),
		}
		f.remaining = 101
		inventory := f.repairer(false, 100).Inventory(t.Context(), *at(t, "2026-12-06T00:00:00Z"))
		if inventory.Complete || len(inventory.Outcomes) != 2 || inventory.Outcomes[1].Result != Budget {
			t.Errorf("inventory complete %v, outcomes %+v: want the second pull request stopped at the floor", inventory.Complete, inventory.Outcomes)
		}
		if f.count("GET /repos/"+testRepo+"/actions/workflows/pr-title.yaml/runs?head_sha="+head7313) != 0 {
			t.Errorf("requests %v: read past the floor", f.recorded())
		}
	})
}

func TestCutoverAllBases(t *testing.T) {
	f := newFake(t)
	stale4843(f)
	title7358(f, false)
	passed7313(f)
	fork2653(f)
	// The captured first page of open pull requests, all into main and with no pr-title.yaml run,
	// then the four scenarios' pull requests, one of them into a stacked base and one a fork's.
	page := loadObject(t, "open-prs-page-1.json")
	for _, node := range page["data"].(object)["repository"].(object)["pullRequests"].(object)["nodes"].([]any) {
		f.open = append(f.open, node.(object))
	}
	f.open = append(f.open,
		openNode(pull4843, "main", head4843),
		openNode(pull7358, "scratch/infra-7988/r1-main", head7358),
		openNode(pull7313, "main", head7313),
		openNode(pull2653, "main", head2653),
	)
	f.openPage = 2
	mergedAt := *at(t, "2026-12-05T22:30:00Z")

	inventory := f.repairer(false, -1).Inventory(t.Context(), mergedAt)
	if !inventory.Complete || inventory.PullRequests != 7 || len(inventory.Outcomes) != 7 {
		t.Fatalf("inventory complete %v of %d pull requests, %d outcomes (%v)", inventory.Complete, inventory.PullRequests, len(inventory.Outcomes), inventory.Incomplete)
	}
	if f.count("POST /graphql") < 4 || f.count("POST /repos/") != 0 {
		t.Errorf("requests %v: want every page of open pull requests read and no write", f.recorded())
	}
	results := map[int]Outcome{}
	for _, o := range inventory.Outcomes {
		results[o.PullRequest] = o
	}
	for _, n := range []int{2176, 2230, 2402} {
		expect(t, results[n], want{result: NoLegacyRun, pull: n})
	}
	expect(t, results[pull4843], want{result: WouldRepair, run: run4843, attempt: 1, editedAt: "2026-11-25T22:10:33Z", source: "body"})
	expect(t, results[pull7358], want{result: WouldRepair, run: failed7358, attempt: 1, editedAt: "2026-12-05T22:26:47Z", source: "title"})
	expect(t, results[pull7313], want{result: LegacyPassed, run: 47566103275})
	expect(t, results[pull2653], want{result: NoLegacyRun})
	if results[pull7358].Base != "scratch/infra-7988/r1-main" || results[pull4843].Base != "main" {
		t.Errorf("bases %q and %q", results[pull7358].Base, results[pull4843].Base)
	}

	// The frozen list goes through its file, and a later failure outside it is not applied.
	var file bytes.Buffer
	if err := json.NewEncoder(&file).Encode(inventory); err != nil {
		t.Fatal(err)
	}
	frozen, err := ReadInventory(&file)
	if err != nil {
		t.Fatal(err)
	}
	f.run(47566103275)["conclusion"] = "failure"
	f.row(head7313, 145819494002)["conclusion"] = "failure"
	applied, err := f.repairer(true, -1).ApplyInventory(t.Context(), frozen)
	if err != nil {
		t.Fatal(err)
	}
	if !applied.Complete || len(applied.Outcomes) != 2 {
		t.Fatalf("applied %+v: want the two frozen tuples", applied)
	}
	expect(t, applied.Outcomes[0], want{result: Repaired, pull: pull4843, run: run4843, attempt: 1, newAttempt: 2})
	expect(t, applied.Outcomes[1], want{result: Repaired, pull: pull7358, run: failed7358, attempt: 1, newAttempt: 2})
	if accepted := f.accepted(); !slices.Equal(accepted, []int64{run4843, failed7358}) {
		t.Errorf("accepted re-runs %v, want only the frozen runs", accepted)
	}

	t.Run("a pre-merge run still pending leaves the inventory incomplete", func(t *testing.T) {
		f := newFake(t)
		title7358(f, true)
		f.open = []object{openNode(pull7358, "scratch/infra-7988/r1-main", head7358)}
		inventory := f.repairer(false, -1).Inventory(t.Context(), mergedAt)
		expect(t, inventory.Outcomes[0], want{result: Deferred, run: queued7358})
		if inventory.Complete || len(inventory.Incomplete) != 1 {
			t.Errorf("complete %v (%v): a run queued before the merge is pending", inventory.Complete, inventory.Incomplete)
		}
		if _, err := f.repairer(true, -1).ApplyInventory(t.Context(), inventory); err == nil {
			t.Error("an incomplete inventory was applied")
		}
		later := f.repairer(false, -1).Inventory(t.Context(), *at(t, "2026-12-05T22:20:00Z"))
		if !later.Complete {
			t.Errorf("incomplete %v: a run queued after the merge is no pre-merge run", later.Incomplete)
		}
	})

	t.Run("an inventory of another repository or kind is refused", func(t *testing.T) {
		for _, text := range []string{
			`{"kind":"pr-title-repair cutover inventory","repository":"example/other","complete":true,"outcomes":[]}`,
			`{"kind":"something else","repository":"cybermonklabs/legion","complete":true,"outcomes":[]}`,
			`{"kind":"pr-title-repair cutover inventory","repository":"cybermonklabs/legion","complete":true,"outcomes":[],"extra":1}`,
		} {
			inventory, err := ReadInventory(strings.NewReader(text))
			if err == nil {
				_, err = newFake(t).repairer(true, -1).ApplyInventory(t.Context(), inventory)
			}
			if err == nil {
				t.Errorf("inventory %s was applied", text)
			}
		}
	})
}

func TestCutoverCancelledWithoutNewEdit(t *testing.T) {
	// No captured cancelled run made a pr-title check run (testdata/README.md), so the cancelled
	// row is the stale failure's with its run's and row's conclusion set to cancelled, and its
	// newest edit is the one that started it.
	cancelled := func(t *testing.T) *fake {
		f := newFake(t)
		stale4843(f)
		f.run(run4843)["conclusion"] = "cancelled"
		f.row(head4843, row4843)["conclusion"] = "cancelled"
		f.setEdits(pull4843, "2026-11-22T02:15:44Z", "")
		f.open = []object{openNode(pull4843, "main", head4843)}
		return f
	}

	t.Run("the cutover re-runs a cancelled newest row once with no newer edit", func(t *testing.T) {
		f := cancelled(t)
		inventory := f.repairer(false, -1).Inventory(t.Context(), *at(t, "2026-12-06T00:00:00Z"))
		expect(t, inventory.Outcomes[0], want{result: WouldRepair, run: run4843, attempt: 1, editedAt: "2026-11-22T02:15:44Z", source: "body"})
		for round, wanted := range []Result{Repaired, AlreadyHandled} {
			applied, err := f.repairer(true, -1).ApplyInventory(t.Context(), inventory)
			if err != nil {
				t.Fatal(err)
			}
			expect(t, applied.Outcomes[0], want{result: wanted, run: run4843, attempt: 1, newAttempt: 2})
			if round == 0 {
				run := f.run(run4843)
				run["status"], run["conclusion"] = "completed", "cancelled" // cancelled again
			}
		}
		if f.count(rerunRequest(run4843)) != 1 {
			t.Errorf("requests %v: want one re-run request for the tuple", f.recorded())
		}
	})

	t.Run("the edit job and the completion handler never take the exception", func(t *testing.T) {
		f := cancelled(t)
		edit := f.repairer(true, -1).Edit(t.Context(), EditRequest{PullRequest: pull4843, Head: head4843, EditedAt: at(t, "2026-11-22T02:15:44Z")})
		expect(t, edit, want{result: CurrentText, run: run4843, attempt: 1})
		late := f.repairer(true, -1).Completion(t.Context(), run4843)
		expect(t, late, want{result: CurrentText, run: run4843, attempt: 1})
		if f.count("POST /repos/") != 0 {
			t.Errorf("requests %v: an automatic repair re-ran a cancellation with no newer edit", f.recorded())
		}
	})

	t.Run("a failed row still needs a newer edit at the cutover", func(t *testing.T) {
		f := cancelled(t)
		f.run(run4843)["conclusion"] = "failure"
		f.row(head4843, row4843)["conclusion"] = "failure"
		inventory := f.repairer(false, -1).Inventory(t.Context(), *at(t, "2026-12-06T00:00:00Z"))
		expect(t, inventory.Outcomes[0], want{result: CurrentText, run: run4843, attempt: 1})
	})
}

func isBudget(err error) bool {
	_, ok := err.(*BudgetError)
	return ok
}

// openNode is the GraphQL node of an open pull request, as the open-pull-requests query answers
// it.
func openNode(number int, base, head string) object {
	return object{"number": json.Number(strconv.Itoa(number)), "state": "OPEN", "baseRefName": base, "headRefOid": head}
}
