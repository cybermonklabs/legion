//go:build testhooks

package delivery_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
)

// A conflict departure's comment lists the files as the worker named them, one to a line, so a
// file name that holds ", " stays one line, and says how many files conflict when the worker named
// fewer. A departure stored with no list keeps the files of its text, one to a line.
func TestMergeBotTellerListsTheConflictFilesAsTheWorkerNamedThem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, update string
		want         []string
		absent       string
	}{
		{"listed", `update merge_bot_staging_left set test='a, b.go, c.go', files='{"a, b.go","c.go"}', file_count=102 where staging=$1`,
			[]string{"Files:\n```\na, b.go\nc.go\n```", "The worker named 2 of the 102 files that conflict."}, "\nb.go\n"},
		{"all listed", `update merge_bot_staging_left set test='a, b.go, c.go', files='{"a, b.go","c.go"}', file_count=2 where staging=$1`,
			[]string{"Files:\n```\na, b.go\nc.go\n```"}, "files that conflict"},
		{"stored before the list", `update merge_bot_staging_left set test='a.go, c.go' where staging=$1`,
			[]string{"Files:\n```\na.go\nc.go\n```"}, "files that conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			teller, database, left := newTellerCase(t, mergebot.ModeLand)
			if _, err := database.Pool.Exec(t.Context(), tc.update, left.Staging); err != nil {
				t.Fatal(err)
			}
			pending, err := mergebotstore.New(database.Pool).UntoldLeft(t.Context(), left.Repo, 10)
			if err != nil || len(pending) != 1 {
				t.Fatalf("pending departures = %+v: %v", pending, err)
			}
			if told, err := teller.Tell(t.Context(), pending[0]); !told || err != nil {
				t.Fatalf("Tell = %t %v", told, err)
			}
			var body string
			if err := database.Pool.QueryRow(t.Context(), `select body from comments`).Scan(&body); err != nil {
				t.Fatal(err)
			}
			for _, want := range tc.want {
				if !strings.Contains(body, want) {
					t.Errorf("missing %q in %q", want, body)
				}
			}
			if strings.Contains(body, tc.absent) {
				t.Errorf("%q in %q", tc.absent, body)
			}
		})
	}
}
