package onesource

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Expected is what a clone has to show before its first server starts.
type Expected struct {
	Follows                  bool
	Machine, Given           string
	SharedBuffers, CacheSize float64
	Logs                     map[string]string
	Bare, Ours               bool
}

// SilentLogs are the settings of the log of a masked copy on Cloud SQL.
var SilentLogs = silent(nil)

// SilentServer are the settings of the log of a masked copy on a PostgreSQL of our own.
var SilentServer = silent(map[string]string{"log_parameter_max_length": "0", "log_parameter_max_length_on_error": "0"})

func silent(more map[string]string) map[string]string {
	all := map[string]string{
		"log_error_verbosity": "terse", "log_min_error_statement": "panic", "log_min_messages": "log",
		"log_statement": "none", "log_min_duration_statement": "-1", "log_min_duration_sample": "-1", "log_transaction_sample_rate": "0",
		"debug_print_parse": "off", "debug_print_rewritten": "off", "debug_print_plan": "off",
		"auto_explain.log_min_duration": "-1", "pgaudit.log": "none",
	}
	maps.Copy(all, more)
	return all
}

func encrypted(config *pgx.ConnConfig) error {
	if config.TLSConfig == nil || slices.ContainsFunc(config.Fallbacks, func(f *pgconn.FallbackConfig) bool { return f.TLSConfig == nil }) {
		return Refuse("a masked copy is read over an encrypted connection alone: sslmode is require, verify-ca or verify-full")
	}
	return nil
}

const countsUtility = "pg_stat_statements.track_utility"

const (
	sizeAtLeast    = 0.9
	searchedStill  = 2 * time.Minute
	searchedEvery  = 10 * time.Second
	indexedStill   = 10 * time.Minute
	indexedMost    = 4 * time.Hour
	builtStill     = 15 * time.Minute
	workerLooks    = time.Minute
	settledEvery   = time.Minute
	upkeptWithin   = 30 * time.Minute
	deliveredEvery = 5 * time.Second
	saidOnce       = 5 * time.Minute
)

// Ready refuses a copy that holds short answers already, and one that is not Fair.
func (e Expected) Ready(ctx context.Context, log *Log, db *pgx.Conn) error {
	if err := e.Fair(ctx, log, db); err != nil {
		return err
	}
	going, err := StillGoing(ctx, db)
	if err != nil {
		return err
	}
	if e.Ours {
		log.Say("short answers of an earlier run on this copy", Count("many", going))
	} else if going != 0 {
		return Refuse("the copy holds short answers, whose nodes the scrub did not change with them")
	}
	return nil
}

// Fair refuses a clone that is no fair place for a measurement, or whose log would hold a row.
func (e Expected) Fair(ctx context.Context, log *Log, db *pgx.Conn) error {
	settings := map[string]string{}
	rows, err := db.Query(ctx, `select name, setting from pg_settings where name = any($1)`,
		append([]string{"shared_buffers", "effective_cache_size", "track_io_timing", "max_worker_processes", countsUtility}, slices.Collect(keysOf(e.Logs))...))
	if err != nil {
		return Fail("the settings of the clone", err)
	}
	var name, setting string
	if _, err := pgx.ForEachRow(rows, []any{&name, &setting}, func() error {
		settings[name] = setting
		return nil
	}); err != nil {
		return Fail("the settings of the clone", err)
	}
	for name, want := range e.Logs {
		have, there := settings[name]
		if ofAModule := strings.Contains(name, "."); have != want && (there || !ofAModule) {
			return Refuse("the database's log has another " + Word(name) + " than the terms for masked data ask")
		}
	}
	if e.Machine != e.Given {
		return Refuse("the clone has another machine than expected")
	}
	for name, want := range map[string]float64{"shared_buffers": e.SharedBuffers, "effective_cache_size": e.CacheSize} {
		have, err := strconv.ParseFloat(settings[name], 64)
		if err != nil {
			return Refuse("the clone's " + Word(name) + " is no number")
		}
		log.Say("the size of the clone", Name("setting", Word(name)), Count("pages", have), Count("expected", want))
		if have < sizeAtLeast*want {
			return Refuse("the clone's " + Word(name) + " is below nine tenths of what was expected")
		}
	}
	if settings["track_io_timing"] != "on" && !e.Bare {
		return Refuse("track_io_timing is off, so nobody could tell the time of reading from the disk")
	}
	if e.Bare {
		return nil
	}
	if err := Named(ctx, db); err != nil {
		return err
	}
	if _, err := Counted(ctx, db, []int64{0}); err != nil {
		return Fail("the counts of the statements, which each hour of load reads", err)
	}
	if settings[countsUtility] != "on" {
		return Refuse(countsUtility + " is not on, so nobody could tell what a commit takes")
	}
	return nil
}

