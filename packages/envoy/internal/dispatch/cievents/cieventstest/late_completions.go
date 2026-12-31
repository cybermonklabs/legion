package cieventstest

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

// Delivery is one webhook delivery of GitHub: its event and its body.
type Delivery struct {
	Event string
	Body  map[string]any
}

// Attempt 1 of each LateCompletion passed LateKept. Attempt 2 keeps them under new check-run ids, with
// attempt 1's times, and runs LateRerun again, which fails.
const LateRerun = "test"

var LateKept = []string{"build", "lint"}

// LateState is how far attempt 2 of a LateCompletion got in the messages that came.
type LateState string

const (
	// LateRunning: no message says that attempt 2 ended.
	LateRunning LateState = "attempt 2 still runs"
	// LateEnded: attempt 2 ended red with each of its jobs, and only its suite's completion is lost.
	LateEnded LateState = "attempt 2 ended, its suite's completion lost"
	// LateLacksJob: LateEnded, with the messages of the failed job lost too.
	LateLacksJob LateState = "attempt 2 ended, its failed job and its suite's completion lost"
	// LateOwn: attempt 2's own completion came.
	LateOwn LateState = "attempt 2's own completion came"
)

// LateCompletion is one order of the messages of a GitHub Actions suite that ran twice, at a commit and
// with ids of its own. Deliveries are those that came, in their order, and Finish those that still have to
// come until the record holds all of attempt 2. Current says that the suite reads completed, by attempt 2,
// after Deliveries, and Needs which of ci_repair_needs are due at the commit then.
type LateCompletion struct {
	Name       string
	State      LateState
	SHA        string
	Number     int
	Deliveries []Delivery
	Finish     []Delivery
	Current    bool
	Needs      []int
}

// FirstEndsAlone says that all of attempt 1 came before the first message of attempt 2, so that the commit
// had attempt 1's result for a time.
func (c LateCompletion) FirstEndsAlone() bool {
	return c.Deliveries[slices.IndexFunc(c.Deliveries, func(d Delivery) bool {
		run, _ := d.Body["workflow_run"].(map[string]any)
		return d.Event == contracts.GithubCheckSuite || run != nil && run["run_attempt"] == 2
	})].Event == contracts.GithubCheckSuite
}

type lateMessages struct {
	repo, sha          string
	number             int
	suite, run, checks int64
}

func lateTime(clock string) string { return "2026-11-05T" + clock + "Z" }

const (
	lateFirstStart, lateFirstEnd, lateFirstCompletion = "02:50:00", "02:52:29", "02:52:30"
	lateSecondEnd                                     = "02:58:00"
)

func (m lateMessages) delivery(event, action, object string, body map[string]any) Delivery {
	body["head_sha"] = m.sha
	if object != "workflow_job" {
		body["pull_requests"] = []any{map[string]any{
			"number": m.number, "head": map[string]any{"sha": m.sha, "ref": "feature"}, "base": map[string]any{"ref": "main"},
		}}
	}
	owner, _, _ := strings.Cut(m.repo, "/")
	repo := repository(m.repo)
	repo["owner"] = map[string]any{"login": owner}
	return Delivery{Event: event, Body: map[string]any{"action": action, "repository": repo, object: body}}
}

func (m lateMessages) attempt(number int, start, end, conclusion string) Delivery {
	run := map[string]any{
		"id": m.run, "name": "CI", "run_attempt": number, "check_suite_id": m.suite, "head_branch": "feature",
		"path": ".github/workflows/ci.yaml", "event": "pull_request", "status": "completed", "conclusion": conclusion, "updated_at": lateTime(end),
		"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", m.repo, m.run),
	}
	if start != "" {
		run["run_started_at"] = lateTime(start)
	}
	action := "completed"
	if conclusion == "" {
		action = "in_progress"
		run["status"], run["conclusion"] = action, nil
	}
	return m.delivery(contracts.GithubWorkflowRun, action, "workflow_run", run)
}

