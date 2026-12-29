package store

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
)

func TestTheStorePrintsNoPartOfTheDatabasePassword(t *testing.T) {
	t.Parallel()
	at := "@"
	const refused = "DATABASE_URL cannot be read: it holds an \"@\" after its user name and password"
	rows := map[string]struct{ dsn, want string }{
		"an @ in the password": {
			"postgres://dispatch:madeuphead" + at + "zqtail0123" + at + "db.invalid:5432/dispatch", refused,
		},
		"a / in the password": {
			"postgres://dispatch:48213579/zqtail0123" + at + "db.invalid:5432/dispatch", refused,
		},
		"a keyword DSN pgx cannot parse": {
			"host=db.invalid user=dispatch password = zqtail0123 dbname=dispatch sslmode=requir",
			"connect to Postgres: DATABASE_URL cannot be parsed as a Postgres DSN",
		},
		"a password that is not valid UTF-8": {
			"postgres://dispatch:madeuphead%FFzqtail0123" + at + testport.Refused(t) + "/dispatch",
			"the password of this connection is not valid UTF-8",
		},
		"a database nothing answers for": {
			"postgres://dispatch:zqtail0123" + at + testport.Refused(t) + "/dispatch",
			"connect to Postgres at 127.0.0.1:",
		},
	}
	for opener, open := range map[string]func(context.Context, string) error{
		"Open": func(ctx context.Context, dsn string) error {
			st, err := Open(ctx, dsn)
			if err == nil {
				st.Pool.Close()
			}
			return err
		},
		"Connect": func(ctx context.Context, dsn string) error {
			conn, err := Connect(ctx, dsn, "a planted password")
			if err == nil {
				_ = conn.Close(ctx)
			}
			return err
		},
		"CheckVersions": func(ctx context.Context, dsn string) error {
			_, err := CheckVersions(ctx, dsn)
			return err
		},
	} {
		for name, row := range rows {
			t.Run(opener+"/"+name, func(t *testing.T) {
				err := open(t.Context(), row.dsn)
				if err == nil {
					t.Fatalf("%s opened %q, want a refusal", opener, name)
				}
				if !strings.Contains(err.Error(), row.want) {
					t.Errorf("%s = %v, want it to name %q", opener, err, row.want)
				}
				for _, part := range []string{"madeuphead", "zqtail0123", "48213579"} {
					if strings.Contains(err.Error(), part) {
						t.Errorf("%s = %v, which holds %q of the password", opener, err, part)
					}
				}
			})
		}
	}
}
