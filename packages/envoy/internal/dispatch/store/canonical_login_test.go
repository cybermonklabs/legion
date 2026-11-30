package store_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestDispatchCanonicalLoginIsCanonicalLoginSQL holds dispatch_canonical_login, the one login fold
// of the row-security rules (migration 20261128165628), to the two folds the rules compare it
// with: graphcensus.CanonicalLoginSQL, by which graphstore's parties are named in SQL, and
// model.CanonicalLogin, by which access.Resolve names the viewer's person. Its body, read from
// pg_proc, is that SQL over its argument; it answers null for null; and it answers what
// model.CanonicalLogin answers for each login below: ASCII capitals, ASCII and Unicode white space
// (U+00A0, U+3000, U+0085, U+2028, U+2029) at either end, and non-ASCII letters, which Postgres's
// lower() and user_threads_login fold and model.CanonicalLogin keeps (U+212A KELVIN SIGN, Ö).
func TestDispatchCanonicalLoginIsCanonicalLoginSQL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := store.OpenMigratedForTest(t)
	var body string
	if err := database.Pool.QueryRow(ctx, `select prosrc from pg_proc
		where proname = 'dispatch_canonical_login' and pronamespace = 'public'::regnamespace`).Scan(&body); err != nil {
		t.Fatalf("read dispatch_canonical_login: %v", err)
	}
	if want := "select " + graphcensus.CanonicalLoginSQL("$1"); body != want {
		t.Errorf("dispatch_canonical_login's body is %q, want %q, graphcensus.CanonicalLoginSQL over its argument", body, want)
	}
	var null bool
	if err := database.Pool.QueryRow(ctx, `select public.dispatch_canonical_login(null) is null`).Scan(&null); err != nil || !null {
		t.Errorf("dispatch_canonical_login(null) is null: %t (%v), want true", null, err)
	}
	for _, login := range []string{
		"Alice@Example.com",
		" bob@x ",
		"\u00a0Carol@x\u3000",
		"\u3000dave@x\u00a0",
		"\t\n\v\f\r\u0085Eve@X\u2028\u2029",
		"\u212Aate@x",
		"\u00d6laf@x",
		"",
		" \u00a0 ",
	} {
		var folded string
		if err := database.Pool.QueryRow(ctx, `select public.dispatch_canonical_login($1)`, login).Scan(&folded); err != nil {
			t.Fatalf("dispatch_canonical_login(%q): %v", login, err)
		}
		if want := model.CanonicalLogin(login); folded != want {
			t.Errorf("dispatch_canonical_login(%q) = %q, want %q, the login model.CanonicalLogin reads", login, folded, want)
		}
	}
}
