package store

import (
	"errors"
	"testing"
)

func TestTransactionControlCheckReadsEveryStatementHead(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"BEGIN", "START /* mode */\nTRANSACTION", "COMMIT", "END", "ABORT", "ROLLBACK", "SAVEPOINT s", "RELEASE s", "ROLLBACK TO s", "PREPARE TRANSACTION 'x'", "COMMIT PREPARED 'x'", "ROLLBACK PREPARED 'x'"} {
		for _, sql := range []string{command, "select 'commit'; /* next */\n" + command + "; select 2"} {
			var refusal *TransactionControlError
			if err := CheckTransactionControl(sql); !errors.As(err, &refusal) {
				t.Errorf("%q: got %v, want TransactionControlError", sql, err)
			}
		}
	}
	for _, sql := range []string{
		"select 'commit', 'rollback'",
		"/* begin */ select 1 -- commit\n",
		"select $body$ begin; rollback; end $body$",
		"select case when true then 1 else 2 end",
		"prepare ordinary_statement as select 1",
		"create function f() returns void language sql as $body$ select 'commit'; $body$",
		"set local statement_timeout = 0",
		"create table ordinary_write (id int)",
	} {
		if err := CheckTransactionControl(sql); err != nil {
			t.Errorf("non-control %q: %v", sql, err)
		}
	}
}
