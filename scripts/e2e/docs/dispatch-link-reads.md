# dispatch-link-reads.sh and dispatch-link-reads.ts

Each list and each count of links, and each read of the parts of comments and questions, answers the same rows with the statement of this build as with the statement of an earlier one, over one database, and reads no more pages.
The pair runs on a database that no build of a branch may write or migrate, such as production's, since it only reads.
[`dispatch-references-two-builds.sh`](./dispatch-references-two-builds.md) compares whole answers of two running servers, on a database that it seeds.

## The statements

```sh
DISPATCH_TEST_DATABASE_URL=<server of the tests> \
  scripts/e2e/dispatch-link-reads.sh --base-commit <rev> --out <new directory>
```

The test `TestTheReadsOfLinksSendTheirStatements` (`packages/envoy/internal/dispatch/api/tests/graph/link_reads_test.go`) asks each route that lists or counts links, and writes down every statement over a place of links that the server sends, with its arguments.
The script runs that one test in the tree of the earlier commit and in this tree, and writes `before.json` and `after.json`.
So both statements are the ones that the code sends.
A new read of links is one row of the table in that test.

An argument that names the item read holds the name of that value, such as `issue` or `spec_ref`, in place of the value of the test.

## The comparison

```sh
bun scripts/e2e/dispatch-link-reads.ts --before before.json --after after.json \
  --psql '<command that runs the file it is given in psql>' --state <directory>
```

It reads for the 100 issues, documents, blocks of documents, questions and parts of questions with the most links, and for 1,000 others of each, which a hash of their ids picks (`--most`, `--others`).
It reads the parts of as many comments and questions, first those that have the most parts, and it searches for a fixed list of words.
It picks no item of a project that is not public.
A search has no such limit, so its line can name a row of such a project, by id alone.
For each item it plans and runs both statements with `explain (analyze, buffers)`, and then counts the rows that only one of them answers.

- The view `graph_ties` comes from its migration and is written into the statement, so the database needs no migration of this build but the tables `text_links` and `text_editions`.

- This build names each part of a question or a comment, and each finding, `block` in `text_links`.
  Where the rows still hold the names `ask_block`, `comment_block` and `lens_block`, its statement reads them through a list in the statement that gives them the one name.
  It looks each name up by itself, so it can read a few pages more there.

- A read login needs no right to run a function of Dispatch's own.
  The statement holds the body of each function that this build adds, and of the two that list what hangs on a document.
  The rule of who sees what a session wrote is replaced by a division by zero, which the recorded viewer, who sees every project, never gets to.

- The session reads only, sends one query at a time, and stops each after 30 seconds.

- `--state` holds the items and one line for each comparison (`results.jsonl`), and a run that is started again goes on after the last one.
  A line holds counts, ids, pages and times, and no text and no title.

- A statement is planned for its values or for any values, as the server has it planned.

For each list of edges it counts:

- `moved`, a link whose time is later because the block that had it first has it no longer.

- `in_part`, a link that the list shows at the block that holds it and no longer at the whole document.

- `beside`, a row of a whole text that the earlier statement answers beside the row of the block that holds the link, where the earlier list goes on to show the block alone.

- `twice`, a row that the earlier statement answers two times, of which the list shows one.

- `gone` and `come`, the rows that are gone or new for no such reason.

Each other answer has key columns, such as the kind and the id of a node.
For it the script counts the keys that are gone or new, and for each column with a time the rows whose value is later or earlier, and for each other column the rows whose value differs (`changed`).

A read of the parts of a comment or a question has other columns in each build, so `dispatch-part-reads.ts` names for each one what both say, such as the words of a part, its type, and the edition that made, changed or removed it.
For it the script counts under `differs` the rows whose value differs, and under `anew` the parts whose stored words are not those of the text, which this build cuts from the text again.

It also names each table that the statement of this build reads as a whole.
A small table is read that way where the same table in production is read by its key, so judge such a line on a database of production's size.
The pages of an item are those of tables and indexes, in memory or on disk, and the temporary pages that a large sort or hash writes and reads.
Each connection runs both statements once before it counts, since a first run also reads the catalog.
For each list with an item that reads more pages now, `plans/` in the state directory holds both plans of the item with the largest excess.

It exits 1 where a row is gone or new with no reason, where a column changed in another way than to a later time, or where an item was not compared.
