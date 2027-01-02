package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

// KeyCount says how many rows of a table hold a wrong key or no complete one. Each of the numbers has to be 0 but Unjudged,
// Strict, Unsure and Follows, which are for a person to read (Wrong). Astray, Open, Strict, Unsure and Follows compare a row
// with those that it was made from (keyCountSources). Some holds the conditions that find a few wrong rows again, for
// KeyRepair: of the rows of Behind only those of a step that the repair does too (keyFill.restamps). SomeOpen does so for
// the rows that nothing can judge, those of Unjudged and Unsure.
type KeyCount struct {
	Table      string
	Rows       int64
	Expected   int64
	Unfinished int64
	Differs    int64
	Elsewhere  int64
	Unjudged   int64
	Astray     int64
	Open       int64
	Strict     int64
	Unsure     int64
	Follows    int64
	Some       []string
	SomeOpen   []string
	Behind     int64
	Repeated   int
	Took       time.Duration
}

// Wrong says whether the table holds a wrong key or an unfinished row. A row whose writer nobody knows is neither while it stands in
// no project.
func (count KeyCount) Wrong() bool {
	return count.Unfinished != 0 || count.Differs != 0 || count.Elsewhere != 0 || count.Astray != 0 || count.Open != 0 || count.Behind != 0
}

// Found says how many rows of each kind the count has found.
func (count KeyCount) Found() string {
	return fmt.Sprintf("%d that the fill leaves unfinished, %d with other keys than the fill would give, %d that their writer does not explain, %d with a writer that cannot be judged, %d in another project than their source, %d that lack a second project of it, %d that `key-fill begin-again` would repair",
		count.Unfinished, count.Differs, count.Elsewhere, count.Unjudged, count.Astray, count.Open, count.Behind)
}

// KeyCountTables lists the tables whose rows store keys that KeyCounter can judge. A partition's rows are its partitioned table's.
func KeyCountTables() []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(RowSecurityClasses)), func(name string) bool { return !RowSecurityClasses[name].keysJudged() })
}

func (t RowSecurityTable) keysJudged() bool {
	return t.installed() && !t.TargetOnly
}

// KeyTablesNotCounted names the tables of the database that have a column for a key and that KeyCountTables lacks. It leaves
// out those whose class says that no policy reads a key there.
func KeyTablesNotCounted(ctx context.Context, q Queryer) (names []string, err error) {
	columns, known := map[string]bool{}, KeyCountTables()
	for name, table := range RowSecurityClasses {
		if !table.Keyed() {
			known = append(known, name)
			continue
		}
		for _, column := range RowSecurityColumns(RowSecurityClasses, name) {
			columns[column.Name] = true
		}
	}
	if err := q.QueryRow(ctx, `select coalesce(array_agg(c.relname::text order by c.relname), '{}') from pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and not c.relispartition and c.relname <> all($2)
			and exists (select from pg_attribute a where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped and a.attname = any($1))`,
		slices.Collect(maps.Keys(columns)), known).Scan(&names); err != nil {
		return nil, fmt.Errorf("read which tables have a column for a key: %w", err)
	}
	return names, nil
}

// KeyCounter counts the wrong keys of a table, in pages of its key: 20,000 rows at first, twice as many after a quick page, and
// half as many, from the same row on, after one that was cancelled or ran out of time. No update changes such a key, so a row
// that moves while the count runs is still found. TestNoSentStatementChangesTheKeyThatTheCountWalksBy holds that for the
// statements recorded in testdata/classof_sent.tsv.zst; one that the server sends since then passes it, and so does a trigger.
// A table without a key, or one of keyCountKeysThatChange, is read in one statement, so it has to stay small.
//
// A row is judged by what placed it, which its writer_origin keeps. An agent's project never changes once agent_sessions has
// it, so a row that an agent placed is compared with that. A message of an agent that had none when it wrote is right where
// it stands, also once the agent has one.
//
// The comparison of keys takes what a row has copied as given, so it does not see that a copied text lacks a project. So the
// count also asks each step that has a statement of its own for the rows that it would change. They go by blocks, and an
// update can move a row behind them, so each is asked twice. A receipt in events is compared with its delivery, so it counts
// only once the delivery is right. What a step of KeyFillStepsToBeginAgain would change is Behind, and the rest is Differs.
type KeyCounter struct {
	Clock        clock.Clock
	Log          *slog.Logger
	Rows, Blocks int64
	Look         func(context.Context) error
	Statement    time.Duration
	Duty         float64
}

