package roleepoch_test

import (
	"fmt"
	"maps"
	"slices"
)

type suspendMarkID struct {
	Owner      string
	Binding, N int64
}

type suspendMark struct {
	State   string
	ID      suspendMarkID
	Visible bool
}

type suspendEntry struct {
	Pair    pair
	Leaving bool
}

type suspendForm struct {
	ID    suspendMarkID
	Roles map[string]suspendEntry
}

func (f suspendForm) none() bool { return f.ID == suspendMarkID{} }

type suspendRecord struct {
	State      string
	Form, Last suspendForm
	Freed      []string
	Noted, Rev int64
}

func (r suspendRecord) lastComplete() suspendForm {
	if r.State == "incomplete" || !r.Last.none() {
		return r.Last
	}
	return r.Form
}

func (r suspendRecord) keepsRole() bool {
	entry, named := r.lastComplete().Roles[leaseRole]
	return named && !entry.Leaving
}

type suspendLeaseSeen struct {
	Generation    int64
	State, Holder string
	Pair          pair
	Rev           int64
}

type suspendTake struct {
	State string
	Seen  suspendLeaseSeen
}

type suspendMaking struct {
	State  string
	Seen   suspendLeaseSeen
	Record int64
}

type suspendGiven struct {
	Source, Holder string
	Lost           []string
	Proven         bool
}

type suspendEvent struct {
	Name, Who, Answer         string
	Owed, Matched, Woke, Late bool
	Given, Held               string
	Proven, Relied, Taken     bool
}

type suspendState struct {
	Marks                               map[string]suspendMark
	Issued                              map[string]suspendMarkID
	Running, Live                       []string
	Beats                               map[string]int64
	Records                             map[string]suspendRecord
	Answers                             map[string]suspendMarkID
	Unscoped                            []string
	Takes                               map[string]suspendTake
	Makings                             map[string]suspendMaking
	Recovery                            suspendGiven
	Day, Revs                           int64
	Relies, Bereft, Unkept, Woken, Owed []string
	Gone                                map[string]int64
	Held                                string
	Served                              int64
	Taking                              map[string]int64
	Event                               suspendEvent
}

func roleHasTwoHolders(s modelState) string {
	if !s.Replicas.Serving {
		return ""
	}
	holders := map[string]bool{}
	if s.Lease.Holder != "" {
		holders[s.Lease.Holder] = true
	}
	for session, record := range s.Suspends.Records {
		if record.keepsRole() {
			holders[session] = true
		}
	}
	if len(holders) > 1 {
		return fmt.Sprintf("after %+v, %v hold the role: the lease names %q at %v, and the records are %+v",
			s.Suspends.Event, slices.Sorted(maps.Keys(holders)), s.Lease.Holder, s.Lease.Pair, s.Suspends.Records)
	}
	return ""
}

func recoveryMovesTheRole(s modelState) string {
	switch e := s.Suspends.Event; {
	case e.Name != "recoverLease" || e.Given == e.Held:
		return ""
	case e.Given != "" && e.Proven:
		return fmt.Sprintf("the recovery gives the role to %s by the %s, and %q held it before the loss", e.Given, e.Answer, e.Held)
	case e.Relied && !e.Taken:
		return fmt.Sprintf("the suspended session %s loses the role to %q in the recovery, and no claim of the generation that served was taking it", e.Held, e.Given)
	}
	return ""
}

func suspendedSessionNotWoken(s modelState) string {
	if e := s.Suspends.Event; e.Name == "pass" && e.Owed && !e.Woke {
		return fmt.Sprintf("the pass over %s answers %q and owed it a wake; its mark is %+v", e.Who, e.Answer, s.Suspends.Marks[e.Who])
	}
	return ""
}

func matchedSessionWoken(s modelState) string {
	if e := s.Suspends.Event; e.Name == "pass" && e.Matched && e.Woke {
		return fmt.Sprintf("the pass wakes %s, whose record %+v matches its mark %+v", e.Who, s.Suspends.Records[e.Who], s.Suspends.Marks[e.Who])
	}
	return ""
}

func goneMarkStillWakes(s modelState) string {
	if e := s.Suspends.Event; e.Name == "pass" && e.Late && e.Woke {
		return fmt.Sprintf("the pass wakes %s on day %d, and its mark was first read absent on day %d", e.Who, s.Suspends.Day, s.Suspends.Gone[e.Who])
	}
	return ""
}

func suspendAnswered(name, answer string) func(modelState) bool {
	return func(s modelState) bool { return s.Suspends.Event.Name == name && s.Suspends.Event.Answer == answer }
}

func recordGivesRoleBack(s modelState) bool {
	return suspendAnswered("recoverLease", "record_alone")(s) && s.Suspends.Event.Relied
}