func keysOf(all map[string]string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for name := range all {
			if !yield(name) {
				return
			}
		}
	}
}

// Freshen reads the statistics of every table anew, with a vacuum where it says so, and refuses a
// database in which a table was left out: another plan would be no fault of the build.
func Freshen(ctx context.Context, db *pgx.Conn, vacuum bool) error {
	var began time.Time
	if err := db.QueryRow(ctx, `select clock_timestamp()`).Scan(&began); err != nil {
		return Fail("the clock of the database", err)
	}
	how := `analyze`
	if vacuum {
		how = `vacuum (analyze)`
	}
	if _, err := db.Exec(ctx, how); err != nil {
		return Fail(Word(how), err)
	}
	var left int64
	if err := db.QueryRow(ctx, `select count(*) from pg_class c left join pg_stat_all_tables s on s.relid = c.oid
where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'm', 'p')
and (coalesce(s.last_analyze, '-infinity') < $1 or $2 and c.relkind <> 'p' and coalesce(s.last_vacuum, '-infinity') < $1)`, began, vacuum).Scan(&left); err != nil {
		return Fail("the age of the statistics", err)
	}
	if left > 0 {
		return Refuse("a table was left out when the statistics were read anew")
	}
	return nil
}

const notBuilt = `select d.index_name from public.index_build_declarations d
	where not exists (select from pg_index i join pg_class c on c.oid = i.indexrelid join pg_namespace n on n.oid = c.relnamespace join pg_class t on t.oid = i.indrelid
		where n.nspname = d.schema and c.relname = d.index_name and t.relname = d.table_name and i.indisvalid)
	and d.index_name <> all($1::text[])`

// Whole refuses a database in which an index is missing or invalid. dropped are those that the control
// has dropped itself.
func Whole(ctx context.Context, db *pgx.Conn, dropped ...string) error {
	for _, check := range []struct {
		what Word
		sql  string
		args []any
	}{
		{"an index that a migration declares is not built", `select count(*) from (` + notBuilt + `) x`, []any{append([]string{""}, dropped...)}},
		{"an index is invalid", `select count(*) from pg_index where not indisvalid`, nil},
	} {
		var wrong int64
		if err := db.QueryRow(ctx, check.sql, check.args...).Scan(&wrong); err != nil {
			return Fail(check.what, err)
		}
		if wrong > 0 {
			return Refuse(check.what)
		}
	}
	return nil
}

// Searched waits until the worker has written the row of the search for each text file, so that no
// measurement has that work beside it. PostgreSQL can refuse a file: once the count has not fallen for
// that long, Searched prints the rest and goes on.
func Searched(ctx context.Context, log *Log, db *pgx.Conn, still, every time.Duration) error {
	const step = "the rows of the search for the text files"
	least, since := int64(math.MaxInt64), time.Now()
	for {
		var rows int64
		if err := db.QueryRow(ctx, `select count(*) from public.artifacts a
			join public.file_text f on f.artifact_id = a.id and f.state = 'text'
			join public.artifact_versions v on v.artifact_id = a.id and v.number = f.number
			where a.kind = 'file' and not exists (select from public.search_items s where s.kind = 'document' and s.id = a.id::text)`).Scan(&rows); err != nil {
			return Fail(step, err)
		}
		if rows < least {
			least, since = rows, time.Now()
		}
		if rows == 0 || time.Since(since) >= still {
			log.Say(step, Count("missing", rows))
			return nil
		}
		if err := pause(ctx, every); err != nil {
			return err
		}
	}
}

// IndexWait says how long Indexed waits. The rows that wait for an index may not stay as many for
// Still, and have to be done within Most where it is set. A build of one release also writes each window of the meanings again: only a measurement
// waits for that, for at most Repair, or closes it with Close, and with neither it is only said.
type IndexWait struct {
	Still, Most, Repair, Every time.Duration
	Close                      bool
}

var ownBlocks = []Word{"ask_block_state", "comment_block_state", "message_block_state"}

