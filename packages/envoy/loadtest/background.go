package main

// loadgen background counts the work each of Dispatch's background loops owes, at a run's window's
// start (-phase start) and end (-phase end), and at the start can first raise it to a multiple of
// what each loop owes then (-multiple M, R20 of dispatch://INFRA-7159): background-start.json and
// background-end.json, which judge-input carries into the report's Background work section.
//
// backgroundLoops names each loop whose owed work grows with the copy's data or its load, as the
// server's job of that name (cmd/dispatch's jobs table) reads it from the database. A loop with a
// raise marks rows it has done owed again, so it does the same work again on rows the copy holds,
// and nothing here makes a row the server could not have made; a loop with none says why the copy
// leaves it at its count. The loops whose owed work no serving process grows are not listed: a
// fill that runs once at boot until its progress row says done (the priority members, issue
// resolved, search items, meaning vectors and embedding project-key fills, the display tree fill
// of each display tree version), and the intakes whose owed work is in the listener's streams,
// not the database.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// The phases of a run loadgen background counts at.
const (
	backgroundPhaseStart = "start"
	backgroundPhaseEnd   = "end"
)

// The files replay-mix writes with loadgen background, at the window's start and its end.
const (
	backgroundStartFile = "background-start.json"
	backgroundEndFile   = "background-end.json"
)

// backgroundFile is background-start.json or background-end.json: the phase it was counted at,
// the multiple the run asked for, when it was counted, and each loop's owed work then.
type backgroundFile struct {
	Phase    string           `json:"phase"`
	Multiple float64          `json:"multiple"`
	At       time.Time        `json:"at"`
	Loops    []backgroundLoop `json:"loops"`
}

// backgroundLoop is one loop's owed work in units of unit, and how what the count reads was made:
// what a raise did, why the copy leaves the loop at its count, or that the count is all there is.
type backgroundLoop struct {
	Loop string `json:"loop"`
	Owed int64  `json:"owed"`
	Unit string `json:"unit"`
	How  string `json:"how"`
}

// backgroundLoopDef is one loop: its name, the unit of its owed work, the tables its count and
// raise read (a database without one runs a build with no such loop), its count, and either its
// raise or why it has none (left).
type backgroundLoopDef struct {
	name, unit string
	tables     []string
	count      string
	raise      func(ctx context.Context, tx pgx.Tx, extra int64) (raised int64, how string, err error)
	left       string
}

