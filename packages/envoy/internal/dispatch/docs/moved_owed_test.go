package docs

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestTheTickWindowsNoMovedOwner migrates over a post the base indexed, windowed and embedded, so
// its message owes no window, and runs one block-index tick: it gives the moved post's comment no
// window and leaves none of its windows pending, and its copy of the windows brings each with its
// vector.
//
// Production change that fails it: a tick that windows a moved owner its message does not owe
// (the comments copy owing windows, or the window arm listing the message too), or a tick with no
// arm that copies the moved posts' windows.
func TestTheTickWindowsNoMovedOwner(t *testing.T) {
	t.Parallel()
	database := openMovedPostsBase(t)
	ctx := context.Background()
	moved := movedID(71)
	writeIndexedBaseMessage(t, database, moved, twoSections)
	migrateMovedPosts(t, database)

	service := blockIndexProcess(t, database, "")
	tick := reconcileBlockIndex(t, service, "")
	if tick.Windows != 0 {
		t.Errorf("one tick after the migrations windowed %d owners, want none", tick.Windows)
	}
	var pending int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from embeddings
		where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1 and embedded_hash is distinct from content_hash`,
		moved).Scan(&pending); err != nil {
		t.Fatalf("count the moved post's pending windows: %v", err)
	}
	if pending != 0 {
		t.Errorf("one tick after the migrations left %d of the moved post's comment windows pending, want none", pending)
	}
	if copied := copiedSuffixes(t, database.Pool, moved); !slices.Equal(copied, []string{"b1", "b3"}) {
		t.Errorf("one tick after the migrations left the moved post's comment windows %v with a vector, want the base's b1 and b3", copied)
	}
}

// countedEmbedder embeds every text and counts each text it was asked to embed.
type countedEmbedder struct {
	mu    sync.Mutex
	texts map[string]int
}

func (e *countedEmbedder) Identity() string     { return "counted" }
func (e *countedEmbedder) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

func (e *countedEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	vectors := make([][]float32, len(texts))
	for index, text := range texts {
		e.texts[text]++
		vectors[index] = make([]float32, embed.Dimension)
		vectors[index][0] = 1
	}
	return vectors, nil
}

// auditIndexes installs on database a trigger only this test holds, which records each write that
// sets body_sha256 on a comment's or a message's block state with the mirroring guard off: an index
// a build's drain or route makes, since the mirror writes the other side under the guard.
func auditIndexes(t *testing.T, database *store.Store) {
	t.Helper()
	movedExec(t, database.Pool, `
		create table moved_indexes (kind text not null, id uuid not null);
		create function moved_indexes_audit() returns trigger language plpgsql as $$
		begin
		  if current_setting('dispatch.mirroring', true) is distinct from 'on'
		     and new.body_sha256 is not null
		     and (tg_op = 'INSERT' or new.body_sha256 is distinct from old.body_sha256) then
		    insert into moved_indexes (kind, id) values (tg_argv[0], (to_jsonb(new) ->> (tg_argv[0] || '_id'))::uuid);
		  end if;
		  return null;
		end $$;
		create trigger moved_indexes_audit after insert or update on comment_block_state
		  for each row execute function moved_indexes_audit('comment');
		create trigger moved_indexes_audit after insert or update on message_block_state
		  for each row execute function moved_indexes_audit('message');`)
}

// indexesOf is how many audited indexes each kind's block state of post took.
func indexesOf(t *testing.T, database *store.Store, post string) (comment, message int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) filter (where kind = 'comment'), count(*) filter (where kind = 'message')
		from moved_indexes where id = $1`, post).Scan(&comment, &message); err != nil {
		t.Fatalf("count the indexes of %s: %v", post, err)
	}
	return comment, message
}

