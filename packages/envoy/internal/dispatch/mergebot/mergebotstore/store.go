package mergebotstore

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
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

	mainFailureWriter func(context.Context, mergebot.Staging, int, string, map[string]string) error
}

var _ mergebot.Store = (*Store)(nil)
var _ mergebot.BotStore = (*Store)(nil)
var _ mergebot.StagingStore = (*Store)(nil)

func New(pool *store.Pool) *Store { return &Store{pool: pool, broker: events.NewBroker()} }

func (s *Store) WithEvents(broker *events.Broker) *Store {
	if broker == nil {
		return s
	}
	copy := *s
	copy.broker = broker
	return &copy
}

func groupRecordedPayloadOf(g mergebot.Group) model.GroupRecordedPayload {
	payload := model.GroupRecordedPayload{Repo: g.Repo, Group: g.ID, Judgement: g.Judgement, PassAt: g.PassAt.UTC(), Mode: g.Mode,
		Members: make([]model.GroupRecordedMember, len(g.Members)), Waits: []model.GroupRecordedWait{}}
	for i, member := range g.Members {
		payload.Members[i] = model.GroupRecordedMember{Number: member.Number, Lower: member.Lower}
	}
	for _, left := range g.LeftOut {
		if left.Reason == mergebot.LeftOutWaitsForLayer {
			payload.Waits = append(payload.Waits, model.GroupRecordedWait{Number: left.Number, Behind: left.Behind})
		}
	}
	return payload
}

type memberRow struct {
	Number      int             `json:"number"`
	Head        string          `json:"head"`
	Rank        rankRow         `json:"rank"`
	Lower       int             `json:"lower,omitempty"`
	OwnCIReused *ownCIReusedRow `json:"own_ci_reused,omitempty"`
}

type ownCIReusedRow struct {
	Base      string `json:"base"`
	State     string `json:"state"`
	Judgement int64  `json:"judgement"`
	Refused   bool   `json:"refused,omitempty"`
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
	Number       int             `json:"number"`
	Head         string          `json:"head,omitempty"`
	Rank         rankRow         `json:"rank"`
	Reason       string          `json:"reason"`
	Check        string          `json:"check,omitempty"`
	Behind       int             `json:"behind,omitempty"`
	Fact         string          `json:"fact,omitempty"`
	OwnReadiness string          `json:"own_readiness,omitempty"`
	NamesKnown   bool            `json:"names_known,omitempty"`
	OwnCIReused  *ownCIReusedRow `json:"own_ci_reused,omitempty"`
}

func groupRowsOf(g mergebot.Group) ([]memberRow, []leftOutRow) {
	type rowKey struct {
		number int
		head   string
	}
	reused := make(map[rowKey]*ownCIReusedRow, len(g.OwnCIReused))
	for _, fact := range g.OwnCIReused {
		reused[rowKey{fact.Number, fact.Head}] = &ownCIReusedRow{Base: fact.Base, State: string(fact.State), Judgement: fact.Judgement, Refused: g.OwnCIRefused}
	}
	members := memberRowsOf(g.Members)
	for k := range members {
		members[k].OwnCIReused = reused[rowKey{members[k].Number, members[k].Head}]
	}
	leftOut := make([]leftOutRow, len(g.LeftOut))
	for k, l := range g.LeftOut {
		leftOut[k] = leftOutRow{Number: l.Number, Head: l.Head, Rank: rankRowOf(l.Rank), Reason: string(l.Reason), Check: l.Check,
			Behind: l.Behind, Fact: l.Fact, OwnReadiness: l.OwnReadiness, NamesKnown: l.NamesKnown, OwnCIReused: reused[rowKey{l.Number, l.Head}]}
	}
	return members, leftOut
}

func ownCIReusedOf(g *mergebot.Group, number int, head string, row *ownCIReusedRow) {
	if row == nil {
		return
	}
	g.OwnCIReused = append(g.OwnCIReused, mergebot.ReusedOwnCI{Number: number, Head: head, Base: row.Base, State: mergebot.OwnCIState(row.State), Judgement: row.Judgement})
	g.OwnCIRefused = g.OwnCIRefused || row.Refused
}

