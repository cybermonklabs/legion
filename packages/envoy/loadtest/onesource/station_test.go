package onesource_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestAServerThatDoesNotSayThatItLeavesOldVersionsAloneIsStopped(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, mode, role string
		earlier          bool
		served           bool
	}{
		{"a worker that says it", "says", "worker", false, true},
		{"a server with every role that says it", "says", "all", false, true},
		{"a worker that does not", "silent", "worker", false, false},
		{"a worker whose earlier start said it", "silent", "worker", true, false},
		{"a server with no work of a worker", "silent", "api", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			station := &onesource.Station{
				Dir: t.TempDir(), Settings: []string{asServer + "=" + c.mode}, Program: func(onesource.Build) string { return self }, Deferred: time.Second,
			}
			if c.earlier {
				says := *station
				says.Settings = []string{asServer + "=says"}
				first, err := says.Serve(ctx, "head", c.role, "postgres://nowhere")
				if err != nil {
					t.Fatal(err)
				}
				if err := first.Stop(); err != nil {
					t.Fatal(err)
				}
			}
			serving, err := station.Serve(ctx, "head", c.role, "postgres://nowhere")
			if err == nil {
				err = serving.Stop()
			} else if c.served || !strings.Contains(err.Error(), "leaves the old versions") {
				t.Errorf("the start ends with %q", err)
			}
			if (serving != nil) != c.served {
				t.Errorf("served: %v, %v; want %v", serving != nil, err, c.served)
			}
		})
	}
}

func TestAServerHandlesTheTextOfFilesAsItsCopyDoes(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		settings []string
		want     string
	}{
		{[]string{"DISPATCH_FILE_SEARCH=all"}, "DISPATCH_FILE_SEARCH=all DISPATCH_VERSION_PASS=off DISPATCH_TABLE_COPIES=off\n"},
		{[]string{"DISPATCH_FILE_SEARCH=off", "DISPATCH_VERSION_PASS=on", "DISPATCH_TABLE_COPIES=on"}, "DISPATCH_FILE_SEARCH=off DISPATCH_VERSION_PASS=off DISPATCH_TABLE_COPIES=off\n"},
	} {
		station := &onesource.Station{Dir: t.TempDir(), Settings: append([]string{asServer + "=says"}, c.settings...), Program: func(onesource.Build) string { return self }, Deferred: time.Second}
		serving, err := station.Serve(context.Background(), "head", "api", "postgres://nowhere")
		if err != nil {
			t.Fatal(err)
		}
		if err := serving.Stop(); err != nil {
			t.Fatal(err)
		}
		if said, err := os.ReadFile(filepath.Join(station.Dir, "dispatch-head-api.log")); err != nil || !strings.HasPrefix(string(said), c.want) {
			t.Errorf("%q: the server got %q, %v; want %q", c.settings, said, err, c.want)
		}
	}
}

func TestAServerThatWaitsSaysForWhat(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		patience time.Duration
		missing  string
		want     string
	}{
		{time.Nanosecond, `["migration 20270101000020_first", "pass person-answers-fill", "assets"]`, `"for":"migration 20270101000020_first, pass person-answers-fill, assets"`},
		{time.Nanosecond, `["a Planted-Word", "assets"]`, `"for":"something else, assets"`},
		{time.Hour, `["assets"]`, ""},
		{time.Nanosecond, `[]`, ""},
	} {
		var log bytes.Buffer
		station := &onesource.Station{
			Log: onesource.NewLog(&log, time.Now), Dir: t.TempDir(), Settings: []string{asServer + "=says", waitsFor + `={"ready":false,"missing":` + c.missing + `}`},
			Program: func(onesource.Build) string { return self }, Deferred: time.Second, Patience: c.patience,
		}
		serving, err := station.Serve(t.Context(), "head", "api", "postgres://nowhere")
		if err != nil {
			t.Fatal(err)
		}
		if err := serving.Stop(); err != nil {
			t.Fatal(err)
		}
		said := strings.Count(log.String(), `"what":"a server waits before it serves","build":"head",`+c.want)
		if (said == 1) != (c.want != "") || c.want == "" && log.Len() > 0 {
			t.Errorf("a server that waits for %s: %s", c.missing, log.String())
		}
	}
}

func TestAMigrateStepThatWasOnlyRefusedALockStartsAgain(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, code     string
		refuses, tried int
		ends           bool
	}{{"refused two times", "55P03", 2, 3, true}, {"refused each time", "55P03", 9, 5, false}, {"failed by something else", "23514", 2, 1, false}} {
		conn := connected(t)
		mustExec(t, conn, `create sequence public.tries`)
		var log bytes.Buffer
		station := &onesource.Station{
			Log: onesource.NewLog(&log, time.Now), Dir: t.TempDir(), Database: conn.Config(), Program: func(onesource.Build) string { return self }, Again: time.Nanosecond,
			Settings: []string{asServer + "=says", fmt.Sprintf(`%s=do $$ begin if nextval('public.tries') <= %d then raise exception 'a secret' using errcode = '%s'; end if; end $$`, migrates, c.refuses, c.code)},
		}
		err := station.Migrate(t.Context(), "head")
		if again := strings.Count(log.String(), `"what":"the migrate step was only refused a lock, so it starts again, as after a deploy"`); (err == nil) != c.ends || station.Starts != c.tried || again != c.tried-1 || strings.Contains(log.String(), "a secret") {
			t.Errorf("%s: it ends with %v after %d starts, and the log says it %d times; want %d starts:\n%s", c.name, err, station.Starts, again, c.tried, log.String())
		}
	}
}

func TestTheMigrationOfABuildThatWantsToKnowItsOwnAddressRuns(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	database, err := pgx.ParseConfig("postgres://nowhere")
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	station := &onesource.Station{
		Dir: t.TempDir(), Settings: []string{asServer + "=says", migrateSays + `={"message":"pgmigrate: a migration's statements ran","migration":"20270101000020_first.up.sql","took":"1s","longest_wait":"0s"}`}, Program: func(onesource.Build) string { return self },
		Database: database, Log: onesource.NewLog(&log, time.Now),
	}
	for n := 1; n <= 2; n++ {
		if err := station.Migrate(context.Background(), "head"); err != nil {
			t.Error(err)
		}
		if said := log.String(); strings.Count(said, `"migration":"20270101000020_first","took":1000`) != n {
			t.Errorf("after the run %d of the migrate step the log says %s", n, said)
		}
	}
	station.Settings = append(station.Settings, works+"=select 1", migrates+"=select 1")
	if _, err := station.Serve(context.Background(), "head", "all", "postgres://nowhere"); err == nil || !strings.Contains(log.String(), `"what":"a server was not ready","build":"head"`) {
		t.Errorf("a server that ends at its start: %v, %s", err, log.String())
	}
	if err := station.Migrate(context.Background(), "head"); err == nil || !strings.Contains(log.String(), `"what":"the migrations of a build failed","build":"head"`) {
		t.Errorf("a build whose migrations fail: %v, %s", err, log.String())
	}
}
