package cijobs

import "fmt"

func (q Request) pageSize() int {
	if q.PerPage == 0 {
		return 100
	}
	return q.PerPage
}

func (q Request) more(a Answer, rows int) bool {
	return rows >= q.pageSize() || a.Next() != ""
}

// following returns to a larger page only at its item boundary. The sizes divide each
// other, so a split covers exactly the failed page before the original size resumes.
func (q Request) following() Request {
	offset := max(q.Page, 1) * q.pageSize()
	for _, size := range []int{100, 50, 10} {
		if offset%size == 0 {
			q.PerPage = size
			q.Page = offset/size + 1
			break
		}
	}
	if q.PerPage == 100 {
		q.PerPage = 0
	}
	q.TransientFailures = 0
	return q
}

func (q Request) split() (Request, bool) {
	switch q.Purpose {
	case "environments", "runs", "jobs", "attempt-jobs", "approvals", "deployments", "deployment-statuses", "commits", "pulls", "branches", "history", "check-suites", "suite-check-runs":
	default:
		return q, false
	}
	size := q.pageSize()
	var smaller int
	switch size {
	case 100:
		smaller = 50
	case 50:
		smaller = 10
	default:
		return q, false
	}
	q.Page = (max(q.Page, 1)-1)*(size/smaller) + 1
	q.PerPage = smaller
	q.TransientFailures = 0
	return q, true
}

func failedRead(a Answer, d Decision) bool {
	return d.Action == Backoff && !a.Proxy && a.Header.Get("Cipher-Proxy-Error") == ""
}

// advance is shared by live collection and raw-answer replay. The answer carries its
// failure count so older unbounded retries, and a restart of an old cursor, stay replayable.
// Retry decisions do not change the pacer's backoffs, pauses or request charges.
func (s *State) advance(q Request, a Answer, d Decision, success bool) bool {
	if success || d.Action == Unreadable || d.Action == OmitRun || d.Action == OmitSHA {
		s.Pending = s.Pending[1:]
		if err := s.accept(q, a, d); err != nil {
			s.refuse(q, a, "invalid response: "+err.Error())
		}
		return true
	}
	if failedRead(a, d) {
		q.TransientFailures = a.RequestFailures
		if q.TransientFailures >= 10 {
			if smaller, ok := q.split(); ok {
				s.Pending[0] = smaller
				return false
			}
			s.Pending = s.Pending[1:]
			s.refuse(q, a, fmt.Sprintf("10 transient read failures over two cycles at %d per page; saved answers for this call record each failure", q.pageSize()))
			return true
		}
	} else if !a.Proxy && a.Status != 407 && a.ErrorKind != FailureCanceled && a.Status < 500 {
		// A GitHub rate-limit answer breaks the transient streak just as in Pacer.Observe.
		q.TransientFailures = 0
	}
	s.Pending[0] = q
	return false
}