// Indexed waits until the worker has given each old question, comment and message the index of its
// blocks, by which the server shows some facts of them.
func Indexed(ctx context.Context, log *Log, db *pgx.Conn, wait IndexWait) error {
	const step = "the index of the blocks"
	if wait.Close {
		if err := CloseRepair(ctx, log, db); err != nil {
			return err
		}
	}
	began, said := time.Now(), time.Time{}
	least, fell := int64(math.MaxInt64), began
	for {
		repaired, windows, err := rewritten(ctx, db)
		if err != nil {
			return Fail(step, err)
		}
		var owed int64
		var behind Word
		for _, table := range ownBlocks {
			var rows int64
			if err := db.QueryRow(ctx, `select count(*) from public.`+string(table)+` where owed_at is not null`).Scan(&rows); err != nil {
				return Fail(step, err)
			}
			if owed += rows; rows > 0 {
				behind += " " + table
			}
		}
		if owed < least {
			least, fell = owed, time.Now()
		}
		idle, waited := owed == 0 && (repaired || wait.Repair == 0), time.Since(began)
		if idle || time.Since(said) >= saidOnce {
			said = time.Now()
			log.Say(step, Yes("idle", idle), Yes("repaired", repaired), Count("windows", windows), Count("owed", owed), Millis("waited", waited))
		}
		switch {
		case idle && !repaired:
			log.Say("the windows of the meanings and their block ids are in no comparison: the build still writes them again", Count("windows", windows))
			return nil
		case idle:
			return nil
		case owed > 0 && time.Since(fell) >= wait.Still:
			return Refuse("the rows that wait for the index of their blocks no longer fall:" + behind)
		case owed > 0 && wait.Most > 0 && waited >= wait.Most:
			return Refuse("rows still waited for the index of their blocks when the time was over:" + behind)
		case owed == 0 && waited >= wait.Repair:
			return Refuse("the build still wrote the windows of the meanings again when the time was over")
		}
		if err := pause(ctx, wait.Every); err != nil {
			return err
		}
	}
}

// Built waits until each index that a migration declares stands. A migration only notes an index of a
// large table, and the worker builds it after its start. Built gives up once no index build has moved for
// still and no index has come. It waits for none that the control has dropped. Another job of the worker builds
// the indexes of search_items, with the definitions of its own build: owing asks the workers for what it has still
// to do. While it changes a definition, the older index goes on to serve and its successor has a name of its own.
func Built(ctx context.Context, log *Log, db *pgx.Conn, still, every time.Duration, owing func(context.Context) ([]string, error), dropped ...string) error {
	const step = "the indexes that the worker has to build"
	began, said := time.Now(), time.Time{}
	least, last, moved := math.MaxInt, "", began
	for {
		missing, err := column(ctx, db, `select index_name from (`+notBuilt+`) x union select c.relname::text from pg_index i join pg_class c on c.oid = i.indexrelid
			where i.indrelid = to_regclass('public.search_items') and c.relname ~ '_(next|old)$' order by 1`, append([]string{""}, dropped...))
		if err != nil {
			return Fail(step, err)
		}
		if owing != nil {
			more, err := owing(ctx)
			if err != nil {
				return Fail(step, err)
			}
			missing = append(missing, more...)
		}
		builds, err := building(ctx, db)
		if err != nil {
			return Fail(step, err)
		}
		var now string
		for _, one := range builds {
			now += one.at + ";"
		}
		if len(missing) < least || now != last {
			least, last, moved = min(least, len(missing)), now, time.Now()
		}
		if len(missing) == 0 || time.Since(said) >= saidOnce {
			said = time.Now()
			log.Say(step, Count("missing", len(missing)), Millis("waited", time.Since(began)))
			for _, one := range builds {
				log.Say("an index build goes on", Name("index", Word(one.index)), Name("table", Word(one.table)), Name("phase", Word(one.phase)))
			}
		}
		switch {
		case len(missing) == 0:
			return nil
		case time.Since(moved) >= still:
			return Refuse("no index build moves, and these indexes are still missing: " + Word(strings.Join(missing, " ")))
		}
		if err := pause(ctx, every); err != nil {
			return err
		}
	}
}

type indexBuild struct{ index, table, phase, at string }