type verdictRow struct {
	Number        int    `json:"number"`
	Head          string `json:"head"`
	Line          string `json:"line,omitempty"`
	Fact          string `json:"fact,omitempty"`
	Trunk         string `json:"trunk,omitempty"`
	DefaultBranch string `json:"default_branch,omitempty"`
	Named         []int  `json:"named"`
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

func (s *Store) RecordGroup(ctx context.Context, g mergebot.Group) (isRecorded bool, _ error) {
	if g.Judgement <= 0 {
		return false, fmt.Errorf("record group of %s: judgement %d is not database-issued", g.Repo, g.Judgement)
	}
	var projects []string
	var recorded []model.Event
	err := s.pool.InBackground(ctx, store.BackgroundStep{
		Name: "merge-groups", Subject: g.Repo,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) (err error) {
			projects, err = s.broker.LockRepositoryProjects(ctx, tx, g.Repo)
			return err
		},
		Work: func(ctx context.Context, tx pgx.Tx) error {
			inserted, err := judgeAndInsertGroup(ctx, tx, &g)
			if err != nil || !inserted {
				return err
			}
			isRecorded = true
			if recorded, err = s.broker.AppendOnProjects(ctx, tx, projects, model.GroupRecorded.New(model.Event{},
				model.Actor{Kind: "system", ID: "merge-bot"}, groupRecordedPayloadOf(g))); err != nil {
				return fmt.Errorf("record group of %s: %w", g.Repo, err)
			}
			return recordForkDepartures(ctx, tx, g)
		},
	})
	if err != nil {
		return false, err
	}
	s.broker.Publish(recorded...)
	if isRecorded {
		if err := s.pruneGroupHistory(ctx, g); err != nil {
			slog.WarnContext(ctx, "dispatch: merge bot: the next group prunes what this one left", "repo", g.Repo, "error", err)
		}
	}
	return isRecorded, nil
}

func judgeAndInsertGroup(ctx context.Context, tx pgx.Tx, g *mergebot.Group) (bool, error) {
	if _, err := tx.Exec(ctx, `insert into merge_bot_marks (repo, kind, judgement) values ($1, 'judgement', 0)
		on conflict (repo, kind) do nothing`, g.Repo); err != nil {
		return false, err
	}
	var latest int64
	if err := tx.QueryRow(ctx, `select judgement from merge_bot_marks where repo = $1 and kind = 'judgement' for update`, g.Repo).Scan(&latest); err != nil {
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
		if _, err := tx.Exec(ctx, `update merge_bot_marks set judgement = $2 where repo = $1 and kind = 'judgement'`, g.Repo, g.Judgement); err != nil {
			return false, err
		}
	}
	last, found, err := oneGroup(ctx, tx, `where repo = $1`, g.Repo)
	if err != nil {
		return false, err
	}
	if found && mergebot.SameGroup(last, *g) {
		if last.OwnCIRefused || !slices.Equal(last.OwnCIReused, g.OwnCIReused) {
			last.OwnCIReused, last.OwnCIRefused = g.OwnCIReused, false
			if err := updateGroupRows(ctx, tx, last); err != nil {
				return false, fmt.Errorf("record group of %s: mark own ci reuse: %w", g.Repo, err)
			}
		}
		return false, nil
	}
	if !isJudgedPass {
		if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&g.PassAt); err != nil {
			return false, err
		}
	}
	members, leftOut := groupRowsOf(*g)
	verdicts := make([]verdictRow, len(g.Verdicts))
	for k, v := range g.Verdicts {
		verdicts[k] = verdictRow(v)
	}
	tag, err := tx.Exec(ctx, `
		insert into merge_bot_groups (repo, id, pass_at, base_sha, members, size, left_out, mode, judgement, waits, verdicts)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		on conflict (repo, id) do nothing`,
		g.Repo, g.ID, g.PassAt, g.BaseSHA, members, g.Size, leftOut, g.Mode, g.Judgement, string(g.Waits), verdicts)
	return err == nil && tag.RowsAffected() == 1, err
}

