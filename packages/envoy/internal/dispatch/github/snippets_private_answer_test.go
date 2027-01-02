package github

import (
	"context"
	"io/fs"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

type overlappingReads struct {
	database     *store.Store
	repository   string
	repositoryID int64
	commit       string
}

func newOverlappingReads(t *testing.T) overlappingReads {
	t.Helper()
	return overlappingReads{database: storetest.Open(t), repository: "acme/widgets", repositoryID: 7, commit: strings.Repeat("a", 40)}
}

func (r overlappingReads) claim(t *testing.T, path string) ReadClaim {
	t.Helper()
	c, won, err := Claim(t.Context(), r.database.Pool, r.repository, CacheKey(r.repository, "main/"+path))
	if err != nil || !won {
		t.Fatalf("claim the read of %s: %v %v", path, won, err)
	}
	return c
}

func (r overlappingReads) send(ctx context.Context, c ReadClaim, path string, generation int64, visibility Visibility) (bool, error) {
	return Publish(ctx, r.database.Pool, c, Publication{
		Generation:   generation,
		RepositoryID: r.repositoryID,
		Decision:     &Decision{Visibility: visibility, DecidedAt: c.StartedAt, Generation: generation},
		Files:        []File{{Commit: r.commit, Path: path, Content: "the lines of " + path}},
	})
}

func (r overlappingReads) of(repositoryID int64) overlappingReads {
	r.repositoryID = repositoryID
	return r
}

func (r overlappingReads) publishUnreadable(t *testing.T, c ReadClaim, generation int64) {
	t.Helper()
	if published, err := Publish(t.Context(), r.database.Pool, c, Publication{
		Generation: generation, Decision: &Decision{DecidedAt: c.StartedAt, Generation: generation},
	}); err != nil || !published {
		t.Fatalf("publish an answer without a repository: %v %v", published, err)
	}
}

func (r overlappingReads) publish(t *testing.T, c ReadClaim, path string, generation int64, visibility Visibility) bool {
	t.Helper()
	published, err := r.send(t.Context(), c, path, generation, visibility)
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
	endAuthorityForTest(t, r.database, AuthorityChange{RepositoryIDs: []int64{r.repositoryID}})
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

func TestANameThatPassesToAnotherRepositoryTakesNoFileAlong(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T, before, after overlappingReads)
		held bool
		want Verdict
	}{
		{name: "one read after the other", run: func(t *testing.T, before, after overlappingReads) {
			before.publish(t, before.claim(t, "old.go"), "old.go", 0, Private)
			after.publish(t, after.claim(t, "new.go"), "new.go", 0, Public)
		}, want: AskVisibility},
		{name: "two reads that overlap", run: func(t *testing.T, before, after overlappingReads) {
			second, first := after.claim(t, "new.go"), before.claim(t, "old.go")
			before.publish(t, first, "old.go", 0, Private)
			after.publish(t, second, "new.go", 0, Public)
		}, want: AskVisibility},
		{name: "a read that lost its claim", run: func(t *testing.T, before, after overlappingReads) {
			lost := after.claim(t, "old.go")
			exec(t, before.database, `update duty_holds set expires_at = now()`)
			before.publish(t, before.claim(t, "old.go"), "old.go", 0, Private)
			after.publish(t, lost, "old.go", 0, Public)
		}, want: AskVisibility},
		{name: "an answer without a repository between the two", run: func(t *testing.T, before, after overlappingReads) {
			before.publish(t, before.claim(t, "old.go"), "old.go", 0, Private)
			before.publishUnreadable(t, before.claim(t, "free.go"), 0)
			after.publish(t, after.claim(t, "new.go"), "new.go", 0, Public)
		}, want: AskVisibility},
		{name: "the same repository after an answer without one", run: func(t *testing.T, before, _ overlappingReads) {
			before.publish(t, before.claim(t, "old.go"), "old.go", 0, Private)
			before.publishUnreadable(t, before.claim(t, "free.go"), 0)
			before.publish(t, before.claim(t, "other.go"), "other.go", 0, Public)
		}, held: true, want: Serve},
		{name: "a stored file without a stored visibility", run: func(t *testing.T, before, after overlappingReads) {
			before.publish(t, before.claim(t, "old.go"), "old.go", 0, Private)
			exec(t, before.database, `delete from github_repository_visibility`)
			exec(t, before.database, `update github_repository_generations set repository_id = null`)
			after.publish(t, after.claim(t, "new.go"), "new.go", 0, Public)
		}, want: AskVisibility},
		{name: "a stored file whose stored visibility names no repository", run: func(t *testing.T, before, after overlappingReads) {
			before.publish(t, before.claim(t, "old.go"), "old.go", 0, Private)
			exec(t, before.database, `update github_repository_visibility set repository_id = 0, visibility = ''`)
			exec(t, before.database, `update github_repository_generations set repository_id = null`)
			after.publish(t, after.claim(t, "new.go"), "new.go", 0, Public)
		}, want: AskVisibility},
		{name: "an event of the new repository while its first read runs", run: func(t *testing.T, before, after overlappingReads) {
			before.publish(t, before.claim(t, "old.go"), "old.go", 0, Public)
			first := after.claim(t, "new.go")
			after.event(t)
			after.publish(t, first, "new.go", 0, Public)
		}, want: AskVisibility},
		{name: "an event of the new repository while its second read runs", run: func(t *testing.T, before, after overlappingReads) {
			before.publish(t, before.claim(t, "old.go"), "old.go", 0, Public)
			after.publish(t, after.claim(t, "new.go"), "new.go", 0, Public)
			second := after.claim(t, "next.go")
			after.event(t)
			after.publish(t, second, "next.go", 1, Public)
		}, want: AskVisibility},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			before := newOverlappingReads(t)
			row.run(t, before, before.of(8))
			file, held, err := FileForNobody(t.Context(), before.database.Pool, before.repository, before.commit, "old.go")
			if err != nil || held != row.held || held && file.RepositoryID != before.repositoryID {
				t.Errorf("the file of the repository that had the name: held %v with the repository id %d, error %v; want held %v", held, file.RepositoryID, err, row.held)
			}
			if verdict := before.verdictForAnyone(t); verdict != row.want {
				t.Errorf("the verdict for a reader with no GitHub account is %d, want %d", verdict, row.want)
			}
		})
	}
}