func building(ctx context.Context, db *pgx.Conn) ([]indexBuild, error) {
	rows, err := db.Query(ctx, `select coalesce(c.relname, '')::text, coalesce(t.relname, '')::text, p.phase, concat_ws(' ', p.pid, p.phase, p.lockers_done, p.blocks_done, p.tuples_done, p.partitions_done)
		from pg_stat_progress_create_index p left join pg_class c on c.oid = p.index_relid left join pg_class t on t.oid = p.relid
		where p.datid = (select oid from pg_database where datname = current_database()) order by p.pid`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (one indexBuild, err error) {
		return one, row.Scan(&one.index, &one.table, &one.phase, &one.at)
	})
}

const indexBuilt = "dispatch: built an owed index"

func (l *Log) built(lines [][]byte) {
	for _, line := range lines {
		var one struct{ Index, Table, Took string }
		err := json.Unmarshal(line, &one)
		took, wrong := time.ParseDuration(one.Took)
		index, table := one.Index[strings.LastIndex(one.Index, ".")+1:], one.Table[strings.LastIndex(one.Table, ".")+1:]
		if err != nil || wrong != nil || !catalogName.MatchString(index) || !catalogName.MatchString(table) {
			l.Say("nobody can read what the worker says of an index that it built")
			continue
		}
		l.Say("an index that the worker built", Name("index", Word(index)), Name("table", Word(table)), Millis("took", took))
	}
}

const searchIndexes = "search index"

var (
	searchesOwed = []string{"in the background", "trying again later", "trying the build again", "dispatch: building a search index"}
	searchesDone = []string{"dispatch: built the search indexes", "dispatch: another process built the search indexes"}
)

// SearchesOwed says whether one of the workers with these logs still builds indexes of the search. A worker looks
// for them by itself once it is ready, and says nothing where none is missing: so its silence counts only after
// looked. What a worker finds still later changes an index, and no measurement counts in which one did.
func SearchesOwed(logs [][][]byte, looked time.Time, now time.Time) []string {
	silent := true
	for _, lines := range logs {
		silent = silent && len(lines) == 0
		if owesSearches(lines) {
			return []string{"the indexes of search_items"}
		}
	}
	if silent && now.Before(looked) {
		return []string{"the first look of a worker for the indexes of search_items"}
	}
	return nil
}

func owesSearches(lines [][]byte) (owes bool) {
	says := func(line []byte, all []string) bool {
		return slices.ContainsFunc(all, func(one string) bool { return bytes.Contains(line, []byte(one)) })
	}
	for _, line := range lines {
		if says(line, searchesDone) {
			owes = false
		} else if says(line, searchesOwed) {
			owes = true
		}
	}
	return owes
}

func (l *Log) searches(ctx context.Context, db *pgx.Conn) error {
	rows, err := db.Query(ctx, `select c.relname::text, regexp_replace(pg_get_indexdef(i.indexrelid), '^.* USING ', '') from pg_index i join pg_class c on c.oid = i.indexrelid where i.indrelid = to_regclass('public.search_items') order by 1`)
	if err != nil {
		return Fail("the indexes of the search", err)
	}
	var name, definition string
	if _, err := pgx.ForEachRow(rows, []any{&name, &definition}, func() error {
		l.Say("an index of search_items", Name("index", Word(name)), Name("definition", Word(definition)))
		return nil
	}); err != nil {
		return Fail("the indexes of the search", err)
	}
	return nil
}

func indexesByTable(ctx context.Context, db *pgx.Conn) (map[string]string, error) {
	rows, err := db.Query(ctx, `select t.relname::text || ' ' || t.oid::text, string_agg(concat_ws(' ', i.indexrelid, i.indisvalid, pg_get_indexdef(i.indexrelid)), '; ' order by i.indexrelid)
		from pg_class t join pg_index i on i.indrelid = t.oid where t.relnamespace = 'public'::regnamespace group by t.relname, t.oid`)
	if err != nil {
		return nil, Fail("the indexes of the tables", err)
	}
	all := map[string]string{}
	var table, indexes string
	if _, err := pgx.ForEachRow(rows, []any{&table, &indexes}, func() error { all[table] = indexes; return nil }); err != nil {
		return nil, Fail("the indexes of the tables", err)
	}
	return all, nil
}

// SameIndexes runs do and refuses what it did while an index of a table that stood before came, went or changed.
func SameIndexes(ctx context.Context, db *pgx.Conn, do func() error) error {
	before, err := indexesByTable(ctx, db)
	if err != nil {
		return err
	}
	if err := do(); err != nil {
		return err
	}
	after, err := indexesByTable(ctx, db)
	if err != nil {
		return err
	}
	if tables := reindexed(before, after); len(tables) > 0 {
		return Refuse("the indexes of a table changed during the measurement: " + Word(strings.Join(tables, ", ")))
	}
	return nil
}

