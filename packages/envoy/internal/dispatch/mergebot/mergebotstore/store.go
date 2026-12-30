package mergebotstore

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Store struct {
	pool   *store.Pool
	broker *events.Broker
}

var _ mergebot.Store = (*Store)(nil)
var _ mergebot.BotStore = (*Store)(nil)
var _ mergebot.StagingStore = (*Store)(nil)

func New(pool *store.Pool) *Store { return &Store{pool: pool, broker: events.NewBroker()} }

func (s *Store) WithEvents(broker *events.Broker) *Store {
	if broker == nil {
		return s
	}
	return &Store{pool: s.pool, broker: broker}
}

const GroupRecordedEventType = "merge_bot.group_recorded"

type GroupRecordedPayload struct {
	Repo      string                `json:"repo"`
	Group     uuid.UUID             `json:"group"`
	Judgement int64                 `json:"judgement"`
	PassAt    time.Time             `json:"pass_at"`
	Mode      string                `json:"mode"`
	Members   []GroupRecordedMember `json:"members"`
	Waits     []GroupRecordedWait   `json:"waits"`
}

type GroupRecordedMember struct {
	Number int `json:"number"`
	Lower  int `json:"lower"`
}

type GroupRecordedWait struct {
	Number int `json:"number"`
	Behind int `json:"behind"`
}

func groupRecordedPayloadOf(g mergebot.Group) GroupRecordedPayload {
	payload := GroupRecordedPayload{Repo: g.Repo, Group: g.ID, Judgement: g.Judgement, PassAt: g.PassAt.UTC(), Mode: g.Mode,
		Members: make([]GroupRecordedMember, len(g.Members)), Waits: []GroupRecordedWait{}}
	for i, member := range g.Members {
		payload.Members[i] = GroupRecordedMember{Number: member.Number, Lower: member.Lower}
	}
	for _, left := range g.LeftOut {
		if left.Reason == mergebot.LeftOutWaitsForLayer {
			payload.Waits = append(payload.Waits, GroupRecordedWait{Number: left.Number, Behind: left.Behind})
		}
	}
	return payload
}

type memberRow struct {
	Number int     `json:"number"`
	Head   string  `json:"head"`
	Rank   rankRow `json:"rank"`
	Lower  int     `json:"lower,omitempty"`
}

func memberRowsOf(members []mergebot.Member) []memberRow {
	rows := make([]memberRow, len(members))
	for i, m := range members {
		rows[i] = memberRow{Number: m.Number, Head: m.Head, Rank: rankRowOf(m.Rank), Lower: m.Lower}
	}
	return rows
}

func membersOf(rows []memberRow) []mergebot.Member {
	members := make([]mergebot.Member, len(rows))
	for i, m := range rows {
		members[i] = mergebot.Member{Number: m.Number, Head: m.Head, Rank: m.Rank.rank(), Lower: m.Lower}
	}
	return members
}

type rankRow struct {
	Known     bool                `json:"known"`
	Unread    string              `json:"unread,omitempty"`
	HasIssue  bool                `json:"has_issue"`
	IssueKey  string              `json:"issue_key,omitempty"`
	Project   string              `json:"project,omitempty"`
	Priority  *int                `json:"priority,omitempty"`
	BoardRank string              `json:"board_rank,omitempty"`
	Ranked    deliveryrank.Ranked `json:"ranked"`
}

func rankRowOf(rank mergewindow.DeliveryRank) rankRow {
	return rankRow{
		Known: rank.Known, Unread: rank.Unread, HasIssue: rank.HasIssue, IssueKey: rank.IssueKey,
		Project: rank.Project, Priority: rank.Priority, BoardRank: rank.BoardRank, Ranked: rank.Ranked,
	}
}

func (r rankRow) rank() mergewindow.DeliveryRank {
	return mergewindow.DeliveryRank{
		Known: r.Known, Unread: r.Unread, HasIssue: r.HasIssue, IssueKey: r.IssueKey,
		Project: r.Project, Priority: r.Priority, BoardRank: r.BoardRank, Ranked: r.Ranked,
	}
}

