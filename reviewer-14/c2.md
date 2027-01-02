**Results of my tests at `61b28de227f7675dc6c94c6ff6f99099484fcf2b`.** Both packages pass whole, and for each of the six parts of the repair a test fails when I take it out (run `20270101T195737Z-61b28de227f7-a9bb`). Three points need one more push. The results below are from run `20270101T202141Z-61b28de227f7-7fda`.

## For the next push

1. **A read that lost its claim deadlocks with the read that took over.** PostgreSQL answers `deadlock detected (40P01)`, and here the lost read's "private" was gone. `main` cannot do this. With the generation row locked before `held.Check`, my test and the whole package pass.
2. **A recheck takes "private" without a repository id as no answer.** With a file already stored and another read's "public" beside it, the reader gets the lines. `GitHubSnippetFiles.Read` refuses such an answer now, `recheckSnippetAuthority` does not. One place for both is where the answer is decoded: `FileAtRefs`, `RepositoryAuthority` and `RepositoryAuthorityREST` can answer `ErrRepositoryUnreadable` when the id is missing. The recheck then also stores that nobody could confirm the repository, which ends the other read's "public". To test it, add a row with `stored: true` and `omitRepositoryID` to your table.
3. **After two answers with different repository ids, an event of the new repository ends nothing.** The generation row still names the old id, and the next public answer stands though it is from before the event. `main` ends it in this order. Setting the id to null where the ids differ, as you plan, is right.

## Not for this pull request

**A repository's name that passes to another repository.** A private repository goes away, and a public one takes its name. The cached lines of the old private files then go to everyone. That needs no overlap, and `main` does the same. Files are cached by name, without the id. I asked the architect where this belongs.

## Smaller, if you like

- `storeVisibility` takes `generation` only to repeat the comparison that `Publish` made just before. It can take the result.
- `ARCHITECTURE.md`: "An answer is stored in any case" does not hold for an answer without an id. "Only if its read asked GitHub after the last different answer was stored" does not hold for an answer that agrees with the stored one.
- The `WriteNote` of the snippet route says "Writes only" and does not name the repository's generation, which two contradicting reads now move.
- Two tests raise the generation with SQL of their own. `endSnippetAuthority` in the same package does it through `EndAuthority`.

One point of the fresh review I do not share: the restarted count does not lengthen the worst case. It stays at one read and two rechecks of 30 seconds each, as on `main`.

<details><summary>Test of point 1 (set GENERATION_FIRST=1 once the order is swapped)</summary>

```go
package github

import (
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestZALostClaimAndItsSuccessorPublishTogether(t *testing.T) {
	reads := newOverlappingReads(t)
	lost := reads.claim(t, "private.go")
	exec(t, reads.database, `update duty_holds set expires_at = now()`)
	next := reads.claim(t, "private.go")
	ctx := t.Context()
	tx, err := reads.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	answered := make(chan error, 1)
	var ended error
	err = store.AsOwner(ctx, tx, OwnerPublishesSnippetRead, func(tx pgx.Tx) error {
		check := func() error { return next.held.Check(ctx, tx) }
		generation := func() error {
			var g int64
			return tx.QueryRow(ctx, `select generation from github_repository_generations where repository = $1 for update`, reads.repository).Scan(&g)
		}
		steps := []func() error{check, generation}
		if os.Getenv("GENERATION_FIRST") != "" {
			steps = []func() error{generation, check}
		}
		for _, step := range steps {
			if err := step(); err != nil {
				return err
			}
		}
		go func() {
			_, err := Publish(ctx, reads.database.Pool, lost, Publication{RepositoryID: 7, Decision: &Decision{Visibility: Private, DecidedAt: lost.StartedAt}})
			answered <- err
		}()
		for waiting := 0; waiting == 0; time.Sleep(10 * time.Millisecond) {
			if err := tx.QueryRow(ctx, `select count(*) from pg_locks where not granted`).Scan(&waiting); err != nil {
				return err
			}
		}
		ended = next.held.End(ctx, tx)
		return ended
	})
	t.Logf("the successor ends its claim: %v", ended)
	if err == nil {
		err = tx.Commit(ctx)
	} else {
		_ = tx.Rollback(ctx)
	}
	late := <-answered
	t.Logf("the lost claim publishes: %v", late)
	if err != nil || late != nil {
		t.Errorf("one of the two reads fails: successor %v, lost claim %v", err, late)
	}
}
```

