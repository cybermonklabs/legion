package store

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const revisionsFunctionSQL = `create or replace function public.artifacts_revisions() returns trigger language plpgsql as $$ begin if tg_op = 'DELETE' then perform 1 from public.issues source where source.key = old.issue_key for key share; end if; return null; end $$;` // allowed: its entry names the trigger function, which takes one for key share

const pairFunctionsSQL = `create or replace function public.recompute_pair(p_key text) returns void language plpgsql as $$ begin insert into public.pairs select issue.key from public.issues issue where issue.key = p_key for key share of issue; end $$; create or replace function public.pair_inserted() returns trigger language plpgsql as $$ begin insert into public.pairs select issue.key from public.issues issue where issue.key = new.issue_key for key share of issue; return null; end $$;` // allowed: one entry names each function

func bumpSQL(source string) (string, error) {
	source = strings.Replace(source, "-- probe", "perform 1 from public.artifacts source where source.id = $1 for key share;\n-- probe", 1) // allowed: a trigger function's statement, spliced into its text
	return source, nil
}

func stampSQL(name string) string {
	var body strings.Builder
	fmt.Fprintf(&body, "create or replace function public.%s_stamp() returns trigger language plpgsql as $$ begin\n", name)
	body.WriteString("perform 1 from public.comments parent where parent.id = new.reply_to for key share;\nperform 1 from public.asks parent where parent.id = new.ask_id for key share;\n") // allowed: one entry names each lock
	body.WriteString("return new; end $$;\n")
	return body.String()
}

func noteSourceGuard(name string) string {
	if name == "messages" {
		return `if new.undelivered_role is not null and (tg_op = 'INSERT' or copy_replacing) then
  if new.issue_key is null then
    raise exception 'a copied source needs an issue';
  end if;
  perform 1 from public.outbox_notes p where p.role = new.undelivered_role for key share;
end if;
` // allowed: its entry names the one lock of the text
	}
	return `if tg_op = 'INSERT' or copy_replacing then
  perform 1 from public.events p where p.id = new.event_id for key share;
end if;
` // allowed: its entry names the lock with the condition that it is taken under
}

func noteSourceAlways() string { // want `^lockwaits: internal/dispatch/store/trigger_text\.go noteSourceAlways is in lockwaits\.Exemptions, but the rule finds no lock that waits there that its entry "if tg_op = 'insert' or copy_replacing then perform 1 from public\.events p" names`
	return `perform 1 from public.events p where p.id = new.event_id for key share;` // want `^lockwaits: internal/dispatch/store/trigger_text\.go noteSourceAlways takes a lock that waits, .* no entry of its location in lockwaits\.Exemptions names it: perform 1 from public\.events p`
}

func propagateSQL(parent string, live []string) (string, error) {
	settings := ""
	if len(live) > 1 {
		settings = " set plan_cache_mode = force_generic_plan"
	}
	return fmt.Sprintf(`create or replace function public.%s_propagate() returns trigger language plpgsql set search_path = public%s as $$ begin perform 1 from public.%s held where held.ctid = new.ctid for update; %s return null; end $$; create or replace trigger zz_propagate after insert or update on public.%s for each row execute function public.%s_propagate();`, parent, settings, parent, strings.Join(live, "\n"), parent, parent), nil // allowed: the generated trigger's one lock, on the row that fired it
}

// TriggerSQL writes every trigger function for a migration.
func TriggerSQL(name string) (string, error) {
	var sql strings.Builder
	sql.WriteString("-- The triggers.\n" + revisionsFunctionSQL) // allowed: its entry names the trigger function
	sql.WriteString(pairFunctionsSQL)                            // allowed: one entry names each function
	bump, err := bumpSQL("create function bump() returns void language plpgsql as $$ begin\n-- probe\nend $$;")
	if err != nil {
		return "", err
	}
	writeRestored(&sql, bump)
	for _, stamp := range []string{stampSQL(name)} {
		sql.WriteString(stamp)
	}
	propagate, err := propagateSQL(name, nil)
	if err != nil {
		return "", err
	}
	sql.WriteString(propagate)
	return sql.String(), nil
}

func writeRestored(sql *strings.Builder, source string) {
	fmt.Fprintf(sql, "do $restore$ begin execute $function$%s$function$; end $restore$;\n", source)
}

