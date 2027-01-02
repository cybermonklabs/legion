# What still names the seven old link tables

For the builder of `links-stop` and `links-drop`. The tables are `refs`, `block_refs`, `comment_block_refs`, `ask_block_refs`, `reference_excerpt_owed`, `reference_excerpt_backoff` and `reference_excerpt_freshness`.

**State:** `legion/INFRA-10504.links-read-first` at 41cd54f77d. The branch `links-write` was not pushed yet, so some of this can already be done there. The database part comes from the catalog of a database with all migrations of that commit. The code part comes from `git grep` on that commit. No line of code is written yet.

## What was decided, and what was easy to miss

1. **The follow of `text_links` also serves `message_block_refs`, which stays.** `text_links_follow_row()`, `text_links_follow()`, `text_links_large()` and `text_links_changed()` each have a trigger on it. If the first migration deletes them, a write to that table no longer reaches `text_links`. **Decided by INFRA-10504's architect on 2 January:** the first migration keeps them for `message_block_refs` alone, and the second one deletes them, with `if exists`. By then each message is a comment.
2. **`graph_edges` still has readers.** The census reads it (`graphcensus/census_decisions.go:136`, and its projections), and so does the report of the seed (`cmd/dispatch-seed/report.go:274`). `scripts/e2e/dispatch-references-two-builds.sh` reads it at lines 237, 445 and 456. 33 test files read it too. In `refs/`, only tests read it. The view can go only after these change. On `legion/INFRA-10511.view-parts` (ca0ed2c1d8) the view has parts: `graph_edges_refs`, `graph_edges_block_refs`, `graph_edges_comment_block_refs` and `graph_edges_ask_block_refs` are the four that read our tables. **Decided by INFRA-10504's architect on 2 January:** only our parts go in release 3, which are these four and the facts that repeat a link. Release 4 moves the last readers of the view to `graph_ties` and drops `graph_edges`. Its `store/README.md`, "Changing a part of graph_edges", has the steps.
3. **Three seeds write the old tables directly.** `cmd/dispatch-seed/write_items.go:595` and `:636`, `going/eval/write.go:781`, and the test seeds `api/apitest/link_seed.go` and `api/apitest/testserver/node_visibility.go`. Today the triggers carry those rows over. After the first migration they fail, because the old tables refuse new values.
4. **The census and its backfill still work on `block_refs`:** `graphcensus/census_decisions.go`, `census_projections.go`, `census_authors.go`, `backfill.go:413` and `backfill_block_refs.go`.
5. **`artifacts_row_security_propagate()` updates `reference_excerpt_freshness` and `reference_excerpt_owed`.** It is generated. A drop of the two tables does not fail on it, but a later change of a document's owner, project or parties can. It must be made again without them, before the drop.
6. **agent-infra holds copies of two migrations that build an index on `block_refs` and `comment_block_refs`:** `dispatch/releaseindexes/20261227095318_…` and `20261227095320_…`, with two lines in `dispatch/BUILD.bazel`. I did not check what its release step does when the table is gone. Look at that before the drop.

`issue_resolved_recompute()` also matches a search for `refs`. Only its comments do: they name the Go package.

## In the database

**Functions that only these tables use, so they can go:** `backlink_mark_refs`, `backlink_mark_block_refs`, `backlink_mark_comment_block_refs`, `backlink_mark_ask_block_refs`, `refs_excerpts_owed_notify`, `refs_forms_owe_deleted`, `refs_forms_owe_deleted_block_refs`, `…_comment_block_refs`, `…_ask_block_refs`, `refs_decisions_forms_owe_inserted_block_refs`, `…_comment_block_refs`, `…_ask_block_refs`, `reference_excerpt_freshness_row_security_stamp`, `reference_excerpt_owed_row_security_stamp`.

**Functions that stay, because other tables use them too:** `backlink_mark_truncate` and `backlink_mark_links`. The second is called by `backlink_mark_ask_blocks`, `backlink_mark_graph_tuples`, `backlink_mark_message_block_refs` and `backlink_mark_text_links` as well.

**Triggers:** 32 on the four link tables, eight on each, and two on each of `reference_excerpt_owed` and `reference_excerpt_freshness`.

| Table | Its triggers |
| --- | --- |
| `block_refs`, `comment_block_refs`, `ask_block_refs` | `backlink_mark_<table>_insert`, `_update`, `_delete` and `_truncate`, `<table>_decisions_forms_owed_insert`, `<table>_refs_forms_owed_delete`, `text_links_changed`, `text_links_follow` |
| `refs` | `backlink_mark_refs_insert`, `_update`, `_delete` and `_truncate`, `refs_excerpts_owed_notify`, `refs_forms_owed_delete`, `text_links_changed`, `text_links_follow` |
| `reference_excerpt_owed`, `reference_excerpt_freshness` | `zz_row_security_stamp`, `zz_row_security_stamp_unfilled` |

The `backlink_mark_*` and `text_links_*` triggers are `ENABLE ALWAYS`.

**View:** `graph_edges` alone. No function of the database names it.

