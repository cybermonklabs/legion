package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
)

const (
	runsPerWindow      = 100_000
	runCreatedEarlier  = time.Minute
	suitesOnCommitList = 1000
)

type headKey struct {
	repo, sha string
	interior  bool
}

type knownHead struct {
	owed   map[string][]receiptDebt
	checks []int64
	suites []int64
}

type owedRun struct {
	debt    receiptDebt
	created time.Time
}

type runsWindow struct {
	repo     string
	from     int64
	interior bool
}

type objectList struct {
	request  repairRequest
	head     headKey
	run      int64
	from, to time.Time
	page     int
	shows    []receiptDebt
}

const owedFrom = `from ci_receipt_debts r
	where r.stream_epoch = $1 and r.raw_stream = $2 and r.repo = $3
		and r.raw_seq > r.claimed_through and r.raw_seq > r.answered_through and not r.recovery_checked
		and case when $4::bigint[] is null
			then exists (select 1 from ci_loss_recovery l where l.id = any($5) and r.raw_seq between l.first_seq and l.last_seq)
			else r.raw_seq = any($4) end
		and exists (select 1 from ci_receipt_uncovered u where
			(u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch, u.delivery_guid) =
			(r.repo, r.head_sha, r.kind, r.object_id, r.context, r.attempt, r.stream_epoch, r.delivery_guid))
		and not exists (select 1 from ci_event_parked x where x.delivery = r.delivery_guid and x.kind = r.kind and x.reason in ('no_handler', 'lock_conflict'))`

const owedAtHead = `select distinct on (r.kind, r.object_id, r.attempt) r.repo, r.head_sha, r.kind, r.object_id, r.context, r.attempt,
		r.stream_epoch, r.raw_seq, r.delivery_guid, coalesce(r.receipt_seq, 0)
	` + owedFrom + ` and r.head_sha = $6 and r.kind <> 'status'
	order by r.kind, r.object_id, r.attempt, r.raw_seq, coalesce(r.receipt_seq, 0)`

const knownAtHead = `select
	array(select check_run_id from ci_check_runs where lower(repo) = $1 and head_sha = $2
		union select job_id from ci_workflow_jobs where lower(repo) = $1 and head_sha = $2
		union select object_id from ci_receipt_debts where repo = $1 and head_sha = $2 and kind in ('check_run', 'workflow_job')
		order by 1 desc),
	array(select check_suite_id from ci_check_suites where lower(repo) = $1 and head_sha = $2
		union select object_id from ci_receipt_debts where repo = $1 and head_sha = $2 and kind = 'check_suite'
		order by 1),
	(select coalesce(jsonb_object_agg(job_id, run_id), '{}') from ci_workflow_jobs where lower(repo) = $1 and head_sha = $2),
	(select coalesce(jsonb_object_agg(run_id, attempt), '{}') from (
		select run_id, max(run_attempt) as attempt from (
			select run_id, run_attempt from ci_workflow_runs where lower(repo) = $1 and head_sha = $2
			union all select object_id, attempt from ci_receipt_debts where repo = $1 and head_sha = $2 and kind = 'workflow_run' and answered_through >= raw_seq
			union all select object_id, attempt from ci_receipt_debts where repo = $1 and head_sha = $2 and kind = 'workflow_run' and attempt > 1) known
		group by run_id) newest)`

const owedRunsOfRepository = `select distinct on (r.object_id) r.repo, r.head_sha, r.kind, r.object_id, r.context, r.attempt,
		r.stream_epoch, r.raw_seq, r.delivery_guid, coalesce(r.receipt_seq, 0),
		least(r.received_at, (select w.run_started_at from ci_workflow_runs w where w.run_id = r.object_id and w.run_attempt = 1))
	` + owedFrom + ` and r.kind = 'workflow_run' and r.attempt = 1 and r.raw_seq between $6 and $7
			and not exists (select 1 from ci_workflow_runs n where n.run_id = r.object_id and n.run_attempt > 1)
			and not exists (select 1 from ci_receipt_debts n where n.repo = r.repo and n.head_sha = r.head_sha and n.kind = r.kind
				and n.object_id = r.object_id and n.attempt > 1)
		order by r.object_id, r.raw_seq, coalesce(r.receipt_seq, 0)`

func (d *receiptDebt) columns() []any {
	return []any{&d.object.Repo, &d.object.HeadSHA, &d.object.Kind, &d.object.ID, &d.object.Name, &d.object.Attempt,
		&d.epoch, &d.rawSeq, &d.delivery, &d.receiptSeq}
}