const unnamedFunctionsSQL = `create function public.named() returns trigger language plpgsql as $$ begin perform 1 from public.issues p for key share; return null; end $$; create function public.unnamed() returns trigger language plpgsql as $$ begin perform 1 from public.asks p for key share; return null; end $$;` // want `^lockwaits: internal/dispatch/store/trigger_text\.go unnamedFunctionsSQL takes a lock that waits, outside the lock-wait helpers, and no entry of its location in lockwaits\.Exemptions names it: create function public\.unnamed\(\)`

const renamedFunctionSQL = `create function public.new_name() returns trigger language plpgsql as $$ begin perform 1 from public.issues p for key share; return null; end $$;` // want `^lockwaits: internal/dispatch/store/trigger_text\.go renamedFunctionSQL takes a lock that waits, .* no entry of its location` `^lockwaits: internal/dispatch/store/trigger_text\.go renamedFunctionSQL is in lockwaits\.Exemptions, but the rule finds no lock that waits there that its entry "create function public\.old_name\(" names`

var placeholder = regexp.MustCompile(`\$[a-z]+`)

type renderedStages struct{ triggers string }

func rendererStages() (renderedStages, error) {
	var stamps strings.Builder
	appendTrigger := func(text string) { stamps.WriteString(text) }
	appendTrigger(revisionsFunctionSQL)
	var stages renderedStages
	stages.triggers = stamps.String()
	return stages, nil
}

func migrationStages() (string, error) {
	stages, err := rendererStages()
	if err != nil {
		return "", err
	}
	texts := []string{"-- The first stage.\n", stages.triggers}
	slices.SortFunc(texts, strings.Compare)
	stagesByName := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(map[string]string{strings.Join(texts, ""): "last"})) {
		stagesByName[name] = placeholder.ReplaceAllStringFunc(name, func(found string) string { return strings.ToUpper(found) })
	}
	return strings.Join(slices.Collect(maps.Values(stagesByName)), ""), nil // allowed: the local function, the field, the sort, the iterators and the rewriting stay inside the renderer
}

func sentTriggerFunction(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `create function public.sent() returns trigger language plpgsql as $$ begin perform 1 from public.issues p for key share; return null; end $$;`) // want `^lockwaits: internal/dispatch/store/trigger_text\.go sentTriggerFunction is in lockwaits\.Exemptions as the one for key share of a trigger function that a migration installs, but Go can send it: sentTriggerFunction passes it to tx\.Exec: `
	return err
}

func builtThenSent() string {
	return `create function public.built() returns trigger language plpgsql as $$ begin perform 1 from public.issues p for key share; return null; end $$;` // want `^lockwaits: internal/dispatch/store/trigger_text\.go builtThenSent is in lockwaits\.Exemptions as the one for key share of a trigger function that a migration installs, but Go can send it: sendBuilt passes it to b\.Queue: `
}

func sendBuilt(b *pgx.Batch) {
	var sql strings.Builder
	sql.WriteString("set local lock_timeout = '1s';")
	fmt.Fprint(&sql, builtThenSent())
	text := sql.String()
	b.Queue(text)
}

type renderedTexts map[string]string

func (r renderedTexts) set(name, text string) { r[name] = text }

func sentThroughAReceiver(ctx context.Context, tx pgx.Tx) error {
	texts := renderedTexts{}
	texts.set("received", `create function public.received() returns trigger language plpgsql as $$ begin perform 1 from public.issues p for key share; return null; end $$;`) // want `^lockwaits: internal/dispatch/store/trigger_text\.go sentThroughAReceiver is in lockwaits\.Exemptions as .* but Go can send it: sentThroughAReceiver passes it to tx\.Exec: `
	_, err := tx.Exec(ctx, texts["received"])
	return err
}

func writtenToABuilder(sql *strings.Builder) {
	sql.WriteString(`create function public.written() returns trigger language plpgsql as $$ begin perform 1 from public.issues p for key share; return null; end $$;`) // want `^lockwaits: internal/dispatch/store/trigger_text\.go writtenToABuilder is in lockwaits\.Exemptions as .* but Go can send it: sendWritten passes it to b\.Queue: `
}

func sendWritten(b *pgx.Batch) {
	var sql strings.Builder
	writtenToABuilder(&sql)
	b.Queue(sql.String())
}