// TestEachMovedPostIsIndexedOnce migrates over posts the base wrote and left owed - a block index,
// the block grammar's and the forms' re-index, and windows - and has this build's block-index tick
// and forms drain run until nothing is owed, beside a base that indexes one moved post's message
// itself and edits another after the migration, each by its own writes, and beside a reply this
// release writes in a moved thread, which the mirror carries to the message side. Each post is
// indexed once, on whichever side drained it first, counted by a trigger only the test installs of
// the writes that set body_sha256 with the mirroring guard off: this build's drain of each comment
// settles its message twin, and the base's index of a message leaves this build's drain nothing
// to write; and the embedder is asked for each window's text once.
//
// Production change that fails it: a drain that lists the message rows of a queue or a state
// table (the message twin is indexed too, by this build, with the guard off), or a mirror that
// carries an edit but not its settle (the twin is owed again, and indexed a second time).
func TestEachMovedPostIsIndexedOnce(t *testing.T) {
	t.Parallel()
	database := openMovedPostsBase(t)
	ctx := context.Background()
	owed, baseIndexed, baseEdited := movedID(81), movedID(82), movedID(83)
	const body = "# Plan\n\nSee dispatch://MOVED-1/plan and dispatch://MOVED-1/spec#b-a1b2c3d4, said by %s."
	writeBaseMessage(t, database, owed, fmt.Sprintf(body, "the owed post"))
	writeBaseMessage(t, database, baseIndexed, fmt.Sprintf(body, "the post the base indexes"))
	writeIndexedBaseMessage(t, database, baseEdited, twoSections)
	migrateMovedPosts(t, database)
	auditIndexes(t, database)

	if indexed, err := refs.IndexOwedItemBlocks(ctx, database.Pool,
		refs.OwedItemBlock{Kind: refs.ItemMessage, ID: baseIndexed}, testOrigins); err != nil || !indexed {
		t.Fatalf("index the moved post's message as the base's drain does: %t (%v)", indexed, err)
	}
	writeBaseEdit(t, database, baseEdited, twoSections+"\n\n# Three\n\nThe third section.")
	var reply string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body, reply_to) values ($1, '{"kind":"user","id":"bob"}', $2, $3)
		returning id::text`, movedIssue, "A reply in the moved thread.", owed).Scan(&reply); err != nil {
		t.Fatalf("write a reply in the moved thread as this release's comment route does: %v", err)
	}

	service := blockIndexProcess(t, database, "")
	for ticks := 1; ; ticks++ {
		tick := reconcileBlockIndex(t, service, "")
		forms := reconcileRefsForms(t, service)
		if !tick.Full && tick.OwedItemBlocks == 0 && tick.OwedItems == 0 && tick.OwedTexts == 0 && forms.OwedTexts == 0 {
			break
		}
		if ticks == 10 {
			t.Fatalf("ten ticks left work owed: %+v, forms %+v", tick, forms)
		}
	}
	for _, post := range []struct {
		what             string
		id               string
		comment, message int
	}{
		{"the moved post the base left owed", owed, 1, 0},
		{"the moved post the base indexed after the migration", baseIndexed, 0, 1},
		{"the moved post the base edited after the migration", baseEdited, 1, 0},
		{"the reply this release wrote in the moved thread", reply, 1, 0},
	} {
		if comment, message := indexesOf(t, database, post.id); comment != post.comment || message != post.message {
			t.Errorf("%s: indexed %d times on the comment side and %d on the message side, want %d and %d",
				post.what, comment, message, post.comment, post.message)
		}
	}

	embedder := &countedEmbedder{texts: map[string]int{}}
	for batches := 1; ; batches++ {
		succeeded, failed, _, _, err := embedqueue.ProcessBatch(ctx, embedqueue.Deps{Store: database, Embedder: embedder})
		if err != nil || failed != 0 {
			t.Fatalf("embed the pending windows: %d failed (%v)", failed, err)
		}
		if succeeded == 0 {
			break
		}
		if batches == 100 {
			t.Fatal("the embed queue never emptied")
		}
	}
	var twice []string
	for text, calls := range embedder.texts {
		if calls > 1 {
			twice = append(twice, fmt.Sprintf("%q x%d", text, calls))
		}
	}
	if len(twice) != 0 {
		t.Errorf("the embedder was asked for these window texts more than once: %v", twice)
	}
	if len(embedder.texts) == 0 {
		t.Error("the embedder was asked for no window text, want each pending window's once")
	}
}