func (s *RepairStep) knownHead(ctx context.Context, sc *accountScan, d receiptDebt, interior bool) (*knownHead, error) {
	key := headKey{d.object.Repo, d.object.HeadSHA, interior}
	if known := sc.known[key]; known != nil {
		return known, nil
	}
	owed, err := collect(ctx, s.Pool, owedAtHead, (*receiptDebt).columns, d.epoch, s.Publisher.CopyStream(), key.repo,
		sc.provedInside(interior), sc.rangeIDs(), key.sha)
	if err != nil {
		return nil, err
	}
	known := &knownHead{owed: map[string][]receiptDebt{}}
	for _, o := range owed {
		known.owed[o.object.Kind] = append(known.owed[o.object.Kind], o)
	}
	var runOf map[int64]int64
	var attempts map[int64]int
	if err := s.Pool.QueryRow(ctx, knownAtHead, key.repo, key.sha).Scan(&known.checks, &known.suites, &runOf, &attempts); err != nil {
		return nil, err
	}
	known.suites = known.suites[max(0, len(known.suites)-suitesOnCommitList):]
	maps.Copy(sc.reads.runOf, runOf)
	for run, attempt := range attempts {
		sc.reads.noteAttempt(run, attempt)
	}
	sc.known[key] = known
	return known, nil
}

func (r *installationReads) noteAttempt(run int64, attempt int) {
	r.attempts[run] = max(r.attempts[run], attempt)
}

func (r *installationReads) jobNamesItsAttempt(job int64) bool {
	run := r.runOf[job]
	return run == 0 || r.attempts[run] == 1
}

func (sc *accountScan) unread(owed []receiptDebt, of func(receiptDebt) bool) []receiptDebt {
	var unread []receiptDebt
	for _, d := range owed {
		if key := receiptObjectKey(d.object); !sc.reads.seen[key] && !sc.reads.alone[key] && of(d) {
			unread = append(unread, d)
		}
	}
	return unread
}

func (sc *accountScan) shownBeside(list repairRequest, listed []int64, id int64, owed []receiptDebt, of func(receiptDebt) bool) (page int, shows []receiptDebt) {
	before := slices.Index(listed, id)
	if before < 0 {
		return 1, nil
	}
	page = list.pageThatShows(before)
	from := (page - 1) * list.onPage()
	on := listed[from:min(from+list.onPage(), len(listed))]
	return page, sc.unread(owed, func(d receiptDebt) bool { return slices.Contains(on, d.object.ID) && of(d) })
}

func (s *RepairStep) listFor(ctx context.Context, sc *accountScan, d receiptDebt, interior bool) (objectList, error) {
	o, reads := d.object, sc.reads
	known, err := s.knownHead(ctx, sc, d, interior)
	if err != nil {
		return objectList{}, err
	}
	list, beside := objectList{head: headKey{o.Repo, o.HeadSHA, interior}, page: 1}, owedBeside{}
	switch {
	case o.Kind == contracts.GithubWorkflowRun:
		if beside.startedAgain = o.Attempt != 1 || reads.attempts[o.ID] > 1; !beside.startedAgain {
			if err := s.showRuns(ctx, sc, d, &list); err != nil {
				return objectList{}, err
			}
		}
		beside.runs = len(list.shows)
	case o.Kind == contracts.GithubCheckSuite:
		list.page, list.shows = sc.shownBeside(listSuites, known.suites, o.ID, known.owed[o.Kind], func(receiptDebt) bool { return true })
		beside.suites = len(list.shows)
	case o.Kind == contracts.GithubWorkflowJob && !reads.jobNamesItsAttempt(o.ID):
		beside.startedAgain, list.run = true, reads.runOf[o.ID]
		var jobs []int64
		for job, run := range reads.runOf {
			if run == list.run {
				jobs = append(jobs, job)
			}
		}
		slices.Sort(jobs)
		list.page, list.shows = sc.shownBeside(listJobs, jobs, o.ID, known.owed[o.Kind], func(receiptDebt) bool { return true })
		beside.jobs = len(list.shows)
	default:
		owed := slices.Concat(known.owed[contracts.GithubCheckRun], known.owed[contracts.GithubWorkflowJob])
		list.page, list.shows = sc.shownBeside(listChecks, known.checks, o.ID, owed, func(d receiptDebt) bool {
			return d.object.Kind == contracts.GithubCheckRun || reads.jobNamesItsAttempt(d.object.ID)
		})
		beside.checks = len(list.shows)
	}
	if slices.ContainsFunc(list.shows, func(shown receiptDebt) bool { return shown.object == o }) {
		list.request = requestFor(o.Kind, beside)
	}
	return list, nil
}

func (sc *accountScan) provedInside(interior bool) []int64 {
	if interior {
		return sc.interior.proved
	}
	return nil
}

