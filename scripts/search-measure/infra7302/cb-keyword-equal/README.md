# cb-keyword-equal

This Job shows whether a search by keywords alone answers the same at a head as at its base.
It compares the rows that the BM25 read finds, the page, their order, `total`, `total_capped` and `reachable`.

The Job restores the expert-press seed, brings it to the head's schema and builds the API test binary of both trees.
One connection exports a snapshot and stays open.
The base's build, the head's build and the base's build again then answer the same queries.
Each query runs through that build's own `runKeywordSearch`, in a read-only transaction that imports the snapshot.
So the reading of the query, the path, the second read, the count and the page statement are each build's own.

## Run it

1. Read a window of at most 24 hours from `GET /api/v1/search-records` into a file, one record a line. That file holds text of the deployment, so keep it private.
2. Run `shapes.py RAW.jsonl SHAPES.jsonl`. It prints counts alone.
3. Set what `launch.sh` names in its first lines, with `SHAPES.jsonl` as the sample, and run it.

`launch.sh --smoke` needs no sample.

The tests run in this directory: `python3 -B -m unittest keyword_equal_test`.

## A record of the sample

The sample holds one JSON object a line. It holds counts and classes, and no text of a record: no word, key, title or caller.
`shapes.py` refuses to write any string but a hashed id and the names below.

| Field | Meaning |
| --- | --- |
| `id` | A hash of the search record's id. Every choice of the rule below is a hash of it. |
| `terms` | The query's terms in order. `{"or": true}` is an `OR`. Any other term has the six fields below. |
| `terms[].classes` | The frequency class of each word: twice the base-10 logarithm of the share of the items that hold it, rounded. 0 is almost every item, -4 is 1 in 100, null is no item. A term of several words that is neither quoted nor `colon` is a compound, such as a path. |
| `terms[].keys` | How many issue keys it holds. |
| `terms[].strangers` | How many words look like a key and name no issue, such as `utf-8`. |
| `terms[].quoted`, `terms[].negated`, `terms[].colon` | Whether it is a quoted phrase, whether it is excluded, and whether it is a `word:word`, which search reads as a phrase. |
| `whole_key` | `space`, `compact` or `number` where the whole query is one key written so (`ABC 12`, `ABC12`, `12`), else null. |
| `projects` | Each project that the search names: its share of the items, and whether the caller may read it. |
| `number_project` | The share of the project that a bare number is read in, else null. |
| `kinds` | The kinds asked for. Empty is every kind. |
| `status`, `author`, `since`, `until` | The share of the items that the filter keeps, else null. |
| `limit`, `offset` | The page. |
| `reach` | What the caller may read: whether it is a restricted member, whether it reads every project, and the share of the items. |
| `recorded` | What the search did: its `path`, whether it named an issue (`named_key`), whether its first page held that issue (`key_answered`), whether its count reached the cap (`capped`), and whether it was `broadened`. |
| `population` | How many records of each path that the head changes the window held. |

A record does not hold a word's frequency, a project's size, the caller's reach or whether a count was capped.
The first lines of `shapes.py` say what stands for each.
Two of those rest on no measurement: a word's length for its frequency in most queries, and one fixed share for each filter.

The sample takes up to 100 records of each path that the head changes and 40 of each other path, in the order of their hashed ids.
It takes up to 1,000 later pages and as many searches with a filter, which was every one on the day it was written for.

## The rule that replaces the words

`replace.py` applies it, from the facts that `seed-facts.sql` reads of the seed.

1. Each record gets eight draws. A choice is a hash of the record's id, the draw's number and what is chosen.
2. The reader gets the set of the seed's projects whose share of the items is nearest to the caller's.
3. Each filter gets a value of the nearest share. A named project stays on its side of 0.08, where search changes from its narrow path to its wide one.
4. Each key becomes the key of an issue that the reader may read.
5. Each word becomes a word of the nearest class that the seed has. A word that no item holds stays one in the first draw.
6. Where a query has a quote, an exclusion, an `OR` or a `word:word`, and production did not broaden it, its words come from one item, since that item must meet them all. That item is the named issue where production's page held it. A phrase becomes words that stand side by side in the item, and an excluded word is one that the item does not show.
7. From the fifth draw on, each word is half a decade commoner than in the draw before.

The first pass of the base reads a record's draws in turn.
It keeps the first that finds a row and takes what `recorded` says of the named issue and the cap.
If none does, it keeps the first that found a row.
A record for which no draw finds a row is still compared, but counts for no path.

## What passes

`compare.py` judges each record and gives its exit codes in its first lines.
It counts each record for the paths that the base's read took on the seed.
Two paths differ between the builds, and each needs 50 records, or as many as the 24 hours held if fewer:

- **A named issue key.** The head changed how the page statement holds the named issue to the query (`searchBM25Legs`). That test decides only for a query with a quote, an exclusion or an `OR`, so the output counts those apart, and those whose named issue was kept or left out.
- **The capped count.** The head changed how the total counts the hits that do not match (`searchBM25Totals`).

A sample with no record of either kind is refused before the Job starts.

## The controls

Each is a patch of the head's `search_bm25.go`, built in the Job alone. The Job fails if one is not caught.

| Control | Mutation | What must differ |
| --- | --- | --- |
| `body-scan-99` | The body scan of messages takes 99 rows, not 100. | The read of every record tried whose reference holds 100 messages, with words and no condition. |
| `named-key` | The changed test of a named issue answers no. | The page of every record tried that the test had kept its issue for. |
| `capped-count` | The changed count takes the hits that match in place of those that do not. | The total of a record whose count reached the cap. |
| `swapped-rows` | The first two rows of the read change places. | A record's order, and nothing else. |

Up to 40 records are read again for each control, and the output names each of them.

## Limits

- The seed's words are generated, and its vocabulary holds no word of 10 items or fewer. A rarer word of production becomes one of the seed's rarest, so more counts reach the cap than in production.
- The items that `dispatch-seed` writes have one author, so an author filter hardly narrows a search there.
- Neither build splits a read by kind, so every record is a single statement.
