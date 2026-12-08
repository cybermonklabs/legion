package textcheck

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// delegateFixture is a module laid out as this one is, each of whose drops is timed: testdb's
// Drop runs the one statement dropStatement builds and starts no span, and each caller of Drop
// records a drop span around its call: inside the package (databaseOn, a bare call), in another
// package under its plain name (storetest's sweep) and in a third under an alias (caller's
// dropLeftover), beside a Drop of that third package's own, whose bare call is no call of
// testdb's. DROP_DATABASE stands for the opening of a drop (siteOpenings), so this file holds no
// opening of its own.
var delegateFixture = map[string]string{
	"internal/testpg/testdb/testdb.go": `package testdb

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/testdbcost"
)

func databaseOn(t testing.TB, ctx context.Context, adminURL, name string) {
	drop := testdbcost.Start(t, "drop", "testdb.DatabaseOn", testdbcost.DB(name))
	conn, err := pgx.Connect(ctx, adminURL)
	if err == nil {
		defer conn.Close(ctx)
		err = Drop(ctx, conn, name)
	}
	drop.End(err)
}

func Drop(ctx context.Context, conn *pgx.Conn, name string) error {
	_, err := conn.Exec(ctx, dropStatement(name))
	return err
}

func dropStatement(name string) string {
	return "DROP_DATABASE if exists " + name
}
`,
	"internal/cipher/store/storetest/storetest.go": `package storetest

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testdbcost"
)

func sweep(ctx context.Context, conn *pgx.Conn, leftovers []string) error {
	for _, leftover := range leftovers {
		span := testdbcost.Start(nil, "drop", "storetest.leftover", testdbcost.DB(leftover))
		err := testdb.Drop(ctx, conn, leftover)
		span.End(err)
		if err != nil {
			return err
		}
	}
	return nil
}
`,
	"internal/caller/caller.go": `package caller

import (
	"context"

	"github.com/jackc/pgx/v5"

	pgtest "github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testdbcost"
)

func dropLeftover(ctx context.Context, adminURL, name string) error {
	span := testdbcost.Start(nil, "drop", "caller.leftover", testdbcost.DB(name))
	conn, err := pgx.Connect(ctx, adminURL)
	if err == nil {
		defer conn.Close(ctx)
		err = pgtest.Drop(ctx, conn, name)
	}
	span.End(err)
	return err
}

// Drop is this package's own, which no listing names.
func Drop() {}

func dropOwn() { Drop() }
`,
}

// delegateFixtureListing is the listing delegateFixture is read with: its testdb.Drop, as
// siteDelegates lists this module's.
var delegateFixtureListing = map[string]string{"internal/testpg/testdb.Drop": "drop"}

// delegateObserver is a test of the fixture's testdb package that runs STATEMENT, a call of
// dropStatement that each row writes in.
const delegateObserver = `package testdb

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestObserver(t *testing.T) {
	ctx := context.Background()
	observer, err := pgx.Connect(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	STATEMENT
		t.Fatal(err)
	}
}
`

