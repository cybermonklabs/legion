package mergebotstore

import (
	"context"
	"fmt"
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
	Number       int                     `json:"number"`
	Head         string                  `json:"head,omitempty"`
	Rank         rankRow                 `json:"rank"`
	Reason       string                  `json:"reason"`
	Check        string                  `json:"check,omitempty"`
	Behind       int                     `json:"behind,omitempty"`
	Fact         string                  `json:"fact,omitempty"`
	OwnReadiness string                  `json:"own_readiness,omitempty"`
	Failing      []string                `json:"failing,omitempty"`
	Refusals     []mergebot.CheckRefusal `json:"refusals,omitempty"`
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
			Behind: l.Behind, Fact: l.Fact, OwnReadiness: l.OwnReadiness, Failing: l.Failing, Refusals: l.Refusals}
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
	if tag.RowsAffected() == 1 {
		projects, err := events.RepositoryProjects(ctx, tx, g.Repo)
		if err != nil {
			return false, err
		}
		var previous mergebot.Group
		if len(groups) != 0 {
			previous = groups[0]
		}
		recorded, err = s.appendQueueChanges(ctx, tx, g.Repo, groupQueueChanges(previous, g), projects)
		if err != nil {
			return false, err
		}
		telemetry, err := s.broker.AppendOnProjects(ctx, tx, projects, model.Event{Type: GroupRecordedEventType,
			Actor: model.Actor{Kind: "system", ID: "merge-bot"}, Payload: groupRecordedPayloadOf(g)})
		if err != nil {
			return false, fmt.Errorf("record group of %s: %w", g.Repo, err)
		}
		recorded = append(recorded, telemetry...)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	for _, event := range recorded {
		s.broker.Publish(event)
	}
	return tag.RowsAffected() == 1, nil
}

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
			Behind: l.Behind, Fact: l.Fact, OwnReadiness: l.OwnReadiness, Failing: l.Failing, Refusals: l.Refusals}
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
	for _, outcome := range outcomes {
		if err := s.recordOutcome(ctx, outcome); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) recordOutcome(ctx context.Context, o mergebot.Outcome) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var group any
	if o.GroupID != uuid.Nil {
		group = o.GroupID
	}
	tag, err := tx.Exec(ctx, `insert into merge_bot_outcomes (repo,number,head,kind,ended_at,group_sha,group_id,run,test)
		values ($1,$2,$3,$4,$5,nullif($6,''),$7,nullif($8,0),nullif($9,''))
		on conflict (repo,number,head) do nothing`,
		o.Repo, o.Number, o.Head, o.Kind, o.At, o.GroupSHA, group, o.Run, o.Test)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	if err := delivery.LockPullRequestHead(ctx, tx, o.Repo, o.Number); err != nil {
		return err
	}
	var merged, journalled bool
	if err := tx.QueryRow(ctx, `select
		exists(select from pull_request_heads where lower(repo)=lower($1) and number=$2 and head_sha=$3 and state='merged'),
		exists(select from merge_bot_merges m, jsonb_array_elements(m.layers) l
			where m.repo=$1 and m.confirmed_at is not null and l->'number'=to_jsonb($2::integer) and l->>'head'=$3)`,
		o.Repo, o.Number, o.Head).Scan(&merged, &journalled); err != nil {
		return err
	}
	if journalled || (merged && o.Kind != mergebot.OutcomeLanded) {
		return tx.Commit(ctx)
	}
	state := mergebot.QueueMerged
	var changes []model.Event
	if o.Kind != mergebot.OutcomeLanded {
		state = mergebot.QueueLeft
		changes, err = delivery.FinalizeQueueDeparture(ctx, tx, s.broker, o.Repo, o.Number, o.Head)
		if err != nil {
			return err
		}
	}
	queue, err := s.appendQueueChanges(ctx, tx, o.Repo, []queueChange{{number: o.Number, head: o.Head, state: state}}, nil)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.publishQueueChanges(changes)
	s.publishQueueChanges(queue)
	return nil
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
