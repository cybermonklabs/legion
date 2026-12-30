package main

import (
	"context"
	"regexp"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/rank"
)

var stubEmbedTextsLogged = regexp.MustCompile(` ([0-9]+) texts, [0-9]+ bytes, HTTP 200`)

// TestTheRaiseOfTheEmbeddingQueueIsWorkTheServersQueueDoes: on a copy whose queue holds 2 rows not
// yet due, the raise of 4 × max(2, 2) − 2 = 6 stored texts, an issue's among them, makes the server's
// own queue send the embedding stand-in 6 texts, and then the queue holds the 2 rows it held before.
func TestTheRaiseOfTheEmbeddingQueueIsWorkTheServersQueueDoes(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	endpoint, client, logged := serveStubEmbed(t, stubEmbedOptions{key: "stub-key"})
	azure := azureClientFor(t, endpoint, "stub-key", client)
	c.exec(t, `insert into people (email, member_kind) values ('alice', 'full') on conflict do nothing`)
	c.exec(t, `insert into projects (key, name, next_number, default_assignee) values ('BGW', 'Background fixture', 2, 'alice')`)
	c.exec(t, `insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('BGW-1', 'BGW', 1, 'An issue to embed', 'triage', '{"kind":"user","id":"alice"}'::jsonb, $1)`, rank.Between("", ""))
	c.exec(t, `insert into embeddings (kind, id, text_snapshot, content_hash)
		select 'comment_block', 'done-' || g, 'text ' || g, 'h' || g from generate_series(1, 5) g`)
	c.exec(t, `update embeddings set embedded_hash = content_hash, model = $1, embedding = array_fill(0.1::real, array[1536])::vector, embedded_at = now()`, azure.Identity())
	for _, table := range []string{"embeddings", "embedding_queue"} {
		c.exec(t, `insert into `+table+` (kind, id, text_snapshot, content_hash, next_attempt_at)
			select 'comment_block', 'owed-' || g, 'owed text ' || g, 'o' || g, now() + interval '1 hour' from generate_series(1, 2) g`)
	}
	c.exec(t, `delete from search_items_queue`)
	c.exec(t, `delete from check_states_owed`)
	c.exec(t, `update suggestion_outcome_cursor set event_id = 0`)

	c.run(t, backgroundPhaseBefore, "4", "-copy", copyFile(t, 10))
	c.run(t, backgroundPhaseHeld, "4")
	start, _ := c.run(t, backgroundPhaseStart, "4", "-before", c.file(backgroundPhaseBefore, "4"), "-held", c.file(backgroundPhaseHeld, "4"), "-phase-record", c.phaseRecord(t, 4))
	if start.EmbeddingAtRaise == nil || *start.EmbeddingAtRaise != (backgroundEmbedding{Pending: 2, Embedded: 6}) ||
		start.Embedding == nil || *start.Embedding != (backgroundEmbedding{Pending: 8}) {
		t.Errorf("the start file holds the queue at %+v before the raise and at %+v after it, want 2 pending and 6 embedded, then 8 pending", start.EmbeddingAtRaise, start.Embedding)
	}
	if u := start.SearchUpkeep; u == nil || !u.Marking || u.ActivatedAt != nil || u.EmbeddingQueue != 8 || u.Marks == 0 {
		t.Errorf("the start file holds the search upkeep at %+v, want marking with no end of its first count, a row in the marks and 8 in the embedding queue", u)
	}

	deps := heldEmbeddingQueue(t, c.database, azure)
	for {
		succeeded, failed, _, _, err := embedqueue.ProcessBatch(context.Background(), deps)
		if err != nil {
			t.Fatal(err)
		}
		if succeeded+failed == 0 {
			break
		}
	}
	texts := 0
	for _, line := range stubEmbedTextsLogged.FindAllStringSubmatch(logged.String(), -1) {
		n, err := strconv.Atoi(line[1])
		if err != nil {
			t.Fatal(err)
		}
		texts += n
	}
	if texts != 6 {
		t.Errorf("the stand-in was sent %d texts after a raise of 6:\n%s", texts, logged.String())
	}
	c.exec(t, `insert into search_upkeep_marks (source, kind, key, items) values ('raise-test', 'issue', 'BGW-1', 1)`)
	end, _ := c.run(t, backgroundPhaseEnd, "4")
	if end.Embedding == nil || *end.Embedding != (backgroundEmbedding{Pending: 2, Embedded: 6}) {
		t.Errorf("once the queue did the raise it stands at %+v, want the 2 pending and 6 embedded from before it", end.Embedding)
	}
	if u := end.SearchUpkeep; u == nil || !u.Marking || u.ActivatedAt == nil || u.EmbeddingQueue != 2 || u.Marks == 0 {
		t.Errorf("the end file holds the search upkeep at %+v, want marks since the end of its first count, a row in the marks and the 2 in the embedding queue", u)
	}
}
