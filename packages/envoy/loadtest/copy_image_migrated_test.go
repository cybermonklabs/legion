package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestCopyImageMigratedIsExplicit(t *testing.T) {
	t.Parallel()
	var cfg copyCLIConfig
	fs := newCopyFlagSet(&cfg)
	if err := fs.Parse([]string{"-image-migrated"}); err != nil {
		t.Fatalf("copy must accept the image's completed migration step explicitly: %v", err)
	}
	flag := fs.Lookup("image-migrated")
	if flag == nil || flag.Value.String() != "true" {
		t.Fatalf("-image-migrated was not recorded: %v", flag)
	}
	var defaults copyCLIConfig
	if flag := newCopyFlagSet(&defaults).Lookup("image-migrated"); flag == nil || flag.Value.String() != "false" {
		t.Fatalf("copy without the flag must keep its migration behavior: %v", flag)
	}
}

func imageMigratedCopyOptions(t *testing.T, dsn string) copyOptions {
	t.Helper()
	file := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(file, []byte(dsn), 0o600); err != nil {
		t.Fatal(err)
	}
	_, opts, err := parseCopyCLI([]string{"-dsn-file", file, "-target", "cloudsql", "-instance", "copy-test-1",
		"-instance-prefix", "copy-test-", "-prod-address", "192.0.2.1", "-multiple", "1", "-private-projects", "none",
		"-out", t.TempDir(), "-recovery-point", time.Now().UTC().Format(time.RFC3339Nano),
		"-build-start", time.Now().UTC().Format(time.RFC3339Nano), "-image-migrated"})
	if err != nil {
		t.Fatal(err)
	}
	return opts
}

func TestCopyImageMigratedRefusesAnUnknownTableBeforeWriting(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	installSupportedCopyLedger(t, database, 0)
	if _, err := database.Pool.Exec(ctx, `create table image_unknown_table (id integer)`); err != nil {
		t.Fatal(err)
	}
	opts := imageMigratedCopyOptions(t, database.Pool.Config().ConnString())
	_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
	if err == nil || !strings.Contains(err.Error(), "image_unknown_table") {
		t.Fatalf("an image-migrated database with an unruled table returned %v", err)
	}
	var progress bool
	if err := database.Pool.QueryRow(ctx, `select to_regclass('public.loadtest_copy_progress') is not null`).Scan(&progress); err != nil {
		t.Fatal(err)
	}
	if progress {
		t.Fatal("the refused schema was written before its compatibility check")
	}
}

func TestCopyImageMigratedDoesNotRewriteMigrationIdentities(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `update schema_migrations set checksum = repeat('a', 64) where version = 20261219040000`); err != nil {
		t.Fatal(err)
	}
	read := func() []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select concat_ws('|', version, name, checksum, applied_checksum) from schema_migrations order by version`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				t.Fatal(err)
			}
			out = append(out, row)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := read()
	opts := imageMigratedCopyOptions(t, database.Pool.Config().ConnString())
	_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
	if err == nil || strings.Contains(err.Error(), "migrate target database") {
		t.Fatalf("an unsupported image schema must be refused by compatibility, not the compiled migration runner: %v", err)
	}
	if after := read(); !slices.Equal(before, after) {
		t.Fatal("the image-migrated path changed the image's migration ledger")
	}
}
