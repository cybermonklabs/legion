package onesource_test

import (
	"context"
	"io"
	"os"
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
	station := &onesource.Station{
		Dir: t.TempDir(), Settings: []string{asServer + "=says"}, Program: func(onesource.Build) string { return self },
		Database: database, Log: onesource.NewLog(io.Discard, time.Now),
	}
	if err := station.Migrate(context.Background(), "head"); err != nil {
		t.Error(err)
	}
}
