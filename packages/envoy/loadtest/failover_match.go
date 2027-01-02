package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	failoverMatchTimeout = 30 * time.Minute
	failoverLastSeconds  = 5 * time.Second
	failoverNamedWrites  = 20
	failoverDoubledRoute = "POST /api/v1/issues/{key}/comments"
	failoverCommentsKey  = "comments_pkey"
	failoverDoubleWait   = time.Minute
)

var failoverPlainComment = []string{"id", "issue_key", "author", "body", "created_at", "search", "node_kind", "node_address", "project_key"}

// The server stamps every comment of an issue with these values, so one with any other is no plain comment.
const failoverPlainStamp = `{"resolved": false, "target_project_keys": [], "target_owner_required": false, "target_parties": [],
	"copied_project_keys": [], "copied_owner_required": false, "copied_parties": []}`

type matchCount struct {
	Acknowledged   int `json:"acknowledged"`
	Matched        int `json:"matched"`
	Replaced       int `json:"replaced"`
	Missing        int `json:"missing"`
	Doubled        int `json:"doubled"`
	StoredNothing  int `json:"stored_nothing"`
	NotJudged      int `json:"not_judged"`
	Unacknowledged int `json:"unacknowledged"`
	NoAnswer       int `json:"no_answer"`
	WithRow        int `json:"unacknowledged_with_row"`
	WithoutRow     int `json:"unacknowledged_without_row"`
	RowUnknown     int `json:"unacknowledged_row_unknown"`
	Unexplained    int `json:"unexplained"`
}

func (c *matchCount) add(o matchCount) {
	c.Acknowledged += o.Acknowledged
	c.Matched += o.Matched
	c.Replaced += o.Replaced
	c.Missing += o.Missing
	c.Doubled += o.Doubled
	c.StoredNothing += o.StoredNothing
	c.NotJudged += o.NotJudged
	c.Unacknowledged += o.Unacknowledged
	c.NoAnswer += o.NoAnswer
	c.WithRow += o.WithRow
	c.WithoutRow += o.WithoutRow
	c.RowUnknown += o.RowUnknown
	c.Unexplained += o.Unexplained
}

func (c matchCount) stored() int { return c.Matched + c.Replaced + c.Missing + c.Doubled }

type matchRoute struct {
	Name  string         `json:"name"`
	Table string         `json:"table,omitempty"`
	Key   string         `json:"key,omitempty"`
	Why   map[string]int `json:"why,omitempty"`
	matchCount
}

type matchResult struct {
	Total   matchCount     `json:"total"`
	Routes  []*matchRoute  `json:"routes"`
	Missing []journalWrite `json:"missing_writes,omitempty"`
	Doubled []journalWrite `json:"doubled_writes,omitempty"`

	LostGates []string `json:"issues_that_lost_a_gate_write,omitempty"`

	matched []journalWrite
}

type writeFacts struct {
	rows, held, again int
	events, own, mine int
	alike, odd        int
	later             bool
	stored, mark      *time.Time
	group, actor      *string
}

type rowAlone struct {
	route   string
	repeats []int64
}

type failoverBase struct {
	event int64
	marks map[int64]time.Time
	gates map[string]gateRecord

	documents []string
	newest    []int32
	reviews   []string
}

func readFailoverBase(ctx context.Context, tx pgx.Tx, writes []journalWrite) (failoverBase, error) {
	base := failoverBase{marks: map[int64]time.Time{}}
	if err := stageJournal(ctx, tx, writes); err != nil {
		return base, err
	}
	if err := tx.QueryRow(ctx, `select coalesce(max(id), 0) from public.events`).Scan(&base.event); err != nil {
		return base, err
	}
	if err := stageEvents(ctx, tx, base.event); err != nil {
		return base, err
	}
	for _, name := range []string{failoverDocumentReadRoute, failoverThreadReadRoute} {
		facts, err := findFacts(ctx, tx, name, failoverRules[name])
		if err != nil {
			return base, fmt.Errorf("read the earlier copy for %s: %w", name, err)
		}
		for seq, f := range facts {
			if f.mark != nil {
				base.marks[seq] = *f.mark
			}
		}
	}
	if err := tx.QueryRow(ctx, `with documents as materialized (`+failoverDocuments+`),
		newest as (select t.artifact_id, max(t.number) as number from documents d join public.artifact_versions t on t.artifact_id = d.id group by t.artifact_id)
		select (select coalesce(array_agg(artifact_id::text order by artifact_id), '{}') from newest), (select coalesce(array_agg(number order by artifact_id), '{}') from newest)`).Scan(&base.documents, &base.newest); err != nil {
		return base, fmt.Errorf("read the earlier copy's document versions: %w", err)
	}
	if err := tx.QueryRow(ctx, `with documents as materialized (`+failoverDocuments+`)
		select coalesce(array_agg(t.id::text), '{}') from documents d join public.artifact_reviews t on t.artifact_id = d.id`).Scan(&base.reviews); err != nil {
		return base, fmt.Errorf("read the earlier copy's reviews: %w", err)
	}
	var err error
	base.gates, err = readGates(ctx, tx)
	return base, err
}

