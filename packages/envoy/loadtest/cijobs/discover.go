package cijobs

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// prepend puts requests ahead of the pending reads. It shifts the list in place when its array
// has room, since a large installation's list holds millions of reads and a new array on each
// call churns the whole list; a State copy read after a later call must clone Pending. An empty
// list becomes the requests slice itself, so the saved cursor writes null or [] as that slice is.
func (s *State) prepend(requests ...Request) {
	if len(s.Pending) == 0 {
		s.Pending = requests
		return
	}
	s.Pending = slices.Insert(s.Pending, 0, requests...)
}
func (r *RepoState) run(id int64) *RunState {
	if r.runIndex == nil {
		r.runIndex = make(map[int64]int, len(r.Runs))
		for i := range r.Runs {
			r.runIndex[r.Runs[i].ID] = i
		}
	}
	if i, ok := r.runIndex[id]; ok {
		return &r.Runs[i]
	}
	return nil
}
func (r *RepoState) addRun(run RunState) {
	if r.run(run.ID) != nil {
		return
	}
	r.runIndex[run.ID] = len(r.Runs)
	r.Runs = append(r.Runs, run)
}
func (r *RepoState) head(sha string) {
	if sha == "" {
		return
	}
	if r.headSet == nil {
		r.headSet = make(map[string]bool, len(r.Heads))
		for _, h := range r.Heads {
			r.headSet[h] = true
		}
	}
	if !r.headSet[sha] {
		r.headSet[sha] = true
		r.Heads = append(r.Heads, sha)
	}
}
func (s *State) prepare() bool {
	for {
		if len(s.Pending) > 0 {
			return true
		}
		if s.RepoIndex >= len(s.Repositories) {
			if s.Phase == "A" && s.Reread != nil {
				return false
			}
			if s.Phase == "A" {
				s.Phase = "B"
				s.RepoIndex = 0
			} else {
				return false
			}
		}
		if s.RepoIndex >= len(s.Repositories) {
			return false
		}
		r := &s.Repositories[s.RepoIndex]
		if r.Excluded != "" || r.Stage == "done" {
			r.Stage = "done"
			s.RepoIndex++
			continue
		}
		if s.Phase == "A" {
			switch r.Stage {
			case "":
				r.Stage = "environments"
				s.Pending = []Request{{Purpose: "environments", Page: 1}}
			case "environments":
				r.Stage = "discovery"
				s.Pending = []Request{{Purpose: "runs", Page: 1, From: s.DiscoveryStart, To: s.WindowEnd.Add(-time.Second)}}
			case "discovery":
				r.Stage = "jobs"
				for _, run := range r.Runs {
					s.Pending = append(s.Pending, Request{Purpose: "jobs", Page: 1, RunID: run.ID})
					for attempt := 1; attempt < run.Attempt; attempt++ {
						s.Pending = append(s.Pending, Request{Purpose: "run-attempt", Page: 1, RunID: run.ID, Attempt: attempt})
					}
				}
			case "jobs":
				r.Stage = "approvals"
				if len(r.Environments) > 0 {
					for _, run := range r.Runs {
						s.Pending = append(s.Pending, Request{Purpose: "approvals", Page: 1, RunID: run.ID})
					}
				}
			case "approvals":
				r.retireRuns()
				r.Stage = "deployments"
				for _, env := range r.Environments {
					s.Pending = append(s.Pending, Request{Purpose: "deployments", Page: 1, Environment: env})
				}
			default:
				r.Stage = "phase-a-done"
				s.RepoIndex++
			}
		} else {
			switch r.Stage {
			case "phase-a-done":
				r.Stage = "heads"
				s.Pending = []Request{{Purpose: "commits", Page: 1}, {Purpose: "pulls", Page: 1}, {Purpose: "branches", Page: 1}}
			case "heads":
				r.Stage = "history"
				r.Roots = slices.Clone(r.Heads)
			case "history":
				if r.HistoryIndex >= len(r.Roots) {
					r.Stage = "sampling"
					continue
				}
				root := r.Roots[r.HistoryIndex]
				r.HistoryIndex++
				history := HistoryState{Root: root}
				if r.visited(root) {
					history.Done = true
					history.Cached = true
				} else {
					s.Pending = []Request{{Purpose: "history", SHA: root, Page: 1}}
				}
				r.Histories = append(r.Histories, history)
			case "sampling":
				r.Stage = "checks"
				r.Seed = "ci-heads-v1"
				ranks := make(map[string][32]byte, len(r.Heads))
				for _, sha := range r.Heads {
					ranks[sha] = sha256.Sum256([]byte(r.Seed + "\x00" + r.Name + "\x00" + sha))
				}
				slices.SortFunc(r.Heads, func(a, b string) int {
					left, right := ranks[a], ranks[b]
					if c := bytes.Compare(left[:], right[:]); c != 0 {
						return c
					}
					return strings.Compare(a, b)
				})
			case "checks":
				for i := range r.Sample {
					if !r.Sample[i].Omitted {
						r.Sample[i].Done = true
					}
				}
				good := 0
				for _, h := range r.Sample {
					if !h.Omitted {
						good++
					}
				}
				if good < 200 && r.DrawIndex < len(r.Heads) {
					sha := r.Heads[r.DrawIndex]
					r.DrawIndex++
					r.Sample = append(r.Sample, HeadState{SHA: sha})
					s.Pending = []Request{{Purpose: "check-suites", Page: 1, SHA: sha}}
				} else {
					r.Stage = "done"
					s.RepoIndex++
				}
			default:
				r.Stage = "done"
				s.RepoIndex++
			}
		}
	}
}
func requestCall(repo string, q Request, start, end time.Time) string {
	base := "repos/" + repo + "/"
	v := url.Values{}
	v.Set("per_page", strconv.Itoa(q.pageSize()))
	v.Set("page", strconv.Itoa(max(q.Page, 1)))
	switch q.Purpose {
	case "environments":
		base += "environments"
	case "runs":
		base += "actions/runs"
		v.Set("created", q.From.Format(time.RFC3339)+".."+q.To.Format(time.RFC3339))
	case "jobs":
		base += fmt.Sprintf("actions/runs/%d/jobs", q.RunID)
		v.Set("filter", "all")
	case "attempt-jobs":
		base += fmt.Sprintf("actions/runs/%d/attempts/%d/jobs", q.RunID, q.Attempt)
	case "run-attempt":
		return base + fmt.Sprintf("actions/runs/%d/attempts/%d", q.RunID, q.Attempt)
	case "run":
		return base + fmt.Sprintf("actions/runs/%d", q.RunID)
	case "approvals":
		base += fmt.Sprintf("actions/runs/%d/approvals", q.RunID)
	case "deployments":
		base += "deployments"
		v.Set("environment", q.Environment)
	case "deployment-statuses":
		base += fmt.Sprintf("deployments/%d/statuses", q.DeploymentID)
	case "history":
		base += "commits"
		v.Set("sha", q.SHA)
	case "commits":
		base += "commits"
		v.Set("since", start.Format(time.RFC3339))
		v.Set("until", end.Add(-time.Second).Format(time.RFC3339))
	case "pulls":
		base += "pulls"
		v.Set("state", "all")
		v.Set("sort", "updated")
		v.Set("direction", "desc")
	case "branches":
		base += "branches"
	case "suite-check-runs":
		base += fmt.Sprintf("check-suites/%d/check-runs", q.SuiteID)
		v.Set("filter", "all")
	case "check-suites":
		base += "commits/" + url.PathEscape(q.SHA) + "/check-suites"
	}
	return base + "?" + v.Encode()
}
func more(a Answer, rows int) bool  { return rows >= 100 || a.Next() != "" }
func (s *State) nextPage(q Request) { s.prepend(q.following()) }
func (s *State) refuse(q Request, a Answer, cause string) {
	r := &s.Repositories[s.RepoIndex]
	if q.Purpose == "deployments" || q.Purpose == "deployment-statuses" {
		cause = "deployments refused"
	}
	r.Failures = append(r.Failures, ReadFailure{Purpose: q.Purpose, Seq: a.Seq, Call: a.Call, Status: a.Status, Cause: cause, RunID: q.RunID, SHA: q.SHA})
	switch q.Purpose {
	case "runs":
		r.Unreadable = true
		s.Pending = nil
		r.Stage = "phase-a-done"
	case "jobs", "attempt-jobs", "run-attempt":
		if run := r.run(q.RunID); run != nil {
			run.Omitted = true
			run.JobsDone = false
			run.Cause = "failed reads"
			run.CauseSeq = a.Seq
		}
		s.Pending = slices.DeleteFunc(s.Pending, func(p Request) bool { return p.RunID == q.RunID && p.Purpose != "approvals" })
		if a.Status == 404 || a.RequestFailures >= 10 {
			s.prepend(Request{Purpose: "run", RunID: q.RunID, Page: 1})
		}
	case "run":
		if run := r.run(q.RunID); run != nil {
			run.Cause = "failed reads"
			if a.Status == 404 {
				run.Cause = "runs not found"
			}
			run.CauseSeq = a.Seq
		}
	case "history":
		for i := range r.Histories {
			if r.Histories[i].Root == q.SHA {
				r.Histories[i].Failed = true
			}
		}
	case "suite-check-runs", "check-suites":
		for i := range r.Sample {
			if r.Sample[i].SHA == q.SHA {
				r.Sample[i].Omitted = true
				r.Sample[i].Done = true
			}
		}
		s.Pending = slices.DeleteFunc(s.Pending, func(p Request) bool { return p.SHA == q.SHA })
	}
}
func (s *State) accept(q Request, a Answer, d Decision) error {
	if a.Status < 200 || a.Status >= 300 || a.Error != "" {
		s.refuse(q, a, d.Reason)
		return nil
	}
	r := &s.Repositories[s.RepoIndex]
	switch q.Purpose {
	case "environments":
		var b struct {
			Environments []struct {
				Name  string `json:"name"`
				Rules []struct {
					Type string `json:"type"`
				} `json:"protection_rules"`
			} `json:"environments"`
		}
		if err := json.Unmarshal(a.Body, &b); err != nil {
			return err
		}
		for _, env := range b.Environments {
			for _, rule := range env.Rules {
				if rule.Type == "required_reviewers" && !slices.Contains(r.Environments, env.Name) {
					r.Environments = append(r.Environments, env.Name)
				}
			}
		}
		if q.more(a, len(b.Environments)) {
			s.nextPage(q)
		}
	case "runs":
		return s.discover(q, a)
	case "jobs", "attempt-jobs":
		var b struct {
			Jobs []struct {
				Attempt int `json:"run_attempt"`
			} `json:"jobs"`
		}
		if err := json.Unmarshal(a.Body, &b); err != nil {
			return err
		}
		run := r.run(q.RunID)
		if run == nil {
			return fmt.Errorf("jobs reference unknown run %d", q.RunID)
		}
		run.JobPages = append(run.JobPages, a.Seq)
		for _, job := range b.Jobs {
			attempt := job.Attempt
			if attempt == 0 && q.Attempt > 0 {
				attempt = q.Attempt
			}
			if attempt < 1 || attempt > len(run.Attempts) {
				return fmt.Errorf("job names attempt %d outside 1..%d", attempt, len(run.Attempts))
			}
			run.Attempts[attempt-1].Jobs++
		}
		if q.more(a, len(b.Jobs)) {
			s.nextPage(q)
			return nil
		}
		if q.Purpose == "jobs" {
			var missing []Request
			for i := range run.Attempts {
				attempt := &run.Attempts[i]
				if attempt.Jobs > 0 {
					attempt.JobsRead = true
				} else {
					missing = append(missing, Request{Purpose: "attempt-jobs", RunID: run.ID, Attempt: attempt.Number, Page: 1})
				}
			}
			s.prepend(missing...)
		} else {
			run.Attempts[q.Attempt-1].JobsRead = true
		}
		run.JobsDone = true
		for _, attempt := range run.Attempts {
			if !attempt.JobsRead {
				run.JobsDone = false
			}
		}
	case "run-attempt":
		var b struct {
			ID      int64 `json:"id"`
			Attempt int   `json:"run_attempt"`
		}
		if err := json.Unmarshal(a.Body, &b); err != nil {
			return err
		}
		if run := r.run(q.RunID); run != nil && q.Attempt > 0 && q.Attempt <= len(run.Attempts) {
			run.Attempts[q.Attempt-1].RecordSeq = a.Seq
		}
	case "run":
		if run := r.run(q.RunID); run != nil {
			run.Cause = "failed reads"
			run.CauseSeq = a.Seq
		}
	case "approvals":
		var rows []json.RawMessage
		if err := json.Unmarshal(a.Body, &rows); err != nil {
			return err
		}
		if run := r.run(q.RunID); run != nil {
			run.ApprovalSeq = append(run.ApprovalSeq, a.Seq)
			run.ApprovalEvidence = run.ApprovalEvidence || len(rows) > 0
		}
		if q.more(a, len(rows)) {
			s.nextPage(q)
		}
	case "deployments":
		var rows []struct {
			ID      int64     `json:"id"`
			Created time.Time `json:"created_at"`
		}
		if err := json.Unmarshal(a.Body, &rows); err != nil {
			return err
		}
		var next []Request
		older := false
		for _, row := range rows {
			if row.Created.Before(s.DiscoveryStart) {
				older = true
				continue
			}
			if row.Created.Before(s.WindowEnd) {
				next = append(next, Request{Purpose: "deployment-statuses", DeploymentID: row.ID, Environment: q.Environment, Page: 1})
			}
		}
		if !older && q.more(a, len(rows)) {
			next = append(next, q.following())
		}
		s.prepend(next...)
	case "deployment-statuses":
		var rows []json.RawMessage
		if err := json.Unmarshal(a.Body, &rows); err != nil {
			return err
		}
		if q.more(a, len(rows)) {
			s.nextPage(q)
		}
	case "commits", "pulls", "branches":
		var rows []struct {
			SHA     string    `json:"sha"`
			Updated time.Time `json:"updated_at"`
			Head    struct {
				SHA string `json:"sha"`
			} `json:"head"`
			Commit struct {
				SHA string `json:"sha"`
			} `json:"commit"`
		}
		if err := json.Unmarshal(a.Body, &rows); err != nil {
			return err
		}
		if q.Purpose == "branches" && r.RefListAt.IsZero() {
			r.RefListAt = a.At
		}
		older := false
		for _, row := range rows {
			switch q.Purpose {
			case "commits":
				r.head(row.SHA)
			case "branches":
				r.head(row.Commit.SHA)
			case "pulls":
				if row.Updated.Before(s.WindowStart) {
					older = true
				} else if row.Updated.Before(s.WindowEnd) {
					r.head(row.Head.SHA)
				}
			}
		}
		if !older && q.more(a, len(rows)) {
			s.nextPage(q)
		}
	case "history":
		return s.acceptHistory(q, a)
	case "suite-check-runs", "check-suites":
		return s.acceptChecks(q, a)
	}
	return nil
}
func (s *State) discover(q Request, a Answer) error {
	var b struct {
		Total *int `json:"total_count"`
		Runs  []struct {
			ID      int64     `json:"id"`
			Attempt int       `json:"run_attempt"`
			SHA     string    `json:"head_sha"`
			Created time.Time `json:"created_at"`
			Started time.Time `json:"run_started_at"`
			Updated time.Time `json:"updated_at"`
		} `json:"workflow_runs"`
	}
	if err := json.Unmarshal(a.Body, &b); err != nil {
		return err
	}
	r := &s.Repositories[s.RepoIndex]
	if q.Page == 1 {
		if b.Total == nil {
			return fmt.Errorf("missing page-one total_count")
		}
		q.Total = *b.Total
		if q.Total > 1000 {
			if !q.From.Before(q.To) {
				r.Ranges = append(r.Ranges, RangeProof{From: q.From, To: q.To, Total: q.Total, Rows: len(b.Runs), Pages: []uint64{a.Seq}})
				r.Failures = append(r.Failures, ReadFailure{Purpose: "runs", Seq: a.Seq, Call: a.Call, Status: a.Status, Cause: "one-second discovery range above 1000 runs"})
				return nil
			}
			middle := q.From.Add(time.Duration(int64(q.To.Sub(q.From)/time.Second)/2) * time.Second)
			s.prepend(Request{Purpose: "runs", From: q.From, To: middle, Page: 1}, Request{Purpose: "runs", From: middle.Add(time.Second), To: q.To, Page: 1})
			return nil
		}
	}
	q.Rows += len(b.Runs)
	q.Pages = append(q.Pages, a.Seq)
	for _, run := range b.Runs {
		r.head(run.SHA)
		if run.Updated.Before(s.WindowStart) {
			continue
		}
		compact := RunState{ID: run.ID, Attempt: max(run.Attempt, 1)}
		if len(r.Environments) > 0 {
			compact.Created = run.Created
			compact.Started = run.Started
		}
		for attempt := 1; attempt <= compact.Attempt; attempt++ {
			compact.Attempts = append(compact.Attempts, AttemptState{Number: attempt})
		}
		r.addRun(compact)
	}
	if q.more(a, len(b.Runs)) && q.Page*q.pageSize() <= 1000 {
		s.nextPage(q)
		return nil
	}
	proof := RangeProof{From: q.From, To: q.To, Total: q.Total, Rows: q.Rows, Pages: q.Pages, Proven: q.Rows == q.Total && len(b.Runs) < q.pageSize()}
	r.Ranges = append(r.Ranges, proof)
	if !proof.Proven {
		r.Failures = append(r.Failures, ReadFailure{Purpose: "runs", Seq: a.Seq, Call: a.Call, Status: a.Status, Cause: "discovery rows or last page do not prove page-one total_count"})
	}
	return nil
}

// Completed response details belong to the hashed raw parts, not an ever-growing cursor.
// Retain omissions and approval time bases; neither may disappear from later accounting.
func (r *RepoState) retireRuns() {
	var kept []RunState
	for i := range r.Runs {
		run := &r.Runs[i]
		if run.Omitted || run.ApprovalEvidence || !run.JobsDone {
			copy := *run
			if copy.JobsDone && !copy.Omitted {
				copy.Attempts = nil
				copy.JobPages = nil
			}
			kept = append(kept, copy)
		} else {
			r.SettledRuns++
		}
	}
	r.Runs = kept
	r.runIndex = nil
}
