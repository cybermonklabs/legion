package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// movedArmSearch is GET /api/v1/search/results for q as login, in project where it is set and in
// every project login may read where it is empty, at cut where it is set; it must answer 200.
func movedArmSearch(t *testing.T, handler http.Handler, q, login, project string, cut *asof.Cut) displaymodel.SearchResponse {
	t.Helper()
	query := url.Values{"q": {q}, "limit": {"50"}}
	if project != "" {
		query.Set("project", project)
	}
	target := "/api/v1/search/results?" + query.Encode()
	if cut != nil {
		target = withAsOf(t, target, *cut)
	}
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
	}
	return decodeBody[displaymodel.SearchResponse](t, response)
}

// movedPosts writes each of bodies as a moved post of issue, of project, as the base writes one
// (baseIssueMessage), each window embedded with the related-words vector of its body
// (embedMovedPostAs), and answers their ids.
func movedPosts(t *testing.T, database *store.Store, issue, project string, bodies ...string) []string {
	t.Helper()
	ids := make([]string, len(bodies))
	for i, body := range bodies {
		ids[i] = baseIssueMessage(t, database, issue, "alice", body)
		embedMovedPostAs(t, database, ids[i], embed.BedrockModel, project, relatedWordsVector(body))
	}
	return ids
}

// movedIndex is what the catalog holds of a project's partition of moved_comment_vectors and of
// that partition's HNSW index, named <partition>_hnsw.
type movedIndex struct {
	// partition is whether the project's partition is attached.
	partition bool
	// present is whether the index exists, and usable whether it is valid, ready and live.
	present, usable bool
	oid, filenode   int64
}

func readMovedIndex(t *testing.T, database *store.Store, project string) movedIndex {
	t.Helper()
	var index movedIndex
	var oid, filenode *int64
	var usable *bool
	err := database.Pool.QueryRow(context.Background(), `
		select x.oid::bigint, pg_relation_filenode(x.oid)::bigint, i.indisvalid and i.indisready and i.indislive
		  from pg_inherits h join pg_class c on c.oid = h.inhrelid
		  left join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || '_hnsw'
		  left join pg_index i on i.indexrelid = x.oid and i.indrelid = c.oid
		 where h.inhparent = 'public.moved_comment_vectors'::regclass and c.relname = moved_comment_vectors_partition_name($1)`,
		project).Scan(&oid, &filenode, &usable)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return index
	case err != nil:
		t.Fatalf("read the moved posts' partition of %s and its index: %v", project, err)
	}
	index.partition = true
	if oid != nil {
		index.present, index.oid, index.filenode = true, *oid, *filenode
		index.usable = usable != nil && *usable
	}
	return index
}

// movedPartitionName is the name of project's partition of moved_comment_vectors.
func movedPartitionName(t *testing.T, database *store.Store, project string) string {
	t.Helper()
	var name string
	if err := database.Pool.QueryRow(context.Background(), `select moved_comment_vectors_partition_name($1)`, project).Scan(&name); err != nil {
		t.Fatalf("name the moved posts' partition of %s: %v", project, err)
	}
	return name
}