func (sc *accountScan) rangeIDs() []int64 {
	ids := make([]int64, len(sc.ready))
	for i, c := range sc.ready {
		ids[i] = c.id
	}
	return ids
}

func (s *RepairStep) showRuns(ctx context.Context, sc *accountScan, d receiptDebt, list *objectList) error {
	const step = runsPerWindow / 2
	window := runsWindow{d.object.Repo, d.rawSeq / step * step, list.head.interior}
	owed, loaded := sc.runs[window]
	if !loaded {
		var err error
		owed, err = collect(ctx, s.Pool, owedRunsOfRepository, func(r *owedRun) []any { return append(r.debt.columns(), &r.created) },
			d.epoch, s.Publisher.CopyStream(), window.repo, sc.provedInside(window.interior), sc.rangeIDs(), window.from, window.from+runsPerWindow)
		if err != nil {
			return err
		}
		slices.SortFunc(owed, func(a, b owedRun) int { return a.created.Compare(b.created) })
		sc.runs[window] = owed
	}
	runs := slices.DeleteFunc(slices.Clone(owed), func(r owedRun) bool {
		key := receiptObjectKey(r.debt.object)
		return sc.reads.seen[key] || sc.reads.alone[key] || sc.reads.attempts[r.debt.object.ID] > 1
	})
	first := slices.IndexFunc(runs, func(r owedRun) bool { return r.debt.object == d.object })
	if first < 0 {
		return nil
	}
	if first < listRuns.onPage() {
		first = 0
	}
	runs = runs[first:min(first+listRuns.onPage(), len(runs))]
	list.from, list.to = runs[0].created.Add(-runCreatedEarlier), runs[len(runs)-1].created
	for _, r := range runs {
		list.shows = append(list.shows, r.debt)
	}
	return nil
}

func (sc *accountScan) runBefore(list objectList) *receiptDebt {
	if list.request != listChecks ||
		!slices.ContainsFunc(list.shows, func(shown receiptDebt) bool { return shown.object.Kind == contracts.GithubWorkflowJob }) {
		return nil
	}
	for _, run := range sc.known[list.head].owed[contracts.GithubWorkflowRun] {
		if key := receiptObjectKey(run.object); !sc.reads.seen[key] && !sc.reads.busy[key] {
			return &run
		}
	}
	return nil
}

func (sc *accountScan) beside(d receiptDebt, interior bool) *readJob {
	j := &readJob{debt: d, interior: interior}
	if interior {
		key := receiptObjectKey(d.object)
		j.at = slices.IndexFunc(sc.interior.page, func(r lossReceipt) bool { return receiptObjectKey(r.object) == key })
	}
	return j
}

func (s *RepairStep) readREST(ctx context.Context, sc *accountScan, lead *readJob) error {
	if sc.reads.alone[receiptObjectKey(lead.debt.object)] {
		s.readLost(ctx, sc, lead)
		return nil
	}
	list, err := s.listFor(ctx, sc, lead.debt, lead.interior)
	if err != nil {
		return err
	}
	if run := sc.runBefore(list); run != nil {
		return s.readREST(ctx, sc, sc.beside(*run, lead.interior))
	}
	if list.request == readAlone {
		s.readLost(ctx, sc, lead)
		return nil
	}
	s.readList(ctx, sc, list, lead)
	return nil
}

func (s *RepairStep) readList(ctx context.Context, sc *accountScan, list objectList, lead *readJob) {
	jobs := make([]*readJob, len(list.shows))
	for i, d := range list.shows {
		if jobs[i] = lead; d.object != lead.debt.object {
			jobs[i] = sc.beside(d, lead.interior)
		}
		sc.take(jobs[i])
	}
	failed := false
	for {
		place, ok := githubreads.Reserve(sc.reads.ctx, 1, 1)
		if !ok {
			break
		}
		before, more := len(jobs), false
		jobs, failed = s.readTogether(place, sc, jobs, sc.reads.readerOf(list, &more), true)
		githubreads.Release(place)
		if failed || !more || len(jobs) < 2 || len(jobs) == before {
			break
		}
		list.page++
	}
	for _, j := range jobs {
		o := j.debt.object
		sc.reads.alone[receiptObjectKey(o)] = failed || list.request != listChecks || o.Kind != contracts.GithubWorkflowJob ||
			sc.reads.jobNamesItsAttempt(o.ID)
	}
	if slices.Contains(jobs, lead) {
		s.setAloneNext(lead.debt.object, true)
	}
	sc.putBack(jobs)
}

