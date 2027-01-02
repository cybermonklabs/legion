package github

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestZStress(t *testing.T) {
	database := storetest.Open(t)
	pool, commit := database.Pool, strings.Repeat("a", 40)
	names, pad := []string{"acme/one", "acme/two"}, strings.Repeat("x", 3<<20)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	var mu sync.Mutex
	problems := map[string]int{}
	problem := func(format string, args ...any) { mu.Lock(); defer mu.Unlock(); problems[fmt.Sprintf(format, args...)]++ }
	failed := func(what string, err error) {
		if ctx.Err() != nil {
			return
		}
		var pg *pgconn.PgError
		if errors.As(err, &pg) {
			problem("%s: SQLSTATE %s", what, pg.Code)
		} else {
			problem("%s: %v", what, err)
		}
	}
	var published, lost, held, served, passes atomic.Int64
	idOf := func(content string) int64 { head, _, _ := strings.Cut(content, "\n"); id, _ := strconv.ParseInt(head, 10, 64); return id }
	var all sync.WaitGroup
	each := func(n int, step func(*rand.Rand)) {
		for i := range n {
			all.Add(1)
			go func() {
				defer all.Done()
				r := rand.New(rand.NewPCG(uint64(i), uint64(n)))
				for ctx.Err() == nil {
					step(r)
				}
			}()
		}
	}
	pathOf := func(r *rand.Rand) string { return fmt.Sprintf("p%d", r.IntN(8)) }
	each(12, func(r *rand.Rand) {
		name, path := names[r.IntN(2)], pathOf(r)
		key := CacheKey(name, path)
		c, won, err := Claim(ctx, pool, name, key)
		if err != nil {
			failed("claim", err)
			return
		}
		if !won {
			time.Sleep(time.Millisecond)
			return
		}
		a, err := Authority(ctx, pool, name, Reader{})
		if err != nil {
			failed("authority", err)
			return
		}
		id, visibility := int64(7), Private
		if r.IntN(2) == 0 {
			id, visibility = 8, Public
		}
		if r.IntN(5) == 0 {
			if _, err := pool.Exec(ctx, `update duty_holds set expires_at = now() where name = $1`, SnippetClaimPrefix+key); err != nil {
				failed("lapse", err)
			}
		}
		time.Sleep(time.Duration(r.IntN(4000)) * time.Microsecond)
		result := Publication{Generation: a.Generation, RepositoryID: id, Decision: &Decision{Visibility: visibility, DecidedAt: c.StartedAt, Generation: a.Generation},
			Files: []File{{Commit: commit, Path: path, Content: fmt.Sprintf("%d\n", id) + pad}}, Blob: "main/" + path, ResolvedAt: time.Now()}
		if r.IntN(8) == 0 {
			result = Publication{Generation: a.Generation, Decision: &Decision{DecidedAt: c.StartedAt, Generation: a.Generation}}
		}
		ok, err := Publish(ctx, pool, c, result)
		switch {
		case err != nil:
			failed("publish", err)
			_ = Release(context.WithoutCancel(ctx), pool, c)
		case ok:
			published.Add(1)
		default:
			lost.Add(1)
		}
	})
	each(10, func(r *rand.Rand) {
		name, path := names[r.IntN(2)], pathOf(r)
		var f File
		var have bool
		var err error
		if r.IntN(2) == 0 {
			f, have, err = FileForNobody(ctx, pool, name, commit, path)
		} else {
			f, _, have, err = BranchForNobody(ctx, pool, name, "main/"+path, time.Now())
		}
		if err != nil {
			failed("read a file", err)
			return
		}
		if !have {
			return
		}
		held.Add(1)
		if id := idOf(f.Content); id != f.RepositoryID {
			problem("a file of %d is read under the id %d", id, f.RepositoryID)
		}
		a, err := Authority(ctx, pool, name, Reader{})
		if err != nil {
			failed("authority", err)
			return
		}
		if verdict, _ := Judge(a.State); verdict == Serve && f.RepositoryID == a.RepositoryID {
			served.Add(1)
			if id := idOf(f.Content); id != 8 {
				problem("everyone gets a line of the private repository %d", id)
			}
		}
	})
	each(1, func(r *rand.Rand) {
		var wrong int
		if err := pool.QueryRow(ctx, `select count(*) from github_snippet_files f join github_repository_visibility v using (repository)
			where split_part(left(f.content, 4), chr(10), 1) <> v.repository_id::text`).Scan(&wrong); err != nil {
			failed("look", err)
		} else if wrong > 0 {
			problem("stored files stand under another id than their own")
		}
		passes.Add(1)
		time.Sleep(3 * time.Millisecond)
	})
	each(1, func(r *rand.Rand) {
		time.Sleep(15 * time.Millisecond)
		tx, err := pool.Begin(ctx)
		if err != nil {
			failed("event", err)
			return
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		if _, err := EndAuthority(ctx, tx, AuthorityChange{RepositoryIDs: []int64{7 + int64(r.IntN(2))}}); err != nil {
			failed("event", err)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			failed("event", err)
		}
	})
	all.Wait()
	t.Logf("published %d, lost %d, files read %d, served to everyone %d, looks %d", published.Load(), lost.Load(), held.Load(), served.Load(), passes.Load())
	if published.Load() < 200 || lost.Load() < 20 || held.Load() < 200 || served.Load() < 20 {
		t.Error("too little happened to say anything")
	}
	for what, count := range problems {
		t.Errorf("%d times: %s", count, what)
	}
}