**Foreign keys out of the tables:** `block_refs` to `artifacts` and `graph_nodes`, `comment_block_refs` to `comments`, `ask_block_refs` to `asks`. No table points at any of the seven. No function, trigger or cascade deletes a row of `graph_nodes`. Only tests and browser scripts do.

**Policies:** three each on `reference_excerpt_owed` and `reference_excerpt_freshness`, none on the other five. No policy of another table names one of them.

**Rights:** `dispatch_app` may select, insert, update and delete in all seven. `dispatch_reader` may select their columns.

**Key fill:** in this fresh database, `key_fills` has no row for them. Read it in production before the migration.

## In the code, under `packages/envoy`

| Place | What it does with them |
| --- | --- |
| `internal/dispatch/refs/`: `refs.go`, `block_nodes.go`, `block_batch.go`, `blocks.go`, `item_blocks.go`, `documents.go`, `rebuild.go`, `decision_nodes.go:458` | write them or read them for a save |
| `internal/dispatch/refs/excerpts.go`, `docs/reference_excerpts.go` (channel `dispatch_excerpts_owed`), `processes/processes.go:351` | the worker of the excerpts and its registration |
| `internal/dispatch/refs/text_links_fill.go`, `text_links_compare.go` | the copy and the comparison |
| `cmd/dispatch-seed/`: `report.go`, `settle.go`, `write_items.go` | the seed. `settle.go` waits for the excerpts |
| `internal/dispatch/api/apitest/`: `excerpt_answers.go`, `item_blocks.go`, `link_seed.go`, `mention_edges.go`, `object_node_address.go`, `question_reference_create.go`, `references_access_inventory.go`, `references_access_world.go`, `testserver/node_visibility.go`, `testserver/read_class_drive.go` | test rigs. `read_class_drive.go` expects `from graph_edges g` and `block_refs` in two reads, and links-read-first changed those reads |
| `internal/dispatch/refs/refstest/` | `backlink_counts.go`, `edge_names.go`, and the SQL of two older builds (`main-*`), which stay as they are |
| `internal/dispatch/store/` | `row_security_classes.go`, `row_security_relationships.go`, `row_security_content.go`, `row_security_insert_pass.go`, `row_security_stamp.go`, `row_security_closed_later.go`, `row_security_direct_posts.go`, `busy_tables.txt`, `table_statements.txt` (also the sources of `backlink_counts`), `testdata/standing_tables.txt` |
| `loadtest/common.sh:956`, `scripts/excerpt-writes.sh`, `scripts/card_questions.py:425` | measurement scripts |

**In `packages/dispatch`:** `e2e/reset.ts` (the list of tables, and the words at 430, 770 and 774), `e2e/harness-postgres.ts:1058`, `e2e/artifacts-refs-load.e2e.ts`, `e2e/references.e2e.ts:410`, `e2e/task-drawing/excerpts.ts:51`.

**Guides:** `docs/site/src/content/docs/dispatch/server/backfills.md` and `packages/envoy/ARCHITECTURE.md`.

**Tests:** 184 test files name one of the six tables other than `refs`. A search for `refs` alone finds the Go package too, so I did not count those.

## What this list does not cover

- The open pull requests. Their heads need the same search right before the merge.
- `links-write`, `parts-read` and the other branches of this issue.
- Statements that build a table's name out of parts. In the database I searched for those and found none. In Go, `itemTables` in `refs/item_blocks.go` holds such names.

## How to make the database again

Copy the migrations out of a commit, and run this script with their directory and the name of a new database. It takes about 50 seconds. Two migrations fail in it, `20261222230008` and `20261229080404`, because they read `schema_migrations`, which only the real runner makes. Neither is about links.

```bash
#!/usr/bin/env bash
set -euo pipefail
dir=$1 db=$2 log=$(mktemp)
base=$(ls "$dir" | grep '_baseline.up.sql$')
covered=$(mktemp); grep -oP '^-- pgmigrate:covers \K\S+' "$dir/$base" | sort > "$covered"
server=${LEGION_TEST_PG_DSN%/*} query=""
case "$LEGION_TEST_PG_DSN" in *\?*) query="?${LEGION_TEST_PG_DSN#*\?}";; esac
psql "$LEGION_TEST_PG_DSN" -qc "drop database if exists $db" -c "create database $db"
for f in "$base" $(ls "$dir" | grep '\.up\.sql$' | sort | comm -23 - "$covered" | grep -vx "$base"); do
  flags=(-1); grep -qiP '^\s*(create|drop|reindex)\b.*\bconcurrently\b' "$dir/$f" && flags=()
  psql "$server/$db$query" -q -v ON_ERROR_STOP=1 "${flags[@]}" -f "$dir/$f" >"$log" 2>&1 || { echo "FAILED $f"; grep -m2 ERROR "$log"; }
done
```

Then search `pg_get_functiondef(oid)` of each function in `public` for the names, and read `pg_trigger`, `pg_policy`, `pg_constraint` and `pg_get_viewdef` for the tables.


Document token: sha256:99630e2a9c4c7fc8facd8919f966bb71716cfdd2d7119eccd466b9830ceb58ba
Delete count: 0