func (s *Store) pruneGroupHistory(ctx context.Context, g mergebot.Group) error {
	var kept, pruned int64
	if err := s.pool.QueryRow(ctx, pruneGroupHistorySQL, g.Repo, g.PassAt, delivery.MergeBotRecordRetention,
		mergebot.LeftOutFactNotRead, mergewindow.UnreadQueue).Scan(&kept, &pruned); err != nil {
		return fmt.Errorf("prune group history of %s: %w", g.Repo, err)
	}
	if pruned > 0 {
		slog.InfoContext(ctx, "dispatch: merge bot: pruned group history", "repo", g.Repo, "kept_before_cutoff", kept, "pruned", pruned)
	}
	if _, err := s.pool.Exec(ctx, expireFirstReadinessSQL, g.Repo, g.PassAt, delivery.MergeBotRecordRetention); err != nil {
		return fmt.Errorf("expire first readiness of %s: %w", g.Repo, err)
	}
	return nil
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

func updateGroupRows(ctx context.Context, tx pgx.Tx, g mergebot.Group) error {
	members, leftOut := groupRowsOf(g)
	_, err := tx.Exec(ctx, `update merge_bot_groups set members = $3, left_out = $4 where repo = $1 and id = $2`, g.Repo, g.ID, members, leftOut)
	return err
}

func (s *Store) SettleOwnCIReuse(ctx context.Context, repo string, group uuid.UUID, checked []mergebot.ReusedOwnCI, refused bool) (bool, error) {
	settled, err := s.settleOwnCIReuse(ctx, repo, group, checked, refused)
	if err != nil {
		return false, fmt.Errorf("settle own ci reuse of group %s of %s: %w", group, repo, err)
	}
	return settled, nil
}

func (s *Store) settleOwnCIReuse(ctx context.Context, repo string, group uuid.UUID, checked []mergebot.ReusedOwnCI, refused bool) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `select `+groupColumns+` from merge_bot_groups where repo = $1 and id = $2 for update`, repo, group)
	if err != nil {
		return false, err
	}
	groups, err := pgx.CollectRows(rows, scanGroup)
	if err != nil || len(groups) == 0 || groups[0].OwnCIRefused || !slices.Equal(groups[0].OwnCIReused, checked) {
		return false, err
	}
	g := groups[0]
	g.OwnCIRefused = refused
	if !refused {
		g.OwnCIReused = nil
	}
	if err := updateGroupRows(ctx, tx, g); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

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
	for _, m := range members {
		ownCIReusedOf(&g, m.Number, m.Head, m.OwnCIReused)
	}
	g.LeftOut = make([]mergebot.LeftOut, len(leftOut))
	for k, l := range leftOut {
		g.LeftOut[k] = mergebot.LeftOut{Number: l.Number, Head: l.Head, Rank: l.Rank.rank(), Reason: mergebot.LeftOutReason(l.Reason), Check: l.Check,
			Behind: l.Behind, Fact: l.Fact, OwnReadiness: l.OwnReadiness, NamesKnown: l.NamesKnown}
		ownCIReusedOf(&g, l.Number, l.Head, l.OwnCIReused)
	}
	if len(verdicts) > 0 {
		g.Verdicts = make([]mergebot.WindowVerdict, len(verdicts))
		for k, v := range verdicts {
			g.Verdicts[k] = mergebot.WindowVerdict(v)
		}
	}
	return g, nil
}

// oneGroup is the latest group where names, if any.
func oneGroup(ctx context.Context, q store.Queryer, where string, args ...any) (mergebot.Group, bool, error) {
	rows, err := q.Query(ctx, `select `+groupColumns+` from merge_bot_groups `+where+` order by judgement desc, pass_at desc, id desc limit 1`, args...)
	if err != nil {
		return mergebot.Group{}, false, err
	}
	groups, err := pgx.CollectRows(rows, scanGroup)
	if err != nil || len(groups) == 0 {
		return mergebot.Group{}, false, err
	}
	return groups[0], true, nil
}

func (s *Store) LastGroup(ctx context.Context, repo string) (mergebot.Group, bool, error) {
	return oneGroup(ctx, s.pool, `where repo = $1`, repo)
}

func (s *Store) GroupAtOrBefore(ctx context.Context, repo string, at time.Time, after *time.Time, members []int) (mergebot.Group, bool, error) {
	return oneGroup(ctx, s.pool, `where repo = $1 and pass_at <= $2 and ($3::timestamptz is null or pass_at > $3)
			and not exists (
				select 1 from jsonb_array_elements(left_out) as omitted(value)
				where (omitted.value->>'number')::int = any($4::int[])
					and omitted.value->>'reason' = $5 and omitted.value->>'fact' = $6)`, repo, at, after, members,
		mergebot.LeftOutFactNotRead, mergewindow.UnreadQueue)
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
