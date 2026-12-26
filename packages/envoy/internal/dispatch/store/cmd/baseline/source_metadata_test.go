package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/testexec"
)

func TestTheSourceDriverReadsAppliedTextsAtACommit(t *testing.T) {
	t.Parallel()
	commit := os.Getenv("BASELINE_SOURCE_COMMIT")
	if commit == "" {
		t.Skip("set BASELINE_SOURCE_COMMIT to build the pinned source runner and read its applied texts")
	}
	ctx := context.Background()
	repo := checkoutRoot(t)
	dir := t.TempDir()
	began := time.Now()
	driver, err := buildSourceDriver(ctx, repo, commit, filepath.Join(dir, "driver"))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("built source metadata driver of %s in %s", commit, time.Since(began).Round(time.Millisecond))
	applied, err := driverAppliedTexts(ctx, driver)
	if err != nil {
		t.Fatal(err)
	}
	files, err := archivedSet(ctx, repo, commit, filepath.Join(dir, "set"))
	if err != nil {
		t.Fatal(err)
	}
	set, err := pgmigrate.LoadBuilt(files, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if err := applySourceTexts(set, applied); err != nil {
		t.Fatal(err)
	}
	database := testDatabase(t, testServer(t))
	if err := runDriver(ctx, driver, database.URL()); err != nil {
		t.Fatal(err)
	}
	rows, err := readVersionRows(ctx, database.URL(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range set {
		cell, ok := rows.cell(strconv.Itoa(m.Version), "applied_checksum")
		if !ok || cell == nil || *cell != applied[m.Version] {
			t.Errorf("version %d: runner's recorded applied text differs from its metadata", m.Version)
		}
	}
	t.Logf("source runner metadata and database agree on %d applied texts", len(applied))
}

// A service's profile can override PGPASSWORD, and libpq takes a TLS password from no environment
// variable, so a URL holding either would reach the archived driver as another connection.
func TestTheDriverRefusesCredentialsItCannotCarryBeforeItStarts(t *testing.T) {
	// Not parallel: it sets the environment the driver inherits.
	t.Setenv("PGPASSWORD", "inherited-password-canary")
	t.Setenv("PGSERVICEFILE", filepath.Join(t.TempDir(), "services.conf"))
	started := filepath.Join(t.TempDir(), "driver-started")
	t.Setenv("BASELINE_DRIVER_STARTED", started)
	driver := filepath.Join(t.TempDir(), "driver")
	script := "#!/bin/sh\n: > \"$BASELINE_DRIVER_STARTED\"\n"
	if err := testexec.WriteFile(driver, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	const bare = "postgres://tester@127.0.0.1:5999/postgres?sslmode=disable"
	for _, row := range []struct {
		name, databaseURL string
		service           *string
	}{
		{"a query password beside a selected service", bare + "&password=driver-password-canary", new("selected-profile")},
		{"an empty query password beside a selected service", bare + "&password=", new("selected-profile")},
		{"a query password beside an empty selected service", bare + "&password=driver-password-canary", new("")},
		{"a TLS password, which no environment variable carries", bare + "&sslpassword=driver-password-canary", nil},
		{"a padded TLS password key", bare + "& sslpass%77ord =driver-password-canary", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv("PGSERVICE", "")
			if row.service != nil {
				t.Setenv("PGSERVICE", *row.service)
			} else if err := os.Unsetenv("PGSERVICE"); err != nil {
				t.Fatal(err)
			}
			err := runDriver(t.Context(), driver, row.databaseURL)
			if err == nil {
				t.Fatal("the driver ran with credentials it cannot carry unchanged")
			}
			if strings.Contains(err.Error(), "driver-password-canary") || strings.Contains(err.Error(), "postgres://") {
				t.Error("the refusal holds the credential or the URL")
			}
			if _, err := os.Stat(started); !errors.Is(err, os.ErrNotExist) {
				t.Error("the driver started before the refusal")
			}
		})
	}
}
