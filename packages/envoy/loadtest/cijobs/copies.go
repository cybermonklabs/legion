package cijobs

import (
	"encoding/json"
	"fmt"
)

func (r *RepoState) visited(sha string) bool {
	if r.visitedSet == nil {
		r.visitedSet = make(map[string]bool, len(r.Visited))
		for _, known := range r.Visited {
			r.visitedSet[known] = true
		}
	}
	return r.visitedSet[sha]
}
func (s *State) acceptHistory(q Request, a Answer) error {
	r := &s.Repositories[s.RepoIndex]
	var rows []struct {
		SHA string `json:"sha"`
	}
	if err := json.Unmarshal(a.Body, &rows); err != nil {
		return err
	}
	if len(r.Histories) == 0 || r.Histories[len(r.Histories)-1].Root != q.SHA {
		return fmt.Errorf("history has no matching root")
	}
	history := &r.Histories[len(r.Histories)-1]
	history.Pages = append(history.Pages, a.Seq)
	if q.Page == 1 && len(rows) == 0 {
		return fmt.Errorf("known retained root returned an empty history")
	}
	for _, row := range rows {
		if row.SHA == "" {
			return fmt.Errorf("history row has no SHA")
		}
		r.head(row.SHA)
		history.Nodes = append(history.Nodes, row.SHA)
	}
	if q.more(a, len(rows)) {
		s.nextPage(q)
		return nil
	}
	history.Done = true
	for _, sha := range history.Nodes {
		if !r.visited(sha) {
			r.visitedSet[sha] = true
			r.Visited = append(r.Visited, sha)
		}
	}
	// Visited is the closure of completed histories, not just any SHA seen on a partial page.
	// A later root in this closure needs no second traversal, including across restarts.
	history.Nodes = nil
	return nil
}
func (h *HeadState) suite(id int64) *SuiteState {
	if h.suiteIndex == nil {
		h.suiteIndex = make(map[int64]int, len(h.SuiteReads))
		for i := range h.SuiteReads {
			h.suiteIndex[h.SuiteReads[i].ID] = i
		}
	}
	if i, ok := h.suiteIndex[id]; ok {
		return &h.SuiteReads[i]
	}
	return nil
}
func (h *HeadState) keepCheck(id int64) {
	if h.checkSet == nil {
		h.checkSet = make(map[int64]bool, len(h.CheckIDs))
		for _, known := range h.CheckIDs {
			h.checkSet[known] = true
		}
	}
	if !h.checkSet[id] {
		h.checkSet[id] = true
		h.CheckIDs = append(h.CheckIDs, id)
	}
}
func (s *State) acceptChecks(q Request, a Answer) error {
	r := &s.Repositories[s.RepoIndex]
	var head *HeadState
	for i := range r.Sample {
		if r.Sample[i].SHA == q.SHA {
			head = &r.Sample[i]
			break
		}
	}
	if head == nil {
		return fmt.Errorf("check read has no sampled head")
	}
	if q.Purpose == "check-suites" {
		var b struct {
			Total  *int `json:"total_count"`
			Suites []struct {
				ID int64 `json:"id"`
			} `json:"check_suites"`
		}
		if err := json.Unmarshal(a.Body, &b); err != nil {
			return err
		}
		if q.Page == 1 {
			if b.Total == nil {
				return fmt.Errorf("suite list has no page-one total_count")
			}
			q.Total = *b.Total
			head.SuitesSeq = a.Seq
		}
		q.Rows += len(b.Suites)
		head.SuitePages = append(head.SuitePages, a.Seq)
		for _, suite := range b.Suites {
			if suite.ID <= 0 {
				return fmt.Errorf("check suite has no id")
			}
			if head.suite(suite.ID) != nil {
				continue
			}
			head.suiteIndex[suite.ID] = len(head.SuiteReads)
			head.SuiteReads = append(head.SuiteReads, SuiteState{ID: suite.ID})
		}
		head.Suites = len(head.SuiteReads)
		if q.more(a, len(b.Suites)) {
			s.nextPage(q)
			return nil
		}
		head.SuitesDone = true
		if q.Rows != q.Total || len(b.Suites) >= q.pageSize() || head.Suites != q.Total {
			head.Truncated = true
			r.Failures = append(r.Failures, ReadFailure{Purpose: q.Purpose, Seq: a.Seq, Call: a.Call, Status: a.Status, SHA: q.SHA, Cause: "check-suite pages do not prove the page-one total_count"})
		}
		for _, suite := range head.SuiteReads {
			s.Pending = append(s.Pending, Request{Purpose: "suite-check-runs", SHA: q.SHA, SuiteID: suite.ID, Page: 1})
		}
		return nil
	}
	suite := head.suite(q.SuiteID)
	if suite == nil {
		return fmt.Errorf("check-run read has no enumerated suite")
	}
	var b struct {
		Total *int `json:"total_count"`
		Runs  []struct {
			ID int64 `json:"id"`
		} `json:"check_runs"`
	}
	if err := json.Unmarshal(a.Body, &b); err != nil {
		return err
	}
	if q.Page == 1 {
		if b.Total == nil {
			return fmt.Errorf("suite check-run page lacks total_count")
		}
		suite.Total = *b.Total
	}
	suite.Pages = append(suite.Pages, a.Seq)
	suite.Rows += len(b.Runs)
	head.Pages = append(head.Pages, a.Seq)
	for _, check := range b.Runs {
		if check.ID <= 0 {
			return fmt.Errorf("check run has no id")
		}
		head.keepCheck(check.ID)
	}
	if q.more(a, len(b.Runs)) {
		s.nextPage(q)
		return nil
	}
	suite.Done = true
	suite.ShortFinal = len(b.Runs) < q.pageSize()
	if suite.Rows != suite.Total || !suite.ShortFinal {
		r.Failures = append(r.Failures, ReadFailure{Purpose: q.Purpose, Seq: a.Seq, Call: a.Call, Status: a.Status, SHA: q.SHA, Cause: "suite check-run pages do not prove the page-one total_count"})
	}
	return nil
}
