package apirefusal_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/ciphercontrol"
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

type loop struct{ next error }

func (e *loop) Error() string { return "loop" }
func (e *loop) Unwrap() error { return e.next }

type sliceError struct{ parts []string }

func (e sliceError) Error() string { return strings.Join(e.parts, ",") }
func (e sliceError) Unwrap() error { return io.ErrUnexpectedEOF }

type ownFields struct {
	text  string
	pairs []any
	next  error
}

func (e *ownFields) Error() string           { return e.text }
func (e *ownFields) Unwrap() error           { return e.next }
func (e *ownFields) RefusalLogFields() []any { return e.pairs }

func fieldsOf(t *testing.T, fields []any) map[string]any {
	t.Helper()
	if len(fields)%2 != 0 {
		t.Fatalf("LogFields gave %d values, which are not pairs", len(fields))
	}
	byKey := make(map[string]any)
	for i := 0; i < len(fields); i += 2 {
		key, ok := fields[i].(string)
		if !ok {
			t.Fatalf("LogFields' value %d is %T, not a key", i, fields[i])
		}
		if _, repeated := byKey[key]; repeated {
			t.Errorf("LogFields gave %s twice", key)
		}
		byKey[key] = fields[i+1]
	}
	return byKey
}

func TestARefusalsLogFieldsHoldNoErrorText(t *testing.T) {
	t.Parallel()
	const canary = "sk-canary-7f3a9c-an-upstream-secret"
	pgError := &pgconn.PgError{
		Severity: "ERROR", Code: pgerrcode.UniqueViolation, Message: canary, Detail: canary, Hint: canary, Where: canary,
		SchemaName: canary, ColumnName: canary, DataTypeName: canary, InternalQuery: canary,
		ConstraintName: "issues_key_key", TableName: "issues",
	}
	statusError := &githubapp.StatusError{Status: http.StatusBadGateway, Body: canary}
	rateLimit := &githubapp.RateLimitError{Status: http.StatusTooManyRequests, Wait: 90 * time.Second, Body: canary, Scope: "search", Held: true}
	brokerError := &ciphercontrol.RefusedError{Status: http.StatusForbidden, Refusal: cipherwire.Refusal{Code: "PROOF_INVALID"}, Body: json.RawMessage(`{"error":"` + canary + `"}`), RetryAfter: "30"}
	selfWrapping := &loop{}
	selfWrapping.next = selfWrapping
	first, second := &loop{}, &loop{}
	first.next, second.next = second, first
	deep := errors.New(canary)
	for range 100 {
		deep = fmt.Errorf("wrap %s: %w", canary, deep)
	}
	deepCanceled := error(context.Canceled)
	for range 100 {
		deepCanceled = fmt.Errorf("wrap: %w", deepCanceled)
	}

	for _, row := range []struct {
		kind  string
		err   error
		check func(t *testing.T, fields map[string]any)
	}{
		{"a Postgres error", fmt.Errorf("insert: %w", pgError), func(t *testing.T, fields map[string]any) {
			if want := []string{"*fmt.wrapError", "*pgconn.PgError"}; !slices.Equal(fields["error_types"].([]string), want) {
				t.Errorf("error_types = %v, want %v", fields["error_types"], want)
			}
			if fields["pg_code"] != pgerrcode.UniqueViolation || fields["pg_constraint"] != "issues_key_key" || fields["pg_table"] != "issues" {
				t.Errorf("fields = %v, want the SQLSTATE, the constraint and the table", fields)
			}
		}},
		{"a Postgres error that names no constraint or table", &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: canary}, func(t *testing.T, fields map[string]any) {
			if fields["pg_code"] != pgerrcode.QueryCanceled {
				t.Errorf("fields = %v, want the SQLSTATE", fields)
			}
			if _, ok := fields["pg_constraint"]; ok {
				t.Errorf("fields = %v, want no constraint", fields)
			}
			if _, ok := fields["pg_table"]; ok {
				t.Errorf("fields = %v, want no table", fields)
			}
		}},
		{"a GitHub status error", fmt.Errorf("mint: %w", statusError), func(t *testing.T, fields map[string]any) {
			if want := []string{"*fmt.wrapError", "*githubapp.StatusError"}; !slices.Equal(fields["error_types"].([]string), want) {
				t.Errorf("error_types = %v, want %v", fields["error_types"], want)
			}
			if fields["upstream_status"] != http.StatusBadGateway {
				t.Errorf("fields = %v, want upstream_status 502", fields)
			}
		}},
		{"a GitHub rate limit", rateLimit, func(t *testing.T, fields map[string]any) {
			if fields["upstream_status"] != http.StatusTooManyRequests || fields["rate_limit_wait_ms"] != int64(90000) || fields["rate_limit_scope"] != "search" || fields["rate_limit_held"] != true {
				t.Errorf("fields = %v, want the status, the wait in milliseconds, the scope and held", fields)
			}
		}},
		{"a broker error", fmt.Errorf("relay: %w", brokerError), func(t *testing.T, fields map[string]any) {
			if fields["upstream_status"] != http.StatusForbidden || fields["upstream_code"] != "PROOF_INVALID" {
				t.Errorf("fields = %v, want the status and the code", fields)
			}
		}},
		{"an error of its own type that gives its fields, outside one that gives the same key", &ownFields{
			text: canary, pairs: []any{"upstream_status", http.StatusTeapot, "own_reason", "quota"}, next: fmt.Errorf("mint: %w", statusError),
		}, func(t *testing.T, fields map[string]any) {
			if fields["upstream_status"] != http.StatusTeapot || fields["own_reason"] != "quota" {
				t.Errorf("fields = %v, want the outer error's own fields, its status over the GitHub error's", fields)
			}
		}},
		{"a join of errors", errors.Join(fmt.Errorf("a: %w", brokerError), fmt.Errorf("b: %w", context.DeadlineExceeded)), func(t *testing.T, fields map[string]any) {
			types := fields["error_types"].([]string)
			for _, want := range []string{"*ciphercontrol.RefusedError", "context.deadlineExceededError"} {
				if !slices.Contains(types, want) {
					t.Errorf("error_types = %v, want %s among them", types, want)
				}
			}
			if types[0] != "*errors.joinError" {
				t.Errorf("error_types = %v, want the join first", types)
			}
			if fields["upstream_code"] != "PROOF_INVALID" {
				t.Errorf("fields = %v, want the broker's code beside the deadline", fields)
			}
			if !slices.Equal(fields["sentinels"].([]string), []string{"context.DeadlineExceeded"}) {
				t.Errorf("sentinels = %v, want the deadline", fields["sentinels"])
			}
		}},
		{"a sign-in issuer's refusal", fmt.Errorf("exchange: %w", &oauth2.RetrieveError{ErrorCode: "invalid_client", ErrorDescription: "the client is not registered"}), func(t *testing.T, fields map[string]any) {
			for key := range fields {
				if key != "error_types" && key != "site" {
					t.Errorf("the fields hold %s=%v, want the error's types and the site alone", key, fields[key])
				}
			}
		}},
		{"a cancelled context", fmt.Errorf("read: %w", context.Canceled), func(t *testing.T, fields map[string]any) {
			if !slices.Equal(fields["sentinels"].([]string), []string{"context.Canceled"}) {
				t.Errorf("sentinels = %v, want the cancel", fields["sentinels"])
			}
		}},
		{"a cancel and a deadline", errors.Join(context.Canceled, context.DeadlineExceeded), func(t *testing.T, fields map[string]any) {
			if !slices.Equal(fields["sentinels"].([]string), []string{"context.Canceled", "context.DeadlineExceeded"}) {
				t.Errorf("sentinels = %v, want both", fields["sentinels"])
			}
		}},
		{"an error of a kind it does not know", errors.New(canary), func(t *testing.T, fields map[string]any) {
			if want := []string{"*errors.errorString"}; !slices.Equal(fields["error_types"].([]string), want) {
				t.Errorf("error_types = %v, want %v", fields["error_types"], want)
			}
			if _, ok := fields["sentinels"]; ok {
				t.Errorf("fields = %v, want no sentinels", fields)
			}
			if len(fields) != 2 {
				t.Errorf("fields = %v, want the types and the site alone", fields)
			}
		}},
		{"an error that wraps itself", selfWrapping, func(t *testing.T, fields map[string]any) {
			if want := []string{"*apirefusal_test.loop"}; !slices.Equal(fields["error_types"].([]string), want) {
				t.Errorf("error_types = %v, want %v", fields["error_types"], want)
			}
		}},
		{"two errors that wrap each other", first, func(t *testing.T, fields map[string]any) {
			if want := []string{"*apirefusal_test.loop", "*apirefusal_test.loop"}; !slices.Equal(fields["error_types"].([]string), want) {
				t.Errorf("error_types = %v, want %v", fields["error_types"], want)
			}
		}},
		{"an error that cannot be compared", sliceError{parts: []string{canary}}, func(t *testing.T, fields map[string]any) {
			if want := []string{"apirefusal_test.sliceError", "*errors.errorString"}; !slices.Equal(fields["error_types"].([]string), want) {
				t.Errorf("error_types = %v, want %v", fields["error_types"], want)
			}
		}},
		{"a chain a hundred errors deep", deep, func(t *testing.T, fields map[string]any) {
			if n := len(fields["error_types"].([]string)); n == 0 || n >= 100 {
				t.Errorf("error_types holds %d types, want a bounded chain", n)
			}
		}},
		{"a cancel a hundred errors deep", deepCanceled, func(t *testing.T, fields map[string]any) {
			if !slices.Equal(fields["sentinels"].([]string), []string{"context.Canceled"}) {
				t.Errorf("sentinels = %v, want the cancel at the end of the chain", fields["sentinels"])
			}
		}},
		{"a pointer to no error", (*pgconn.PgError)(nil), func(t *testing.T, fields map[string]any) {
			if _, ok := fields["pg_code"]; ok {
				t.Errorf("fields = %v, want no SQLSTATE", fields)
			}
		}},
	} {
		t.Run(row.kind, func(t *testing.T) {
			t.Parallel()
			_, file, line, _ := runtime.Caller(0)
			fields := apirefusal.LogFields(row.err)
			byKey := fieldsOf(t, fields)
			if site, want := byKey["site"], fmt.Sprintf("%s:%d", file, line+1); site != want {
				t.Errorf("site = %v, want this test's line that calls LogFields, %q", site, want)
			}
			row.check(t, byKey)
			for _, shown := range []string{fmt.Sprint(fields...), fmt.Sprintf("%v", fields), fmt.Sprintf("%+v", fields), fmt.Sprintf("%#v", fields)} {
				if strings.Contains(shown, canary) {
					t.Errorf("the fields %q hold error text", shown)
				}
			}
		})
	}

	t.Run("no error has no types", func(t *testing.T) {
		t.Parallel()
		byKey := fieldsOf(t, apirefusal.LogFields(nil))
		if _, ok := byKey["error_types"]; ok || len(byKey) != 1 {
			t.Errorf("fields = %v, want the site alone", byKey)
		}
	})
}