// TooFew says whether the count has read less than half of what PostgreSQL expects: it has missed rows, or the estimate is old.
func (count KeyCount) TooFew() bool {
	return count.Expected >= 1000 && count.Rows < count.Expected/2
}

// NewKeyCounter returns the counter for a database of production's size.
func NewKeyCounter(c clock.Clock, log *slog.Logger, duty float64) KeyCounter {
	return KeyCounter{Clock: c, Log: log, Rows: 20000, Blocks: 1024, Statement: 10 * time.Second, Duty: duty}
}

const (
	keyCountMostBlocks = int64(16384)
	keyCountMostRows   = int64(80000)
	keyCountTries      = 8
	keyCountWhole      = 5 * time.Minute
	replayMargin       = 5 * time.Second

	keyCountUnnamed   = `'missing-project', '` + UnseenSessionOrigin + `', '` + AbsentSessionOrigin + `'`
	keyCountElsewhere = `case when source.writer_origin in ('credential', 'legacy-actor') then source.row_project is distinct from source.writer_project
		when source.writer_origin = 'recipient' then source.row_project is distinct from source.recipient_project
		when source.writer_origin in ('broker-session', 'conversation') then source.row_project is distinct from source.agent_project
		when source.writer_origin in (` + keyCountUnnamed + `) then source.row_project is not null and (source.row_project in (source.agent_project, source.recipient_project)) is not true
		else source.row_project is not null end`
)

const keyCountShown = 5

// keyCountSQL counts the rows of relation. finds gives the condition that finds a row again.
func keyCountSQL(name, relation, finds, also string) (string, error) {
	keys, err := RowSecurityStoredKeysOf(RowSecurityClasses, name)
	if err != nil {
		return "", err
	}
	owed, err := keyCountOwed(name, keys)
	if err != nil {
		return "", err
	}
	sources, err := RowSecurityClasses.countedSources(name)
	if err != nil {
		return "", err
	}
	recipient := "null::text"
	if table := RowSecurityClasses[name]; table.Recipient != "" {
		recipient = table.decidedRecipient("t.recipient_project")
	}
	placement := keys.Placement
	for _, part := range []string{keys.Complete, keys.ExpectedKeys, placement.WriterDecides, placement.WriterProject, placement.RowProject, placement.WriterOrigin, placement.RecipientProject} {
		if strings.TrimSpace(part) == "" {
			return "", fmt.Errorf("the keys of %s cannot be counted, because the registry names no key or no rule for one", name)
		}
	}
	return fmt.Sprintf(`select count(*),
	count(*) filter (where judged.unfinished),
	count(*) filter (where source.owed),
	count(*) filter (where judged.elsewhere),
	count(*) filter (where source.writer_decides and source.writer_origin = 'unknown' and source.row_project is null),
	count(*) filter (where judged.astray and not judged.follows),
	count(*) filter (where judged.open),
	count(*) filter (where judged.strict and (not judged.astray or judged.follows)),
	count(*) filter (where judged.unsure),
	count(*) filter (where judged.follows),
	(array_agg(%[1]s) filter (where judged.unfinished or source.owed or judged.elsewhere or judged.astray and not judged.follows or judged.open))[1:%[2]d],
	(array_agg(%[1]s) filter (where judged.unsure or source.writer_decides and source.writer_origin = 'unknown' and source.row_project is null))[1:%[2]d]%[3]s
from %s t
cross join lateral (select (%s) is true as complete, (%s) is true as owed, (%s)::boolean as writer_decides, (%s)::text as writer_project, (%s)::text as row_project,
	(%s)::text as writer_origin, (%s)::text as recipient_project, (%s)::text as recipient_now, (%s)::text as agent_project offset 0) source%s
cross join lateral (select compared.*, compared.astray and (%s) is true as follows,
	(not source.complete or source.writer_decides is null) and not source.owed as unfinished,
	source.writer_decides and (`+keyCountElsewhere+` or source.row_project is null and (source.recipient_now is not null or compared.another_owner)) or compared.baseless as elsewhere from (select source.complete and not source.owed and (%s) is true as astray, source.complete and not source.owed and (%s) is true as open,
	source.complete and not source.owed and (%s) is true as strict, source.complete and not source.owed and (%s) is true as unsure, source.complete and (%s) is true as baseless,
	source.writer_decides and source.row_project is null and (%s) is true as another_owner offset 0) compared offset 0) judged`,
		finds, keyCountShown, also, relation, keys.Complete, owed, placement.WriterDecides, placement.WriterProject, placement.RowProject, placement.WriterOrigin, placement.RecipientProject, recipient, keyCountAgentProject(name),
		sources.From, sources.Follows, sources.Astray, sources.Open, sources.Strict, sources.Unsure, sources.Baseless, RowSecurityClasses.ownerOfWriter(name)), nil
}

