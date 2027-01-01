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

func (r overlappingReads) servesAnyone(t *testing.T, path string) bool {
	t.Helper()
	authority, err := Authority(t.Context(), r.database.Pool, r.repository, Reader{})
	if err != nil {
		t.Fatal(err)
	}
	_, held, err := FileForNobody(t.Context(), r.database.Pool, r.repository, r.commit, path)
	if err != nil {
		t.Fatal(err)
	}
	verdict, _ := Judge(authority.State)
	return held && verdict == Serve
}

func TestAReadThatLearnsItsRepositoryIsPrivateServesNobodyWithoutAccess(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T, reads overlappingReads, private, public ReadClaim)
	}{
		{"the public answer is stored first", func(t *testing.T, reads overlappingReads, private, public ReadClaim) {
			reads.publish(t, public, "public.go", 0, Public)
			reads.publish(t, private, "private.go", 0, Private)
		}},
		{"the public answer is stored last", func(t *testing.T, reads overlappingReads, private, public ReadClaim) {
			reads.publish(t, private, "private.go", 0, Private)
			reads.publish(t, public, "public.go", 0, Public)
		}},
		{"an event ends the evidence and the public answer is stored first", func(t *testing.T, reads overlappingReads, private, public ReadClaim) {
			endAuthorityForTest(t, reads.database, AuthorityChange{RepositoryIDs: []int64{7}})
			reads.publish(t, public, "public.go", 1, Public)
			reads.publish(t, private, "private.go", 0, Private)
		}},
		{"an event ends the evidence and the public answer is stored last", func(t *testing.T, reads overlappingReads, private, public ReadClaim) {
			endAuthorityForTest(t, reads.database, AuthorityChange{RepositoryIDs: []int64{7}})
			reads.publish(t, private, "private.go", 0, Private)
			reads.publish(t, public, "public.go", 1, Public)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reads := newOverlappingReads(t)
			private := reads.claim(t, "private.go")
			public := reads.claim(t, "public.go")
			row.run(t, reads, private, public)
			if reads.servesAnyone(t, "private.go") {
				t.Error("a reader with no GitHub account gets the file of the read that learned the repository is private")
			}
		})
	}
}

func TestTwoOverlappingReadsThatBothFindTheRepositoryPublicStoreBothFiles(t *testing.T) {
	t.Parallel()
	reads := newOverlappingReads(t)
	first, second := reads.claim(t, "first.go"), reads.claim(t, "second.go")
	for path, c := range map[string]ReadClaim{"second.go": second, "first.go": first} {
		if !reads.publish(t, c, path, 0, Public) {
			t.Errorf("the read of %s is not published, though both reads found the repository public", path)
		}
	}
	for _, path := range []string{"first.go", "second.go"} {
		if !reads.servesAnyone(t, path) {
			t.Errorf("%s is not served from the store, though both reads found the repository public", path)
		}
	}
}

func TestAReadThatAnotherReadContradictedIsStoredOnceItHasAskedAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ stored, late Visibility }{{Public, Private}, {Private, Public}} {
		t.Run(string(row.late)+" after "+string(row.stored), func(t *testing.T) {
			t.Parallel()
			reads := newOverlappingReads(t)
			late, other := reads.claim(t, "late.go"), reads.claim(t, "other.go")
			if !reads.publish(t, other, "other.go", 0, row.stored) {
				t.Fatal("the first answer is not published")
			}
			if reads.publish(t, late, "late.go", 0, row.late) {
				t.Error("a read is published whose answer contradicts one that was stored while it ran")
			}
			if _, held, err := FileForNobody(t.Context(), reads.database.Pool, reads.repository, reads.commit, "late.go"); err != nil || held {
				t.Errorf("the contradicted read's file is stored: %t %v", held, err)
			}
			if !reads.publish(t, reads.claim(t, "late.go"), "late.go", 0, row.late) {
				t.Error("the read that asked again is not published")
			}
			if serves, want := reads.servesAnyone(t, "late.go"), row.late == Public; serves != want {
				t.Errorf("after the second answer, %s, the store serves everybody: %t, want %t", row.late, serves, want)
			}
		})
	}
}