type leftOutRow struct {
	Number       int     `json:"number"`
	Head         string  `json:"head,omitempty"`
	Rank         rankRow `json:"rank"`
	Reason       string  `json:"reason"`
	Check        string  `json:"check,omitempty"`
	Behind       int     `json:"behind,omitempty"`
	Fact         string  `json:"fact,omitempty"`
	OwnReadiness string  `json:"own_readiness,omitempty"`
}

type verdictRow struct {
	Number        int    `json:"number"`
	Head          string `json:"head"`
	Line          string `json:"line,omitempty"`
	Fact          string `json:"fact,omitempty"`
	Trunk         string `json:"trunk,omitempty"`
	DefaultBranch string `json:"default_branch,omitempty"`
}

type queueGroupRow struct {
	GroupSHA string          `json:"group_sha,omitempty"`
	Entries  []queueEntryRow `json:"entries"`
}

type queueEntryRow struct {
	Number   int    `json:"number,omitempty"`
	Head     string `json:"head,omitempty"`
	Position int    `json:"position"`
}

func dayBounds(day time.Time) (start, end time.Time) {
	day = day.UTC()
	start = time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
	return start, start.AddDate(0, 0, 1)
}

func (s *Store) RecordGroup(ctx context.Context, g mergebot.Group) (bool, error) {
	if g.Judgement <= 0 {
		return false, fmt.Errorf("record group of %s: judgement %d is not database-issued", g.Repo, g.Judgement)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `insert into merge_bot_judgements (repo, judgement) values ($1, 0)
		on conflict (repo) do nothing`, g.Repo); err != nil {
		return false, err
	}
	var latest int64
	if err := tx.QueryRow(ctx, `select judgement from merge_bot_judgements where repo = $1 for update`, g.Repo).Scan(&latest); err != nil {
		return false, err
	}
	if latest > g.Judgement {
		return false, nil
	}
	isJudgedPass := latest < g.Judgement
	if isJudgedPass && g.PassAt.IsZero() {
		return false, fmt.Errorf("record group of %s: judgement %d has no PassAt", g.Repo, g.Judgement)
	}
	if isJudgedPass {
		if _, err := tx.Exec(ctx, `update merge_bot_judgements set judgement = $2 where repo = $1`, g.Repo, g.Judgement); err != nil {
			return false, err
		}
	}
	rows, err := tx.Query(ctx, `select `+groupColumns+` from merge_bot_groups
		where repo = $1 order by judgement desc, pass_at desc, id desc limit 1`, g.Repo)
	if err != nil {
		return false, err
	}
	groups, err := pgx.CollectRows(rows, scanGroup)
	if err != nil {
		return false, err
	}
	if len(groups) != 0 && mergebot.SameGroup(groups[0], g) {
		return false, tx.Commit(ctx)
	}
	if !isJudgedPass {
		if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&g.PassAt); err != nil {
			return false, err
		}
	}
	members := memberRowsOf(g.Members)
	leftOut := make([]leftOutRow, len(g.LeftOut))
	for k, l := range g.LeftOut {
		leftOut[k] = leftOutRow{Number: l.Number, Head: l.Head, Rank: rankRowOf(l.Rank), Reason: string(l.Reason), Check: l.Check,
			Behind: l.Behind, Fact: l.Fact, OwnReadiness: l.OwnReadiness}
	}
	verdicts := make([]verdictRow, len(g.Verdicts))
	for k, v := range g.Verdicts {
		verdicts[k] = verdictRow(v)
	}
	tag, err := tx.Exec(ctx, `
		insert into merge_bot_groups (repo, id, pass_at, base_sha, members, size, left_out, mode, judgement, waits, verdicts)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		on conflict (repo, id) do nothing`,
		g.Repo, g.ID, g.PassAt, g.BaseSHA, members, g.Size, leftOut, g.Mode, g.Judgement, string(g.Waits), verdicts)
	if err != nil {
		return false, err
	}
	var recorded []model.Event
	var kept, pruned int64
	if tag.RowsAffected() == 1 {
		projects, err := events.RepositoryProjects(ctx, tx, g.Repo)
		if err != nil {
			return false, err
		}
		recorded, err = s.broker.AppendOnProjects(ctx, tx, projects, model.Event{Type: GroupRecordedEventType,
			Actor: model.Actor{Kind: "system", ID: "merge-bot"}, Payload: groupRecordedPayloadOf(g)})
		if err != nil {
			return false, fmt.Errorf("record group of %s: %w", g.Repo, err)
		}
		if err := recordForkDepartures(ctx, tx, g); err != nil {
			return false, err
		}
		if err := tx.QueryRow(ctx, pruneGroupHistorySQL, g.Repo, g.PassAt, delivery.MergeBotRecordRetention,
			mergebot.LeftOutFactNotRead, mergewindow.UnreadQueue).Scan(&kept, &pruned); err != nil {
			return false, fmt.Errorf("prune group history of %s: %w", g.Repo, err)
		}
		if _, err := tx.Exec(ctx, expireFirstReadinessSQL, g.Repo, g.PassAt, delivery.MergeBotRecordRetention); err != nil {
			return false, fmt.Errorf("expire first readiness of %s: %w", g.Repo, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	if pruned > 0 {
		slog.InfoContext(ctx, "dispatch: merge bot: pruned group history", "repo", g.Repo, "kept_before_cutoff", kept, "pruned", pruned)
	}
	for _, event := range recorded {
		s.broker.Publish(event)
	}
	return tag.RowsAffected() == 1, nil
}

const expireFirstReadinessSQL = `
	with expired as (
		update pull_request_heads p set merge_bot_readiness_history_incomplete=true
		from merge_bot_first_readiness r
		where r.repo=$1 and lower(p.repo)=lower(r.repo) and r.number=p.number and p.state in ('closed','merged')
			and coalesce(p.closed_at,p.merged_at) < $2::timestamptz - $3::interval
			and not exists (
				select from pull_request_heads other
				where lower(other.repo)=lower(p.repo) and other.number=p.number
					and (other.state in ('closed','merged')
						and coalesce(other.closed_at,other.merged_at) < $2::timestamptz - $3::interval) is not true
			)
		returning r.repo,p.number
	)
	delete from merge_bot_first_readiness r using expired e where e.repo=r.repo and e.number=r.number`

const pruneGroupHistorySQL = `
	with retention as (
		select date_trunc('day', $2::timestamptz - $3::interval, 'UTC') as cutoff,
			(select min(read_at) from merge_bot_queue_reads where repo=$1) as first_queue_read
	), old_proposals as materialized (
		select g.id,g.judgement,g.pass_at,array(
			select (omitted.value->>'number')::int from jsonb_array_elements(g.left_out) as omitted(value)
			where omitted.value->>'reason'=$4 and omitted.value->>'fact'=$5
				and omitted.value->>'number' is not null
		) as queue_unread
		from merge_bot_groups g, retention where g.repo=$1 and g.pass_at < retention.cutoff
	), pruned as (
		delete from merge_bot_groups g using old_proposals older, retention
		where g.repo=$1 and g.id=older.id
			and exists (
				select from old_proposals dominating
				where (dominating.judgement,dominating.pass_at,dominating.id) > (older.judgement,older.pass_at,older.id)
					and dominating.pass_at >= older.pass_at
					and dominating.pass_at < least(retention.cutoff,retention.first_queue_read)
					and dominating.queue_unread <@ older.queue_unread
			)
			and not exists (
				select from merge_bot_stagings s where s.repo=g.repo and s.group_id=g.id and (
					s.ended_at is null
					or (s.verdict='splits' and cardinality(s.consumed_halves) <
						case when jsonb_typeof(s.halves)='array' then jsonb_array_length(s.halves) else 0 end)
					or (s.verdict in ('unknown','stalled') and cardinality(s.told_members) <
						case when jsonb_typeof(s.members)='array' then jsonb_array_length(s.members) else 0 end)
					or exists (select from merge_bot_staging_left l where l.repo=s.repo and l.staging=s.id and l.told_at is null)
				)
			)
		returning g.id
	)
	select (select count(*) from old_proposals) - count(*), count(*) from pruned`

const groupColumns = `repo, id, pass_at, base_sha, members, size, left_out, mode, judgement, waits, verdicts`

func scanGroup(row pgx.CollectableRow) (mergebot.Group, error) {
	var (
		g        mergebot.Group
		members  []memberRow
		leftOut  []leftOutRow
		waits    string
		verdicts []verdictRow
	)
	if err := row.Scan(&g.Repo, &g.ID, &g.PassAt, &g.BaseSHA, &members, &g.Size, &leftOut, &g.Mode, &g.Judgement, &waits, &verdicts); err != nil {
		return mergebot.Group{}, err
	}
	g.Waits = mergebot.LandingWait(waits)
	g.PassAt = g.PassAt.UTC()
	g.Members = membersOf(members)
	g.LeftOut = make([]mergebot.LeftOut, len(leftOut))
	for k, l := range leftOut {
		g.LeftOut[k] = mergebot.LeftOut{Number: l.Number, Head: l.Head, Rank: l.Rank.rank(), Reason: mergebot.LeftOutReason(l.Reason), Check: l.Check,
			Behind: l.Behind, Fact: l.Fact, OwnReadiness: l.OwnReadiness}
	}
	if len(verdicts) > 0 {
		g.Verdicts = make([]mergebot.WindowVerdict, len(verdicts))
		for k, v := range verdicts {
			g.Verdicts[k] = mergebot.WindowVerdict(v)
		}
	}
	return g, nil
}

func (s *Store) LastGroup(ctx context.Context, repo string) (mergebot.Group, bool, error) {
	rows, err := s.pool.Query(ctx, `select `+groupColumns+` from merge_bot_groups
		where repo = $1 order by judgement desc, pass_at desc, id desc limit 1`, repo)
	if err != nil {
		return mergebot.Group{}, false, err
	}
	groups, err := pgx.CollectRows(rows, scanGroup)
	if err != nil || len(groups) == 0 {
		return mergebot.Group{}, false, err
	}
	return groups[0], true, nil
}

func (s *Store) GroupAtOrBefore(ctx context.Context, repo string, at time.Time, after *time.Time, members []int) (mergebot.Group, bool, error) {
	rows, err := s.pool.Query(ctx, `select `+groupColumns+` from merge_bot_groups
		where repo = $1 and pass_at <= $2 and ($3::timestamptz is null or pass_at > $3)
			and not exists (
				select 1 from jsonb_array_elements(left_out) as omitted(value)
				where (omitted.value->>'number')::int = any($4::int[])
					and omitted.value->>'reason' = $5 and omitted.value->>'fact' = $6)
		order by judgement desc, pass_at desc, id desc limit 1`, repo, at, after, members,
		mergebot.LeftOutFactNotRead, mergewindow.UnreadQueue)
	if err != nil {
		return mergebot.Group{}, false, err
	}
	groups, err := pgx.CollectRows(rows, scanGroup)
	if err != nil || len(groups) == 0 {
		return mergebot.Group{}, false, err
	}
	return groups[0], true, nil
}

func (s *Store) DayGroups(ctx context.Context, repo string, day time.Time) ([]mergebot.Group, error) {
	start, end := dayBounds(day)
	rows, err := s.pool.Query(ctx, `select `+groupColumns+` from merge_bot_groups
		where repo = $1 and pass_at >= $2 and pass_at < $3 order by judgement, pass_at, id`, repo, start, end)
	if err != nil {
		return nil, err
	}
	groups, err := pgx.CollectRows(rows, scanGroup)
	if err != nil {
		return nil, err
	}
	if groups == nil {
		groups = []mergebot.Group{}
	}
	return groups, nil
}

func (s *Store) RecordOutcomes(ctx context.Context, outcomes []mergebot.Outcome) error {
	if len(outcomes) == 0 {
		return nil
	}
	var (
		repos, heads, kinds, groupSHAs, groupIDs, tests []string
		numbers                                         []int
		ended                                           []time.Time
		runs                                            []int64
	)
	for _, o := range outcomes {
		groupID := ""
		if o.GroupID != uuid.Nil {
			groupID = o.GroupID.String()
		}
		repos, numbers, heads, kinds = append(repos, o.Repo), append(numbers, o.Number), append(heads, o.Head), append(kinds, o.Kind)
		ended, groupSHAs, groupIDs = append(ended, o.At), append(groupSHAs, o.GroupSHA), append(groupIDs, groupID)
		runs, tests = append(runs, o.Run), append(tests, o.Test)
	}
	_, err := s.pool.Exec(ctx, `
		insert into merge_bot_outcomes (repo, number, head, kind, ended_at, group_sha, group_id, run, test)
		select repo, number, head, kind, ended_at, nullif(group_sha, ''), nullif(group_id, '')::uuid, nullif(run, 0), nullif(test, '')
		from unnest($1::text[], $2::integer[], $3::text[], $4::text[], $5::timestamptz[], $6::text[], $7::text[], $8::bigint[], $9::text[])
			with ordinality as o(repo, number, head, kind, ended_at, group_sha, group_id, run, test, k)
		order by k
		on conflict (repo, number, head) do nothing`,
		repos, numbers, heads, kinds, ended, groupSHAs, groupIDs, runs, tests)
	return err
}

const outcomeSelect = `select repo, number, head, kind, ended_at, coalesce(group_sha, ''),
	coalesce(group_id, '00000000-0000-0000-0000-000000000000'::uuid), coalesce(run, 0), coalesce(test, '')
	from merge_bot_outcomes`

func collectOutcomes(rows pgx.Rows, err error) ([]mergebot.Outcome, error) {
	if err != nil {
		return nil, err
	}
	outcomes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.Outcome, error) {
		var o mergebot.Outcome
		err := row.Scan(&o.Repo, &o.Number, &o.Head, &o.Kind, &o.At, &o.GroupSHA, &o.GroupID, &o.Run, &o.Test)
		o.At = o.At.UTC()
		return o, err
	})
	if err != nil {
		return nil, err
	}
	if outcomes == nil {
		outcomes = []mergebot.Outcome{}
	}
	return outcomes, nil
}