const failoverDocuments = `select distinct ` + failoverPathID + ` as id from pg_temp.failover_writes w where w.name in ('` + failoverEditRoute + `', '` + failoverPlanReviewRoute + `')`

func (r failoverDocumentRows) query() string {
	return `with documents as materialized (
			select d.id, coalesce(b.number, 0) as newest from (` + failoverDocuments + `) d left join unnest($1::text[], $2::int[]) b (id, number) on b.id::uuid = d.id),
		held as materialized (select unnest($3::text[])::uuid as id),
		acknowledged as materialized (select w.seq, t.id from pg_temp.failover_writes w join ` + r.Table + ` t on ` + failoverRules[r.Route].Named + `
			where w.name = '` + r.Route + `' and w.acknowledged and w.v->>'changed' is distinct from 'false'),
		added as materialized (
			select t.id, ` + r.Key + ` as key, row_number() over (partition by ` + r.Key + ` order by t.id in (select id from acknowledged) desc, t.id) as nth
			from documents d join ` + r.Table + ` t on t.artifact_id = d.id where ` + r.New + `),
		recorded (key) as (` + strings.Join(r.Events, " union all ") + `)
		select coalesce((select array_agg(a.seq order by a.seq) from acknowledged a join ` + r.Table + ` o on o.id = a.id where o.artifact_id = t.artifact_id and ` + r.Same + `), '{}')
		from (select key, nth from added except select key, row_number() over (partition by key) from recorded) alone
			join added using (key, nth) join ` + r.Table + ` t on t.id = added.id
		where t.id not in (select id from acknowledged)`
}

func findRowsAlone(ctx context.Context, tx pgx.Tx, r failoverDocumentRows, base failoverBase) ([]rowAlone, error) {
	rows, err := tx.Query(ctx, r.query(), base.documents, base.newest, base.reviews)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (rowAlone, error) {
		alone := rowAlone{route: r.Route}
		return alone, row.Scan(&alone.repeats)
	})
}

func matchJournal(ctx context.Context, tx pgx.Tx, writes []journalWrite, base failoverBase, log *failoverLog) (*matchResult, error) {
	byRoute := map[string][]journalWrite{}
	for _, w := range writes {
		byRoute[w.name()] = append(byRoute[w.name()], w)
	}
	if err := stageJournal(ctx, tx, writes); err != nil {
		return nil, err
	}
	if err := stageEvents(ctx, tx, base.event); err != nil {
		return nil, err
	}
	j := &journalJudge{base: base, log: log, writes: byRoute, facts: map[int64]writeFacts{}, outcomes: map[int64]writeOutcome{}}
	for _, name := range slices.Sorted(maps.Keys(byRoute)) {
		if rule := failoverRules[name]; rule != nil && rule.From != "" {
			facts, err := findFacts(ctx, tx, name, rule)
			if err != nil {
				return nil, fmt.Errorf("match %s: %w", name, err)
			}
			maps.Copy(j.facts, facts)
		}
	}
	for _, r := range failoverRowsOfDocuments {
		if len(byRoute[r.Route]) == 0 {
			continue
		}
		alone, err := findRowsAlone(ctx, tx, r, base)
		if err != nil {
			return nil, fmt.Errorf("match the rows of %s with their events: %w", r.Route, err)
		}
		j.alone = append(j.alone, alone...)
	}
	var err error
	if j.gates, err = readGates(ctx, tx); err != nil {
		return nil, fmt.Errorf("match %s: %w", failoverGatesRoute, err)
	}
	return j.judge(), nil
}

func stageEvents(ctx context.Context, tx pgx.Tx, after int64) error {
	_, err := tx.Exec(ctx, fmt.Sprintf(`drop table if exists pg_temp.failover_events;
		create temp table failover_events on commit drop as
			select e.id, e.seq, e.type, e.issue_key, e.artifact_id, e.project_key, e.actor, e.payload, e.created_at, answered.id is not null as named
			from public.events e left join (select distinct unnest(events) as id from pg_temp.failover_writes) answered on answered.id = e.id where e.id > %d;
		create unique index on pg_temp.failover_events (id);
		create index on pg_temp.failover_events (issue_key, type);
		create index on pg_temp.failover_events (type);
		create index on pg_temp.failover_events ((payload->>'id'));
		analyze pg_temp.failover_events`, after))
	if err != nil {
		return fmt.Errorf("stage the run's events: %w", err)
	}
	return nil
}

