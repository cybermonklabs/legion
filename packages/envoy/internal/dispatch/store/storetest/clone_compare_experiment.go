package storetest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

var restCloneExperiment = func() bool {
	switch strings.TrimLeft(os.Getenv("TEST_TARGET"), "@") {
	case "//packages/envoy/internal/dispatch/api/tests/rest:rest_test",
		"//packages/envoy/internal/dispatch/api/tests/rest:rest_test_shard_2":
		return true
	default:
		return false
	}
}()

var restCloneAudit = restCloneExperiment && os.Getenv("DISPATCH_TEST_REST_CLONE_AUDIT") == "1"

const restClonePlantCase = "TestABlockIDPrefixIsMatchedWithinTheDocumentItsRouteNames"

// No case uses the reference database. Its fingerprint is shared so the audit does not
// need to keep a connection or database open on the actual template used by CREATE DATABASE.
var restCloneReferences sync.Map

type restCloneFingerprint struct {
	dump             [sha256.Size]byte
	jit              string
	statementTimeout string
}

func checkRESTClone(t testing.TB, name, template string) {
	ref, _ := restCloneReferences.LoadOrStore(template, sync.OnceValues(func() (restCloneFingerprint, error) {
		return referenceRESTClone(t, template)
	}))
	want, err := ref.(func() (restCloneFingerprint, error))()
	if err != nil {
		t.Fatalf("prepare FILE_COPY clone reference for %s: %v", template, err)
	}
	if t.Name() == restClonePlantCase {
		conn, err := pgx.Connect(t.Context(), databaseURL(shared.server, name))
		if err != nil {
			t.Fatalf("connect to the plant's private clone: %v", err)
		}
		inserted, err := conn.Exec(t.Context(), `insert into public.people (email) values ('leftover@example.test')`)
		closeErr := conn.Close(t.Context())
		if err != nil || closeErr != nil || inserted.RowsAffected() != 1 {
			t.Fatalf("plant one leftover person: inserted %d rows, exec error %v, close error %v", inserted.RowsAffected(), err, closeErr)
		}
		t.Log("storetest: planted exactly one leftover people row")
	}
	got, err := fingerprintRESTClone(t.Context(), name)
	if err != nil {
		t.Fatalf("read WAL_LOG clone %s: %v", name, err)
	}
	if got != want {
		t.Fatalf("initial clone state differs for %s from %s: WAL_LOG %x (%s, %s), FILE_COPY %x (%s, %s)",
			name, template, got.dump, got.jit, got.statementTimeout, want.dump, want.jit, want.statementTimeout)
	}
	t.Logf("storetest: clone equivalence checked name=%s from=%s sha256=%x", name, template, got.dump)
}

func referenceRESTClone(t testing.TB, template string) (restCloneFingerprint, error) {
	end, bounded := testdb.ConnectEnd(t)
	name := newPrivateDatabaseName(t, testDatabasePrefix)
	if err := adminExecUntil(end, bounded, cloneStatement(name, template)); err != nil {
		return restCloneFingerprint{}, err
	}
	defer dropDatabase(name)
	if err := productionSettings(name, "the reference clone "+name, func(statement string) error {
		return adminExecUntil(end, bounded, statement)
	}); err != nil {
		return restCloneFingerprint{}, err
	}
	return fingerprintRESTClone(t.Context(), name)
}

func fingerprintRESTClone(ctx context.Context, name string) (restCloneFingerprint, error) {
	var result restCloneFingerprint
	dsn := databaseURL(shared.server, name)
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return result, fmt.Errorf("connect to the clone for its state: %w", err)
	}
	err = conn.QueryRow(ctx, "select current_setting('jit'), current_setting('statement_timeout')").Scan(&result.jit, &result.statementTimeout)
	var generated [sha256.Size]byte
	if err == nil {
		generated, err = fingerprintStoredGeneratedRows(ctx, conn)
	}
	closeErr := conn.Close(ctx)
	if err != nil {
		return result, fmt.Errorf("read the clone's settings or stored generated values: %w", err)
	}
	if closeErr != nil {
		return result, fmt.Errorf("close the clone's audit connection: %w", closeErr)
	}

	parsed, err := url.Parse(dsn)
	if err != nil {
		return result, fmt.Errorf("invalid clone connection URL")
	}
	password, _ := parsed.User.Password()
	parsed.User = url.User(parsed.User.Username())
	// Keep the restrict markers stable between dumps. The audit never executes or restores a dump.
	dump := exec.CommandContext(ctx, "pg_dump", "--no-password", "--restrict-key=dispatchtest", "--dbname="+parsed.String())
	dump.Env = append(dump.Environ(), "LC_ALL=C", "PGPASSWORD="+password)
	data, err := dump.Output()
	if err != nil {
		return result, fmt.Errorf("dump the clone: %w", err)
	}
	if !bytes.Contains(data, []byte("-- PostgreSQL database dump complete")) {
		return result, fmt.Errorf("pg_dump did not emit a complete logical database dump")
	}
	result.dump = sha256.Sum256(append(data, generated[:]...))
	return result, nil
}

// pg_dump omits generated columns from COPY, including values stored in table rows.
// Read those rows in full so a stored value remains associated with the row it belongs to.
func fingerprintStoredGeneratedRows(ctx context.Context, conn *pgx.Conn) ([sha256.Size]byte, error) {
	var result [sha256.Size]byte
	if _, err := conn.Exec(ctx, "set row_security = off"); err != nil {
		return result, err
	}
	rows, err := conn.Query(ctx, `
		select format('%I.%I', n.nspname, c.relname)
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind = 'r' and n.nspname <> 'information_schema' and n.nspname !~ '^pg_'
		  and exists (
			select 1 from pg_attribute a
			where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped and a.attgenerated = 's'
		  )
		order by n.nspname collate "C", c.relname collate "C"
	`)
	if err != nil {
		return result, err
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return result, err
	}
	digest := sha256.New()
	for _, table := range tables {
		rows, err := conn.Query(ctx, `select row(r.*)::text from only `+table+` r order by row(r.*)::text collate "C"`)
		if err != nil {
			return result, fmt.Errorf("read complete rows of %s: %w", table, err)
		}
		values, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return result, fmt.Errorf("read complete rows of %s: %w", table, err)
		}
		fmt.Fprintf(digest, "%q %d\n", table, len(values))
		for _, value := range values {
			fmt.Fprintf(digest, "%q\n", value)
		}
	}
	return [sha256.Size]byte(digest.Sum(nil)), nil
}
