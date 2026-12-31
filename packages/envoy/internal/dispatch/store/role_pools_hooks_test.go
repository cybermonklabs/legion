//go:build testhooks

package store

import (
	"context"
	"net/url"
	"testing"

	"github.com/google/uuid"
)

func TestTheTestHooksListenerNamesItsConnection(t *testing.T) {
	dsn, err := url.Parse(testDatabaseURL(t))
	if err != nil {
		t.Fatal("the test database URL does not parse")
	}
	t.Setenv("PGAPPNAME", "")
	identity := uuid.New()
	for _, row := range []struct {
		name, base string
		identity   uuid.UUID
		want       string
	}{
		{"bare", "", uuid.Nil, "dispatch-test-hooks"},
		{"prefixed", "x", uuid.Nil, "x/dispatch-test-hooks"},
		{"of a named process", "x", identity, "x/dispatch-test-hooks " + identity.String()},
	} {
		t.Run(row.name, func(t *testing.T) {
			q := dsn.Query()
			q.Del("application_name")
			if row.base != "" {
				q.Set("application_name", row.base)
			}
			configured := *dsn
			configured.RawQuery = q.Encode()
			conn, err := openRolePoolStore(t, configured.String(), WithIdentity(row.identity)).Pool.TestHooksListener(t.Context())
			if err != nil {
				t.Fatalf("TestHooksListener: %v", err)
			}
			t.Cleanup(func() { _ = conn.Close(context.Background()) })
			checkSessionApplicationName(t, row.want, conn.QueryRow)
		})
	}
}