func stageJournal(ctx context.Context, tx pgx.Tx, writes []journalWrite) error {
	if _, err := tx.Exec(ctx, `set local statement_timeout = `+fmt.Sprint(failoverMatchTimeout.Milliseconds())+`;
		drop table if exists pg_temp.failover_writes;
		create temp table failover_writes (seq bigint primary key, name text not null, acknowledged boolean not null, sent timestamptz not null,
			answered timestamptz not null, marker text, person text, v jsonb not null, events bigint[] not null) on commit drop`); err != nil {
		return fmt.Errorf("stage the journal: %w", err)
	}
	logins, err := journalLogins(ctx, tx, writes)
	if err != nil {
		return fmt.Errorf("stage the journal: %w", err)
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"pg_temp", "failover_writes"}, []string{"seq", "name", "acknowledged", "sent", "answered", "marker", "person", "v", "events"},
		pgx.CopyFromSlice(len(writes), func(i int) ([]any, error) {
			w := writes[i]
			named, events := w.named(logins), w.Events
			if named == nil {
				named = map[string]string{}
			}
			if events == nil {
				events = []int64{}
			}
			return []any{w.Seq, w.name(), w.acknowledged(), w.Sent, w.Answered, emptyNull(w.Marker), emptyNull(logins[w.Person]), named, events}, nil
		})); err != nil {
		return fmt.Errorf("stage the journal: %w", err)
	}
	if _, err := tx.Exec(ctx, `create index on pg_temp.failover_writes (name); analyze pg_temp.failover_writes`); err != nil {
		return fmt.Errorf("stage the journal: %w", err)
	}
	return nil
}

