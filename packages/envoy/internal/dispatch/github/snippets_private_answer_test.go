package github

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type overlappingReads struct {
	database   *store.Store
	repository string
	commit     string
}

func newOverlappingReads(t *testing.T) overlappingReads {
	t.Helper()
	return overlappingReads{database: storetest.Open(t), repository: "acme/widgets", commit: strings.Repeat("a", 40)}
}

func (r overlappingReads) claim(t *testing.T, path string) ReadClaim {
	t.Helper()
	c, won, err := Claim(t.Context(), r.database.Pool, r.repository, CacheKey(r.repository, "main/"+path))
	if err != nil || !won {
		t.Fatalf("claim the read of %s: %v %v", path, won, err)
	}
	return c
}

func (r overlappingReads) publish(t *testing.T, c ReadClaim, path string, generation int64, visibility Visibility) bool {
	t.Helper()
	published, err := Publish(t.Context(), r.database.Pool, c, Publication{
		Generation:   generation,
		RepositoryID: 7,
		Decision:     &Decision{Visibility: visibility, DecidedAt: c.StartedAt, Generation: generation},
		Files:        []File{{Commit: r.commit, Path: path, Content: "the lines of " + path}},
	})
	if err != nil {
		t.Fatalf("publish the read of %s: %v", path, err)
	}
	return published
}

func (r overlappingReads) verdictForAnyone(t *testing.T) Verdict {
	t.Helper()
	authority, err := Authority(t.Context(), r.database.Pool, r.repository, Reader{})
	if err != nil {
		t.Fatal(err)
	}
	verdict, _ := Judge(authority.State)
	return verdict
}

func (r overlappingReads) event(t *testing.T) {
	t.Helper()
	endAuthorityForTest(t, r.database, AuthorityChange{RepositoryIDs: []int64{7}})
}

func TestOverlappingReadsThatDisagreeMakeEveryReaderAskGitHubAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T, reads overlappingReads)
	}{
		{"the public answer is stored first", func(t *testing.T, reads overlappingReads) {
			private, public := reads.claim(t, "private.go"), reads.claim(t, "public.go")
			reads.publish(t, public, "public.go", 0, Public)
			reads.publish(t, private, "private.go", 0, Private)
		}},
		{"the later read learns that the repository is private", func(t *testing.T, reads overlappingReads) {
			public, private := reads.claim(t, "public.go"), reads.claim(t, "private.go")
			reads.publish(t, public, "public.go", 0, Public)
			reads.publish(t, private, "private.go", 0, Private)
		}},
		{"the private answer is stored first", func(t *testing.T, reads overlappingReads) {
			private, public := reads.claim(t, "private.go"), reads.claim(t, "public.go")
			reads.publish(t, private, "private.go", 0, Private)
			reads.publish(t, public, "public.go", 0, Public)
		}},
		{"an event comes between and the public answer is stored first", func(t *testing.T, reads overlappingReads) {
			private, public := reads.claim(t, "private.go"), reads.claim(t, "public.go")
			reads.event(t)
			reads.publish(t, public, "public.go", 1, Public)
			reads.publish(t, private, "private.go", 0, Private)
		}},
		{"an event comes between and the private answer is stored first", func(t *testing.T, reads overlappingReads) {
			private, public := reads.claim(t, "private.go"), reads.claim(t, "public.go")
			reads.event(t)
			reads.publish(t, private, "private.go", 0, Private)
			reads.publish(t, public, "public.go", 1, Public)
		}},
		{"a private answer that began earlier agrees with the stored one", func(t *testing.T, reads overlappingReads) {
			private := reads.claim(t, "private.go")
			reads.publish(t, reads.claim(t, "other.go"), "other.go", 0, Private)
			public := reads.claim(t, "public.go")
			reads.publish(t, private, "private.go", 0, Private)
			reads.publish(t, public, "public.go", 0, Public)
		}},
		{"a private answer that began earlier replaces one from before an event", func(t *testing.T, reads overlappingReads) {
			private := reads.claim(t, "private.go")
			reads.publish(t, reads.claim(t, "other.go"), "other.go", 0, Public)
			reads.event(t)
			public := reads.claim(t, "public.go")
			reads.publish(t, private, "private.go", 1, Private)
			reads.publish(t, public, "public.go", 1, Public)
		}},
		{"a public answer from before an event comes before a private one from after it", func(t *testing.T, reads overlappingReads) {
			public := reads.claim(t, "public.go")
			reads.event(t)
			private := reads.claim(t, "private.go")
			reads.publish(t, public, "public.go", 0, Public)
			reads.publish(t, private, "private.go", 1, Private)
		}},
		{"the read that learned private has lost its claim", func(t *testing.T, reads overlappingReads) {
			private := reads.claim(t, "private.go")
			exec(t, reads.database, `update duty_holds set expires_at = now()`)
			reads.publish(t, reads.claim(t, "private.go"), "private.go", 0, Public)
			if reads.publish(t, private, "private.go", 0, Private) {
				t.Error("a read that lost its claim is published")
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reads := newOverlappingReads(t)
			row.run(t, reads)
			if verdict := reads.verdictForAnyone(t); verdict != AskVisibility {
				t.Fatalf("the verdict for a reader with no GitHub account is %d, want %d: ask again", verdict, AskVisibility)
			}
			authority, err := Authority(t.Context(), reads.database.Pool, reads.repository, Reader{})
			if err != nil {
				t.Fatal(err)
			}
			for _, next := range []struct {
				learned Visibility
				want    Verdict
			}{{Private, Deny}, {Public, Serve}} {
				if !reads.publish(t, reads.claim(t, "next.go"), "next.go", authority.Generation, next.learned) {
					t.Fatalf("the next read, which learns %s, is not published", next.learned)
				}
				if verdict := reads.verdictForAnyone(t); verdict != next.want {
					t.Errorf("after the next read learned %s, the verdict for a reader with no GitHub account is %d, want %d", next.learned, verdict, next.want)
				}
			}
		})
	}
}

func TestTwoOverlappingReadsThatBothFindTheRepositoryPublicStoreBothFiles(t *testing.T) {
	t.Parallel()
	for _, order := range [][2]string{{"first.go", "second.go"}, {"second.go", "first.go"}} {
		t.Run(order[0]+" is stored first", func(t *testing.T) {
			t.Parallel()
			reads := newOverlappingReads(t)
			claims := map[string]ReadClaim{}
			for _, path := range []string{"first.go", "second.go"} {
				claims[path] = reads.claim(t, path)
			}
			for _, path := range order {
				if !reads.publish(t, claims[path], path, 0, Public) {
					t.Errorf("the read of %s is not published, though both reads found the repository public", path)
				}
			}
			if verdict := reads.verdictForAnyone(t); verdict != Serve {
				t.Errorf("the verdict for a reader with no GitHub account is %d, want %d: serve", verdict, Serve)
			}
			for _, path := range order {
				if _, held, err := FileForNobody(t.Context(), reads.database.Pool, reads.repository, reads.commit, path); err != nil || !held {
					t.Errorf("%s is not stored: %v", path, err)
				}
			}
		})
	}
}