// backgroundLoops are the loops loadgen background counts, in the order the files list them.
var backgroundLoops = []backgroundLoopDef{
	{
		name: "embedding queue", unit: "embeddings", tables: []string{"embeddings"},
		// embedqueue's pending rows, as its scan and nextPendingDue read them.
		count: `select count(*) from embeddings where embedded_hash is distinct from content_hash and not dead`,
		raise: raiseEmbeddings,
	},
	{
		name: "keyword fill", unit: "events", tables: []string{"events", "search_text_versions", "search_text_versions_fill", "search_text_versions_spec"},
		// textversions' fill reads every event above its cursor.
		count: `select count(*) from events where id > coalesce((select event_id from search_text_versions_fill where id = 1), 0)`,
		raise: raiseKeywordFill,
	},
	{
		name: "search items worker", unit: "queued items", tables: []string{"search_items", "search_items_queue"},
		count: `select count(*) from search_items_queue`,
		raise: raiseSearchItems,
	},
	{
		name: "reference excerpt reconciliation", unit: "mentions", tables: []string{"refs", "artifact_retirements"},
		// refs' drift: a document's mention whose excerpt_version is null, a retired document's
		// apart, which the reconciliation never lists.
		count: `select count(*) from refs r where r.from_kind = 'artifact' and r.excerpt_version is null
			and not exists (select 1 from artifact_retirements x where x.artifact_id = r.from_id::uuid)`,
		raise: raiseReferenceExcerpts,
	},
	{
		name: "check states settler", unit: "issues", tables: []string{"check_states_owed", "check_state_sets"},
		count: `select count(distinct issue_key) from check_states_owed`,
		raise: raiseCheckStates,
	},
	{
		name: "outbox publisher", unit: "events", tables: []string{"events"},
		// outbox's owed events, as readOldestUnsentSQL reads them.
		count: `select count(*) from events where published_at is null and (payload ->> 'pending') is distinct from 'true'`,
		left: "an owed event is one not yet published; marking a published event unpublished would publish it " +
			"to the copy's sessions and listener a second time",
	},
	{
		name: "compaction sweep", unit: "documents", tables: []string{"doc_compaction_owed"},
		count: `select count(*) from doc_compaction_owed`,
		left: "a document is owed while it holds updates no compaction folded; the copy cannot unfold folded " +
			"updates, and a document marked owed with none folds nothing",
	},
	{
		name: "edit notices", unit: "notices", tables: []string{"document_edit_notices"},
		count: `select count(*) from document_edit_notices`,
		left:  "each owed notice is a message to a document's followers; making one again would send them a notice of no edit",
	},
	{
		name: "settlement resumption", unit: "documents", tables: []string{"doc_settlements_pending"},
		count: `select count(*) from doc_settlements_pending`,
		left: "a row stands for document updates no settlement covered; marking a settled document owed asks " +
			"for a settlement of no update, which versions nothing",
	},
	{
		name: "term statistics refresh", unit: "queued changes", tables: []string{"search_term_queue"},
		count: `select count(*) from search_term_queue`,
		left: "each queued change carries the text it replaced, which the refresh takes out of its project's " +
			"counts; a change queued again would take that text out twice",
	},
	{
		name: "refs forms reconciliation", unit: "texts",
		tables: []string{"refs_forms_owed", "refs_decisions_forms_owed", "refs_decisions_forms_seed_owed", "refs_store_forms_owed", "refs_result_forms_owed"},
		count: `select (select count(*) from refs_forms_owed) + (select count(*) from refs_decisions_forms_owed)
			+ (select count(*) from refs_decisions_forms_seed_owed) + (select count(*) from refs_store_forms_owed)
			+ (select count(*) from refs_result_forms_owed)`,
		left: "only an older build's index writes these queues, of texts it indexed without the forms this build " +
			"reads; the copy's load adds none, and the copy runs no older build whose work it could repeat",
	},
	{
		name: "suggestion outcome sweep", unit: "events", tables: []string{"events", "suggestion_outcome_cursor"},
		count: `select count(*) from events where id > coalesce((select event_id from suggestion_outcome_cursor), 0)`,
		left: "the sweep judges each suggestion once against the events after it; moving its cursor back would " +
			"judge those events again and write their outcomes twice",
	},
}