func keyCountAgentProject(name string) string {
	table := RowSecurityClasses[name]
	if !table.Writer {
		return "null"
	}
	actor := "(" + table.writerActor() + ")"
	return `case when t.writer_origin in ('broker-session', 'conversation', ` + keyCountUnnamed + `) then (select held.project_key from public.agent_sessions held
		where held.placed_by_broker and held.id = case when t.writer_origin = 'conversation' then substring((` + cmp.Or(table.Owner, "null") + `)::text from 'session:(.*)')
			when ` + actor + ` ->> 'kind' = 'session' then ` + actor + ` ->> 'id' else ` + actor + ` -> 'act' ->> 'session' end) end`
}

// keyCountOutlived says which rows outlive their source and keep what it gave them. A removed document leaves the row of its
// room, and nothing is left that could say which project is right there.
var keyCountOutlived = map[string]string{
	documentRoomState: "t.removed and not exists (select from public.artifacts p where p.id = t.artifact_id)",
}

// keyCountOwed says which rows hold other keys than the fill would give. A search for an issue key keeps the projects that
// were there when it ran, or when the fill reached it, and one of an agent without a project says so only where Dispatch has
// a record of that agent.
func keyCountOwed(name string, keys RowSecurityStoredKeys) (string, error) {
	if len(RowSecurityClasses[name].CustomKeyColumns) != 0 {
		owed := keys.differenceSQL()
		if name == "search_records" {
			keys.ExpectedKeys = searchRecordExpectedKeys(" and p.created_at <= t.searched_at")
			owed = owed + " and " + keys.differenceSQL() + ` or t.caller_kind = 'session' and t.maker_project_key is null
				and not exists (select from public.agent_sessions s where s.id = t.caller_id)`
		}
		return owed, nil
	}
	owed, err := RowSecurityClasses.KeysOwedSQL(name)
	if outlived := keyCountOutlived[name]; outlived != "" {
		owed = "(" + owed + ") and not (" + outlived + ")"
	}
	return owed, err
}

var keyCountKeysThatChange = []string{"merge_bot_pull_request_claims", "pull_request_former_heads", "pull_request_heads"}

type keyCountKey []keyCountColumn

type keyCountColumn struct{ Name, Type string }

