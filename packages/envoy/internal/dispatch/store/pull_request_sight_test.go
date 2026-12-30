package store

import "testing"

type wrappedQueryer struct{ Queryer }

func TestAWrappedReaderIsARequestUnderEachRoleOfARequest(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, test := range []struct {
		role    string
		request bool
	}{{RequestRole, true}, {OpenRole, true}, {"none", false}} {
		t.Run(test.role, func(t *testing.T) {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(t.Context()) }()
			if _, err := tx.Exec(t.Context(), `select set_config('role', $1, true)`, test.role); err != nil {
				t.Fatal(err)
			}
			if request, err := asRequest(t.Context(), wrappedQueryer{tx}); err != nil || request != test.request {
				t.Errorf("as %s the reader is a request = %t, %v, want %t", test.role, request, err, test.request)
			}
		})
	}
}
