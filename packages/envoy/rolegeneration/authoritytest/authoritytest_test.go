package authoritytest_test

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"

	"cloud.google.com/go/storage"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/rolegeneration"
	"github.com/sjawhar/envoy/rolegeneration/authoritytest"
	"github.com/sjawhar/envoy/rolegeneration/rolegenerationtest"
)

const (
	fakeBucket = "role-generation-test"
	fakeName   = "roles/generation.json"
)

func TestTheSuiteOnTheCloudStorageFake(t *testing.T) {
	authoritytest.Run(t, func(t *testing.T) authoritytest.Store {
		server := rolegenerationtest.NewServer(t)
		return authoritytest.Store{
			Backend: rolegeneration.New(server.Client(t), fakeBucket, fakeName),
			Reopen: func(t testing.TB) rolegeneration.Backend {
				return rolegeneration.New(server.Client(t), fakeBucket, fakeName)
			},
			Delete: func(testing.TB) { server.Delete(fakeBucket, fakeName) },
		}
	})
}

// TestTheSuiteOnPostgres runs each case in a schema of its own on the server that LEGION_TEST_PG_DSN names, whose
// tables the test's user makes, as the provisioning job's user does.
func TestTheSuiteOnPostgres(t *testing.T) {
	dsn := postgresDSN(t)
	authoritytest.Run(t, func(t *testing.T) authoritytest.Store {
		admin, inSchema, schema := madeSchema(t, dsn)
		backend := rolegeneration.NewPostgres(pool(t, inSchema))
		if err := backend.MakeStore(t.Context()); err != nil {
			t.Fatalf("MakeStore: %v", err)
		}
		return authoritytest.Store{
			Backend: backend,
			Reopen: func(t testing.TB) rolegeneration.Backend {
				return rolegeneration.NewPostgres(pool(t, inSchema))
			},
			Delete: func(t testing.TB) {
				if _, err := admin.Exec(t.Context(), "DELETE FROM "+pgx.Identifier{schema, "role_generation_current"}.Sanitize()); err != nil {
					t.Fatalf("delete the current version: %v", err)
				}
			},
		}
	})
}

// TestTheWriterRoleAdvancesAndChangesNoVersion signs in as a user whose only grant is rolegeneration.WriterRole, as
// the role service's user does: it advances the generation, and cannot make a table, create the copy, or update or
// delete a version.
func TestTheWriterRoleAdvancesAndChangesNoVersion(t *testing.T) {
	dsn := postgresDSN(t)
	admin, inSchema, schema := madeSchema(t, dsn)
	ctx := t.Context()
	owner := rolegeneration.NewAuthority(rolegeneration.NewPostgres(pool(t, inSchema)))
	if err := owner.MakeStore(ctx); err != nil {
		t.Fatalf("MakeStore: %v", err)
	}
	if again := owner.MakeStore(ctx); again != nil {
		t.Fatalf("MakeStore again over the made tables: %v", again)
	}
	if _, err := owner.CreateAt(ctx, "bootstrap", 1); err != nil {
		t.Fatalf("CreateAt as the tables' owner: %v", err)
	}

	user := "rolegeneration_writer_" + strings.ToLower(rand.Text())
	password := rand.Text()
	quoted := pgx.Identifier{user}.Sanitize()
	for _, statement := range []string{
		"CREATE ROLE " + quoted + " LOGIN PASSWORD '" + password + "'",
		"GRANT " + rolegeneration.WriterRole + " TO " + quoted,
		"GRANT USAGE ON SCHEMA " + pgx.Identifier{schema}.Sanitize() + " TO " + quoted,
	} {
		if _, err := admin.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", strings.Replace(statement, password, "<password>", 1), err)
		}
	}
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP ROLE "+quoted) })
	u, err := url.Parse(inSchema)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(user, password)
	writerPool := pool(t, u.String())
	writer := rolegeneration.NewAuthority(rolegeneration.NewPostgres(writerPool))

	if got, err := writer.Advance(ctx, "recovery"); err != nil || got != 2 {
		t.Fatalf("Advance as the writer = %d, %v; want 2", got, err)
	}
	if err := writer.MakeStore(ctx); err != nil {
		t.Fatalf("MakeStore as the writer over made tables changes nothing, so it must not fail: %v", err)
	}
	for _, statement := range []string{
		"UPDATE role_generation_versions SET body = body",
		"DELETE FROM role_generation_versions",
		"DELETE FROM role_generation_current",
		"INSERT INTO role_generation_current (one, token) VALUES (true, gen_random_uuid()) ON CONFLICT DO NOTHING",
		"CREATE TABLE role_generation_more (one int)",
	} {
		if _, err := writerPool.Exec(ctx, statement); err == nil {
			t.Errorf("the writer ran %q, want a refusal", statement)
		}
	}
	if _, err := admin.Exec(ctx, "UPDATE "+pgx.Identifier{schema, "role_generation_versions"}.Sanitize()+" SET body = body"); err == nil {
		t.Error("the tables' owner updated a version, want the append-only trigger's refusal")
	}
	if got, err := writer.Read(ctx); err != nil || got.Body.Generation != 2 {
		t.Errorf("Read as the writer after the refusals = %+v, %v; want generation 2", got.Body, err)
	}
}

func postgresDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("needs LEGION_TEST_PG_DSN, a Postgres server on which the test may make schemas and roles")
	}
	admin := pool(t, dsn)
	_, err := admin.Exec(t.Context(), `DO $$
BEGIN
	CREATE ROLE `+rolegeneration.WriterRole+` NOLOGIN;
EXCEPTION WHEN duplicate_object OR unique_violation THEN
	NULL;
END
$$`)
	if err != nil {
		t.Fatalf("make the role %s: %v", rolegeneration.WriterRole, err)
	}
	return dsn
}

func madeSchema(t *testing.T, dsn string) (admin *pgxpool.Pool, inSchema, schema string) {
	t.Helper()
	schema = "rolegeneration_" + strings.ToLower(rand.Text())
	admin = pool(t, dsn)
	if _, err := admin.Exec(t.Context(), "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatalf("make schema %s: %v", schema, err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
	})
	return admin, withSearchPath(t, dsn, schema), schema
}

// TestTheSuiteOnCloudStorage runs each case on a new object under the gs://<bucket>/<prefix> that
// ROLEGENERATION_TEST_OBJECTS names, with Application Default Credentials, as the builds Job runs it.
func TestTheSuiteOnCloudStorage(t *testing.T) {
	prefix := os.Getenv("ROLEGENERATION_TEST_OBJECTS")
	if prefix == "" {
		t.Skip("needs ROLEGENERATION_TEST_OBJECTS, a gs://<bucket>/<prefix> that the builds Job's credentials write")
	}
	bucket, under, err := rolegeneration.ParseURI(strings.TrimSuffix(prefix, "/") + "/x")
	if err != nil {
		t.Fatalf("ROLEGENERATION_TEST_OBJECTS: %v", err)
	}
	under = strings.TrimSuffix(under, "x")
	client := gcsClient(t)
	authoritytest.Run(t, func(t *testing.T) authoritytest.Store {
		name := under + strings.ReplaceAll(t.Name(), "/", "-") + "-" + strings.ToLower(rand.Text())
		t.Cleanup(func() { _ = client.Bucket(bucket).Object(name).Delete(context.Background()) })
		return authoritytest.Store{
			Backend: rolegeneration.New(client, bucket, name),
			Reopen: func(t testing.TB) rolegeneration.Backend {
				return rolegeneration.New(gcsClient(t), bucket, name)
			},
			Delete: func(t testing.TB) {
				if err := client.Bucket(bucket).Object(name).Delete(t.Context()); err != nil && !errors.Is(err, storage.ErrObjectNotExist) {
					t.Fatalf("delete gs://%s/%s: %v", bucket, name, err)
				}
			},
		}
	})
}

func pool(t testing.TB, dsn string) *pgxpool.Pool {
	t.Helper()
	p, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatalf("open Postgres: %v", err)
	}
	t.Cleanup(p.Close)
	return p
}

func withSearchPath(t testing.TB, dsn, schema string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("LEGION_TEST_PG_DSN is no URL: %v", err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}

func gcsClient(t testing.TB) *storage.Client {
	t.Helper()
	client, err := storage.NewClient(context.Background(), storage.WithJSONReads())
	if err != nil {
		t.Fatalf("a Cloud Storage client: %v", fmt.Errorf("with Application Default Credentials: %w", err))
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}