func (count *KeyCount) uniqueKey(ctx context.Context, conn *pgx.Conn, table string) (key keyCountKey, err error) {
	err = count.retry(ctx, func() error {
		rows, err := conn.Query(ctx, `select a.attname, format_type(a.atttypid, a.atttypmod)
			from (select i.indrelid, i.indkey, i.indnkeyatts from pg_index i
				where i.indrelid = ('public.' || $1)::regclass and i.indisunique and i.indisvalid and i.indpred is null and i.indexprs is null
					and not exists (select from pg_attribute n where n.attrelid = i.indrelid and n.attnum = any(i.indkey) and not n.attnotnull)
				order by i.indisprimary desc, i.indnkeyatts, i.indexrelid limit 1) found
			cross join unnest(found.indkey) with ordinality part (attnum, place)
			join pg_attribute a on a.attrelid = found.indrelid and a.attnum = part.attnum
			where part.place <= found.indnkeyatts order by part.place`, table)
		if err != nil {
			return err
		}
		key, err = pgx.CollectRows(rows, pgx.RowToStructByPos[keyCountColumn])
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the key of %s: %w", table, err)
	}
	return key, nil
}

func (key keyCountKey) pageSQL(table string) (string, error) {
	var columns, after, last []string
	size := fmt.Sprintf("$%d::bigint", len(key)+1)
	for index, column := range key {
		name := "t." + pgx.Identifier{column.Name}.Sanitize()
		columns = append(columns, name)
		after = append(after, fmt.Sprintf("$%d::text::%s", index+1, column.Type))
		last = append(last, fmt.Sprintf(",\n\tmax(%s::text) filter (where t.key_count_place = %s)", name, size))
	}
	order := strings.Join(columns, ", ")
	page := fmt.Sprintf(`(select t.*, t.ctid as key_count_row, row_number() over (order by %[1]s) as key_count_place from %[2]s t
	where $1::text is null or (%[1]s) > (%[3]s) order by %[1]s limit %[4]s)`, order, pgx.Identifier{"public", table}.Sanitize(), strings.Join(after, ", "), size)
	return keyCountSQL(table, page, key.finds("key_count_row"), strings.Join(last, ""))
}

// finds gives the condition that finds a row again without showing a word of it: a text column of a key can hold one, so only
// those that hold an id are shown, and the row's place beside them where that leaves a column out. row is the column that
// holds the place.
func (key keyCountKey) finds(row string) string {
	var shown []string
	for _, column := range key {
		if column.Type != "text" || slices.Contains([]string{"block_id", "issue_key", "key", "target"}, column.Name) {
			shown = append(shown, "format('%I = %L', '"+column.Name+"', t."+pgx.Identifier{column.Name}.Sanitize()+")")
		}
	}
	if len(shown) == 0 || len(shown) < len(key) {
		shown = append(shown, "format('ctid = %L', t."+row+")")
	}
	return "concat_ws(' and ', " + strings.Join(shown, ", ") + ")"
}

func (counter KeyCounter) judge(ctx context.Context, conn *pgx.Conn, count *KeyCount) error {
	key, err := count.uniqueKey(ctx, conn, count.Table)
	if err != nil {
		return err
	}
	if len(key) == 0 || slices.Contains(keyCountKeysThatChange, count.Table) {
		statement, err := keyCountSQL(count.Table, pgx.Identifier{"public", count.Table}.Sanitize(), key.finds("ctid"), "")
		if err != nil {
			return err
		}
		return counter.paced(ctx, count, 1, 1, func() string { return "in one statement" }, func(int64) (bool, error) {
			return true, count.add(ctx, conn, keyCountWhole, statement, nil)
		})
	}
	statement, err := key.pageSQL(count.Table)
	if err != nil {
		return err
	}
	last := make([]*string, len(key))
	return counter.paced(ctx, count, counter.Rows, keyCountMostRows, func() string { return fmt.Sprintf("after %d rows", count.Rows) }, func(rows int64) (bool, error) {
		args, next, also := make([]any, 0, len(key)+1), make([]*string, len(key)), make([]any, len(key))
		for index := range key {
			args, also[index] = append(args, last[index]), &next[index]
		}
		if err := count.add(ctx, conn, counter.Statement, statement, append(args, rows), also...); err != nil {
			return false, err
		}
		last = next
		return last[0] == nil, nil
	})
}

type keyCountLeaf struct {
	Name         string
	Blocks, Rows int64
}

// ErrKeyTableGone is a table of KeyCountTables that the database no longer has. A running server can drop a table, and its
// class stays in the release that does so.
var ErrKeyTableGone = errors.New("the database no longer has the table")

// RequireKeyTablesGone refuses where the database has one of names again, which Count answered with ErrKeyTableGone.
func RequireKeyTablesGone(ctx context.Context, q Queryer, names []string) error {
	var back []string
	if err := q.QueryRow(ctx, `select coalesce(array_agg(name order by name), '{}') from unnest($1::text[]) name where to_regclass('public.' || name) is not null`, names).Scan(&back); err != nil {
		return fmt.Errorf("read which tables are still gone: %w", err)
	}
	if len(back) != 0 {
		return fmt.Errorf("a table that was passed over is there again, and its rows are not counted: %s", strings.Join(back, ", "))
	}
	return nil
}

// Count counts the wrong keys of table over conn. Each page is a statement of its own, so no snapshot is held for long.
func (counter KeyCounter) Count(ctx context.Context, conn *pgx.Conn, table string) (KeyCount, error) {
	count, err := counter.count(ctx, conn, table)
	return count, keyTableGone(ctx, conn, table, err)
}

// keyTableGone answers ErrKeyTableGone in place of err where err comes from the lack of table.
func keyTableGone(ctx context.Context, q Queryer, table string, err error) error {
	if ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
		var gone bool
		if asked := q.QueryRow(ctx, `select to_regclass('public.' || $1) is null`, table).Scan(&gone); asked == nil && gone {
			return ErrKeyTableGone
		}
	}
	return err
}