</details>

<details><summary>Tests of point 3 and of the replaced repository</summary>

```go
package github

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestZReplaced(t *testing.T) {
	commit, repository := strings.Repeat("a", 40), "acme/widgets"
	for _, row := range []struct {
		name string
		run  func(t *testing.T, claim func(string) ReadClaim, publish func(ReadClaim, string, int64, Visibility), event func(int64)) string
	}{
		{"one after the other", func(t *testing.T, claim func(string) ReadClaim, publish func(ReadClaim, string, int64, Visibility), event func(int64)) string {
			publish(claim("private.go"), "private.go", 7, Private)
			publish(claim("new.go"), "new.go", 8, Public)
			return "private.go"
		}},
		{"two that overlap, then a third", func(t *testing.T, claim func(string) ReadClaim, publish func(ReadClaim, string, int64, Visibility), event func(int64)) string {
			second, first := claim("new.go"), claim("private.go")
			publish(first, "private.go", 7, Private)
			publish(second, "new.go", 8, Public)
			publish(claim("new2.go"), "new2.go", 8, Public)
			return "private.go"
		}},
		{"an event of the new repository comes while its first read runs", func(t *testing.T, claim func(string) ReadClaim, publish func(ReadClaim, string, int64, Visibility), event func(int64)) string {
			publish(claim("old.go"), "old.go", 7, Public)
			c := claim("new.go")
			event(8)
			publish(c, "new.go", -8, Public)
			return "new.go"
		}},
		{"the same after two that overlap", func(t *testing.T, claim func(string) ReadClaim, publish func(ReadClaim, string, int64, Visibility), event func(int64)) string {
			first, second := claim("old.go"), claim("new.go")
			publish(first, "old.go", 7, Public)
			publish(second, "new.go", 8, Public)
			c := claim("new2.go")
			event(8)
			publish(c, "new2.go", -8, Public)
			return "new2.go"
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			generation := func() int64 {
				a, err := Authority(t.Context(), database.Pool, repository, Reader{})
				if err != nil {
					t.Fatal(err)
				}
				return a.Generation
			}
			seen := int64(0)
			claim := func(path string) ReadClaim {
				c, won, err := Claim(t.Context(), database.Pool, repository, CacheKey(repository, path))
				if err != nil || !won {
					t.Fatal(won, err)
				}
				seen = generation()
				return c
			}
			publish := func(c ReadClaim, path string, id int64, v Visibility) {
				g := generation()
				if id < 0 {
					id, g = -id, seen
				}
				ok, err := Publish(t.Context(), database.Pool, c, Publication{Generation: g, RepositoryID: id,
					Decision: &Decision{Visibility: v, DecidedAt: c.StartedAt, Generation: g}, Files: []File{{Commit: commit, Path: path, Content: "x"}}})
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("publish %s of %d %s at generation %d: %t", path, id, v, g, ok)
			}
			event := func(id int64) { endAuthorityForTest(t, database, AuthorityChange{RepositoryIDs: []int64{id}}) }
			path := row.run(t, claim, publish, event)
			a, err := Authority(t.Context(), database.Pool, repository, Reader{})
			if err != nil {
				t.Fatal(err)
			}
			_, held, err := FileForNobody(t.Context(), database.Pool, repository, commit, path)
			if verdict, _ := Judge(a.State); verdict == Serve && held {
				t.Errorf("everyone gets %s (%v)", path, err)
			}
		})
	}
}
```

</details>


<!-- legion-key: 2e6c60403a6c9aca -->