func runBackground(args []string) error {
	fs := newCommandFlagSet("background", "", "")
	var pg, pgFile string
	var pgGiven argvFlag
	pgGiven.register(fs, "pg", &pg, pgValueRefusal, "direct Postgres URL of the copy's dispatch database, with no password in it (required, or -pg-file)")
	fs.StringVar(&pgFile, "pg-file", "", "file holding the -pg value, so no password reaches the command line")
	phase := fs.String("phase", "", "start, at the window's start, where -multiple raises the owed work first; or end, at the window's end, which only counts (required)")
	multiple := fs.Float64("multiple", 1, "the multiple of each loop's owed work -phase start raises it to, at least 1; 1 raises nothing, and -phase end records it only")
	out := fs.String("out", "", "where the file is written, <step>/"+backgroundStartFile+" or <step>/"+backgroundEndFile+" (required)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen background -phase start|end [-multiple <m>] (-pg <postgres url> | -pg-file <path>) -out <file>")
		_, _ = fmt.Fprintln(fs.Output(), "Counts the work each of Dispatch's background loops owes, from the copy's database, and writes")
		_, _ = fmt.Fprintln(fs.Output(), `{"phase","multiple","at","loops":[{"loop","owed","unit","how"}]}. With -phase start and -multiple`)
		_, _ = fmt.Fprintln(fs.Output(), "above 1 it first raises each loop that has a raise to that multiple of what it owes then, by")
		_, _ = fmt.Fprintln(fs.Output(), "marking rows it has done owed again; how says what it did, or why a loop was left at its count.")
		_, _ = fmt.Fprintln(fs.Output(), "Loops: "+backgroundLoopNames()+".")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := readCredentials(credentialFile{"-pg", "-pg-file", pgFile, &pg}); err != nil {
		return err
	}
	switch {
	case pg == "":
		return errors.New("-pg or -pg-file is required: the copy's dispatch database")
	case *phase != backgroundPhaseStart && *phase != backgroundPhaseEnd:
		return fmt.Errorf("-phase must be %s or %s, not %q", backgroundPhaseStart, backgroundPhaseEnd, *phase)
	case math.IsNaN(*multiple) || math.IsInf(*multiple, 0) || *multiple < 1:
		return fmt.Errorf("-multiple must be a number of at least 1, not %g", *multiple)
	case *out == "":
		return errors.New("-out is required: where the file is written")
	}
	if _, ok := parsePG(pg); !ok {
		return fmt.Errorf("-pg %s is not a Postgres URL", redactPG(pg))
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, pg)
	if err != nil {
		return fmt.Errorf("connect to %s: %w", redactPG(pg), err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	file, err := countBackground(ctx, conn, *phase, *multiple, time.Now)
	if err != nil {
		return err
	}
	if dir := filepath.Dir(*out); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if err := writeIndentedJSON(*out, file); err != nil {
		return err
	}
	lg := newLogger("background")
	for _, l := range file.Loops {
		lg.Printf("%s: %d %s owed (%s)", l.Loop, l.Owed, l.Unit, l.How)
	}
	lg.Printf("wrote %s: %d loops at the window's %s, multiple %g", *out, len(file.Loops), *phase, *multiple)
	return nil
}

// backgroundLoopNames is every loop's name, comma separated, for the command's help.
func backgroundLoopNames() string {
	names := make([]string, len(backgroundLoops))
	for i, l := range backgroundLoops {
		names[i] = l.name
	}
	return strings.Join(names, ", ")
}

// countBackground counts every loop of backgroundLoops on conn at phase and, at the start with a
// multiple above 1, first raises each loop that has a raise to that multiple of its count then,
// each loop in a transaction of its own. A loop whose tables the database does not hold is
// counted 0, named so. now stamps the file at the counts.
func countBackground(ctx context.Context, conn *pgx.Conn, phase string, multiple float64, now func() time.Time) (backgroundFile, error) {
	present := make([]bool, len(backgroundLoops))
	missing := make([]string, len(backgroundLoops))
	for i, def := range backgroundLoops {
		for _, table := range def.tables {
			var found bool
			if err := conn.QueryRow(ctx, `select to_regclass('public.' || $1) is not null`, table).Scan(&found); err != nil {
				return backgroundFile{}, fmt.Errorf("%s: look for table %s: %w", def.name, table, err)
			}
			if !found {
				missing[i] = table
				break
			}
		}
		present[i] = missing[i] == ""
	}
	hows := make([]string, len(backgroundLoops))
	for i, def := range backgroundLoops {
		switch {
		case !present[i]:
			hows[i] = "the database holds no table " + missing[i] + ", so the build it runs has no such loop"
		case phase == backgroundPhaseEnd:
			hows[i] = "counted at the window's end"
		case def.raise == nil:
			hows[i] = "left at its count: " + def.left
		case multiple == 1:
			hows[i] = "counted at the window's start; at multiple 1 nothing is raised"
		default:
			how, err := raiseBackgroundLoop(ctx, conn, def, multiple)
			if err != nil {
				return backgroundFile{}, err
			}
			hows[i] = how
		}
	}
	file := backgroundFile{Phase: phase, Multiple: multiple, At: now().UTC()}
	for i, def := range backgroundLoops {
		var owed int64
		if present[i] {
			if err := conn.QueryRow(ctx, def.count).Scan(&owed); err != nil {
				return backgroundFile{}, fmt.Errorf("%s: count its owed %s: %w", def.name, def.unit, err)
			}
		}
		file.Loops = append(file.Loops, backgroundLoop{Loop: def.name, Owed: owed, Unit: def.unit, How: hows[i]})
	}
	return file, nil
}

// raiseBackgroundLoop raises def's owed work to multiple times its count, in one transaction that
// counts and raises, and says what it did.
func raiseBackgroundLoop(ctx context.Context, conn *pgx.Conn, def backgroundLoopDef, multiple float64) (string, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("%s: %w", def.name, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var owed int64
	if err := tx.QueryRow(ctx, def.count).Scan(&owed); err != nil {
		return "", fmt.Errorf("%s: count its owed %s: %w", def.name, def.unit, err)
	}
	target := int64(math.Round(multiple * float64(owed)))
	if target <= owed {
		return fmt.Sprintf("owed %d %s at the window's start, so %g times it raises nothing", owed, def.unit, multiple), nil
	}
	raised, how, err := def.raise(ctx, tx, target-owed)
	if err != nil {
		return "", fmt.Errorf("%s: raise its owed %s from %d to %d: %w", def.name, def.unit, owed, target, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("%s: %w", def.name, err)
	}
	text := fmt.Sprintf("%s: from %d %s owed to %d, for %g times %d (%d)", how, owed, def.unit, owed+raised, multiple, owed, target)
	if raised < target-owed {
		text += fmt.Sprintf("; the copy held only %d of the %d done %s a raise needed", raised, target-owed, def.unit)
	}
	return text, nil
}

// raiseEmbeddings makes up to extra embedded rows, each holding its vector, pending again: their
// embedded hash cleared and their retry state reset as a write's enqueue resets it, so the queue
// claims and embeds each again through the copy's embedder; then wakes the queue.
func raiseEmbeddings(ctx context.Context, tx pgx.Tx, extra int64) (int64, string, error) {
	var raised int64
	if err := tx.QueryRow(ctx, `
		with pick as (
			select kind, id from embeddings
			where embedded_hash = content_hash and not dead and embedding is not null
			order by kind, id
			limit $1
			for update skip locked
		), marked as (
			update embeddings e set embedded_hash = null, attempt_count = 0, confirmed_failures = 0, next_attempt_at = now()
			from pick where e.kind = pick.kind and e.id = pick.id
			returning 1
		)
		select count(*) from marked`, extra).Scan(&raised); err != nil {
		return 0, "", err
	}
	if _, err := tx.Exec(ctx, `select pg_notify('dispatch_embeddings', '')`); err != nil {
		return 0, "", err
	}
	return raised, fmt.Sprintf("cleared the embedded hash of %d embedded rows, which the queue embeds again", raised), nil
}

// raiseKeywordFill moves the keyword fill's cursor back over up to extra events below it, as if
// the fill had stopped there: it deletes the keyword rows of the events above the new cursor and
// the spec vector pass's marks of those rows, sets the cursor to the last event left below, and
// lowers the reach to that event's time, so the fill writes those events' rows again and no
// search reads the reach as covering them.
func raiseKeywordFill(ctx context.Context, tx pgx.Tx, extra int64) (int64, string, error) {
	var cursor int64
	if err := tx.QueryRow(ctx, `select event_id from search_text_versions_fill where id = 1 for update`).Scan(&cursor); errors.Is(err, pgx.ErrNoRows) {
		return 0, "the fill has written no event yet, so every event is owed already", nil
	} else if err != nil {
		return 0, "", err
	}
	var lowest *int64
	if err := tx.QueryRow(ctx, `select coalesce(
			(select id from events where id <= $1 order by id desc offset $2 - 1 limit 1),
			(select min(id) from events where id <= $1))`, cursor, extra).Scan(&lowest); err != nil {
		return 0, "", err
	}
	if lowest == nil {
		return 0, "the fill's cursor stands below every event", nil
	}
	var newCursor int64
	var newAt *time.Time
	if err := tx.QueryRow(ctx, `select id, created_at from events where id < $1 order by id desc limit 1`, *lowest).Scan(&newCursor, &newAt); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, "", err
	}
	var rows int64
	if err := tx.QueryRow(ctx, `
		with gone as (
			delete from search_text_versions where event_id > $1 returning id, event_seq
		), marks as (
			delete from search_text_versions_spec s using gone g where s.id = g.id and s.event_seq = g.event_seq
		)
		select count(*) from gone`, newCursor).Scan(&rows); err != nil {
		return 0, "", err
	}
	if _, err := tx.Exec(ctx, `
		update search_text_versions_fill
		   set event_id = $1, event_at = $2::timestamptz,
		       reach = case when $2::timestamptz is null then null else least(reach, $2::timestamptz) end,
		       updated_at = now()
		 where id = 1`, newCursor, newAt); err != nil {
		return 0, "", err
	}
	var raised int64
	if err := tx.QueryRow(ctx, `select count(*) from events where id > $1 and id <= $2`, newCursor, cursor).Scan(&raised); err != nil {
		return 0, "", err
	}
	return raised, fmt.Sprintf("moved the fill's cursor back from event %d to %d over %d events, deleting their %d keyword rows", cursor, newCursor, raised, rows), nil
}

// raiseSearchItems queues up to extra stored search items that no queue row names, which the
// worker reads again from their sources and writes again.
func raiseSearchItems(ctx context.Context, tx pgx.Tx, extra int64) (int64, string, error) {
	tag, err := tx.Exec(ctx, `
		insert into search_items_queue (kind, item_id)
		select s.kind, s.id from search_items s
		where not exists (select 1 from search_items_queue q where q.kind = s.kind and q.item_id = s.id)
		order by s.kind, s.id
		limit $1`, extra)
	if err != nil {
		return 0, "", err
	}
	return tag.RowsAffected(), fmt.Sprintf("queued %d stored search items again, which the worker reads again from their sources", tag.RowsAffected()), nil
}

// raiseReferenceExcerpts clears the excerpt version of up to extra stored excerpts of documents
// that are not retired, the owe the reconciliation cuts each one again from, and wakes it.
func raiseReferenceExcerpts(ctx context.Context, tx pgx.Tx, extra int64) (int64, string, error) {
	var raised int64
	if err := tx.QueryRow(ctx, `
		with pick as (
			select r.from_kind, r.from_id, r.to_kind, r.to_id from refs r
			where r.from_kind = 'artifact' and r.excerpt_version is not null
			  and not exists (select 1 from artifact_retirements x where x.artifact_id = r.from_id::uuid)
			order by r.from_id, r.to_kind, r.to_id
			limit $1
			for update skip locked
		), marked as (
			update refs r set excerpt_version = null
			from pick p
			where r.from_kind = p.from_kind and r.from_id = p.from_id and r.to_kind = p.to_kind and r.to_id = p.to_id
			returning 1
		)
		select count(*) from marked`, extra).Scan(&raised); err != nil {
		return 0, "", err
	}
	if _, err := tx.Exec(ctx, `select pg_notify('dispatch_excerpts_owed', '')`); err != nil {
		return 0, "", err
	}
	return raised, fmt.Sprintf("cleared the excerpt version of %d stored mentions, which the reconciliation cuts again", raised), nil
}

// raiseCheckStates marks up to extra issues that hold check states, and are owed no settle, owed
// one, through the server's own check_states_owe, which wakes the settler. The marks are made in a
// materialized CTE, so each call is made once whatever the count reads of it.
func raiseCheckStates(ctx context.Context, tx pgx.Tx, extra int64) (int64, string, error) {
	var raised int64
	if err := tx.QueryRow(ctx, `
		with owed as materialized (
			select i.issue_key, check_states_owe(i.issue_key) from (
				select distinct s.issue_key from check_state_sets s
				where not exists (select 1 from check_states_owed o where o.issue_key = s.issue_key)
				order by s.issue_key
				limit $1
			) i
		)
		select count(*) from owed`, extra).Scan(&raised); err != nil {
		return 0, "", err
	}
	return raised, fmt.Sprintf("marked %d issues that hold check states owed a settle again", raised), nil
}

// readBackgroundFile reads one of the step's background files; found is false for a step without
// it, a run that counted no background work.
func readBackgroundFile(step, name string) (*backgroundFile, error) {
	f, found, err := readStepFile[backgroundFile](filepath.Join(step, name), "background work", "a background work file", true)
	if err != nil || !found {
		return nil, err
	}
	return &f, nil
}