func (counter KeyCounter) count(ctx context.Context, conn *pgx.Conn, table string) (KeyCount, error) {
	count := KeyCount{Table: table}
	began := counter.Clock.Now()
	if _, err := conn.Exec(ctx, `set jit = off; set plan_cache_mode = force_custom_plan`); err != nil {
		return count, fmt.Errorf("prepare the count of %s: %w", table, err)
	}
	leaves, err := count.leaves(ctx, conn, table)
	if err != nil {
		return count, err
	}
	for _, leaf := range leaves {
		if count.Expected += leaf.Rows; leaf.Rows < 0 {
			count.Expected = math.MinInt64 / 2
		}
	}
	if err := counter.judge(ctx, conn, &count); err != nil {
		return count, err
	}
	for _, step := range rowSecurityKeyFills() {
		if step.table != table || step.walksItsTable() || step.compared {
			continue
		}
		name := cmp.Or(step.progress, step.table)
		if step.picks == "" && step.places == "" {
			return count, fmt.Errorf("the step %s writes keys by a statement of its own, and nothing tells the count which rows that would still change (keyFill.picks)", name)
		}
		owed, places, err := counter.behind(ctx, conn, &count, step)
		if err != nil {
			return count, fmt.Errorf("ask what the step %s would change: %w", name, err)
		}
		if slices.Contains(KeyFillStepsToBeginAgain(), name) {
			count.Behind += owed
			count.show(places)
		} else {
			count.Differs += owed
		}
	}
	count.Took = counter.Clock.Now().Sub(began)
	return count, nil
}

func (counter KeyCounter) behind(ctx context.Context, conn *pgx.Conn, count *KeyCount, step keyFill) (most int64, places []string, err error) {
	for range 2 {
		leaves, err := count.leaves(ctx, conn, cmp.Or(step.over, step.table))
		if err != nil {
			return 0, nil, err
		}
		var found int64
		places = nil
		for _, leaf := range leaves {
			if err := counter.walk(ctx, count, leaf, func(first, past string) error {
				if err := limitStatement(ctx, conn, counter.Statement); err != nil {
					return err
				}
				rows, shown, err := step.leftBehind(ctx, conn, counter.Look, first, past)
				found, places = found+rows, append(places, shown...)
				return err
			}); err != nil {
				return 0, nil, err
			}
		}
		most = max(most, found)
	}
	return most, places, nil
}

func (count *KeyCount) show(rows []string) {
	count.Some = append(count.Some, rows[:min(len(rows), keyCountShown-len(count.Some))]...)
}

