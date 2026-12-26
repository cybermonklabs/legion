package api // want `^lockwaits: internal/dispatch/api/gone\.go goneFunction is in lockwaits\.Exemptions, but the rule finds no lock that waits there that its entry "for update" names: drop the entry, or name the statement the lock moved to$`

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// readAnswer reads the row it locks, which its exemption names.
func readAnswer(ctx context.Context, tx pgx.Tx, id string) (body string, err error) {
	err = tx.QueryRow(ctx, `select body from messages where id = $1 for update`, id).Scan(&body) // allowed: its entry names it, a row lock whose answer its caller reads
	return body, err
}

// readWhetherAnswered reads whether a row answered.
func readWhetherAnswered(ctx context.Context, tx pgx.Tx, key string) error {
	var one int
	return tx.QueryRow(ctx, `select 1 from project_controllers where project_key = $1 for share`, key).Scan(&one) // allowed: a row lock of a constant whose caller reads whether a row answered
}

// lockAhead locks rows inside a larger statement.
func lockAhead(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `with locked as (select id from messages where id = $1 for update) delete from messages where id in (select id from locked)`, id) // allowed: a lock inside a larger statement
	return err
}

// lockUnderItsBound keeps a lock_timeout of its own.
func lockUnderItsBound(ctx context.Context, tx pgx.Tx, key string) error {
	if _, err := tx.Exec(ctx, `set local lock_timeout = '100ms'`); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1))`, key) // allowed: a lock that keeps a bound of its own
	return err
}

func readTwoAnswers(ctx context.Context, tx pgx.Tx, id string) error { // want `^lockwaits: internal/dispatch/api/exempt\.go readTwoAnswers's entry "where id = \$1 for update" in lockwaits\.Exemptions names 2 locks that wait there: make it name one$`
	var body, target string
	if err := tx.QueryRow(ctx, `select body from messages where id = $1 for update`, id).Scan(&body); err != nil {
		return err
	}
	return tx.QueryRow(ctx, `select target from messages where id = $1 for update`, id).Scan(&target)
}

func readWithTwoEntries(ctx context.Context, tx pgx.Tx, id string) error {
	var body string
	return tx.QueryRow(ctx, `select body from messages where id = $1 for update`, id).Scan(&body) // want `^lockwaits: internal/dispatch/api/exempt\.go readWithTwoEntries takes a lock that waits that 2 entries of lockwaits\.Exemptions name \("select body from messages", "where id = \$1 for update"\): make each name one statement: select body from messages where id = \$1 for update$`
}

func constantRead(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `select 1 from messages where id = $1 for update`, id) // want `^lockwaits: internal/dispatch/api/exempt\.go constantRead is in lockwaits\.Exemptions as a row lock whose answer its caller reads, but it returns no data: select 1 from messages where id = \$1 for update$`
	return err
}

func wrongConstant(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `select body from messages where id = $1 for share`, id) // want `^lockwaits: internal/dispatch/api/exempt\.go wrongConstant is in lockwaits\.Exemptions as a row lock whose caller reads whether a row answered, but it is not a row lock that selects a constant: `
	return err
}

func notWith(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `select body from messages for update`) // want `^lockwaits: internal/dispatch/api/exempt\.go notWith is in lockwaits\.Exemptions as a lock inside a larger statement, ahead of the write or the read it guards, but it is not a with ahead of a write or a read: `
	return err
}

func noTimeout(ctx context.Context, tx pgx.Tx, key string) error {
	_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1))`, key) // want `^lockwaits: internal/dispatch/api/exempt\.go noTimeout is in lockwaits\.Exemptions as a lock that keeps a bound of its own, but nothing beside it sets a lock_timeout: `
	return err
}

func notMigration(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `lock table issues in share update exclusive mode`) // want `^lockwaits: internal/dispatch/api/exempt\.go notMigration is in lockwaits\.Exemptions as a migration's lock wait under pgmigrate\.LockTimeout, but it is outside internal/pgmigrate: `
	return err
}

func staleEntry(ctx context.Context, tx pgx.Tx, id string) error { // want `^lockwaits: internal/dispatch/api/exempt\.go staleEntry is in lockwaits\.Exemptions, but the rule finds no lock that waits there that its entry "for update" names`
	_, err := tx.Exec(ctx, `delete from messages where id = $1`, id) // allowed: no lock, so the entry above is stale
	return err
}

const generatedConstant = `create function generated_constant() returns void language plpgsql as $$ begin perform 1 from messages for key share; end $$;`

func generatedDefinition() string {
	return `create or replace function generated_definition() returns void language plpgsql as $body$ begin perform 1 from messages for key share; end $body$;`
}