func (m lateMessages) completion(updated, conclusion string, count int) Delivery {
	return m.delivery(contracts.GithubCheckSuite, "completed", "check_suite", map[string]any{
		"id": m.suite, "head_branch": "feature", "status": "completed", "conclusion": conclusion, "latest_check_runs_count": count,
		"app":        map[string]any{"id": GitHubActionsApp, "slug": GitHubActionsAppSlug},
		"created_at": lateTime(lateFirstStart), "updated_at": lateTime(updated),
	})
}

func (m lateMessages) job(attempt int, id int64, name, start, end, conclusion string) []Delivery {
	url := fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", m.repo, m.run, id)
	return []Delivery{
		m.delivery(contracts.GithubWorkflowJob, "completed", "workflow_job", map[string]any{
			"id": id, "run_id": m.run, "run_attempt": attempt, "name": name, "status": "completed", "conclusion": conclusion,
			"started_at": lateTime(start), "completed_at": lateTime(end), "html_url": url,
		}),
		m.delivery(contracts.GithubCheckRun, "completed", "check_run", map[string]any{
			"id": id, "name": name, "status": "completed", "conclusion": conclusion, "started_at": lateTime(start), "completed_at": lateTime(end), "html_url": url,
			"app": map[string]any{"id": GitHubActionsApp, "slug": GitHubActionsAppSlug}, "output": map[string]any{"title": nil, "summary": nil},
			"check_suite": map[string]any{"id": m.suite, "head_branch": "feature", "head_sha": m.sha, "created_at": lateTime(lateFirstStart)},
		}),
	}
}

func (m lateMessages) kept(attempt int, firstID int64) []Delivery {
	var kept []Delivery
	for i, name := range LateKept {
		kept = append(kept, m.job(attempt, m.checks+firstID+int64(i), name, lateFirstStart, "02:52:00", "success")...)
	}
	return kept
}

func lateOrder(parts ...[]Delivery) []Delivery {
	var all []Delivery
	for _, part := range parts {
		all = append(all, part...)
	}
	return all
}