func (count *KeyCount) leaves(ctx context.Context, conn *pgx.Conn, table string) ([]keyCountLeaf, error) {
	var leaves []keyCountLeaf
	if err := count.retry(ctx, func() error {
		rows, err := conn.Query(ctx, `select format('%I.%I', n.nspname, c.relname), pg_relation_size(c.oid) / current_setting('block_size')::bigint, c.reltuples::bigint
			from (select ('public.' || $1)::regclass as oid) named
			join pg_class c on c.oid = named.oid and c.relkind = 'r' or c.oid in (select part.relid from pg_partition_tree(named.oid) part where part.isleaf)
			join pg_namespace n on n.oid = c.relnamespace order by 1`, table)
		if err != nil {
			return err
		}
		leaves, err = pgx.CollectRows(rows, pgx.RowToStructByPos[keyCountLeaf])
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the size of %s: %w", table, err)
	}
	if len(leaves) == 0 {
		return nil, fmt.Errorf("%s has no relation that holds rows, so its keys cannot be counted", table)
	}
	return leaves, nil
}

func (counter KeyCounter) walk(ctx context.Context, count *KeyCount, leaf keyCountLeaf, read func(first, past string) error) error {
	if leaf.Blocks == 0 {
		return nil
	}
	next := int64(0)
	return counter.paced(ctx, count, counter.Blocks, keyCountMostBlocks, func() string { return fmt.Sprintf("from block %d of %d of %s", next, leaf.Blocks, leaf.Name) }, func(blocks int64) (bool, error) {
		if err := read(fmt.Sprintf("(%d,0)", next), fmt.Sprintf("(%d,0)", next+blocks)); err != nil {
			return false, err
		}
		next += blocks
		return next >= leaf.Blocks, nil
	})
}

func (counter KeyCounter) paced(ctx context.Context, count *KeyCount, first, most int64, place func() string, read func(size int64) (last bool, err error)) error {
	var said time.Time
	size, tries := first, 0
	for {
		from := counter.Clock.Now()
		if said.IsZero() {
			said = from
		}
		last, err := read(size)
		if err != nil {
			if tries++; !keyCountPasses(ctx, err) || tries == keyCountTries {
				return fmt.Errorf("count the keys of %s %s: %w", count.Table, place(), err)
			}
			count.Repeated++
			size = max(size/2, 1)
			if err := counter.rest(ctx, counter.Clock.Now().Sub(from)); err != nil {
				return err
			}
			continue
		}
		tries = 0
		if counter.Look != nil {
			if err := count.retry(ctx, func() error { return counter.Look(ctx) }); err != nil {
				return err
			}
		}
		now := counter.Clock.Now()
		ran := now.Sub(from)
		if ran < counter.Statement/4 {
			size = min(size*2, max(most, first))
		}
		if err := counter.rest(ctx, ran); err != nil {
			return err
		}
		if last {
			return nil
		}
		if now.Sub(said) >= keyFillProgressEvery {
			said = now
			counter.Log.Info("dispatch: the count of the keys goes on", "table", count.Table, "place", place(), "rows", count.Rows, "expected", count.Expected)
		}
	}
}

func (counter KeyCounter) rest(ctx context.Context, ran time.Duration) error {
	if counter.Duty >= 1 {
		return nil
	}
	return counter.Clock.Sleep(ctx, time.Duration(float64(ran)*(1/counter.Duty-1)))
}

func (fill keyFill) leftBehind(ctx context.Context, q Queryer, look func(context.Context) error, first, past string) (rows int64, places []string, err error) {
	if fill.places == "" {
		shown := "null::text[]"
		if fill.restamps {
			shown = fmt.Sprintf("(array_agg(format('ctid = %%L', row_place)))[1:%d]", keyCountShown)
		}
		err = q.QueryRow(ctx, fill.picks+` select count(*), `+shown+` from `+fill.picked, first, past).Scan(&rows, &places)
		return rows, places, err
	}
	var sessions []string
	if err := q.QueryRow(ctx, fill.places, first, past).Scan(&sessions); err != nil {
		return 0, nil, err
	}
	waiting := make([]sessionPlace, len(sessions))
	for index, session := range sessions {
		waiting[index].Session = session
	}
	for len(waiting) != 0 {
		found, _, unfinished, err := readSessionPlaces(ctx, q, waiting, sessionPageEntries)
		if err != nil {
			return 0, nil, err
		}
		rows, waiting = rows+int64(len(found)), unfinished
		if look != nil && len(waiting) != 0 {
			if err := look(ctx); err != nil {
				return 0, nil, err
			}
		}
	}
	return rows, nil, nil
}

func (count *KeyCount) retry(ctx context.Context, send func() error) error {
	for tries := 1; ; tries++ {
		err := send()
		if err == nil || !keyCountPasses(ctx, err) || tries == keyCountTries {
			return err
		}
		count.Repeated++
	}
}

func limitStatement(ctx context.Context, conn *pgx.Conn, limit time.Duration) error {
	_, err := conn.Exec(ctx, fmt.Sprintf("set statement_timeout = %d", limit.Milliseconds()))
	return err
}

func (count *KeyCount) add(ctx context.Context, conn *pgx.Conn, limit time.Duration, statement string, args []any, also ...any) error {
	if err := limitStatement(ctx, conn, limit); err != nil {
		return err
	}
	var rows, unfinished, differs, elsewhere, unjudged, astray, open, strict, unsure, follows int64
	var some, someOpen []string
	if err := conn.QueryRow(ctx, statement, args...).Scan(append([]any{&rows, &unfinished, &differs, &elsewhere, &unjudged, &astray, &open, &strict, &unsure, &follows, &some, &someOpen}, also...)...); err != nil {
		return err
	}
	count.Astray, count.Open, count.Strict, count.Follows = count.Astray+astray, count.Open+open, count.Strict+strict, count.Follows+follows
	count.show(some)
	count.Unsure, count.SomeOpen = count.Unsure+unsure, append(count.SomeOpen, someOpen[:min(len(someOpen), keyCountShown-len(count.SomeOpen))]...)
	count.Rows, count.Unfinished = count.Rows+rows, count.Unfinished+unfinished
	count.Differs, count.Elsewhere, count.Unjudged = count.Differs+differs, count.Elsewhere+elsewhere, count.Unjudged+unjudged
	return nil
}

func keyCountPasses(ctx context.Context, err error) bool {
	state := ReadSQLState(err)
	return ctx.Err() == nil && (state.Is(pgerrcode.QueryCanceled, pgerrcode.LockNotAvailable) || state.TransactionRollback())
}

// ErrReplicaBehind is a read replica that has not replayed what its primary wrote up to the asked time.
var ErrReplicaBehind = errors.New("the read replica has not replayed what the primary wrote before the count's start")

// AwaitReplay waits until conn shows every write that its database's primary committed before the call, for limit at most.
// On a primary it waits for nothing. A replica shows a time only with a commit, and the servers' heartbeats commit all the time.
func AwaitReplay(ctx context.Context, conn *pgx.Conn, c clock.Clock, limit time.Duration) error {
	var now time.Time
	if err := conn.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		return fmt.Errorf("read the database's time: %w", err)
	}
	return awaitReplay(ctx, c, limit, now, func() (replica bool, replayed *time.Time, err error) {
		err = conn.QueryRow(ctx, `select pg_is_in_recovery(), pg_last_xact_replay_timestamp()`).Scan(&replica, &replayed)
		return replica, replayed, err
	})
}

