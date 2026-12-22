package versions_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// writeForms writes texts as versions 1 to len(texts) of artifactID, whole, then turns each version
// that bases names into a delta on its base, as the pass writes one: versions.Encode of the base's
// text and its own, with its text's SHA-256 and length.
func writeForms(t *testing.T, db *store.Store, artifactID string, texts []string, bases map[int]int) {
	t.Helper()
	for i, text := range texts {
		insertWholeVersion(t, db, artifactID, i+1, text, 1)
	}
	for number, base := range bases {
		text := texts[number-1]
		sum := sha256.Sum256([]byte(text))
		plantDelta(t, db, artifactID, number, base, string(versions.Encode(texts[base-1], text)), sum[:], len(text))
	}
}

// requireCorrupt fails t unless a read of version number of artifactID answers ErrCorruptVersion.
func requireCorrupt(t *testing.T, db *store.Store, artifactID string, number int) {
	t.Helper()
	got, err := versions.Text(context.Background(), db.Pool, artifactID, number)
	if !errors.Is(err, versions.ErrCorruptVersion) {
		t.Fatalf("a read of version %d answered %q, %v; want ErrCorruptVersion", number, got.Text, err)
	}
}

// TestTheTextFunctionWalksARunInOneStep: artifact_version_text follows each delta row's
// delta_base, so a member of a run of equal versions reads its top in one step whatever the run's
// length, and a read walks at most 15 steps. It refuses a 16th step, a step whose length or
// SHA-256 is not its row's, a delta that changes the text and names a base other than the version
// after it, and a base at or below the version it is read from.
func TestTheTextFunctionWalksARunInOneStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	text := func(name string, n int) string {
		return fmt.Sprintf("# %s %d\n\nA line of %s.\nAnother line, %d.\n", name, n, name, n*7)
	}

	t.Run("a chain of 15 steps, 10 that change the text and 5 runs of 3 versions", func(t *testing.T) {
		artifactID := seedDocument(t, db, "RUN", "RUN-1", 1, "fifteen")
		texts := make([]string, 21)
		bases := map[int]int{}
		for run := range 5 {
			top := 3*run + 3
			for number := top - 2; number <= top; number++ {
				texts[number-1] = text("run", run)
			}
			bases[top-2], bases[top-1], bases[top] = top, top, top+1
		}
		for number := 16; number <= 21; number++ {
			texts[number-1] = text("single", number)
			if number < 21 {
				bases[number] = number + 1
			}
		}
		writeForms(t, db, artifactID, texts, bases)
		for number, want := range texts {
			got, err := versions.Text(ctx, db.Pool, artifactID, number+1)
			if err != nil || got.Text != want {
				t.Errorf("version %d reads %q, %v; want %q", number+1, got.Text, err, want)
			}
		}
	})

	t.Run("a run of 300 members reads its middle member past the members above it", func(t *testing.T) {
		artifactID := seedDocument(t, db, "RUN", "RUN-1", 1, "three-hundred")
		texts := make([]string, 301)
		bases := map[int]int{}
		for number := range texts {
			texts[number] = text("equal", 0)
			if number+1 < 301 {
				bases[number+1] = 301
			}
		}
		writeForms(t, db, artifactID, texts, bases)
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `
			update artifact_version_forms f set delta = '"x"'::jsonb
			  from artifact_versions v
			 where v.id = f.version_id and v.artifact_id = $1::uuid and v.number between 151 and 300`, artifactID); err != nil {
			t.Fatalf("break the members above the middle one: %v", err)
		}
		start := time.Now()
		got, err := versions.Text(ctx, tx, artifactID, 150)
		took := time.Since(start)
		if err != nil || got.Text != texts[149] {
			t.Fatalf("the middle member reads %q, %v; want %q", got.Text, err, texts[149])
		}
		t.Logf("the middle member of a run of 300 read in %s", took)
	})

	t.Run("16 steps are refused", func(t *testing.T) {
		artifactID := seedDocument(t, db, "RUN", "RUN-1", 1, "sixteen")
		texts := make([]string, 17)
		bases := map[int]int{}
		for number := range texts {
			texts[number] = text("step", number)
			if number+1 < 17 {
				bases[number+1] = number + 2
			}
		}
		writeForms(t, db, artifactID, texts, bases)
		if got, err := versions.Text(ctx, db.Pool, artifactID, 2); err != nil || got.Text != texts[1] {
			t.Fatalf("version 2, 15 steps from a whole row, reads %q, %v; want %q", got.Text, err, texts[1])
		}
		requireCorrupt(t, db, artifactID, 1)
	})

	t.Run("a member whose SHA-256 differs by one byte is refused", func(t *testing.T) {
		artifactID := seedDocument(t, db, "RUN", "RUN-1", 1, "sha")
		body := text("sha", 1)
		for number := 1; number <= 3; number++ {
			insertWholeVersion(t, db, artifactID, number, body, 1)
		}
		sum := sha256.Sum256([]byte(body))
		sum[0] ^= 1
		plantDelta(t, db, artifactID, 1, 3, string(versions.Encode(body, body)), sum[:], len(body))
		requireCorrupt(t, db, artifactID, 1)
	})

	t.Run("a delta that changes the text and names a base above the version after it is refused", func(t *testing.T) {
		artifactID := seedDocument(t, db, "RUN", "RUN-1", 1, "skip")
		texts := []string{text("skip", 1), text("skip", 2), text("skip", 3)}
		for i, body := range texts {
			insertWholeVersion(t, db, artifactID, i+1, body, 1)
		}
		sum := sha256.Sum256([]byte(texts[0]))
		plantDelta(t, db, artifactID, 1, 3, string(versions.Encode(texts[2], texts[0])), sum[:], len(texts[0]))
		requireCorrupt(t, db, artifactID, 1)
	})

	t.Run("a member whose base is at or below its own number is refused", func(t *testing.T) {
		artifactID := seedDocument(t, db, "RUN", "RUN-1", 1, "down")
		body := text("down", 1)
		for number := 1; number <= 3; number++ {
			insertWholeVersion(t, db, artifactID, number, body, 1)
		}
		sum := sha256.Sum256([]byte(body))
		copied := string(versions.Encode(body, body))
		plantDelta(t, db, artifactID, 2, 1, copied, sum[:], len(body))
		plantDelta(t, db, artifactID, 3, 3, copied, sum[:], len(body))
		insertWholeVersion(t, db, artifactID, 4, strings.ToUpper(body), 1)
		requireCorrupt(t, db, artifactID, 2)
		requireCorrupt(t, db, artifactID, 3)
	})
}
