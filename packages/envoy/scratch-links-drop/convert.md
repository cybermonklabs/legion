# Converting tests to text_links

Checkout: /legion/scratch/tmp/links-drop/work (branch legion/INFRA-10504.links-drop). Go module: packages/envoy.

## What changed

Until now each link that a text states stood in old places (the tables refs, block_refs, comment_block_refs, ask_block_refs, message_block_refs, and facts of graph_tuples that repeat a link) and in the new table text_links. This branch closes the old places:

- a trigger refuses each insert and update in refs, block_refs, comment_block_refs, ask_block_refs ("takes no link of a text any more"); rows there only go away with their text. Nothing copies between the old places and text_links any more, and the triggers that did are dropped (text_links_follow_*, text_links_back*).
- graph_tuples refuses a fact that repeats a link: from_kind 'block' (id not like 'lens/%') with kind mentions, attests, needs, parent, serves, shaped, from_ask; from_kind 'ask' with kind shaped. Facts of other kinds (decided_by, anchored_to, owned_by, followed_by, part_of, states ...) stay.
- view graph_edges answers no link of a text any more; it equals view graph_ties. Use graph_ties in tests, never graph_edges.
- stored passages are gone: excerpt_* columns of refs, reference_excerpt_owed, reference_excerpt_backoff, reference_excerpt_freshness get no row.
- production code writes and reads text_links alone.

## text_links

    create table text_links (
      from_kind text not null,        -- 'artifact', 'ask' or 'comment' ('message' goes away: each message is a comment now, never use it)
      from_id uuid not null,          -- the id of the document, ask or comment: a real uuid
      block_id text not null,         -- the block that states the link; '' for a link of the whole text, and then kind must be 'mentions'
      kind text not null, to_kind text not null, to_id text not null,
      created_at timestamptz not null,
      created_version integer, source_seq bigint, source_event bigint,   -- optional
      ... key columns that a trigger fills, leave them out ...
      primary key (from_kind, from_id, block_id, kind, to_kind, to_id));

A whole-text row ('' block) stands only for a target that no block of the same text names.

| old row | text_links row |
|---|---|
| refs (from_kind, from_id, to_kind, to_id, source_seq) | (from_kind, from_id::uuid, '', 'mentions', to_kind, to_id, now(), source_seq) |
| block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version) | ('artifact', artifact_id, block_id, kind, to_kind, to_id, now(), created_version) |
| comment_block_refs (comment_id, block_id, ...) | ('comment', comment_id, block_id, ...) |
| ask_block_refs (ask_id, block_id, ...) | ('ask', ask_id, block_id, ...) |
| message_block_refs, refs of a message | the same as a row of a comment, with a comment in the fixture; or delete the case if the file already has it for a comment |

Columns node_kind, node_address, from_node, to_types have no counterpart. An item of text_links that names block b of a document <ref_key> has the node address '<ref_key>#b'.

## Rules

1. A test that proves behaviour which still exists: plant its links in text_links, and read its expectations from text_links (or graph_ties for what no text states). Keep what it asserts as strong as before. Keep its control, if it has one.
2. Delete a test (or a case) whose only subject is gone: a build of an older release that writes the old tables, the mirror between old and new, the node columns or the facts of a link, stored passages, a comparison with a statement or a view of an older build. Delete what only it used. If a file ends empty, delete it, and remove it from srcs in the BUILD.bazel of its directory.
3. Never loosen an assertion to make a test pass, never skip a test, never disable a trigger, never add a helper that writes the old tables.
4. If a test shows that production code is wrong or still uses an old place, change no production code: report it with file and line.
5. Add no comment. Keep a doc comment above a test true: change or delete the words that are false now. No history, no issue keys.
6. Edit Go files with python or sed in the shell, not with the edit and write tools (these start a language server, and this pod's memory is small). Run gofmt -l on your files at the end. Start no go build, go vet, go test and no bazel, and run no git command that writes: the caller compiles and tests. `git grep` and `git diff` are fine. Commands on this disk are slow: give paths, do not search the whole repository.
7. Edit only the files assigned to you. If a shared helper outside your files must change, say so in the report.

## Report

For each file: converted, or what was deleted and why, in one line each. Then the open points: production code that looks wrong, helpers to change, tests you are unsure about.