func sentThroughALocalFunction(b *pgx.Batch) {
	var stages renderedStages
	set := func(text string) { stages.triggers = text }
	set(`create function public.staged() returns trigger language plpgsql as $$ begin perform 1 from public.issues p for key share; return null; end $$;`) // want `^lockwaits: internal/dispatch/store/trigger_text\.go sentThroughALocalFunction is in lockwaits\.Exemptions as .* but Go can send it: sentThroughALocalFunction passes it to b\.Queue: `
	b.Queue(stages.triggers)
}

func anotherRenderer(b *pgx.Batch) (func(string), error) {
	return func(text string) { b.Queue(text) }, nil
}

func sentThroughAReboundFunction(b *pgx.Batch) error {
	var sql strings.Builder
	render := func(text string) { sql.WriteString(text) }
	var err error
	if render, err = anotherRenderer(b); err != nil {
		return err
	}
	render(`create function public.rebound() returns trigger language plpgsql as $$ begin perform 1 from public.issues p for key share; return null; end $$;`) // want `^lockwaits: internal/dispatch/store/trigger_text\.go sentThroughAReboundFunction is in lockwaits\.Exemptions as .* but Go can send it: sentThroughAReboundFunction passes it to render: `
	return nil
}

func sentThroughACallback(b *pgx.Batch) {
	texts := []string{`create function public.called_back() returns trigger language plpgsql as $$ begin perform 1 from public.issues p for key share; return null; end $$;`} // want `^lockwaits: internal/dispatch/store/trigger_text\.go sentThroughACallback is in lockwaits\.Exemptions as .* but Go can send it: sentThroughACallback passes it to b\.Queue: `
	slices.ContainsFunc(texts, func(text string) bool {
		b.Queue(text)
		return false
	})
}

func sentThroughAnUnknownCallback(send func(string) bool) {
	texts := []string{`create function public.handed_on() returns trigger language plpgsql as $$ begin perform 1 from public.issues p for key share; return null; end $$;`} // want `^lockwaits: internal/dispatch/store/trigger_text\.go sentThroughAnUnknownCallback is in lockwaits\.Exemptions as .* but Go can send it: sentThroughAnUnknownCallback passes it to send: `
	slices.ContainsFunc(texts, send)
}

func sentAsACallbacksAnswer(ctx context.Context, tx pgx.Tx) error {
	text := placeholder.ReplaceAllStringFunc("$trigger", func(string) string {
		return `create function public.answered() returns trigger language plpgsql as $$ begin perform 1 from public.issues p for key share; return null; end $$;` // want `^lockwaits: internal/dispatch/store/trigger_text\.go sentAsACallbacksAnswer is in lockwaits\.Exemptions as .* but Go can send it: sentAsACallbacksAnswer passes it to tx\.Exec: `
	})
	_, err := tx.Exec(ctx, text)
	return err
}

type installer struct{ statement string }

func keptInAField(i *installer) {
	i.statement = `create function public.kept() returns trigger language plpgsql as $$ begin perform 1 from public.issues p for key share; return null; end $$;` // want `^lockwaits: internal/dispatch/store/trigger_text\.go keptInAField is in lockwaits\.Exemptions as .* but Go can send it: keptInAField keeps it in i\.statement, which the rule does not follow: `
}

func ordinaryKeyShare() string {
	return `select 1 from public.issues p where p.key = 'A-1' for key share` // want `^lockwaits: internal/dispatch/store/trigger_text\.go ordinaryKeyShare is in lockwaits\.Exemptions as .* but it is not the text of a trigger function: `
}

func quotedPerform() string {
	return `select 'perform' from public.issues p where p.key = 'A-1' for key share` // want `^lockwaits: internal/dispatch/store/trigger_text\.go quotedPerform is in lockwaits\.Exemptions as .* but it is not the text of a trigger function: `
}

func quotedBodyPerform() string {
	return `create function public.quoted_body() returns trigger language plpgsql as $$ begin perform 1 from public.issues p where p.title = 'for key share' for update; return null; end $$;` // want `^lockwaits: internal/dispatch/store/trigger_text\.go quotedBodyPerform is in lockwaits\.Exemptions as .* but its lock is not a for key share: `
}

func functionBesideAStatement() string {
	return `create function public.beside() returns trigger language plpgsql as $$ begin return null; end $$; select 1 from public.issues p for key share;` // want `^lockwaits: internal/dispatch/store/trigger_text\.go functionBesideAStatement is in lockwaits\.Exemptions as .* but it is not the text of a trigger function: `
}