// LateCompletions is each order of messages in which the completion of attempt 1 could count for attempt 2,
// and the ordinary orders beside them, for commits of repo that a pull request each names.
func LateCompletions(repo string) []LateCompletion {
	var rows []LateCompletion
	add := func(name string, state LateState, current bool, needs []int, build func(m lateMessages) (deliveries, finish []Delivery)) {
		row := len(rows) + 1
		m := lateMessages{repo: repo, sha: fmt.Sprintf("5e1d%036x", row), number: row,
			suite: int64(23000 + row), run: int64(48668000 + row), checks: int64(1000 * row)}
		deliveries, finish := build(m)
		rows = append(rows, LateCompletion{Name: name, State: state, SHA: m.sha, Number: m.number,
			Deliveries: deliveries, Finish: finish, Current: current, Needs: needs})
	}
	one := func(d Delivery) []Delivery { return []Delivery{d} }
	first := func(m lateMessages) []Delivery {
		return lateOrder(m.kept(1, 101), one(m.attempt(1, lateFirstStart, lateFirstEnd, "success")))
	}
	firstCompletion := func(m lateMessages) []Delivery {
		return one(m.completion(lateFirstCompletion, "success", len(LateKept)))
	}
	secondCompletion := func(m lateMessages, updated string) []Delivery {
		return one(m.completion(updated, "failure", len(LateKept)+1))
	}
	failed := func(m lateMessages) []Delivery {
		return m.job(2, m.checks+203, LateRerun, "02:53:05", "02:57:55", "failure")
	}
	starts := func(m lateMessages, start string) []Delivery { return one(m.attempt(2, start, "02:53:00", "")) }
	ends := func(m lateMessages, start string) []Delivery {
		return one(m.attempt(2, start, lateSecondEnd, "failure"))
	}

	const start = "02:53:00"
	for _, form := range []struct {
		name, start string
		running     []int
		begin       func(m lateMessages) []Delivery
	}{
		{"attempt 2 starts 1 second before attempt 1's completion, which came on time", lateFirstEnd, nil, func(m lateMessages) []Delivery {
			return lateOrder(first(m), firstCompletion(m), starts(m, lateFirstEnd))
		}},
		{"attempt 2 starts 1 second before attempt 1's completion, which comes late", lateFirstEnd, []int{10}, func(m lateMessages) []Delivery {
			return lateOrder(first(m), starts(m, lateFirstEnd), firstCompletion(m))
		}},
		{"attempt 2's start is unknown, and attempt 1's completion is delivered again", "", []int{10}, func(m lateMessages) []Delivery {
			return lateOrder(first(m), firstCompletion(m), starts(m, ""), firstCompletion(m))
		}},
		{"attempt 2 starts in the second of attempt 1's completion, which comes late", lateFirstCompletion, []int{10}, func(m lateMessages) []Delivery {
			return lateOrder(first(m), starts(m, lateFirstCompletion), firstCompletion(m))
		}},
	} {
		last := func(m lateMessages) []Delivery {
			return lateOrder(ends(m, cmp.Or(form.start, start)), secondCompletion(m, lateSecondEnd))
		}
		add(form.name, LateRunning, false, form.running, func(m lateMessages) ([]Delivery, []Delivery) {
			return lateOrder(form.begin(m), m.kept(2, 201)), lateOrder(failed(m), last(m))
		})
		add(form.name, LateEnded, false, []int{2}, func(m lateMessages) ([]Delivery, []Delivery) {
			return lateOrder(form.begin(m), m.kept(2, 201), failed(m), ends(m, form.start)), last(m)
		})
		add(form.name, LateLacksJob, false, []int{2}, func(m lateMessages) ([]Delivery, []Delivery) {
			return lateOrder(form.begin(m), m.kept(2, 201), ends(m, form.start)), lateOrder(failed(m), last(m))
		})
	}
	begin := func(m lateMessages) []Delivery {
		return lateOrder(first(m), firstCompletion(m), starts(m, start), m.kept(2, 201), failed(m))
	}
	add("a plain re-run", LateEnded, false, []int{2}, func(m lateMessages) ([]Delivery, []Delivery) {
		return lateOrder(begin(m), ends(m, start)), secondCompletion(m, lateSecondEnd)
	})
	add("attempt 2's end is lost", LateOwn, false, []int{10}, func(m lateMessages) ([]Delivery, []Delivery) {
		return lateOrder(begin(m), secondCompletion(m, lateSecondEnd)), ends(m, start)
	})
	add("in the second of its run's end", LateOwn, true, nil, func(m lateMessages) ([]Delivery, []Delivery) {
		return lateOrder(begin(m), ends(m, start), secondCompletion(m, lateSecondEnd)), nil
	})
	add("1 second before its run's end", LateOwn, true, nil, func(m lateMessages) ([]Delivery, []Delivery) {
		return lateOrder(begin(m), ends(m, start), secondCompletion(m, "02:57:59")), nil
	})
	add("stored before its run", LateOwn, true, nil, func(m lateMessages) ([]Delivery, []Delivery) {
		return lateOrder(first(m), firstCompletion(m), secondCompletion(m, lateSecondEnd), m.kept(2, 201), failed(m), ends(m, start)), nil
	})
	return rows
}

// Deliver writes deliveries in their order, each in a transaction of its own.
func (w *Writer) Deliver(repo string, deliveries ...Delivery) {
	w.t.Helper()
	for _, d := range deliveries {
		action, _ := d.Body["action"].(string)
		Apply(w.t, w.pool, []cievents.Raw{w.raw(d.Event, repo, action, d.Body)}...)
	}
}
