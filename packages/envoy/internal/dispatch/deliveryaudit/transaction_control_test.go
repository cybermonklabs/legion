package deliveryaudit_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryaudit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAuditTransactionControlsCannotEscapeReadOnly(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	for _, command := range []string{"COMMIT", "END", "ABORT", "ROLLBACK", "BEGIN", "START /* boundary */ TRANSACTION", "PREPARE TRANSACTION 'audit'", "SAVEPOINT audit", "RELEASE audit", "ROLLBACK TO audit", "COMMIT PREPARED 'audit'", "ROLLBACK PREPARED 'audit'", "select 1; /* boundary */ cOmMiT"} {
		t.Run(command, func(t *testing.T) {
			var out bytes.Buffer
			err := deliveryaudit.Run(ctx, database.Pool.Config().ConnString(), "select 'kept' as earlier;\n"+command+";\ncreate table delivery_audit_escaped (id int);\n", nil, &out)
			var refusal *store.TransactionControlError
			if !errors.As(err, &refusal) {
				t.Fatalf("control %q: got %v, want TransactionControlError", command, err)
			}
			if !strings.Contains(err.Error(), "statement 2 of 3") {
				t.Errorf("lost statement position: %v", err)
			}
			if out.String() != "earlier\nkept\n" {
				t.Errorf("earlier CSV = %q", out.String())
			}
			var absent bool
			if err := database.Pool.QueryRow(ctx, `select to_regclass('delivery_audit_escaped') is null`).Scan(&absent); err != nil {
				t.Fatal(err)
			}
			if !absent {
				t.Error("a statement after the refused control created its table")
			}
		})
	}
}

func TestAuditRejectsModesAndUnreadSQLAfterEarlierCSV(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	for _, sql := range []string{
		"set transaction read write",
		"set local transaction_read_only = off",
		`SET SESSION "TRANSACTION_READ_ONLY" TO OFF`,
		"set session characteristics as transaction read write",
		"set default_transaction_read_only = off",
		`select U&"escaped"`,
		"select (1",
		"select 'unterminated",
	} {
		t.Run(sql, func(t *testing.T) {
			var out bytes.Buffer
			err := deliveryaudit.Run(ctx, database.Pool.Config().ConnString(), "select 'kept' as earlier;\n"+sql+";\n", nil, &out)
			if err == nil || !strings.Contains(err.Error(), "delivery audit:") || !strings.Contains(err.Error(), "statement 2 of 2") {
				t.Fatalf("got %v, want audit-specific per-statement refusal", err)
			}
			if out.String() != "earlier\nkept\n" {
				t.Errorf("earlier CSV = %q", out.String())
			}
		})
	}
}