func anonymousBlockLock() string {
	return `do $$ begin perform 1 from public.issues p for key share; end $$;` // want `^lockwaits: internal/dispatch/store/trigger_text\.go anonymousBlockLock is in lockwaits\.Exemptions as .* but it is not the text of a trigger function: `
}

func strongerTriggerLock() string {
	return `create function public.stronger() returns trigger language plpgsql as $$ begin perform 1 from public.asks p where p.id = new.ask_id for update; return null; end $$;` // want `^lockwaits: internal/dispatch/store/trigger_text\.go strongerTriggerLock is in lockwaits\.Exemptions as .* but its lock is not a for key share: `
}

func twoTriggerLocks() string {
	return `create function public.twice() returns trigger language plpgsql as $$ begin perform 1 from public.asks p for key share; perform pg_advisory_xact_lock(7); return null; end $$;` // want `^lockwaits: internal/dispatch/store/trigger_text\.go twoTriggerLocks is in lockwaits\.Exemptions as .* but the text takes 2 locks that wait: `
}

func beforeTrigger() string {
	return `create function public.before_row() returns trigger language plpgsql as $$ begin perform 1 from public.asks held where held.ctid = new.ctid for update; return null; end $$; create trigger zz before insert or update on public.asks for each row execute function public.before_row();` // want `^lockwaits: internal/dispatch/store/trigger_text\.go beforeTrigger is in lockwaits\.Exemptions as the for update of a generated trigger on the row that fired it, but the same text gives the function no after insert or update trigger for each row: `
}

func anotherFunctionsTrigger() string {
	return `create function public.untriggered() returns trigger language plpgsql as $$ begin perform 1 from public.asks held where held.ctid = new.ctid for update; return null; end $$; create trigger zz after insert or update on public.asks for each row execute function public.elsewhere();` // want `^lockwaits: internal/dispatch/store/trigger_text\.go anotherFunctionsTrigger is in lockwaits\.Exemptions as .* but the same text gives the function no after insert or update trigger for each row: `
}

func selfRowKeyShare() string {
	return `create function public.shared_row() returns trigger language plpgsql as $$ begin perform 1 from public.asks held where held.ctid = new.ctid for key share; return null; end $$; create trigger zz after insert or update on public.asks for each row execute function public.shared_row();` // want `^lockwaits: internal/dispatch/store/trigger_text\.go selfRowKeyShare is in lockwaits\.Exemptions as .* but its lock is not perform 1 from … held where held\.ctid = new\.ctid for update: `
}

func rowByItsID() string {
	return `create function public.by_id() returns trigger language plpgsql as $$ begin perform 1 from public.asks held where held.id = new.id for update; return null; end $$; create trigger zz after insert or update on public.asks for each row execute function public.by_id();` // want `^lockwaits: internal/dispatch/store/trigger_text\.go rowByItsID is in lockwaits\.Exemptions as .* but its lock is not perform 1 from … held where held\.ctid = new\.ctid for update: `
}

func standaloneUpgrade(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `select 1 from public.asks held where held.id = $1 for update`, 1) // want `^lockwaits: internal/dispatch/store/trigger_text\.go standaloneUpgrade is in lockwaits\.Exemptions as .* but it is not the text of a trigger function: `
	return err
}

func secondWaitingLock() string {
	return `create function public.second() returns trigger language plpgsql as $$ begin perform 1 from public.asks held where held.ctid = new.ctid for update; perform 1 from public.issues p for key share; return null; end $$; create trigger zz after insert or update on public.asks for each row execute function public.second();` // want `^lockwaits: internal/dispatch/store/trigger_text\.go secondWaitingLock is in lockwaits\.Exemptions as .* but the text takes 2 locks that wait: `
}

func sentUpgrade(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `create function public.sent_row() returns trigger language plpgsql as $$ begin perform 1 from public.asks held where held.ctid = new.ctid for update; return null; end $$; create trigger zz after insert or update on public.asks for each row execute function public.sent_row();`) // want `^lockwaits: internal/dispatch/store/trigger_text\.go sentUpgrade is in lockwaits\.Exemptions as .* but Go can send it: sentUpgrade passes it to tx\.Exec: `
	return err
}