func (r *installationReads) readerOf(list objectList, more *bool) lanerepair.GroupReader {
	return func(ctx context.Context, client *githubapp.Client, token string, objects []lanerepair.Object) ([][]lanerepair.Answer, error) {
		owner, repo, err := objects[0].OwnerRepo()
		if err != nil {
			return nil, err
		}
		var body []byte
		var status int
		at := githubapp.ListPage{Page: list.page, PerPage: list.request.onPage()}
		switch list.request {
		case listRuns:
			body, status, err = client.CreatedWorkflowRunsJSON(ctx, token, owner, repo, list.from, list.to, at)
		case listSuites:
			body, status, err = client.CommitCheckSuitesJSON(ctx, token, owner, repo, list.head.sha, at)
		case listJobs:
			body, status, err = client.WorkflowRunJobsJSON(ctx, token, owner, repo, list.run, at)
		default:
			body, status, err = client.CommitCheckRunsJSON(ctx, token, owner, repo, list.head.sha, at)
		}
		if err == nil && status != http.StatusOK {
			err = fmt.Errorf("GitHub answered HTTP %d", status)
		}
		var entries map[int64]json.RawMessage
		if err == nil {
			entries, *more, err = listEntries(body, at)
		}
		if err != nil {
			return nil, fmt.Errorf("cievents: list %d objects of %s, page %d: %w", len(objects), objects[0].Repo, list.page, err)
		}
		if list.request == listRuns {
			for id, entry := range entries {
				var run struct {
					Attempt int `json:"run_attempt"`
				}
				if json.Unmarshal(entry, &run) == nil {
					r.noteAttempt(id, run.Attempt)
				}
			}
		}
		answers := make([][]lanerepair.Answer, len(objects))
		for i, o := range objects {
			entry := entries[o.ID]
			if entry != nil && o.Kind == contracts.GithubWorkflowJob && list.request == listChecks {
				var run int64
				if entry, run = jobOfCheckRun(o.ID, entry); entry != nil {
					r.runOf[o.ID] = run
				}
				if r.attempts[run] != 1 {
					continue
				}
			}
			if entry != nil && receiptAnswerMatches(o.Kind, o.ID, o.Attempt, o.Name, o.HeadSHA, entry) {
				answers[i] = []lanerepair.Answer{{Kind: o.Kind, ID: o.ID, Status: http.StatusOK, Phase: contracts.RepairPhaseObject, Body: entry}}
			}
		}
		return answers, nil
	}
}

func listEntries(body []byte, at githubapp.ListPage) (entries map[int64]json.RawMessage, more bool, err error) {
	var list struct {
		Total  *int              `json:"total_count"`
		Runs   []json.RawMessage `json:"workflow_runs"`
		Suites []json.RawMessage `json:"check_suites"`
		Checks []json.RawMessage `json:"check_runs"`
		Jobs   []json.RawMessage `json:"jobs"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, false, githubapp.ShownErr(err)
	}
	if list.Total == nil {
		return nil, false, errors.New("GitHub's answer is no list")
	}
	entries = map[int64]json.RawMessage{}
	for _, entry := range slices.Concat(list.Runs, list.Suites, list.Checks, list.Jobs) {
		var of struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(entry, &of); err != nil || of.ID <= 0 {
			return nil, false, errors.New("GitHub's list holds an entry with no id")
		}
		entries[of.ID] = entry
	}
	return entries, *list.Total > at.Page*at.PerPage, nil
}

var jobPage = regexp.MustCompile(`/actions/runs/([0-9]+)/job/([0-9]+)$`)

func jobOfCheckRun(id int64, check json.RawMessage) (job json.RawMessage, run int64) {
	var of struct {
		ID          int64           `json:"id"`
		RunID       int64           `json:"run_id"`
		RunAttempt  int             `json:"run_attempt"`
		HeadSHA     string          `json:"head_sha"`
		Status      string          `json:"status"`
		Conclusion  json.RawMessage `json:"conclusion"`
		StartedAt   json.RawMessage `json:"started_at"`
		CompletedAt json.RawMessage `json:"completed_at"`
		DetailsURL  string          `json:"details_url,omitempty"`
	}
	if json.Unmarshal(check, &of) != nil || of.Conclusion == nil || of.StartedAt == nil || of.CompletedAt == nil {
		return nil, 0
	}
	page := jobPage.FindStringSubmatch(of.DetailsURL)
	if page == nil || page[2] != strconv.FormatInt(id, 10) {
		return nil, 0
	}
	run, err := strconv.ParseInt(page[1], 10, 64)
	if err != nil {
		return nil, 0
	}
	of.RunID, of.RunAttempt, of.DetailsURL = run, 1, ""
	job, err = json.Marshal(of)
	if err != nil {
		return nil, 0
	}
	return job, run
}