func generatedBody() string {
	return `perform 1 from messages where id = $1 for key share;`
}

func generatedReplacement(source string) string {
	return strings.Replace(source, "-- probe", "perform 1 from messages where id = $1 for key share;", 1)
}

func generatedBuilder() string {
	var body strings.Builder
	fragment := "perform 1 from messages where id = $1 for key share;"
	body.WriteString(fragment)
	return body.String()
}

func executedGeneratedBody(ctx context.Context, tx pgx.Tx) string {
	body := "perform 1 from messages where id = $1 for key share;" // want `^lockwaits: .*executedGeneratedBody is in lockwaits\.Exemptions .*but its declaration executes SQL`
	func() { _, _ = tx.Exec(ctx, body) }()
	return body
}

func executedGeneratedDefinition(ctx context.Context, tx pgx.Tx) string {
	definition := "create function executed_generated() returns void language plpgsql as $body$ begin perform 1 from messages for key share; end $body$;" // want `^lockwaits: .*executedGeneratedDefinition is in lockwaits\.Exemptions .*but its declaration executes SQL`
	_, _ = tx.Exec(ctx, "select 1 from messages for key share")                                                                                           // want `^lockwaits: .*executedGeneratedDefinition is in lockwaits\.Exemptions .*but it contains a lock outside`
	return definition
}

func generatedRuntimeLock() string {
	return "select 1 from messages for key share" // want `^lockwaits: .*generatedRuntimeLock is in lockwaits\.Exemptions .*but it contains a lock outside`
}

func generatedDo() string {
	return "do $$ begin perform 1 from messages for key share; end $$;" // want `^lockwaits: .*generatedDo is in lockwaits\.Exemptions .*but it contains a lock outside`
}

func generatedTaggedDo() string {
	return "do $run$ begin perform 1 from messages for key share; end $run$;" // want `^lockwaits: .*generatedTaggedDo is in lockwaits\.Exemptions .*but it contains a lock outside`
}

func generatedQuotedDo() string {
	return "do 'begin perform 1 from messages for key share; end';" // want `^lockwaits: .*generatedQuotedDo is in lockwaits\.Exemptions .*but it contains a lock outside`
}

func generatedTrailingLock() string {
	return "create function generated_trailing() returns void language plpgsql as $$ begin perform 1 from messages for key share; end $$; select 1 from comments for key share;" // want `^lockwaits: .*generatedTrailingLock is in lockwaits\.Exemptions .*but it contains a lock outside`
}

func generatedCommentedTrailingLock() string {
	return "-- definition\ncreate function generated_commented() returns void language plpgsql as $body$ begin perform 1 from messages for key share; end $body$;\nselect 1 from comments for key share;" // want `^lockwaits: .*generatedCommentedTrailingLock is in lockwaits\.Exemptions .*but it contains a lock outside`
}

func generatedStale() string { // want `^lockwaits: .*generatedStale is in lockwaits\.Exemptions, but the rule finds no lock that waits there`
	return "select 1 from messages"
}

func generatedUnlistedLock(choose bool) string {
	if choose {
		return "perform 1 from messages for key share;"
	}
	return "select 1 from comments for key share" // want `^lockwaits: .*generatedUnlistedLock takes a lock that waits, outside the lock-wait helpers, and no entry of its location`
}

func generatedFormattedDefinition(table string) string {
	return fmt.Sprintf(`create or replace function public.%s_probe() returns trigger language plpgsql as $$ begin perform 1 from public.%s held where held.ctid = new.ctid for update; return null; end $$;`, table, table)
}

func generatedFormattedTrailingLock(table string) string {
	return fmt.Sprintf(`create or replace function public.%s_trailing() returns trigger language plpgsql as $$ begin perform 1 from public.%s held where held.ctid = new.ctid for update; return null; end $$; select 1 from messages for update;`, table, table) // want `^lockwaits: .*generatedFormattedTrailingLock is in lockwaits\.Exemptions .*but it contains a lock outside` `^lockwaits: .*generatedFormattedTrailingLock is in lockwaits\.Exemptions .*but it contains a lock outside`
}

func executedGeneratedFormat(ctx context.Context, tx pgx.Tx, table string) string {
	definition := fmt.Sprintf(`create or replace function public.%s_executed() returns trigger language plpgsql as $$ begin perform 1 from public.%s held where held.ctid = new.ctid for update; return null; end $$;`, table, table) // want `^lockwaits: .*executedGeneratedFormat is in lockwaits\.Exemptions .*but its declaration executes SQL` `^lockwaits: .*executedGeneratedFormat is in lockwaits\.Exemptions .*but its declaration executes SQL`
	_, _ = tx.Exec(ctx, "select 1")
	return definition
}
