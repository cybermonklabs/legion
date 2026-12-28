package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type refusingCILaneTarget struct{ copyTarget }

func (refusingCILaneTarget) guard(context.Context, copyTargetProbe) (copyTargetInfo, error) {
	return copyTargetInfo{}, errors.New("ci-lane target refused")
}

const (
	ciLaneControlServingSQL = `insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, backfill_completed_at, serving)
		values (1, 'activate', 'test-serving', 'test', now(), 1, 1, 'lane-control:1:test-serving', '{}', now(), true)`
	ciCheckRunSQL = `insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name,
		app_id, app_slug, check_suite_id, status, conclusion, html_url, first_stored_at, first_delivery_at,
		last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		values (1, 7, 'acme/widgets', '1111111111111111111111111111111111111111', 'build', 15368, 'github-actions', 9, 'completed', 'success',
		'https://github.com/acme/widgets/runs/1', now(), now(), now(), now(), 1, 1, 'delivery')`
	ciLaneServingSQL = ciLaneControlServingSQL + ";\n" + ciCheckRunSQL
)

// TestTheCILaneReadReadsTheLaneThroughTheGuard: loadgen ci-lane reads the lane's mode, its latest
// control's generation, op and id and the CI record's size only after the copy target guard passes,
// and a target the guard refuses gets no reading. The lane serves only with a CI record: serving
// with no ci_check_runs row is an error, which loadgen background takes from the same reading.
func TestTheCILaneReadReadsTheLaneThroughTheGuard(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	target := newStoreTestCopyTarget(t, database)
	if got, err := readCILane(ctx, refusingCILaneTarget{target}); err == nil || !strings.Contains(err.Error(), "ci-lane target refused") || got.View {
		t.Fatalf("a target the guard refuses was read: %+v, %v", got, err)
	}
	check := func(want string, serves bool, empty bool) {
		t.Helper()
		got, err := readCILane(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		var line bytes.Buffer
		if err := json.NewEncoder(&line).Encode(got); err != nil {
			t.Fatal(err)
		}
		if line.String() != want+"\n" {
			t.Errorf("loadgen ci-lane read %s, want %s", strings.TrimSpace(line.String()), want)
		}
		if ok, err := got.serves(); ok != serves || errors.Is(err, errCILaneEmpty) != empty || (err != nil && !empty) {
			t.Errorf("the reading %s serves %t, %v; want %t, with the empty CI record's error %t", strings.TrimSpace(line.String()), ok, err, serves, empty)
		}
	}
	check(`{"view":true,"serving":false,"generation":0,"op":"none","id":"","check_runs":0}`, false, false)
	if _, err := database.Pool.Exec(ctx, ciLaneControlServingSQL); err != nil {
		t.Fatal(err)
	}
	check(`{"view":true,"serving":true,"generation":1,"op":"activate","id":"test-serving","check_runs":0}`, false, true)
	if _, err := database.Pool.Exec(ctx, ciCheckRunSQL); err != nil {
		t.Fatal(err)
	}
	check(`{"view":true,"serving":true,"generation":1,"op":"activate","id":"test-serving","check_runs":1}`, true, false)
	if ok, err := (ciLaneReading{View: false}).serves(); ok || err != nil {
		t.Errorf("a database with no ci_lane_serving serves %t, %v; want false and no error", ok, err)
	}
}

// TestTheCILaneCommandRefusesProductionsInstance: loadgen ci-lane takes its target as loadgen copy
// does and refuses, before it connects, a Cloud SQL DSN whose host is production's address, a target
// it does not know and a missing DSN file, printing nothing.
func TestTheCILaneCommandRefusesProductionsInstance(t *testing.T) {
	t.Parallel()
	dsnFile := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(dsnFile, []byte("postgres://dispatch:secret@192.0.2.10:5432/dispatch?sslmode=require\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cloudsql := []string{"-dsn-file", dsnFile, "-target", "cloudsql", "-instance", "loadtest-clone-1", "-instance-prefix", "loadtest-clone-"}
	for _, c := range []struct {
		args []string
		want string
	}{
		{append(cloudsql, "-prod-address", "192.0.2.10"), "matches production address 192.0.2.10"},
		{append(cloudsql, "-prod-address", "192.0.2.10", "-service-run", "lt-a", "-lock-run", "lt-a"), "-service-run and -lock-run are for -target incluster"},
		{[]string{"-dsn-file", dsnFile, "-target", "local"}, `unsupported -target "local"`},
		{[]string{"-dsn-file", dsnFile}, `unsupported -target ""`},
		{[]string{"-target", "cloudsql"}, "-dsn-file is required"},
	} {
		var out bytes.Buffer
		if err := runCILaneRead(c.args, &out); err == nil || !strings.Contains(err.Error(), c.want) || out.Len() != 0 || strings.Contains(err.Error(), "secret") {
			t.Errorf("loadgen ci-lane %v gave %v and printed %q; want a refusal naming %q, with nothing printed and no password", c.args, err, out.String(), c.want)
		}
	}
}

// TestEachGuardedCommandTakesTheCopyTargetFlags: loadgen copy, ci-lane, fill-search-items and
// mix-credentials each take every flag of the copy target guard, as copyTargetFlags defines it,
// with its meaning; copy alone defaults -target, to cloudsql.
func TestEachGuardedCommandTakesTheCopyTargetFlags(t *testing.T) {
	t.Parallel()
	want := flag.NewFlagSet("want", flag.ContinueOnError)
	copyTargetFlags(want, &copyCLIConfig{}, "")
	for _, c := range []struct {
		name   string
		run    func() error
		target string
	}{
		{"copy", func() error { _, _, err := parseCopyCLI([]string{"-h"}); return err }, "cloudsql"},
		{"ci-lane", func() error { return runCILaneRead([]string{"-h"}, io.Discard) }, ""},
		{"fill-search-items", func() error { return runSearchFill([]string{"-h"}, io.Discard) }, ""},
		{"mix-credentials", func() error { return runMixCredentialsCommand([]string{"-h"}) }, ""},
	} {
		var help commandHelp
		if err := c.run(); !errors.As(err, &help) {
			t.Fatalf("loadgen %s -h gave %v, not its help", c.name, err)
		}
		want.VisitAll(func(f *flag.Flag) {
			got := help.flags.Lookup(f.Name)
			def := f.DefValue
			if f.Name == "target" {
				def = c.target
			}
			switch {
			case got == nil:
				t.Errorf("loadgen %s takes no -%s", c.name, f.Name)
			case got.DefValue != def || (f.Name != "target" && got.Usage != f.Usage):
				t.Errorf("loadgen %s's -%s is %q (default %q), not the guard's %q (default %q)", c.name, f.Name, got.Usage, got.DefValue, f.Usage, def)
			}
		})
	}
}
