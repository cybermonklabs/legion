package cijobs

import (
	"encoding/json"
	"fmt"
	"net/url"
	"testing"
)

func TestEveryPagedProofUsesTheCurrentPageSize(t *testing.T) {
	t.Parallel()
	for _, purpose := range []string{"jobs", "attempt-jobs", "history", "check-suites", "suite-check-runs"} {
		for _, size := range []int{50, 10} {
			t.Run(fmt.Sprintf("%s/%d", purpose, size), func(t *testing.T) {
				t.Parallel()
				var q Request
				if err := json.Unmarshal(fmt.Appendf(nil, `{"purpose":%q,"page":1,"per_page":%d,"run_id":1,"attempt":1,"sha":"head-a","suite_id":1}`, purpose, size), &q); err != nil {
					t.Fatal(err)
				}
				r := RepoState{Repository: Repository{Name: "owner-a/repo-0001"}, Runs: []RunState{{ID: 1, Attempt: 1, Attempts: []AttemptState{{Number: 1}}}}, Histories: []HistoryState{{Root: "head-a"}}, Sample: []HeadState{{SHA: "head-a", SuiteReads: []SuiteState{{ID: 1}}}}}
				s := State{Repositories: []RepoState{r}}
				call := requestCall(r.Name, q, s.WindowStart, s.WindowEnd)
				u, _ := url.Parse(call)
				if u.Query().Get("per_page") != fmt.Sprint(size) {
					t.Fatalf("read ignored saved page size %d: %s", size, call)
				}
				page := func(first, n int) Answer {
					rows := make([]any, n)
					for i := range rows {
						rows[i] = map[string]any{"id": first + i, "run_attempt": 1, "sha": fmt.Sprint("sha-", first+i)}
					}
					switch purpose {
					case "jobs", "attempt-jobs":
						return answerJSON(map[string]any{"total_count": size + 1, "jobs": rows})
					case "check-suites":
						return answerJSON(map[string]any{"total_count": size + 1, "check_suites": rows})
					case "suite-check-runs":
						return answerJSON(map[string]any{"total_count": size + 1, "check_runs": rows})
					default:
						return answerJSON(rows)
					}
				}
				a := page(1, size)
				a.Seq = 1
				if err := s.accept(q, a, Decision{Action: Continue}); err != nil {
					t.Fatal(err)
				}
				if len(s.Pending) != 1 || s.Pending[0].Page != 2 || s.Pending[0].Purpose != purpose {
					t.Fatalf("a full page of %d ended the read: %+v", size, s.Pending)
				}
				// The persisted cursor, not an in-memory index, must keep the next size and totals.
				raw, _ := json.Marshal(s)
				if err := json.Unmarshal(raw, &s); err != nil {
					t.Fatal(err)
				}
				q, s.Pending = s.Pending[0], nil
				a = page(size+1, 1)
				a.Seq = 2
				if err := s.accept(q, a, Decision{Action: Continue}); err != nil {
					t.Fatal(err)
				}
				r = s.Repositories[0]
				if len(r.Failures) != 0 {
					t.Fatalf("a complete smaller-page read failed proof: %+v", r.Failures)
				}
				switch purpose {
				case "jobs", "attempt-jobs":
					if !r.Runs[0].JobsDone || r.Runs[0].Attempts[0].Jobs != size+1 {
						t.Fatalf("jobs %+v", r.Runs[0])
					}
				case "history":
					if !r.Histories[0].Done || len(r.Visited) != size+1 {
						t.Fatalf("history %+v visited %d", r.Histories, len(r.Visited))
					}
				case "check-suites":
					if !r.Sample[0].SuitesDone || r.Sample[0].Truncated || r.Sample[0].Suites != size+1 {
						t.Fatalf("suite proof %+v", r.Sample[0])
					}
				case "suite-check-runs":
					if suite := r.Sample[0].SuiteReads[0]; !suite.Done || !suite.ShortFinal || suite.Rows != size+1 || suite.Total != size+1 {
						t.Fatalf("suite check-run proof %+v", suite)
					}
				}
			})
		}
	}
}
