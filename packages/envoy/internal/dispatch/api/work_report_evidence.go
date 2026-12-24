package api

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { engineCheckStateHooks = append(engineCheckStateHooks, prepareReportStanding) }

func reportEvidenceID(report, repo string, number int64) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("work-report:"+report+":"+repo+"#"+strconv.FormatInt(number, 10))).String()
}

func (s *server) creditReportEvidence(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, report engineevent.EngineWorkReport, revision int64) error {
	if report.Outcome != "pass" && report.Outcome != "fail" {
		return nil
	}
	var role string
	if err := tx.QueryRow(ctx, `select role from work_session_requests where request_id=$1`, report.RequestID).Scan(&role); err != nil {
		return err
	}
	if role != "tester" && role != "reviewer" && role != "attester" {
		return nil
	}
	if report.Outcome == "fail" {
		return s.revokeReportEvidence(ctx, tx, issue, actor, report)
	}
	settle := false
	for _, task := range report.Attests {
		independent, err := independentOfImplementation(ctx, tx, issue.Key, task, report.Author.AgentKey)
		if err != nil {
			return err
		}
		if !independent {
			continue
		}
		for _, pr := range report.Evidence.PullRequests {
			var current, bound bool
			if err := tx.QueryRow(ctx, `select exists(select 1 from work_pr_bindings b join pull_request_heads h
				on lower(h.repo)=b.repo and h.number=b.number where b.issue_key=$1 and b.task_id=$2 and b.repo=$3 and b.number=$4
				and h.head_sha=$5 and h.state in ('open','merged') and h.read_via is null),
				exists(select 1 from work_pr_bindings where issue_key=$1 and task_id=$2 and repo=$3 and number=$4)`,
				issue.Key, task, pr.Repo, pr.Number, pr.Head).Scan(&current, &bound); err != nil {
				return err
			}
			if !bound {
				continue
			}
			standing := "unread"
			if current {
				standing = "holds"
			}
			settle = settle || !current
			architect, engine := evidenceStandingEnvelopes(issue, "check_result", reportEvidenceID(report.ReportID, pr.Repo, pr.Number),
				standing, task, report.WorkRound, pr.Repo, pr.Head, revision, &independent)
			if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventEvidenceStandingChanged, architect, engine); err != nil {
				return err
			}
		}
	}
	if settle {
		_, err := tx.Exec(ctx, `select check_states_owe($1)`, issue.Key)
		return err
	}
	return nil
}

func (s *server) revokeReportEvidence(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, report engineevent.EngineWorkReport) error {
	passes, err := readReportPasses(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	for _, pass := range passes {
		if !slices.Contains(pass.revokedBy, report.ReportID) || pass.published == "stale" {
			continue
		}
		c := pass.check
		architect, engine := evidenceStandingEnvelopes(issue, "check_result", c.EvidenceID, "stale", c.TaskID, c.WorkRound, c.Repo, c.Commit, c.ReceiptRevision, new(true))
		if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventEvidenceStandingChanged, architect, engine); err != nil {
			return err
		}
	}
	return nil
}

func independentOfImplementation(ctx context.Context, q queryer, issue, task, agent string) (bool, error) {
	var independent bool
	err := q.QueryRow(ctx, `select not exists(select 1 from work_session_requests w
		where w.issue_key=$1 and w.task_id=$2 and w.role='implementer' and (
		  (w.agent_key=$3 and w.current_attempt is not null) or exists (
		    select 1 from issue_session_facts f where f.issue_key=w.issue_key and f.payload->>'request_id'=w.request_id::text
		      and f.proves_running and f.agent_key=$3) or exists (
		    select 1 from work_reports r where r.session_request_id=w.request_id and r.state='credited'
		      and r.payload->'author'->>'agent_key'=$3)))`, issue, task, agent).Scan(&independent)
	return independent, err
}

type reportPass struct {
	check               engineevent.EngineWorkCheck
	head, base          *string
	agent, role, step   string
	runEpoch, modeEpoch int64
	recordedAt          time.Time
	active              bool
	revokedBy           []string
	published           string
}

type reportFailure struct {
	report              engineevent.EngineWorkReport
	role, step          string
	runEpoch, modeEpoch int64
	recordedAt          time.Time
}

