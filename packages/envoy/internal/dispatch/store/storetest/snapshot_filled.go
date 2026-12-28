package storetest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testservicetiming"
)

// bazelFilledEnv, where it is 1, says the server was restored from an archive that a Bazel action
// made after it filled each Snapshot Filled's template on it (BuildSnapshotFilled), so the server
// holds those templates: makeFilled finds each one (findSnapshotFilled) and fills none.
// bazel/go/services.bzl gives it to the services of such servers, beside DISPATCH_TEST_BAZEL_TEMPLATE.
const bazelFilledEnv = "DISPATCH_TEST_BAZEL_FILLED"

// snapshotPrefix begins the name of each Snapshot Filled's template. No sweep of this package
// selects it: the sweeps take dispatch_test_run_, dispatch_template_run_ and Open's scheme's
// dispatch_shared_v1_ alone.
const snapshotPrefix = "dispatch_snapshot_"

// snapshotTemplate is the name and the digest of key's Snapshot template. The digest, which the
// template carries as its comment, is of key and of Open's template's digest (templateDigest), so a
// server restored from an archive made for another Key, or on another set of migrations, holds no
// template of this name and digest. The Fill's code is in neither: the archive's action takes the
// test binary that ran the Fill as an input, so Bazel builds the archive again whenever that code
// changes, and only Bazel's service of the archive sets bazelFilledEnv.
func snapshotTemplate(key string) (name, digest string, err error) {
	open, err := openSet.digest()
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256([]byte(key + "\x00" + open))
	digest = hex.EncodeToString(sum[:])
	return snapshotPrefix + digest[:16], digest, nil
}

// errSnapshotFrom refuses a Snapshot Filled whose From does not set Snapshot: the action copies
// From's template, which it made only where From is a Snapshot Filled too.
var errSnapshotFrom = errors.New("a Snapshot Filled copies Open's template or a Snapshot Filled's, so a From it names sets Snapshot")

func snapshotFrom(filled Filled) error {
	if filled.From != nil && !filled.From.Snapshot {
		return fmt.Errorf("Filled %q copies Filled %q: %w", filled.Key, filled.From.Key, errSnapshotFrom)
	}
	return nil
}

// heldSnapshot answers key's Snapshot template (snapshotTemplate) and whether the server holds it:
// a database of that name, closed to connections, whose comment is that digest.
func heldSnapshot(key string, end time.Time, bounded bool) (name, digest string, held bool, err error) {
	name, digest, err = snapshotTemplate(key)
	if err != nil {
		return "", "", false, err
	}
	connection, err := acquireAdminUntil(end, bounded, nil)
	if err != nil {
		return "", "", false, err
	}
	defer connection.Release()
	err = connection.QueryRow(context.Background(), `select exists (
		select from pg_database
		where datname = $1 and not datallowconn and datconnlimit <> -2
			and shobj_description(oid, 'pg_database') = $2
	)`, name, digest).Scan(&held)
	if err != nil {
		return "", "", false, fmt.Errorf("read the Bazel snapshot's template %s: %w", name, err)
	}
	return name, digest, held, nil
}

// BuildSnapshotFilled makes filled's template under its Snapshot name (snapshotTemplate) on the
// server, as makeFilled makes a filled template (buildTemplate, fillStep): a file copy of Open's
// template, or of the Snapshot template of its From, which must be on the server already, filled by
// filled.Fill and closed to connections. It then gives the template its digest as its comment,
// which findSnapshotFilled requires, and answers its name. Run never drops it: no entry of the
// binary's templates names it. It is for the Bazel action that archives the server's data
// directory once it returns (bazel/postgres/pg_filled_snapshot.sh), which runs it in a test of the
// package that owns the Fill; a server that already holds the template fails t.
func BuildSnapshotFilled(t testing.TB, filled Filled) string {
	t.Helper()
	if !filled.Snapshot {
		t.Fatalf("BuildSnapshotFilled: Filled %q does not set Snapshot, so no server would look for its template", filled.Key)
	}
	if err := snapshotFrom(filled); err != nil {
		t.Fatalf("BuildSnapshotFilled: %v", err)
	}
	ready(t)
	end, bounded := testdb.ConnectEnd(t)
	began := time.Now()
	var from string
	if filled.From != nil {
		name, _, held, err := heldSnapshot(filled.From.Key, end, bounded)
		if err != nil {
			t.Fatalf("find the Snapshot template Filled %q copies, of %q: %v", filled.Key, filled.From.Key, err)
		}
		if !held {
			t.Fatalf("BuildSnapshotFilled: Filled %q copies the Snapshot template %s of %q, which the server does not hold: build its From first", filled.Key, name, filled.From.Key)
		}
		from = name
	} else {
		var err error
		if from, err = makeOpen(end, bounded); err != nil {
			t.Fatalf("prepare the template Filled %q copies, %q: %v", filled.Key, openKey, err)
		}
	}
	name, digest, err := snapshotTemplate(filled.Key)
	if err != nil {
		t.Fatalf("name the Snapshot template of Filled %q: %v", filled.Key, err)
	}
	if err := buildTemplate(name, from, nil, end, bounded, "fill", func() {}, fillStep(filled, end, bounded)); err != nil {
		t.Fatalf("make the Snapshot template %s of Filled %q: %v", name, filled.Key, err)
	}
	if err := adminExecUntil(end, bounded, "comment on database "+pgx.Identifier{name}.Sanitize()+" is '"+digest+"'"); err != nil {
		t.Fatalf("mark the Snapshot template %s of Filled %q with its digest: %v", name, filled.Key, err)
	}
	t.Logf("storetest: Snapshot template %s of %q made from %s in %s", name, filled.Key, from, time.Since(began).Round(time.Millisecond))
	return name
}

// findSnapshotFilled answers filled's template on a server that holds it (bazelFilledEnv): the
// database of its Snapshot name, closed to connections, whose comment is its digest
// (heldSnapshot), as serverTemplate requires Open's on a server restored from a snapshot. It
// makes nothing and fills nothing, so where the server holds no such database its error fails every
// test that asks: a service that declares the archive never fills a replacement. Its entry is kept,
// so Run leaves the template on the server. It writes the template's timing line
// (testservicetiming.Template), the time of the look.
func findSnapshotFilled(filled Filled, end time.Time, bounded bool) (string, error) {
	entry := templateEntry(filled.Key)
	entry.once.Do(func() {
		entry.kept = true
		began := time.Now()
		if err := snapshotFrom(filled); err != nil {
			entry.err = err
			return
		}
		name, digest, held, err := heldSnapshot(filled.Key, end, bounded)
		if err != nil {
			entry.err = err
			return
		}
		if !held {
			entry.err = fmt.Errorf("Bazel snapshot has no current template %s, closed to connections with the digest %s of this Key and these migrations as its comment", name, digest)
			return
		}
		entry.name = name
		entry.err = testservicetiming.Template(time.Since(began), testdb.Endpoint(shared.server.String()))
	})
	return entry.name, entry.err
}