func TestALostReadAndTheReadThatTookOverBothStoreTheirAnswersAtOnce(t *testing.T) {
	t.Parallel()
	reads := newOverlappingReads(t)
	lost := reads.claim(t, "private.go")
	exec(t, reads.database, `update duty_holds set expires_at = now()`)
	successor := reads.claim(t, "private.go")
	held, err := reads.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback(context.WithoutCancel(t.Context()))
	if _, err := held.Exec(t.Context(), `select from github_repository_generations where repository = $1 for update`, reads.repository); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		published bool
		err       error
	}
	start := func(name string, c ReadClaim, learned Visibility, waiting int) <-chan answer {
		answered := make(chan answer, 1)
		go func() {
			published, err := reads.send(t.Context(), c, "private.go", 0, learned)
			answered <- answer{published, err}
		}()
		testwait.Eventually(t, name+" to wait for the repository's generation", func() bool {
			var count int
			err := reads.database.Pool.QueryRow(t.Context(), lockwaittest.CountWaiting).Scan(&count)
			return err == nil && count == waiting
		})
		return answered
	}
	successorAnswered := start("the read that took over", successor, Public, 1)
	lostAnswered := start("the read that lost its claim", lost, Private, 2)
	if err := held.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the read that took over to be stored", successorAnswered); got.err != nil || !got.published {
		t.Errorf("the read that took over: published %v, error %v", got.published, got.err)
	}
	if got := testwait.Receive(t, "the lost read's answer to be stored", lostAnswered); got.err != nil || got.published {
		t.Errorf("the read that lost its claim: published %v, error %v", got.published, got.err)
	}
	if verdict := reads.verdictForAnyone(t); verdict != AskVisibility {
		t.Errorf("the verdict for a reader with no GitHub account is %d, want %d: ask again", verdict, AskVisibility)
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

func TestTheMigrationThatEndsGitHubsAnswersLeavesNothingToServe(t *testing.T) {
	t.Parallel()
	reads := newOverlappingReads(t)
	_, reader := linkedReader(t, reads.database)
	c := reads.claim(t, "main.go")
	if published, err := Publish(t.Context(), reads.database.Pool, c, Publication{
		RepositoryID: reads.repositoryID, Decision: &Decision{Visibility: Public, DecidedAt: c.StartedAt},
		Reader: &reader.Key, Proof: &Proof{Granted: true, MadeAt: c.StartedAt},
		Files: []File{{Commit: reads.commit, Path: "main.go", Content: "package main"}}, Blob: "main/main.go", ResolvedAt: c.StartedAt,
	}); err != nil || !published {
		t.Fatalf("publish the answer of a public repository: %v %v", published, err)
	}
	type standing struct {
		public, proved bool
		rows           snippetRows
	}
	stands := func() standing {
		t.Helper()
		authority, err := Authority(t.Context(), reads.database.Pool, reads.repository, reader)
		if err != nil {
			t.Fatal(err)
		}
		return standing{reads.verdictForAnyone(t) == Serve, authority.Proof != nil, countSnippetRows(t, t.Context(), reads.database.Pool)}
	}
	before := stands()
	if !before.public || !before.proved || before.rows.files != 1 || before.rows.refs != 1 {
		t.Fatalf("before the migration %+v stands, want the public answer, the proof, the file and the branch", before)
	}
	listener, err := reads.database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Release()
	if _, err := listener.Exec(t.Context(), "listen "+AuthorityChannel); err != nil {
		t.Fatal(err)
	}
	migration, err := fs.ReadFile(store.Migrations(), "migrations/20270102050300_github_answers_ended.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(t, reads.database, string(migration))
	after := stands()
	if after.public || after.proved || after.rows.files != 0 || after.rows.refs != 0 {
		t.Errorf("after the migration %+v stands, want nothing that a reader can be served", after)
	}
	if _, err := listener.Conn().WaitForNotification(testwait.Context(t)); err != nil {
		t.Errorf("no server is told to drop its copies: %v", err)
	}
}