func reindexed(before, after map[string]string) (tables []string) {
	for _, table := range slices.Sorted(maps.Keys(before)) {
		if now, there := after[table]; there && now != before[table] {
			name, _, _ := strings.Cut(table, " ")
			tables = append(tables, name)
		}
	}
	return tables
}

func linesWith(log io.Reader, words string) (found [][]byte) {
	lines := bufio.NewReader(log)
	for {
		line, err := lines.ReadBytes('\n')
		if bytes.Contains(line, []byte(words)) {
			found = append(found, line)
		}
		if err != nil {
			return found
		}
	}
}

func rewritten(ctx context.Context, db *pgx.Conn) (done bool, left int64, err error) {
	found, err := column(ctx, db, `select 'yes' where to_regclass('public.embedding_window_membership_repair') is not null`)
	if err != nil || len(found) == 0 {
		return err == nil, 0, err
	}
	err = db.QueryRow(ctx, `select coalesce(bool_and(completed_at is not null), false), (select count(*) from public.embedding_window_membership_owed where reason is null)
		from public.embedding_window_membership_repair`).Scan(&done, &left)
	return done, left, err
}

// Untaken prints the rows of a queue that only a later build empties. On a server without it they grow
// with each write, so the pages of a measurement read beside a long one mean something else.
func Untaken(ctx context.Context, log *Log, db *pgx.Conn) error {
	there, err := column(ctx, db, `select 'yes' where to_regclass('public.meaning_vectors_repeat_queue') is not null`)
	if err != nil {
		return Fail("the queue that only a later build empties", err)
	}
	if len(there) == 0 {
		return nil
	}
	var rows int64
	if err := db.QueryRow(ctx, `select count(*) from public.meaning_vectors_repeat_queue`).Scan(&rows); err != nil {
		return Fail("the queue that only a later build empties", err)
	}
	log.Say("a queue that only a later build empties", Name("table", "meaning_vectors_repeat_queue"), Count("rows", rows))
	return nil
}

var unknownVersion = regexp.MustCompile(`(?m)^versions: NO FILE version (\d+):`)

// Known reads what a build says about the migrations that a database has seen. Its exit code would
// also fail for a migration of a later build that is no danger, which allowed names.
func Known(log *Log, said string, allowed []int64) error {
	switch {
	case !strings.Contains(said, "versions: schema_migrations records "):
		return Refuse("the build did not read the migrations of the database")
	case strings.Contains(said, "versions: REFUSED"):
		return Refuse("the build refuses a migration of the database, whose file has changed since")
	case strings.Contains(said, "versions: pending"):
		return Refuse("a migration of the build is still to come")
	}
	for _, found := range unknownVersion.FindAllStringSubmatch(said, -1) {
		version, err := strconv.ParseInt(found[1], 10, 64)
		if err != nil {
			return Fail("the version of a migration", err)
		}
		if !slices.Contains(allowed, version) {
			return Refuse("the build does not know the migration of version " + Word(strconv.FormatInt(version, 10)))
		}
		log.Say("the build does not know a migration that may be there", Count("version", version))
	}
	return nil
}

// AtItsEnd refuses a copy on which a worker still owes an old message its comment, or a comment its node:
// nobody would know what the first build has done by itself.
func (e Expected) AtItsEnd(ctx context.Context, log *Log, db *pgx.Conn) error {
	if !e.Follows {
		return nil
	}
	moved, err := column(ctx, db, `select 'yes' where to_regclass('public.moved_posts_copy') is not null`)
	if err != nil {
		return Fail("the old messages of the copy", err)
	}
	if len(moved) == 0 {
		log.Say("this copy was made before the old messages became comments")
		return nil
	}
	var done bool
	var without int64
	if err := db.QueryRow(ctx, `select coalesce((select bool_and(done) from public.moved_posts_copy), false),
		(select count(*) from public.comments where node_kind is null and node_address is null)`).Scan(&done, &without); err != nil {
		return Fail("the old messages of the copy", err)
	}
	log.Say("the old messages of the copy are comments", Yes("done", done), Count("comments_that_name_no_node", without))
	if !done || without > 0 {
		return Refuse("the copy is not at its end: an old message is no comment yet, or a comment names no node")
	}
	return nil
}
