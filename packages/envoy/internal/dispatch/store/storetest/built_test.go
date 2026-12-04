package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// builtRuns numbers the templates this file's rows make. A Built's template is made once per key
// in the test binary, so a row that named the same key in each run under -count would make it in
// its first run only, and every later run would read what the first one made.
var builtRuns atomic.Int64

// builtKey is a key that no other test names, nor another run of t's row: t's name and the run's
// number.
func builtKey(t *testing.T) string {
	return fmt.Sprintf("%s #%d", t.Name(), builtRuns.Add(1))
}

// A Built's template is a copy of its From's template, brought on by its own Build, so a clone
// holds what both wrote; and it is made once per key, so a second OpenBuilt clones it again and
// runs neither Build.
func TestABuiltTemplateHoldsWhatItsFromAndItsBuildWrote(t *testing.T) {
	t.Parallel()
	var fromBuilds, ownBuilds atomic.Int64
	from := Built{Key: builtKey(t), Build: func(ctx context.Context, databaseURL string) error {
		fromBuilds.Add(1)
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return err
		}
		defer database.Pool.Close()
		if _, err := database.Pool.Exec(ctx, "create table built_template_rows (n integer primary key)"); err != nil {
			return err
		}
		_, err = database.Pool.Exec(ctx, "insert into built_template_rows values (1)")
		return err
	}}
	built := Built{Key: builtKey(t), From: &from, Build: func(ctx context.Context, databaseURL string) error {
		ownBuilds.Add(1)
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return err
		}
		defer database.Pool.Close()
		_, err = database.Pool.Exec(ctx, "insert into built_template_rows values (2)")
		return err
	}}

	var firstClone string
	for i := range 2 {
		clone := OpenBuilt(t, built)
		var name string
		var rows []int32
		if err := clone.Pool.QueryRow(t.Context(), "select current_database(), array_agg(n order by n) from built_template_rows").Scan(&name, &rows); err != nil {
			t.Fatalf("read the rows on clone %d: %v", i+1, err)
		}
		if !slices.Equal(rows, []int32{1, 2}) {
			t.Errorf("clone %d holds rows %v; want row 1 from From and row 2 from Build", i+1, rows)
		}
		if i == 0 {
			firstClone = name
		} else if name == firstClone {
			t.Errorf("the second OpenBuilt returned database %q again; want a new clone", name)
		}
	}
	if got := fromBuilds.Load(); got != 1 {
		t.Errorf("From's Build ran %d times for two clones; want 1", got)
	}
	if got := ownBuilds.Load(); got != 1 {
		t.Errorf("the final template's Build ran %d times for two clones; want 1", got)
	}
}

// A Built whose From could not be made fails every test that asks for it with From's error,
// naming both keys, and never runs its own Build on a template that does not exist; From's Build
// runs once however often it is asked for.
func TestABuiltWhoseFromFailedFailsWithItsError(t *testing.T) {
	t.Parallel()
	ready(t) // Skip on the test goroutine if the database URL is unset, not inside fatalOf.
	buildErr := errors.New("the source build failed")
	var fromBuilds atomic.Int64
	from := Built{Key: builtKey(t), Build: func(context.Context, string) error {
		fromBuilds.Add(1)
		return buildErr
	}}
	built := Built{Key: builtKey(t), From: &from, Build: func(context.Context, string) error {
		return errors.New("the dependent Build ran despite its source's failure")
	}}

	failure := fatalOf(t, func(t testing.TB) { OpenBuilt(t, built) })
	for _, want := range []string{fmt.Sprintf("%q", built.Key), fmt.Sprintf("%q", from.Key), buildErr.Error()} {
		if !strings.Contains(failure, want) {
			t.Errorf("OpenBuilt failed with %q; want it to say %q", failure, want)
		}
	}
	if again := fatalOf(t, func(t testing.TB) { OpenBuilt(t, built) }); again != failure {
		t.Errorf("a second OpenBuilt failed with %q; want the first error, %q", again, failure)
	}
	if got := fromBuilds.Load(); got != 1 {
		t.Errorf("the failed source's Build ran %d times; want 1", got)
	}
}
