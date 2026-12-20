package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The routes by which the repair owes a withheld object (plan D7), each with its bound (plan line
// 790): a proof's delivery plus G and 2 passes for a proven need; the head's quiet plus W and 4
// passes for the quiet-head fallback's chain; the object's own later delivery, which the record
// stores with no read, for a check run whose creation alone is withheld.
const (
	RouteProven = "proven"
	RouteQuiet  = "quiet"
	RouteOwn    = "own_delivery"
	// RouteNone is an object no need covers at its head: not owed, so out of recall's scope.
	RouteNone = "none"
)

// passEvery is the delivery reconcile's interval, the length of one pass (production's).
const passEvery = 5 * time.Minute

// Item is one withheld object the record must end up holding: what it is, the delivery that was
// withheld (its reason), its head, how the repair owes it, from when its bound runs, and when the
// watcher first saw the record hold it.
type Item struct {
	ID       string    `json:"id"`
	Reason   string    `json:"reason"`
	Object   string    `json:"object"` // check_run, check_suite, workflow_run
	ObjectID int64     `json:"object_id"`
	Attempt  int       `json:"attempt,omitempty"`
	Fact     string    `json:"fact"` // stored, completed
	Repo     string    `json:"repo"`
	HeadSHA  string    `json:"head_sha"`
	HeadKind string    `json:"head_kind"`
	HeadAt   string    `json:"head_state"`
	Withheld time.Time `json:"withheld_at"`
	Need     string    `json:"need,omitempty"`
	Route    string    `json:"route"`
	// Start is when the bound starts: the proof's send for a proven need, the head's quiet for the
	// fallback, the object's own send otherwise; Bound is Start plus G and 2 passes, W and 4 passes,
	// or 2 minutes for the intake. The report moves Bound to an hour after the 10x phase where a
	// pass between Start and Bound left due needs unread.
	Start   time.Time  `json:"bound_start"`
	Bound   time.Time  `json:"bound"`
	Applied *time.Time `json:"applied_at,omitempty"`
	Note    string     `json:"note,omitempty"`

	head *Head
	job  *CheckRun
	run  *WorkflowRun
	// proofs are the deliveries whose sends start the bound of a proven need, with the grace each
	// adds, and quietFrom the head's deliveries whose last send starts the fallback's.
	proofs []proof
}

type proof struct {
	d     *Delivery
	grace time.Duration
}

// headState is what pull_request_heads says of h at t: open (its pull request's current head),
// former (an earlier head of an open pull request), merged (the final head of a merged one),
// merged-former (an earlier head of a merged one), or its kind for a head of no pull request.
func headState(h *Head, t time.Time) string {
	if h.PR == nil {
		return h.Kind
	}
	merged := !h.PR.MergedAt.IsZero() && !h.PR.MergedAt.After(t)
	current := h.PR.CurrentAt(t) == h
	switch {
	case merged && current:
		return "merged"
	case merged:
		return "merged-former"
	case current:
		return "open"
	}
	return "former"
}

// askable says whether needs 1 to 8 cover a head in state: an open pull request's head or former
// head, or a merged one's final head (the run is shorter than the 30 days the view keeps one).
func askable(state string) bool { return state == "open" || state == "former" || state == "merged" }

// quietHead says whether need 9 covers a head in state: an open pull request's current head, a
// merged one's final head, a merge-group head and a default-branch push head.
func quietHead(state string) bool {
	return state == "open" || state == "merged" || state == HeadMergeGroup || state == HeadPush
}

// recallItems are the objects the world withholds a delivery of, each with the route the repair
// owes it by. A quiet head owes the chain need 9 reaches: each workflow-run attempt it holds from
// before the cut, the suite its stored check run names, and that suite's runs.
func (w *World) recallItems() []*Item {
	var items []*Item
	seen := map[string]bool{}
	add := func(it *Item) {
		if seen[it.ID] {
			return
		}
		seen[it.ID] = true
		it.Repo, it.HeadSHA, it.HeadKind = it.head.Repo, it.head.SHA, it.head.Kind
		items = append(items, it)
	}
	for _, d := range w.Deliveries {
		switch {
		case d.Withheld == "" || d.Head.Quiet != "":
			continue
		case d.Kind == KindCheckRun && d.Action == "created":
			it := &Item{ID: fmt.Sprintf("check_run %d stored", d.Job.ID), Reason: d.Withheld, Object: KindCheckRun, ObjectID: d.Job.ID,
				Fact: "stored", Withheld: d.At, head: d.Head, job: d.Job, run: d.Run, Route: RouteOwn}
			if own := w.checkDelivery(d.Job, "completed"); own != nil && own.Withheld == "" {
				it.proofs = []proof{{own, 0}}
			}
			add(it)
		case d.Kind == KindCheckRun && d.Action == "completed":
			it := &Item{ID: fmt.Sprintf("check_run %d completed", d.Job.ID), Reason: d.Withheld, Object: KindCheckRun, ObjectID: d.Job.ID,
				Fact: "completed", Withheld: d.At, head: d.Head, job: d.Job, run: d.Run, Route: RouteProven}
			a := d.Job.Attempt
			if job := w.jobDelivery(d.Job, "completed"); job != nil && job.Withheld == "" {
				it.proofs = append(it.proofs, proof{job, waitGJob})
			}
			if cs := w.runDeliveryOf(d.Run, a.N, KindCheckSuite, "completed"); cs != nil && cs.Withheld == "" {
				it.proofs = append(it.proofs, proof{cs, waitG})
			}
			if wr := w.runDeliveryOf(d.Run, a.N, KindWorkflowRun, "completed"); wr != nil && wr.Withheld == "" {
				it.proofs = append(it.proofs, proof{wr, waitG})
			}
			add(it)
		case d.Kind == KindCheckSuite && d.Action == "completed":
			it := &Item{ID: fmt.Sprintf("check_suite %d completed attempt %d", d.Run.Suite.ID, d.Attempt), Reason: d.Withheld,
				Object: KindCheckSuite, ObjectID: d.Run.Suite.ID, Attempt: d.Attempt, Fact: "completed", Withheld: d.At, head: d.Head,
				run: d.Run, Route: RouteProven, Need: "2"}
			if wr := w.runDeliveryOf(d.Run, d.Attempt, KindWorkflowRun, "completed"); wr != nil && wr.Withheld == "" {
				it.proofs = []proof{{wr, waitG}}
			}
			add(it)
		case d.Kind == KindWorkflowRun && d.Action == "completed":
			it := &Item{ID: fmt.Sprintf("workflow_run %d completed attempt %d", d.Run.ID, d.Attempt), Reason: d.Withheld,
				Object: KindWorkflowRun, ObjectID: d.Run.ID, Attempt: d.Attempt, Fact: "completed", Withheld: d.At, head: d.Head,
				run: d.Run, Route: RouteProven, Need: "10"}
			if cs := w.runDeliveryOf(d.Run, d.Attempt, KindCheckSuite, "completed"); cs != nil && cs.Withheld == "" {
				it.proofs = []proof{{cs, waitG}}
			}
			add(it)
		}
	}
	for _, h := range w.Heads {
		if h.Quiet == "" {
			continue
		}
		var first *CheckRun
		for _, run := range h.Runs {
			for _, job := range run.Attempts[0].Jobs {
				if job.Created.Equal(h.Cut) && (first == nil || job.ID < first.ID) {
					first = job
				}
			}
		}
		for _, run := range h.Runs {
			if run.Attempts[0].Start.After(h.Cut) {
				continue
			}
			for _, a := range run.Attempts {
				add(&Item{ID: fmt.Sprintf("workflow_run %d completed attempt %d", run.ID, a.N), Reason: h.Quiet, Object: KindWorkflowRun,
					ObjectID: run.ID, Attempt: a.N, Fact: "completed", Withheld: h.Cut, head: h, run: run, Route: RouteQuiet})
			}
		}
		if first == nil {
			continue
		}
		run := first.Attempt.Run
		add(&Item{ID: fmt.Sprintf("check_suite %d completed attempt %d", run.Suite.ID, len(run.Attempts)), Reason: h.Quiet,
			Object: KindCheckSuite, ObjectID: run.Suite.ID, Attempt: len(run.Attempts), Fact: "completed", Withheld: h.Cut, head: h, run: run, Route: RouteQuiet})
		for _, job := range run.Attempts[len(run.Attempts)-1].Jobs {
			add(&Item{ID: fmt.Sprintf("check_run %d completed", job.ID), Reason: h.Quiet, Object: KindCheckRun, ObjectID: job.ID,
				Fact: "completed", Withheld: h.Cut, head: h, job: job, run: run, Route: RouteQuiet})
		}
	}
	return items
}

// checkDelivery is the check_run delivery of job with action, nil where none.
func (w *World) checkDelivery(job *CheckRun, action string) *Delivery {
	return w.jobLevel(job, KindCheckRun, action)
}

// jobDelivery is the workflow_job delivery of job with action, nil where none.
func (w *World) jobDelivery(job *CheckRun, action string) *Delivery {
	return w.jobLevel(job, KindWorkflowJob, action)
}

func (w *World) jobLevel(job *CheckRun, kind, action string) *Delivery {
	w.jobOnce.Do(func() {
		w.jobIndex = map[jobKey]*Delivery{}
		for _, d := range w.Deliveries {
			if d.Job != nil {
				w.jobIndex[jobKey{d.Job, d.Kind, d.Action}] = d
			}
		}
	})
	return w.jobIndex[jobKey{job, kind, action}]
}

type jobKey struct {
	job          *CheckRun
	kind, action string
}

// bound sets it's route, start and bound from the sends: a proven need from its earliest proof
// sent, plus that proof's grace, plus 2 passes, at a head needs 1 to 8 cover (need 10 at any head);
// with no proof sent, or at a head they do not cover, the quiet-head fallback where need 9 covers
// the head, from the head's last send plus W, or the object's own last send plus G and W, plus 4
// passes; otherwise no route.
func (it *Item) bound(w *World, s *Sender, lastSent func(*Head, time.Time) time.Time) {
	state := headState(it.head, it.Withheld)
	it.HeadAt = state
	switch it.Route {
	case RouteOwn:
		if len(it.proofs) == 0 || s.SentTime(it.proofs[0].d.Seq).IsZero() {
			it.Route, it.Note = RouteNone, "its completion was not delivered either"
			return
		}
		it.Start = s.SentTime(it.proofs[0].d.Seq)
		it.Bound = it.Start.Add(2 * time.Minute)
		return
	case RouteProven:
		covered := askable(state) || it.Need == "10"
		var earliest time.Time
		for _, p := range it.proofs {
			sent := s.SentTime(p.d.Seq)
			if sent.IsZero() || !s.Delivered(p.d.Seq) {
				continue
			}
			if due := sent.Add(p.grace); earliest.IsZero() || due.Before(earliest) {
				earliest = due
			}
		}
		if covered && !earliest.IsZero() {
			it.Start = earliest
			it.Bound = earliest.Add(2 * passEvery)
			return
		}
		it.Route = RouteQuiet
		if !covered {
			it.Note = "needs 1-8 do not cover a " + state + " head"
		} else {
			it.Note = "no proof of it was delivered"
		}
	}
	quietAt := lastSent(it.head, it.Withheld.Add(48*time.Hour))
	state = headState(it.head, quietAt.Add(waitW))
	it.HeadAt = state
	if !quietHead(state) {
		it.Route = RouteNone
		it.Note = strings.TrimPrefix(it.Note+"; need 9 does not cover a "+state+" head", "; ")
		return
	}
	it.Start = quietAt.Add(waitW)
	it.Bound = it.Start.Add(4 * passEvery)
}

// watch reads the record for each item not yet applied and marks those it now holds.
func (ob *observers) watch(ctx context.Context) {
	ob.mu.Lock()
	var runs, suites, attempts []*Item
	for _, it := range ob.items {
		if it.Applied != nil {
			continue
		}
		switch it.Object {
		case KindCheckRun:
			runs = append(runs, it)
		case KindCheckSuite:
			suites = append(suites, it)
		case KindWorkflowRun:
			attempts = append(attempts, it)
		}
	}
	ob.mu.Unlock()
	now := time.Now().UTC()
	mark := func(it *Item) {
		ob.mu.Lock()
		if it.Applied == nil {
			it.Applied = &now
		}
		ob.mu.Unlock()
	}
	if len(runs) > 0 {
		ids := make([]int64, len(runs))
		for i, it := range runs {
			ids[i] = it.ObjectID
		}
		held := map[int64]string{}
		rows, err := ob.pool.Query(ctx, `select check_run_id, coalesce(status, '') from ci_check_runs where check_run_id = any($1) and not stub`, ids)
		if err == nil {
			for rows.Next() {
				var id int64
				var status string
				if rows.Scan(&id, &status) == nil {
					held[id] = status
				}
			}
			rows.Close()
		}
		for _, it := range runs {
			if status, ok := held[it.ObjectID]; ok && (it.Fact == "stored" || status == "completed") {
				mark(it)
			}
		}
	}
	if len(suites) > 0 {
		ids := make([]int64, len(suites))
		for i, it := range suites {
			ids[i] = it.ObjectID
		}
		type suiteRow struct {
			status  string
			updated time.Time
		}
		held := map[int64]suiteRow{}
		rows, err := ob.pool.Query(ctx, `select check_suite_id, coalesce(status, ''), coalesce(updated_at, 'epoch') from ci_check_suites
			where check_suite_id = any($1) and not stub`, ids)
		if err == nil {
			for rows.Next() {
				var id int64
				var r suiteRow
				if rows.Scan(&id, &r.status, &r.updated) == nil {
					held[id] = r
				}
			}
			rows.Close()
		}
		for _, it := range suites {
			done := it.run.Attempts[it.Attempt-1].SuiteDoneAt.Truncate(time.Second)
			if r, ok := held[it.ObjectID]; ok && r.status == "completed" && !r.updated.Before(done) {
				mark(it)
			}
		}
	}
	if len(attempts) > 0 {
		ids := make([]int64, len(attempts))
		ns := make([]int32, len(attempts))
		for i, it := range attempts {
			ids[i], ns[i] = it.ObjectID, int32(it.Attempt)
		}
		held := map[[2]int64]bool{}
		rows, err := ob.pool.Query(ctx, `select w.run_id, w.run_attempt from ci_workflow_runs w
			join unnest($1::bigint[], $2::int[]) as k (run_id, run_attempt) on k.run_id = w.run_id and k.run_attempt = w.run_attempt
			where not w.stub and w.status = 'completed'`, ids, ns)
		if err == nil {
			for rows.Next() {
				var id int64
				var n int32
				if rows.Scan(&id, &n) == nil {
					held[[2]int64{id, int64(n)}] = true
				}
			}
			rows.Close()
		}
		for _, it := range attempts {
			if held[[2]int64{it.ObjectID, int64(it.Attempt)}] {
				mark(it)
			}
		}
	}
}

// allApplied says whether the record holds every item a route owes.
func (ob *observers) allApplied() bool {
	ob.mu.Lock()
	defer ob.mu.Unlock()
	for _, it := range ob.items {
		if it.Applied == nil && it.Route != RouteNone {
			return false
		}
	}
	return true
}

// lastSentFn answers, for a head and a time, the latest send of any of the head's deliveries before
// that time (the head's last delivery as Dispatch's view reads it), zero where none.
func (ob *observers) lastSentFn() func(*Head, time.Time) time.Time {
	sent := map[*Head][]time.Time{}
	for _, d := range ob.world.Deliveries {
		if t := ob.sender.SentTime(d.Seq); !t.IsZero() && ob.sender.Delivered(d.Seq) {
			sent[d.Head] = append(sent[d.Head], t)
		}
	}
	for h := range sent {
		slices.SortFunc(sent[h], func(a, b time.Time) int { return a.Compare(b) })
	}
	return func(h *Head, before time.Time) time.Time {
		times := sent[h]
		i, _ := slices.BinarySearchFunc(times, before, func(a, b time.Time) int { return a.Compare(b) })
		if i == 0 {
			return time.Time{}
		}
		return times[i-1]
	}
}

// ReadLine is one GitHub read the repair made at the stand-in, as the stand-in logged it, with the
// need the lane message of its answer names, its head, and whether the repair owed it, and why.
type ReadLine struct {
	RequestLine
	Read     int    `json:"read"`
	Need     string `json:"need,omitempty"`
	HeadSHA  string `json:"head_sha,omitempty"`
	HeadKind string `json:"head_kind,omitempty"`
	HeadAt   string `json:"head_state,omitempty"`
	Owed     bool   `json:"owed"`
	Why      string `json:"why"`
}

// classify reads each of the repair's requests (User-Agent envoy-dispatch-ci-repair) to an object,
// groups a listing's pages into one read, finds its need from the lane, and judges it owed (plan
// line 789) where it names a withheld object, the suite of one, an object of a quiet head, or the
// listing of a re-run suite whose jobs sent no workflow_job delivery.
func (ob *observers) classify(requests []RequestLine, lastSent func(*Head, time.Time) time.Time) []ReadLine {
	w := ob.world
	withheldRun := map[*CheckRun]time.Time{}
	withheldSuite := map[*Suite]time.Time{}
	withheldAttempt := map[[2]int64]time.Time{}
	for _, d := range w.Deliveries {
		if d.Withheld == "" || d.Head.Quiet != "" {
			continue
		}
		at := d.At
		switch d.Kind {
		case KindCheckRun:
			withheldRun[d.Job] = earliestTime(withheldRun[d.Job], at)
			withheldSuite[d.Run.Suite] = earliestTime(withheldSuite[d.Run.Suite], at)
		case KindCheckSuite:
			withheldSuite[d.Run.Suite] = earliestTime(withheldSuite[d.Run.Suite], at)
		case KindWorkflowRun:
			withheldAttempt[[2]int64{d.Run.ID, int64(d.Attempt)}] = earliestTime(withheldAttempt[[2]int64{d.Run.ID, int64(d.Attempt)}], at)
			withheldSuite[d.Run.Suite] = earliestTime(withheldSuite[d.Run.Suite], at)
		}
	}
	ob.mu.Lock()
	repairs := slices.Clone(ob.repairs)
	ob.mu.Unlock()
	needOf := func(kind string, id int64, at time.Time) string {
		best, gap := "", 30*time.Second
		for _, r := range repairs {
			if r.ObjectID != id || r.Kind != kind {
				continue
			}
			if d := absDuration(r.ReadAt.Sub(at)); d <= gap {
				best, gap = r.Need, d
			}
		}
		return best
	}
	var out []ReadLine
	read := 0
	lastListing := map[int64]time.Time{}
	for _, r := range requests {
		if r.UserAgent != "envoy-dispatch-ci-repair" {
			continue
		}
		line := ReadLine{RequestLine: r}
		var head *Head
		var suite *Suite
		var job *CheckRun
		var attempt [2]int64
		switch r.Kind {
		case ReadCheckRun:
			if job = w.Check(r.ID); job != nil {
				head, suite = job.Attempt.Run.Head, job.Attempt.Run.Suite
			}
			line.Need = needOf(KindCheckRun, r.ID, r.At)
		case ReadSuite, ReadSuiteRuns:
			if suite = w.SuiteByID(r.ID); suite != nil {
				head = suite.Run.Head
			}
			if r.Kind == ReadSuite {
				line.Need = needOf(KindCheckSuite, r.ID, r.At)
			} else {
				line.Need = "3"
			}
		case ReadRun, ReadAttempt:
			if run := w.Run(r.ID); run != nil {
				head, suite = run.Head, run.Suite
				attempt = [2]int64{run.ID, int64(r.Attempt)}
			}
			line.Need = needOf(KindWorkflowRun, r.ID, r.At)
		case ReadStatuses:
			line.Need = "5"
		default:
			continue
		}
		if r.Kind == ReadSuiteRuns && r.Page > 1 && r.At.Sub(lastListing[r.ID]) < time.Minute {
			line.Read = read
		} else {
			read++
			line.Read = read
		}
		if r.Kind == ReadSuiteRuns {
			lastListing[r.ID] = r.At
		}
		if head == nil {
			line.Why = "names no object of the run"
			out = append(out, line)
			continue
		}
		line.HeadSHA, line.HeadKind, line.HeadAt = head.SHA, head.Kind, headState(head, r.At)
		before := func(t time.Time) bool { return !t.IsZero() && !t.After(r.At) }
		switch {
		case head.Quiet != "" && r.At.After(head.Cut):
			line.Owed, line.Why = true, "an object of a head that went quiet ("+head.Quiet+")"
		case job != nil && before(withheldRun[job]):
			line.Owed, line.Why = true, "a check run with a withheld delivery"
		case (r.Kind == ReadRun || r.Kind == ReadAttempt) && before(withheldAttempt[attempt]):
			line.Owed, line.Why = true, "a workflow-run attempt whose completion was withheld"
		case suite != nil && before(withheldSuite[suite]):
			line.Owed, line.Why = true, "an object of a suite with a withheld delivery"
		case r.Kind == ReadSuiteRuns && suite.Run.ReRun != nil && !suite.Run.ReRun.Fed && !r.At.Before(suite.Run.Attempts[1].Start):
			line.Owed, line.Why = true, "the listing of a re-run suite whose jobs sent no workflow_job delivery"
		case r.At.Sub(lastSent(head, r.At)) >= waitW-30*time.Second:
			line.Owed, line.Why = true, "an object of a quiet head"
		default:
			line.Why = "owed nothing: its own deliveries were sent"
		}
		out = append(out, line)
	}
	return out
}

func earliestTime(held, t time.Time) time.Time {
	if held.IsZero() || t.Before(held) {
		return t
	}
	return held
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// ReRunLine is one re-run suite's reads by the repair after its attempt 2 started (plan line 788).
type ReRunLine struct {
	Suite            int64  `json:"suite"`
	Run              int64  `json:"run"`
	Partial          bool   `json:"partial"`
	Fed              bool   `json:"fed"`
	OneFewer         bool   `json:"one_fewer"`
	Lose             string `json:"lose,omitempty"`
	Withheld         bool   `json:"withheld_other"`
	HeadKind         string `json:"head_kind"`
	HeadAt           string `json:"head_state"`
	Listings         int    `json:"listings"`
	SuiteReads       int    `json:"suite_reads"`
	AttemptReads     int    `json:"attempt_reads"`
	EarlyListings    int    `json:"listings_before_attempt_2_completed"`
	WantListings     *int   `json:"want_listings,omitempty"`
	WantSuiteReads   *int   `json:"want_suite_reads,omitempty"`
	Pass             *bool  `json:"pass,omitempty"`
	CompletionSentAt string `json:"attempt_2_completion_sent_at,omitempty"`
}

// reRuns judges each re-run suite's reads: none where workflow_job facts placed its runs and
// nothing of it was withheld; one listing where no facts were fed; one suite read where its
// attempt 2's check_suite completed was withheld; never a listing before attempt 2's completion
// reached the record. A suite whose head needs 1-8 do not cover is posted with no judgement.
func (ob *observers) reRuns(reads []ReadLine) []ReRunLine {
	w := ob.world
	bySuite := map[int64][]ReadLine{}
	for _, r := range reads {
		switch r.Kind {
		case ReadSuite, ReadSuiteRuns:
			bySuite[r.ID] = append(bySuite[r.ID], r)
		case ReadRun, ReadAttempt:
			if run := w.Run(r.ID); run != nil {
				bySuite[run.Suite.ID] = append(bySuite[run.Suite.ID], r)
			}
		}
	}
	withheld := map[*WorkflowRun]bool{}
	for _, d := range w.Deliveries {
		if d.Withheld != "" && d.Withheld != ReasonD {
			withheld[d.Run] = true
		}
	}
	var out []ReRunLine
	for _, run := range w.Runs {
		if run.ReRun == nil {
			continue
		}
		second := run.Attempts[1]
		state := headState(run.Head, second.SuiteDoneAt)
		line := ReRunLine{Suite: run.Suite.ID, Run: run.ID, Partial: run.ReRun.Partial, Fed: run.ReRun.Fed, OneFewer: run.ReRun.OneFewer,
			Lose: run.ReRun.Lose, Withheld: withheld[run] || run.Head.Quiet != "", HeadKind: run.Head.Kind, HeadAt: state}
		completion := time.Time{}
		if cs := w.runDeliveryOf(run, 2, KindCheckSuite, "completed"); cs != nil && cs.Withheld == "" {
			completion = ob.sender.SentTime(cs.Seq)
		}
		for _, r := range bySuite[run.Suite.ID] {
			if r.At.Before(second.Start) {
				continue
			}
			switch {
			case r.Kind == ReadSuiteRuns && (r.Page <= 1):
				line.Listings++
				if completion.IsZero() || r.At.Before(completion) {
					// Before attempt 2's completion was delivered: a listing then is one an earlier
					// completion started, unless the suite read of need 2 brought the completion.
					if !slices.ContainsFunc(bySuite[run.Suite.ID], func(s ReadLine) bool {
						return s.Kind == ReadSuite && !s.At.Before(second.SuiteDoneAt) && s.At.Before(r.At)
					}) {
						line.EarlyListings++
					}
				}
			case r.Kind == ReadSuite:
				line.SuiteReads++
			case r.Kind == ReadAttempt || r.Kind == ReadRun:
				line.AttemptReads++
			}
		}
		if !completion.IsZero() {
			line.CompletionSentAt = completion.Format(time.RFC3339)
		}
		if askable(state) && !line.Withheld {
			listings, suiteReads := 0, 0
			if !run.ReRun.Fed {
				listings = 1
			}
			if run.ReRun.Lose == KindCheckSuite {
				suiteReads = 1
			}
			pass := line.Listings == listings && line.SuiteReads == suiteReads && line.EarlyListings == 0
			line.WantListings, line.WantSuiteReads, line.Pass = &listings, &suiteReads, &pass
		}
		out = append(out, line)
	}
	return out
}

// write writes the run's judged files: withheld.jsonl (each item with its route, bound and
// application), reads.jsonl (each of the repair's reads judged), reruns.jsonl, and sends.json.
func (ob *observers) write(requests []RequestLine) error {
	lastSent := ob.lastSentFn()
	for _, it := range ob.items {
		it.bound(ob.world, ob.sender, lastSent)
	}
	items, err := newJSONL(filepath.Join(ob.o.out, "withheld.jsonl"))
	if err != nil {
		return err
	}
	for _, it := range ob.items {
		items.Write(it)
	}
	if err := items.Close(); err != nil {
		return err
	}
	reads := ob.classify(requests, lastSent)
	readsFile, err := newJSONL(filepath.Join(ob.o.out, "reads.jsonl"))
	if err != nil {
		return err
	}
	for _, r := range reads {
		readsFile.Write(r)
	}
	if err := readsFile.Close(); err != nil {
		return err
	}
	reruns, err := newJSONL(filepath.Join(ob.o.out, "reruns.jsonl"))
	if err != nil {
		return err
	}
	for _, r := range ob.reRuns(reads) {
		reruns.Write(r)
	}
	if err := reruns.Close(); err != nil {
		return err
	}
	s := ob.sender
	s.mu.Lock()
	defer s.mu.Unlock()
	type minute struct {
		Minute time.Time `json:"minute"`
		Kind   string    `json:"kind"`
		*sendCount
	}
	var minutes []minute
	for k, c := range s.counts {
		minutes = append(minutes, minute{k.Minute, k.Kind, c})
	}
	slices.SortFunc(minutes, func(a, b minute) int {
		if c := a.Minute.Compare(b.Minute); c != 0 {
			return c
		}
		return strings.Compare(a.Kind, b.Kind)
	})
	return writeJSON(filepath.Join(ob.o.out, "sends.json"), map[string]any{
		"minutes": minutes, "losses": s.losses, "late_over_1s": s.late[0], "late_over_5s": s.late[1], "late_over_30s": s.late[2],
		"latest_seconds": s.latest.Seconds(),
	})
}