// movedCopyPartitions is the partition that holds each copy of post's windows.
func movedCopyPartitions(t *testing.T, database *store.Store, post string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select tableoid::regclass::text from moved_comment_vectors where comment_id = $1::uuid order by id`, post)
	if err != nil {
		t.Fatalf("read the partitions of the copies of %s: %v", post, err)
	}
	partitions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the partitions of the copies of %s: %v", post, err)
	}
	return partitions
}

// requireCopiesIn fails t unless every copy of each of posts is in partition, and each has one.
func requireCopiesIn(t *testing.T, database *store.Store, what, partition string, posts ...string) {
	t.Helper()
	for _, post := range posts {
		held := movedCopyPartitions(t, database, post)
		if len(held) == 0 {
			t.Errorf("%s: moved post %s has no copy", what, post)
		}
		for _, in := range held {
			if in != partition {
				t.Errorf("%s: a copy of moved post %s is in %s, want %s", what, post, in, partition)
			}
		}
	}
}

// movedCopyDone is embeddings_copy.done.
func movedCopyDone(t *testing.T, database *store.Store) bool {
	t.Helper()
	var done bool
	if err := database.Pool.QueryRow(context.Background(), `select done from embeddings_copy`).Scan(&done); err != nil {
		t.Fatalf("read embeddings_copy.done: %v", err)
	}
	return done
}

// makeProjectPrivate gives project to alice and makes it private, so a full member who is not on
// its access list, bob, reads every other project and not it.
func makeProjectPrivate(t *testing.T, database *store.Store, deps Deps, project string) {
	t.Helper()
	ctx := context.Background()
	by := model.Actor{Kind: "user", ID: "alice"}
	accessWrite(t, database, "make "+project+" alice's private project", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(ctx, tx, deps.Events, project, "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(ctx, tx, deps.Events, project, model.ProjectPrivate, by)
		return err
	})
}

// leaveMovedIndexInvalid leaves on project's partition of moved_comment_vectors an index of the
// name its HNSW index takes that is not valid, as a concurrent build cancelled before its end
// leaves one: the build waits for a writer of the partition, and its statement_timeout cancels it
// there, after its index is in the catalog.
func leaveMovedIndexInvalid(t *testing.T, database *store.Store, project string) {
	t.Helper()
	ctx := context.Background()
	partition := movedPartitionName(t, database, project)
	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a writer of %s: %v", partition, err)
	}
	defer func() { _ = writer.Rollback(context.Background()) }()
	if _, err := writer.Exec(ctx, `lock table `+pgx.Identifier{"public", partition}.Sanitize()+` in row exclusive mode`); err != nil {
		t.Fatalf("hold %s as a writer: %v", partition, err)
	}
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the build: %v", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `set statement_timeout = '1s'`); err != nil {
		t.Fatalf("bound the build: %v", err)
	}
	_, err = conn.Exec(ctx, `create index concurrently `+pgx.Identifier{partition + "_hnsw"}.Sanitize()+
		` on `+pgx.Identifier{"public", partition}.Sanitize()+` using hnsw (embedding vector_cosine_ops)`)
	if _, resetErr := conn.Exec(ctx, `reset statement_timeout`); resetErr != nil {
		t.Fatalf("unbind the build's connection: %v", resetErr)
	}
	if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.QueryCanceled {
		t.Fatalf("the build of %s_hnsw ended with %v, want it cancelled by its statement_timeout", partition, err)
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatalf("end the writer of %s: %v", partition, err)
	}
	if index := readMovedIndex(t, database, project); !index.present || index.usable {
		t.Fatalf("after the cancelled build %s holds %+v, want an index that is not valid", partition, index)
	}
}

// requireMovedPath fails t unless the last meaning statement rig's server ran read project's moved
// posts by want, "" for not at all.
func requireMovedPath(t *testing.T, rig *movedMeaningRig, what, project string, want store.MovedCommentVectorPath) {
	t.Helper()
	if path := rig.path(project); path != want {
		t.Errorf("%s: the moved posts' arm read %s by %q, want %q", what, project, path, want)
	}
}

// requireDegraded fails t unless answer is marked want, "" for no mark.
func requireDegraded(t *testing.T, what string, answer displaymodel.SearchResponse, want string) {
	t.Helper()
	if answer.Degraded != want {
		t.Errorf("%s: the answer is marked %q, want %q", what, answer.Degraded, want)
	}
}

// requireEveryMeaningGraph fails t unless meaning_vectors_fill is done and paused and every named
// partition of meaning_vectors holds a valid, ready and live graph, the state in which main's index
// build (BuildMeaningVectorIndexes) builds nothing and takes no build session.
func requireEveryMeaningGraph(t *testing.T, database *store.Store) {
	t.Helper()
	var done, paused bool
	var partitions, unbuilt int
	if err := database.Pool.QueryRow(context.Background(), `
		select f.done, f.paused,
		       (select count(*) from pg_inherits h join pg_class c on c.oid = h.inhrelid
		         where h.inhparent = 'public.meaning_vectors'::regclass and c.relname <> 'meaning_vectors_default'),
		       (select count(*) from pg_inherits h join pg_class c on c.oid = h.inhrelid
		         where h.inhparent = 'public.meaning_vectors'::regclass and c.relname <> 'meaning_vectors_default'
		           and not exists (select from pg_class x join pg_index i on i.indexrelid = x.oid
		                            where x.relnamespace = c.relnamespace and x.relname = c.relname || '_hnsw' and i.indrelid = c.oid
		                              and i.indisvalid and i.indisready and i.indislive))
		  from meaning_vectors_fill f`).Scan(&done, &paused, &partitions, &unbuilt); err != nil {
		t.Fatalf("read meaning_vectors_fill and its graphs: %v", err)
	}
	if !done || !paused || partitions == 0 || unbuilt != 0 {
		t.Fatalf("meaning_vectors_fill done=%t paused=%t, %d partitions of which %d lack their graph; want done, paused and every graph built",
			done, paused, partitions, unbuilt)
	}
}

// TestTheMovedPostsArmWaitsForItsIndex holds the moved posts' arm to reading a project above the
// bound of an exact read through its partition's HNSW index alone, and to leaving it out, its
// answer marked meaning_partial, while that index is not valid; and the index pass to building
// that index once the vector copy has recorded its end, on a build session of its own, whatever
// the state of meaning_vectors_fill, again where a cancelled build left it invalid, and never
// twice, and to settling embeddings_copy.done once no such index is owed.
//   - Skipped: a project above the test bound with its partition and no index records skipped and
//     its answer is marked, while a search of every project by a reader who may not read it, and a
//     search of another project, read nothing of it and are not marked. An index pass while the
//     copy has not ended builds no index and leaves done unset.
//   - Built: with the fill paused and every meaning_vectors graph built, the index pass builds the
//     owed index once the copy has ended, done stays unset until then and sets once it is valid,
//     the read records index and finds the moved post, and a second pass builds nothing.
//   - Invalid: an index a cancelled build left invalid makes the read record skipped and mark its
//     answer until the next pass builds it again, after which it records index.
//   - Exact: a project at or below the bound records exact with no index and no mark; a project
//     that gains its first moved post by a base write is read exactly at once; and a project made
//     after the migration, its copies in the default partition, records exact above the bound.
//   - An index made valid outside the pass, as a build that outlived its process leaves one, sets
//     done at the next pass, which builds nothing.
//
// Production change that fails it: the skip decided over every partition rather than the projects
// the search reads and its caller may read (the reader's and the other project's answers are
// marked); a project above the bound read exactly while its index is not valid, or after it is
// valid (the recorded path); BuildMovedCommentVectorIndexes without its gate on
// embeddings_copy.ended (an index built before the copy ended), or leaving an index a cancelled
// build left invalid as it is (the project stays skipped); SettleMovedEmbeddingsCopy setting done
// once the copy ends alone (done set with an index owed); or the index pass settling the copy only
// after a build of its own (done never set).
func TestTheMovedPostsArmWaitsForItsIndex(t *testing.T) {
	t.Parallel()
	const (
		near, nearer = "The bobcat crossed the survey line at dawn.", "A bobcat was heard at night."
		query        = "lynx"
	)

	t.Run("skipped while its index is owed, for its own readers alone", func(t *testing.T) {
		t.Parallel()
		rig := newMovedMeaningRig(t, testServerOptions{movedVectorExactBound: 1}, "WAITA")
		big := movedPosts(t, rig.database, rig.issue, rig.project, near, nearer)
		const other = "WAITO"
		otherPost := movedPosts(t, rig.database, createInteractionIssue(t, rig.handler, other, "Shore gear", "Notes of the shore.").Key,
			other, "A bobcat walked the shore.")[0]
		seedMember(t, rig.database, rig.deps, "bob", "full", "")
		makeProjectPrivate(t, rig.database, rig.deps, rig.project)

		rig.indexPass(t)
		index := readMovedIndex(t, rig.database, rig.project)
		if !index.partition {
			t.Fatalf("after the index pass %s has no partition of its own: %+v", rig.project, index)
		}
		if index.present {
			t.Errorf("the index pass built %s's index while the copy has not recorded its end: %+v", rig.project, index)
		}
		if movedCopyDone(t, rig.database) {
			t.Error("embeddings_copy.done is set while the copy has not recorded its end")
		}

		answer := movedArmSearch(t, rig.handler, query, "alice", rig.project, nil)
		requireMovedPath(t, rig, "alice's search of "+rig.project, rig.project, store.MovedCommentVectorSkipped)
		requireDegraded(t, "alice's search of "+rig.project, answer, contracts.SearchDegradedMeaningPartial)
		for _, post := range big {
			requireNotFound(t, "alice's search of "+rig.project+", which skips its moved posts", answer, post)
		}

		answer = movedArmSearch(t, rig.handler, query, "bob", "", nil)
		requireMovedPath(t, rig, "bob's search of every project", rig.project, "")
		requireMovedPath(t, rig, "bob's search of every project", other, store.MovedCommentVectorExact)
		requireDegraded(t, "bob's search of every project, who may not read "+rig.project, answer, "")
		requireFoundByMeaning(t, "bob's search of every project", answer, otherPost)

		answer = movedArmSearch(t, rig.handler, query, "alice", other, nil)
		requireMovedPath(t, rig, "alice's search of "+other, rig.project, "")
		requireMovedPath(t, rig, "alice's search of "+other, other, store.MovedCommentVectorExact)
		requireDegraded(t, "alice's search of "+other, answer, "")
		requireFoundByMeaning(t, "alice's search of "+other, answer, otherPost)
	})

	t.Run("built once the copy ends, on its own session while the fill is paused, then walked", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		rig := newMovedMeaningRig(t, testServerOptions{movedVectorExactBound: 1}, "WAITB")
		big := movedPosts(t, rig.database, rig.issue, rig.project, near, nearer)
		if err := rig.database.EnsureMovedCommentVectorPartitions(ctx); err != nil {
			t.Fatalf("give each project its partition of moved_comment_vectors: %v", err)
		}
		if err := rig.database.EnsureMeaningVectorPartitions(ctx); err != nil {
			t.Fatalf("give each project its partition of meaning_vectors: %v", err)
		}
		if _, err := rig.database.BuildMeaningVectorIndexes(ctx); err != nil {
			t.Fatalf("build the graphs of meaning_vectors: %v", err)
		}
		seedExec(t, rig.database, "pause the meaning vector fill", `update meaning_vectors_fill set paused = true`)
		requireEveryMeaningGraph(t, rig.database)
		if index := readMovedIndex(t, rig.database, rig.project); !index.partition || index.present {
			t.Fatalf("before the copy ends %s holds %+v, want its partition and no index", rig.project, index)
		}

		if rig.copyDone(t) || movedCopyDone(t, rig.database) {
			t.Errorf("embeddings_copy.done is set once the copy ended while %s, above the bound, has no valid index", rig.project)
		}
		rig.indexPass(t)
		index := readMovedIndex(t, rig.database, rig.project)
		if !index.usable {
			t.Fatalf("with meaning_vectors_fill paused and every graph built, the index pass left %s with %+v, want a valid index", rig.project, index)
		}
		if !movedCopyDone(t, rig.database) {
			t.Error("embeddings_copy.done is unset after the index pass made the owed index valid")
		}

		answer := movedArmSearch(t, rig.handler, query, "alice", rig.project, nil)
		requireMovedPath(t, rig, "once the index is valid", rig.project, store.MovedCommentVectorIndex)
		requireDegraded(t, "once the index is valid", answer, "")
		for _, post := range big {
			requireFoundByMeaning(t, "once the index is valid", answer, post)
		}

		rig.indexPass(t)
		if again := readMovedIndex(t, rig.database, rig.project); again.oid != index.oid || again.filenode != index.filenode || !again.usable {
			t.Errorf("a second index pass left %s's index as %+v, after %+v: it built it again", rig.project, again, index)
		}
	})

	t.Run("an index a cancelled build left invalid is built again by the next pass", func(t *testing.T) {
		t.Parallel()
		rig := newMovedMeaningRig(t, testServerOptions{movedVectorExactBound: 1}, "WAITC")
		big := movedPosts(t, rig.database, rig.issue, rig.project, near, nearer)
		if err := rig.database.EnsureMovedCommentVectorPartitions(context.Background()); err != nil {
			t.Fatalf("give each project its partition of moved_comment_vectors: %v", err)
		}
		rig.copyDone(t)
		leaveMovedIndexInvalid(t, rig.database, rig.project)

		answer := movedArmSearch(t, rig.handler, query, "alice", rig.project, nil)
		requireMovedPath(t, rig, "with the index invalid", rig.project, store.MovedCommentVectorSkipped)
		requireDegraded(t, "with the index invalid", answer, contracts.SearchDegradedMeaningPartial)
		for _, post := range big {
			requireNotFound(t, "with the index invalid", answer, post)
		}

		rig.indexPass(t)
		if index := readMovedIndex(t, rig.database, rig.project); !index.usable {
			t.Errorf("after the next index pass %s holds %+v, want a valid index", rig.project, index)
		}
		answer = movedArmSearch(t, rig.handler, query, "alice", rig.project, nil)
		requireMovedPath(t, rig, "after the next index pass", rig.project, store.MovedCommentVectorIndex)
		requireDegraded(t, "after the next index pass", answer, "")
		for _, post := range big {
			requireFoundByMeaning(t, "after the next index pass", answer, post)
		}
	})

	t.Run("read exactly where no index is owed", func(t *testing.T) {
		t.Parallel()
		rig := newMovedMeaningRig(t, testServerOptions{movedVectorExactBound: 1}, "WAITD")
		small := movedPosts(t, rig.database, rig.issue, rig.project, near)[0]
		const fresh, late = "WAITF", "WAITL"
		freshIssue := createInteractionIssue(t, rig.handler, fresh, "Road gear", "Notes of the road.").Key
		rig.copyDone(t)
		rig.indexPass(t)

		if index := readMovedIndex(t, rig.database, rig.project); !index.partition || index.present {
			t.Errorf("%s, at the bound, holds %+v after the index pass, want its partition and no index", rig.project, index)
		}
		answer := movedArmSearch(t, rig.handler, query, "alice", rig.project, nil)
		requireMovedPath(t, rig, "a project at the bound", rig.project, store.MovedCommentVectorExact)
		requireDegraded(t, "a project at the bound", answer, "")
		requireFoundByMeaning(t, "a project at the bound", answer, small)

		if index := readMovedIndex(t, rig.database, fresh); !index.partition {
			t.Fatalf("%s, made before the index pass, has no partition: %+v", fresh, index)
		}
		first := movedPosts(t, rig.database, freshIssue, fresh, "A bobcat crossed the road.")[0]
		answer = movedArmSearch(t, rig.handler, query, "alice", fresh, nil)
		requireMovedPath(t, rig, "a project's first moved post, at once", fresh, store.MovedCommentVectorExact)
		requireDegraded(t, "a project's first moved post, at once", answer, "")
		requireFoundByMeaning(t, "a project's first moved post, at once", answer, first)

		lateIssue := createInteractionIssue(t, rig.handler, late, "Late gear", "Notes made late.").Key
		later := movedPosts(t, rig.database, lateIssue, late, near, nearer)
		requireCopiesIn(t, rig.database, "a project made after the index pass", "moved_comment_vectors_default", later...)
		answer = movedArmSearch(t, rig.handler, query, "alice", late, nil)
		requireMovedPath(t, rig, "a project in the default partition above the bound", late, store.MovedCommentVectorExact)
		requireDegraded(t, "a project in the default partition above the bound", answer, "")
		for _, post := range later {
			requireFoundByMeaning(t, "a project in the default partition above the bound", answer, post)
		}
	})

	t.Run("an index made valid outside the pass sets done at the next pass", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		rig := newMovedMeaningRig(t, testServerOptions{movedVectorExactBound: 1}, "WAITE")
		movedPosts(t, rig.database, rig.issue, rig.project, near, nearer)
		if err := rig.database.EnsureMovedCommentVectorPartitions(ctx); err != nil {
			t.Fatalf("give each project its partition of moved_comment_vectors: %v", err)
		}
		if rig.copyDone(t) {
			t.Fatalf("embeddings_copy.done is set while %s, above the bound, has no index", rig.project)
		}
		partition := movedPartitionName(t, rig.database, rig.project)
		if _, err := rig.database.Pool.Exec(ctx, `create index concurrently `+pgx.Identifier{partition + "_hnsw"}.Sanitize()+
			` on `+pgx.Identifier{"public", partition}.Sanitize()+` using hnsw (embedding vector_cosine_ops)`); err != nil {
			t.Fatalf("build the index outside the pass: %v", err)
		}
		built := readMovedIndex(t, rig.database, rig.project)
		if !built.usable || movedCopyDone(t, rig.database) {
			t.Fatalf("after the build outside the pass %s holds %+v and done is %t, want a valid index and done unset",
				rig.project, built, movedCopyDone(t, rig.database))
		}
		rig.indexPass(t)
		if index := readMovedIndex(t, rig.database, rig.project); index.oid != built.oid || index.filenode != built.filenode {
			t.Errorf("the index pass built %s's index again: %+v, after %+v", rig.project, index, built)
		}
		if !movedCopyDone(t, rig.database) {
			t.Error("embeddings_copy.done is unset after an index pass found the owed index valid")
		}
	})
}

// TestAProjectMadeLaterGetsItsPartitionThenItsIndex holds the moved posts' arm and the index pass
// to a project made after the migration, its moved posts written by SQL as the base writes them:
// while its copies are in the default partition, beside another later project's, it is read
// exactly, above the bound too, and its search finds its own moved posts and not the other's; the
// index pass gives it its partition, moving its copies out of the default, then builds its index,
// and it is walked.
//
// Production change that fails it: the default partition indexed and read as a project's
// partition (the project still in it is not read exactly); or the index pass leaving the project
// in the default partition (its copies never move and it is never walked).
func TestAProjectMadeLaterGetsItsPartitionThenItsIndex(t *testing.T) {
	t.Parallel()
	rig := newMovedMeaningRig(t, testServerOptions{movedVectorExactBound: 1}, "LATEA")
	own := movedPosts(t, rig.database, rig.issue, rig.project, "The bobcat crossed the survey line at dawn.", "A bobcat was heard at night.")
	const other = "LATEB"
	others := movedPosts(t, rig.database, createInteractionIssue(t, rig.handler, other, "Shore gear", "Notes of the shore.").Key,
		other, "A bobcat walked the shore.", "The bobcat slept on the shore.")
	requireCopiesIn(t, rig.database, "projects made after the migration", "moved_comment_vectors_default", append(own, others...)...)

	read := func(when string, want store.MovedCommentVectorPath) {
		t.Helper()
		answer := movedArmSearch(t, rig.handler, "lynx", "alice", rig.project, nil)
		requireMovedPath(t, rig, when, rig.project, want)
		requireDegraded(t, when, answer, "")
		for _, post := range own {
			requireFoundByMeaning(t, when, answer, post)
		}
		for _, post := range others {
			requireNotFound(t, when+", a moved post of "+other, answer, post)
		}
	}
	read("in the default partition", store.MovedCommentVectorExact)

	rig.copyDone(t)
	rig.indexPass(t)
	requireCopiesIn(t, rig.database, "after the index pass", movedPartitionName(t, rig.database, rig.project), own...)
	requireCopiesIn(t, rig.database, "after the index pass", movedPartitionName(t, rig.database, other), others...)
	if index := readMovedIndex(t, rig.database, rig.project); !index.usable {
		t.Errorf("after the index pass %s holds %+v, want its partition and a valid index", rig.project, index)
	}
	read("after the index pass", store.MovedCommentVectorIndex)
}