// Each call of a function siteDelegates lists is one site of its caller's, and the listed function
// holds one site and starts no span: the M2 inventories themselves (readDatabaseWork) read a module
// written for this test (delegateFixture), which records every drop and so passes. Each other row
// changes one thing of it and names the file and function, or the listing, that the inventories'
// one offence must name: a caller in another package that imports testdb under an alias, a caller
// inside the package, a caller that calls Drop twice under one span and one that hands Drop's
// error to a text reader, each short of the span it owes; a span, or a second site, inside Drop; an
// entry that names no function, and one that no file calls; and a call of a builder as Exec's
// statement with no span, beside the same call as a bound parameter, which is no site. Each
// offence the inventories print is logged as printed.
func TestEachCallOfAListedFunctionIsASiteOfItsCaller(t *testing.T) {
	t.Parallel()
	const (
		testdbFile    = "internal/testpg/testdb/testdb.go"
		storetestFile = "internal/cipher/store/storetest/storetest.go"
		callerFile    = "internal/caller/caller.go"
		observerFile  = "internal/testpg/testdb/observer_test.go"
	)
	// edited is the fixture's file with each old text of pairs, which it must hold, replaced by the
	// new text that follows it.
	edited := func(file string, pairs ...string) string {
		t.Helper()
		text := delegateFixture[file]
		for i := 0; i+1 < len(pairs); i += 2 {
			if !strings.Contains(text, pairs[i]) {
				t.Fatalf("the fixture's %s holds no %q to replace", file, pairs[i])
			}
			text = strings.Replace(text, pairs[i], pairs[i+1], 1)
		}
		return text
	}
	for _, row := range []struct {
		name    string
		files   map[string]string
		listing map[string]string
		want    string
	}{
		{name: "every call is timed"},
		{
			name: "an aliased caller in another package records no span",
			files: map[string]string{callerFile: edited(callerFile,
				`span := testdbcost.Start(nil, "drop", "caller.leftover", testdbcost.DB(name))`, "",
				`span.End(err)`, "")},
			want: callerFile + " dropLeftover",
		},
		{
			name: "a caller inside the package records no span",
			files: map[string]string{"internal/testpg/testdb/drop_test.go": `package testdb

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestDrop(t *testing.T) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := Drop(ctx, conn, "leftover"); err != nil {
		t.Error(err)
	}
}
`},
			want: "internal/testpg/testdb/drop_test.go TestDrop",
		},
		{
			name: "a caller that calls Drop twice records one span",
			files: map[string]string{storetestFile: edited(storetestFile,
				`err := testdb.Drop(ctx, conn, leftover)`,
				"err := testdb.Drop(ctx, conn, leftover)\n\t\tif err == nil {\n\t\t\terr = testdb.Drop(ctx, conn, leftover+\"_copy\")\n\t\t}")},
			want: storetestFile + " sweep",
		},
		{
			name: "a caller that hands the error of Drop to a text reader records no span",
			files: map[string]string{callerFile: delegateFixture[callerFile] + `
func dropWrapped(ctx context.Context, conn *pgx.Conn, name string) error {
	return fmt.Errorf("drop %s: %w", name, pgtest.Drop(ctx, conn, name))
}
`},
			want: callerFile + " dropWrapped",
		},
		{
			name: "a span inside Drop",
			files: map[string]string{testdbFile: edited(testdbFile,
				`_, err := conn.Exec(ctx, dropStatement(name))`,
				"span := testdbcost.Start(nil, \"drop\", \"testdb.Drop\", testdbcost.DB(name))\n\t_, err := conn.Exec(ctx, dropStatement(name))\n\tspan.End(err)")},
			want: testdbFile + " Drop",
		},
		{
			name: "a migration span inside Drop",
			files: map[string]string{testdbFile: edited(testdbFile,
				"_, err := conn.Exec(ctx, dropStatement(name))\n\treturn err",
				"return testdbcost.Migration(nil, name, 1, \"drop\", func() error {\n\t\t_, err := conn.Exec(ctx, dropStatement(name))\n\t\treturn err\n\t})")},
			want: testdbFile + " Drop",
		},
		{
			name: "a second site inside Drop",
			files: map[string]string{testdbFile: edited(testdbFile,
				`_, err := conn.Exec(ctx, dropStatement(name))`,
				"if _, err := conn.Exec(ctx, dropStatement(name)); err != nil {\n\t\treturn err\n\t}\n\t_, err := conn.Exec(ctx, \"DROP_DATABASE \"+name+\"_copy\")")},
			want: testdbFile + " Drop",
		},
		{
			name:    "a listed function that does not exist",
			listing: map[string]string{"internal/testpg/testdb.Drop": "drop", "internal/testpg/testdb.DropAll": "drop"},
			want:    "internal/testpg/testdb.DropAll",
		},
		{
			name: "a listed function no file calls",
			files: map[string]string{testdbFile: delegateFixture[testdbFile] + `
func DropQuietly(ctx context.Context, conn *pgx.Conn, name string) error {
	_, err := conn.Exec(ctx, dropStatement(name))
	return err
}
`},
			listing: map[string]string{"internal/testpg/testdb.Drop": "drop", "internal/testpg/testdb.DropQuietly": "drop"},
			want:    "internal/testpg/testdb.DropQuietly",
		},
		{
			name: "a builder bound as a parameter is no site",
			files: map[string]string{observerFile: strings.Replace(delegateObserver, "STATEMENT",
				"var pid int\n\tif err := observer.QueryRow(ctx, \"select pid from pg_stat_activity where query = $1\", dropStatement(\"leftover\")).Scan(&pid); err != nil {", 1)},
		},
		{
			name: "a builder as the statement of Exec records no span",
			files: map[string]string{observerFile: strings.Replace(delegateObserver, "STATEMENT",
				"if _, err := observer.Exec(ctx, dropStatement(\"leftover\")); err != nil {", 1)},
			want: observerFile + " TestObserver",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			files := maps.Clone(delegateFixture)
			maps.Copy(files, row.files)
			for name, text := range files {
				at := filepath.Join(root, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(at, []byte(strings.ReplaceAll(text, "DROP_DATABASE", siteOpenings["drop"])), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			listing := row.listing
			if listing == nil {
				listing = delegateFixtureListing
			}
			inventory, err := readDatabaseWork(root, workExemptions{delegates: listing})
			if err != nil {
				t.Fatalf("read the fixture module: %v", err)
			}
			var named []string
			for _, kind := range siteKinds {
				for _, offence := range inventory.unrecorded[kind] {
					t.Logf("the inventory prints: %s", offence)
					named = append(named, offender(root, offence))
				}
			}
			var want []string
			if row.want != "" {
				want = []string{row.want}
			}
			if !slices.Equal(named, want) {
				t.Fatalf("the inventory's offences name %q, want %q", named, want)
			}
		})
	}
}

// offender is what an offence of the M2 inventories names: the file, relative to root, and the
// function of "<path>:<line> <function>: …", or the listing of "<entry>: …".
func offender(root, offence string) string {
	at, _, _ := strings.Cut(offence, ": ")
	place, function, found := strings.Cut(at, " ")
	if !found {
		return at
	}
	if line := strings.LastIndex(place, ":"); line >= 0 {
		place = place[:line]
	}
	return strings.TrimPrefix(place, filepath.ToSlash(root)+"/") + " " + function
}

// The same M2 delegate fixture also proves the statement rule. The SQL carrier passes
// through a same-directory sender; both retry paths must record through the caller's span.
func TestStatementInventoryFollowsADelegateCarrierAndEveryRetry(t *testing.T) {
	t.Parallel()
	const delegateFile = "internal/testpg/testdb/testdb.go"
	for _, defect := range []string{"carrier records every retry", "plain retry moved out", "caller passes another span"} {
		t.Run(defect, func(t *testing.T) {
			t.Parallel()
			files := maps.Clone(delegateFixture)
			files[delegateFile] = strings.Replace(files[delegateFile], "err = Drop(ctx, conn, name)", "err = Drop(ctx, conn, name, drop)", 1)
			files[delegateFile] = strings.Replace(files[delegateFile],
				"func Drop(ctx context.Context, conn *pgx.Conn, name string) error {\n\t_, err := conn.Exec(ctx, dropStatement(name))\n\treturn err\n}",
				`func Drop(ctx context.Context, conn *pgx.Conn, name string, span *testdbcost.Span) error {
	statement := dropStatement(name)
	for {
		err := span.Statement(func() error { return send(ctx, conn, statement) })
		if err == nil { return nil }
		break
	}
	return span.Statement(func() error { return send(ctx, conn, statement+" with (force)") })
}

func send(ctx context.Context, conn *pgx.Conn, statement string) error {
	_, err := conn.Exec(ctx, statement)
	return err
}`, 1)
			files["internal/cipher/store/storetest/storetest.go"] = strings.Replace(files["internal/cipher/store/storetest/storetest.go"],
				"testdb.Drop(ctx, conn, leftover)", "testdb.Drop(ctx, conn, leftover, span)", 1)
			files["internal/caller/caller.go"] = strings.Replace(files["internal/caller/caller.go"],
				"pgtest.Drop(ctx, conn, name)", "pgtest.Drop(ctx, conn, name, span)", 1)
			var want []string
			switch defect {
			case "plain retry moved out":
				files[delegateFile] = strings.Replace(files[delegateFile],
					"err := span.Statement(func() error { return send(ctx, conn, statement) })",
					"err := send(ctx, conn, statement)", 1)
				want = []string{delegateFile + " send"}
			case "caller passes another span":
				file := "internal/caller/caller.go"
				files[file] = strings.Replace(files[file], "err = pgtest.Drop(ctx, conn, name, span)",
					"other := testdbcost.Start(nil, \"drop\", \"other\")\n\t\terr = pgtest.Drop(ctx, conn, name, other)\n\t\tother.End(err)", 1)
				want = []string{"internal/caller/caller.go dropLeftover"}
			}
			root := t.TempDir()
			for name, text := range files {
				at := filepath.Join(root, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(at, []byte(strings.ReplaceAll(text, "DROP_DATABASE", siteOpenings["drop"])), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			inventory, err := readDatabaseWork(root, workExemptions{delegates: delegateFixtureListing})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, offence := range inventory.statementOffences {
				who := offender(root, offence)
				if !slices.Contains(got, who) {
					got = append(got, who)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Fatalf("offending locations = %v, want %v:\n%s", got, want, strings.Join(inventory.statementOffences, "\n"))
			}
			for _, kind := range siteKinds {
				if len(inventory.unrecorded[kind]) != 0 {
					t.Errorf("statement control changed M2's %s verdict: %v", kind, inventory.unrecorded[kind])
				}
			}
		})
	}
}