const countedWorkReport = `(r.review_round_id is null and r.submitted_review_round_id is null
	or exists (select 1 from work_review_rounds v where v.round_id=r.review_round_id and v.report_id=r.report_id))`

func readReportPasses(ctx context.Context, q queryer, issue string) ([]reportPass, error) {
	rows, err := q.Query(ctx, `select r.report_id::text, attested.task, coalesce((r.payload->>'work_round')::bigint, 1), b.repo, b.number,
		lower(pr.head), o.record_revision, coalesce(r.payload->'author'->>'agent_key', ''), (r.payload->>'recorded_at')::timestamptz,
		w.role, w.task_id, w.run_epoch, w.mode_epoch, w.run_epoch=i.run_epoch and w.mode_epoch=i.mode_epoch, h.head_sha, h.base_ref
		from work_reports r
		join issues i on i.key=r.issue_key
		join work_session_requests w on w.request_id=r.session_request_id
		join work_obligations o on o.addressed_issue=r.issue_key and o.kind='report' and o.source_id=r.report_id::text
		cross join lateral jsonb_array_elements_text(case jsonb_typeof(r.payload->'attests') when 'array' then r.payload->'attests' else '[]'::jsonb end) attested(task)
		cross join lateral jsonb_to_recordset(case jsonb_typeof(r.payload->'evidence'->'pull_requests') when 'array'
			then r.payload->'evidence'->'pull_requests' else '[]'::jsonb end) pr(repo text, number bigint, head text)
		join work_pr_bindings b on b.issue_key=r.issue_key and b.task_id=attested.task and b.repo=pr.repo and b.number=pr.number
		left join lateral (`+workAcceptanceHead+`) h on true
		where r.issue_key=$1 and r.state='credited' and r.payload->>'outcome'='pass'
		  and w.role in ('tester','reviewer','attester') and `+countedWorkReport+`
		order by attested.task, b.repo, b.number, o.record_revision, r.report_id`, issue)
	if err != nil {
		return nil, err
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (reportPass, error) {
		var p reportPass
		c := &p.check
		var number int64
		err := row.Scan(&c.EvidenceID, &c.TaskID, &c.WorkRound, &c.Repo, &number, &c.Commit, &c.ReceiptRevision, &p.agent, &p.recordedAt,
			&p.role, &p.step, &p.runEpoch, &p.modeEpoch, &p.active, &p.head, &p.base)
		c.EvidenceID = reportEvidenceID(c.EvidenceID, c.Repo, number)
		c.State, c.CheckID, c.PullRequest = "yes", c.EvidenceID, &number
		return p, err
	})
	if err != nil || len(candidates) == 0 {
		return nil, err
	}
	rows, err = q.Query(ctx, `select r.payload, w.role, w.task_id, w.run_epoch, w.mode_epoch, (r.payload->>'recorded_at')::timestamptz
		from work_reports r join work_session_requests w on w.request_id=r.session_request_id
		where r.issue_key=$1 and r.state='credited' and r.payload->>'outcome'='fail'
		  and w.role in ('tester','reviewer','attester') and `+countedWorkReport, issue)
	if err != nil {
		return nil, err
	}
	failures, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (reportFailure, error) {
		var f reportFailure
		err := row.Scan(&f.report, &f.role, &f.step, &f.runEpoch, &f.modeEpoch, &f.recordedAt)
		return f, err
	})
	if err != nil {
		return nil, err
	}
	rows, err = q.Query(ctx, `select distinct on (engine_payload->'payload'->>'evidence_id')
		engine_payload->'payload'->>'evidence_id', engine_payload->'payload'->>'standing'
		from events where issue_key=$1 and type=$2 and engine_payload->'payload'->>'evidence_id' is not null
		order by engine_payload->'payload'->>'evidence_id', seq desc`, issue, engineevent.EngineEventEvidenceStandingChanged)
	if err != nil {
		return nil, err
	}
	published := map[string]string{}
	var evidence, standing string
	if _, err := pgx.ForEachRow(rows, []any{&evidence, &standing}, func() error {
		published[evidence] = standing
		return nil
	}); err != nil {
		return nil, err
	}
	independent := map[[2]string]bool{}
	independentOf := func(task, agent string) (bool, error) {
		key := [2]string{task, agent}
		if known, read := independent[key]; read {
			return known, nil
		}
		answer, err := independentOfImplementation(ctx, q, issue, task, agent)
		independent[key] = answer
		return answer, err
	}
	passes := candidates[:0]
	for _, p := range candidates {
		ok, err := independentOf(p.check.TaskID, p.agent)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		for _, f := range failures {
			if f.step != p.step || f.role != p.role || f.runEpoch != p.runEpoch || f.modeEpoch != p.modeEpoch ||
				!f.recordedAt.After(p.recordedAt) || !slices.Contains(f.report.Attests, p.check.TaskID) ||
				!slices.Contains(f.report.FailedTasks, p.check.TaskID) || !f.names(p) {
				continue
			}
			ok, err := independentOf(p.check.TaskID, f.report.Author.AgentKey)
			if err != nil {
				return nil, err
			}
			if ok {
				p.revokedBy = append(p.revokedBy, f.report.ReportID)
			}
		}
		p.published = published[p.check.EvidenceID]
		passes = append(passes, p)
	}
	return passes, nil
}