func emptyNull(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (r *failoverRule) query() string {
	rows := func(conditions ...string) string {
		return "(select count(*) from " + r.From + " where (" + strings.Join(conditions, ") and (") + "))"
	}
	events := func(what string, conditions ...string) string {
		return "(select " + what + " from pg_temp.failover_events e where (" + strings.Join(conditions, ") and (") + "))"
	}
	columns := map[string]string{"rows": "0", "held": "0", "again": "0", "events": "0", "own": "0", "mine": "0", "alike": "0", "odd": "0", "later": "false", "stored": "null::timestamptz",
		"mark": "null::timestamptz", "own_group": "null::text", "own_actor": "null::text"}
	columns["rows"] = "case when w.acknowledged then " + rows(r.Named) + " else 0 end"
	columns["held"] = "case when w.acknowledged then " + rows(r.Named, cmp.Or(r.Holds, "true")) + " else 0 end"
	if r.Mark != "" {
		columns["mark"] = "(select max(" + r.Mark + ") from " + r.From + " where " + r.Named + ")"
	}
	if r.Trace != "" {
		columns["again"] = "case when w.acknowledged then " + rows(r.Trace, "("+r.Named+") is not true") + " else " + rows(r.Trace) + " end"
	}
	if r.Event != "" {
		const named, unnamed = "e.id = any(w.events)", "not e.named"
		columns["events"] = events("count(*)", named)
		columns["own"] = events("count(*)", named, r.Event, r.Is)
		columns["stored"] = events("max(e.created_at)", named, r.Event, r.Is)
		columns["later"] = "exists " + events("1", cmp.Or(r.Later, r.Event), "e.id > (select max(own) from unnest(w.events) own)")
		if r.Group == "" {
			columns["again"] = "greatest(" + columns["again"] + ", " + events("count(*)", r.Event, r.Is, "("+named+") is not true") + ")"
			if r.Repeat != "" {
				columns["alike"] = events("count(*)", unnamed, r.Event, r.Repeat)
			}
		} else {
			actor := "coalesce(" + events("max(e.actor->>'id')", named, r.Event, r.Is) + ", w.v->>'actor')"
			columns["own_group"], columns["own_actor"] = r.Group, actor
			same := "e.actor->>'id' = " + actor
			columns["mine"] = events("count(*)", named, r.Event, same)
			columns["alike"] = events("count(*)", unnamed, r.Event, same, cmp.Or(r.Repeat, "true"))
			if r.Repeat != "" {
				columns["odd"] = events("count(*)", unnamed, r.Event, same, "("+r.Repeat+") is not true", "("+r.Aside+") is not true")
			}
		}
	}
	var list []string
	for _, name := range []string{"rows", "held", "again", "events", "own", "mine", "alike", "odd", "later", "stored", "mark", "own_group", "own_actor"} {
		list = append(list, columns[name])
	}
	return "select w.seq, " + strings.Join(list, ", ") + " from pg_temp.failover_writes w where w.name = $1"
}

func findFacts(ctx context.Context, tx pgx.Tx, name string, rule *failoverRule) (map[int64]writeFacts, error) {
	rows, err := tx.Query(ctx, rule.query(), name)
	if err != nil {
		return nil, err
	}
	found := map[int64]writeFacts{}
	var seq int64
	var f writeFacts
	_, err = pgx.ForEachRow(rows, []any{&seq, &f.rows, &f.held, &f.again, &f.events, &f.own, &f.mine, &f.alike, &f.odd, &f.later, &f.stored, &f.mark, &f.group, &f.actor}, func() error {
		found[seq] = f
		return nil
	})
	return found, err
}

func matchDatabase(ctx context.Context, cfg *pgx.ConnConfig, writes []journalWrite, base failoverBase, log *failoverLog) (*matchResult, error) {
	var result *matchResult
	err := inDiscardedTx(ctx, cfg, func(tx pgx.Tx) (err error) {
		result, err = matchJournal(ctx, tx, writes, base, log)
		return err
	})
	return result, err
}

func readEarlierCopy(ctx context.Context, cfg *pgx.ConnConfig, writes []journalWrite) (base failoverBase, err error) {
	err = inDiscardedTx(ctx, cfg, func(tx pgx.Tx) (err error) {
		base, err = readFailoverBase(ctx, tx, writes)
		return err
	})
	return base, err
}

func inDiscardedTx(ctx context.Context, cfg *pgx.ConnConfig, do func(pgx.Tx) error) error {
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	return do(tx)
}

type doubledControl struct {
	Write      journalWrite `json:"write"`
	Constraint string       `json:"constraint"`
	Before     matchCount   `json:"before"`
	After      matchCount   `json:"after"`
}

func (c doubledControl) shown() bool {
	return c.After.Doubled == c.Before.Doubled+1 && c.After.Matched == c.Before.Matched-1 && c.After.Missing == c.Before.Missing
}

func plainComment(ctx context.Context, q store.Queryer, ids []string) (at int, comment refs.PlainComment, err error) {
	err = q.QueryRow(ctx, `select given.at - 1, c.id::text, c.issue_key, c.author, c.body, c.created_at
		from unnest($1::uuid[]) with ordinality given(id, at) join public.comments c on c.id = given.id
		join public.graph_nodes n on n.kind = c.node_kind and n.id = c.node_address
		where jsonb_strip_nulls(to_jsonb(c)) - $2::text[] = $4::jsonb and n.visibility = $3
		order by given.at limit 1`, ids, failoverPlainComment, graphstore.VisibilityProject, failoverPlainStamp).
		Scan(&at, &comment.ID, &comment.IssueKey, &comment.Author, &comment.Body, &comment.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, comment, fmt.Errorf("each of the %d comments that matched holds more than its issue, author, body and time, or is not for its whole project, so none can be added twice as it is", len(ids))
	}
	if err != nil {
		return 0, comment, fmt.Errorf("choose the comment to add twice: %w", err)
	}
	return at, comment, nil
}

func matchWithDouble(ctx context.Context, cfg *pgx.ConnConfig, writes []journalWrite, base failoverBase, log *failoverLog, before *matchResult, wait time.Duration) (*doubledControl, error) {
	var comments []journalWrite
	var ids []string
	for _, w := range before.matched {
		if w.name() == failoverDoubledRoute {
			comments, ids = append(comments, w), append(ids, w.Named["id"])
		}
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("no acknowledged write of %s matched, so none can be added twice", failoverDoubledRoute)
	}
	control := &doubledControl{Before: before.Total}
	add := func(tx pgx.Tx, comment refs.PlainComment) error {
		ctx, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		return refs.InsertComment(ctx, tx, comment)
	}
	err := inDiscardedTx(ctx, cfg, func(tx pgx.Tx) error {
		at, comment, err := plainComment(ctx, tx, ids)
		if err != nil {
			return err
		}
		control.Write = comments[at]
		var refused *pgconn.PgError
		err = pgx.BeginFunc(ctx, tx, func(tx pgx.Tx) error { return add(tx, comment) })
		if !errors.As(err, &refused) || refused.Code != "23505" || refused.TableName != "comments" || refused.ConstraintName != failoverCommentsKey {
			return fmt.Errorf("the comment %s added again under its own id was not refused by %s: %w", comment.ID, failoverCommentsKey, err)
		}
		control.Constraint = refused.ConstraintName
		comment.ID = uuid.NewString()
		if err := add(tx, comment); err != nil {
			return fmt.Errorf("add the comment %s a second time: %w", ids[at], err)
		}
		after, err := matchJournal(ctx, tx, writes, base, log)
		if err != nil {
			return err
		}
		control.After = after.Total
		return nil
	})
	return control, err
}

func blindRoutes(whole, earlier *matchResult) (blind []string) {
	for i, route := range whole.Routes {
		if found := earlier.Routes[i]; route.stored() > 0 && (found.Missing == 0 || found.stored() > found.Missing) {
			blind = append(blind, route.Name)
		}
	}
	return blind
}