func awaitReplay(ctx context.Context, c clock.Clock, limit time.Duration, since time.Time, read func() (bool, *time.Time, error)) error {
	began := c.Now()
	for {
		replica, replayed, err := read()
		switch {
		case err != nil:
			return fmt.Errorf("read how far the replica has replayed: %w", err)
		case !replica || replayed != nil && !replayed.Before(since.Add(replayMargin)):
			return nil
		case c.Now().Sub(began) >= limit:
			shown := "nothing yet"
			if replayed != nil {
				shown = "commits up to " + replayed.UTC().Format(time.RFC3339)
			}
			return fmt.Errorf("%w: after %s it shows %s, and the start was %s", ErrReplicaBehind, limit, shown, since.UTC().Format(time.RFC3339))
		}
		if err := c.Sleep(ctx, time.Second); err != nil {
			return err
		}
	}
}

// ReplicaState says how conn's database stands as a read replica: how far it lags behind its primary, and how many
// statements its replay has cancelled so far. It is empty on a primary.
func ReplicaState(ctx context.Context, q Queryer) (string, error) {
	var state string
	err := q.QueryRow(ctx, `select case when pg_is_in_recovery() then format('a read replica, %s behind its primary; its replay has cancelled %s statements so far',
			coalesce((clock_timestamp() - pg_last_xact_replay_timestamp())::text, 'an unknown time'),
			(select c.confl_tablespace + c.confl_lock + c.confl_snapshot + c.confl_bufferpin + c.confl_deadlock from pg_stat_database_conflicts c where c.datname = current_database()))
		else '' end`).Scan(&state)
	if err != nil {
		return "", fmt.Errorf("read how the replica stands: %w", err)
	}
	return state, nil
}