func (f reportFailure) names(p reportPass) bool {
	named := f.report.Evidence.PullRequests
	return len(named) == 0 || slices.ContainsFunc(named, func(pr engineevent.EnginePullRequestHead) bool {
		return pr.Repo == p.check.Repo && p.check.PullRequest != nil && pr.Number == *p.check.PullRequest &&
			(pr.Head == p.check.Commit || p.head != nil && pr.Head == *p.head)
	})
}

func (p reportPass) standing() string {
	switch {
	case len(p.revokedBy) != 0 || !p.active:
		return "stale"
	case p.head == nil:
		return "unread"
	case *p.head == p.check.Commit:
		return "holds"
	case p.published != "":
		return p.published
	default:
		return "unread"
	}
}

func readWorkReportChecks(ctx context.Context, tx pgx.Tx, record *engineevent.EngineWorkRecord) error {
	passes, err := readReportPasses(ctx, tx, record.IssueKey)
	if err != nil {
		return err
	}
	for _, p := range passes {
		check := p.check
		check.Standing = p.standing()
		record.Checks = append(record.Checks, check)
	}
	return nil
}

func prepareReportStanding(ctx context.Context, c *checkStatesSettler, key string, computed *checkStatesComputed) (engineCheckStateCommit, error) {
	passes, err := readReportPasses(ctx, c.pool, key)
	if err != nil {
		return nil, err
	}
	type change struct {
		pass reportPass
		next string
	}
	var changes []change
	for _, p := range passes {
		if !p.active || len(p.revokedBy) != 0 {
			continue
		}
		next := c.standing.acceptanceStandingOf(ctx, key, p.check.Repo, p.head, p.base, &p.check.Commit)
		if next == "unread" && c.standing.worker != nil {
			computed.retry = true
		}
		if next != p.published {
			changes = append(changes, change{p, next})
		}
	}
	if len(changes) == 0 {
		return nil, nil
	}
	return func(ctx context.Context, tx pgx.Tx, issue engineIssue) ([]model.Event, error) {
		var published []model.Event
		for _, move := range changes {
			p, e := move.pass, move.pass.check
			var head, base *string
			err := tx.QueryRow(ctx, `select h.head_sha, h.base_ref from work_pr_bindings b left join lateral (`+workAcceptanceHead+`) h on true
				where b.issue_key=$1 and b.task_id=$2 and b.repo=$3 and b.number=$4`, issue.Key, e.TaskID, e.Repo, *e.PullRequest).Scan(&head, &base)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if !samePointer(head, p.head) || !samePointer(base, p.base) {
				continue
			}
			architect, engine := evidenceStandingEnvelopes(issue, "check_result", e.EvidenceID, move.next, e.TaskID, e.WorkRound, e.Repo, e.Commit, e.ReceiptRevision, new(true))
			fact := events.EngineWorkEvent(issueOwner(issue.Key).event(engineevent.EngineEventEvidenceStandingChanged, model.CheckStatesActor, nil), architect, engine)
			stored, err := c.events.Append(ctx, tx, fact)
			if err != nil {
				return nil, err
			}
			published = append(published, stored)
		}
		return published, nil
	}, nil
}

func samePointer(a, b *string) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}
