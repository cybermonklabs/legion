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
