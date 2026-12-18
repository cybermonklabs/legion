package api // want `^lockwaits: internal/dispatch/api/gone\.go goneFunction is in lockwaits\.Exemptions, but the rule finds no lock that waits there that its entry "for update" names: drop the entry, or name the statement the lock moved to$`

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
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

// writeFromLockedRows writes from the rows it locks, in one statement.
func writeFromLockedRows(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `insert into archived (id) select id from messages where id = $1 for update`, id) // allowed: a row lock in the select an insert writes from
	return err
}

// tieUnderItsStatement embeds a registry take in the one statement that writes from it.
func tieUnderItsStatement(ctx context.Context, tx pgx.Tx, key string) error {
	take := advisorystore.OwnerWrite(key)
	lock, args := take.Fragment()
	return take.Embed(`with locked as (`+lock+`), written as (insert into ties (id) select 1 from locked returning 1) select count(*) from written`, args...).Exec(ctx, tx) // allowed: a lock inside a larger statement
}

// countUnderItsBound embeds a registry take behind the statement_timeout its statement list sets.
func countUnderItsBound(ctx context.Context, tx pgx.Tx, key string) error {
	take := advisorystore.OwnerWrite(key)
	lock, args := take.Fragment()
	return take.Embed(store.StatementTimeoutSetting(5000)+"; "+lock, args...).Exec(ctx, tx) // allowed: a lock behind the statement_timeout its own statement list sets
}

// embeddedWithNoBound embeds a registry take with no statement_timeout ahead of it.
func embeddedWithNoBound(ctx context.Context, tx pgx.Tx, key string) error {
	take := advisorystore.OwnerWrite(key)
	lock, args := take.Fragment()
	return take.Embed("select 2; "+lock, args...).Exec(ctx, tx) // want `^lockwaits: internal/dispatch/api/exempt\.go embeddedWithNoBound is in lockwaits\.Exemptions as a lock behind the statement_timeout its own statement list sets, but its statement does not set its statement_timeout ahead of its lock: select 2;$`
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
	_, err := tx.Exec(ctx, `select body from messages for update`) // want `^lockwaits: internal/dispatch/api/exempt\.go notWith is in lockwaits\.Exemptions as a lock inside a larger statement, ahead of the write or the read it guards, but it is not a with ahead of a write or a read, nor an insert or a delete from rows it locks: `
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