func (s *Store) OutcomesBetween(ctx context.Context, repo string, from, to time.Time) ([]mergebot.Outcome, error) {
	return collectOutcomes(s.pool.Query(ctx, outcomeSelect+` where repo = $1 and ended_at >= $2 and ended_at < $3
		order by ended_at, number, head`, repo, from, to))
}

func (s *Store) DayQueueReads(ctx context.Context, repo string, day time.Time) ([]mergebot.QueueRead, error) {
	start, end := dayBounds(day)
	rows, err := s.pool.Query(ctx, `select read_at, groups from merge_bot_queue_reads
		where repo = $1 and read_at >= $2 and read_at < $3 order by read_at`, repo, start, end)
	return collectQueueReads(repo, rows, err)
}

func (s *Store) QueueReadsAfter(ctx context.Context, repo string, after time.Time, limit int) ([]mergebot.QueueRead, error) {
	rows, err := s.pool.Query(ctx, `select read_at, groups from merge_bot_queue_reads
		where repo = $1 and read_at > $2 order by read_at limit $3`, repo, after, limit)
	return collectQueueReads(repo, rows, err)
}

func collectQueueReads(repo string, rows pgx.Rows, err error) ([]mergebot.QueueRead, error) {
	if err != nil {
		return nil, err
	}
	reads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.QueueRead, error) {
		read := mergebot.QueueRead{Repo: repo}
		var groups []queueGroupRow
		if err := row.Scan(&read.ReadAt, &groups); err != nil {
			return mergebot.QueueRead{}, err
		}
		read.ReadAt = read.ReadAt.UTC()
		read.Groups = make([]mergebot.QueueGroup, len(groups))
		for k, g := range groups {
			entries := make([]mergebot.QueueEntry, len(g.Entries))
			for j, e := range g.Entries {
				entries[j] = mergebot.QueueEntry{Number: e.Number, Head: e.Head, Position: e.Position}
			}
			read.Groups[k] = mergebot.QueueGroup{GroupSHA: g.GroupSHA, Entries: entries}
		}
		return read, nil
	})
	if err != nil {
		return nil, err
	}
	if reads == nil {
		reads = []mergebot.QueueRead{}
	}
	return reads, nil
}
