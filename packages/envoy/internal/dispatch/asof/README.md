# Past-time read implementation and test constraints

## Issue state reads

`issueStateAt` first finds the selected event's id through the history's state index, which includes `created_at` and `event_id`.
It then fetches that one row through the narrower unique key on `event_id`.
The outer `LIMIT 1` also keeps PostgreSQL from flattening that subquery into an issue listing and estimating a fraction of a row per issue.
On a copy of production's event log, the flattened form took 87 s.
A form that fetched each event after the cut to compare its time took 1.2–1.6 s for an issue read with children's progress.
Those measurements explain the query shape, not a current production latency guarantee.

## Index-test statistics

`postEditStatistics` in `indexes_test.go` models a log of 1,300,000 events.
The retained count inputs are 3,250 entries in `events_post_text_changes`, 54,730 in `events_comment_state`, and 39,520 in `events_message_state`.
The two ask-index counts are estimates, not production measurements: 18,200 for `events_ask_state` and 13,000 for `events_ask_follower`.
They use the fixture's event-type frequencies: 1,300,000 × (0.008 + 0.006) for `ask.opened` and `ask.answered`, and 1,300,000 × 0.01 for `ask.follower_added`.
The attribute statistics describe eleven common types among 120 types.

The seed has 13,200 events and changes a post's text in about a quarter of them.
Its own statistics would make the post's index cheaper regardless of a statement's shape and would price `events_created_at` for that small seed.
PostgreSQL scales `reltuples` by the ratio between the relation's actual pages and its recorded `relpages`.
The restored `relpages` therefore use the seed's actual page counts, while `reltuples` and the type frequencies model the larger log.
These counts are fixture inputs, not the seven-day request count that selects typed histories.

## Trigger and version checks

`TestAHistoryRowCommitsWithItsWrite` appends each commit row's event six times, a second apart, in one transaction on one connection.
PL/pgSQL normally plans the first five executions with their values, then considers a cached generic plan.
The sixth append reaches that choice even when the connection has executed no earlier statement of the trigger.
A generic plan can evaluate a cast that a value-specific plan folds away.
PostgreSQL can retain custom plans when their estimated cost is lower, so six executions do not force a generic plan.

The version tests compare every column returned by the payload derivation and the history reader at each workload time minus one microsecond, at that time, and plus one microsecond.
Their workload placements are before triggers, after triggers, across triggers, and after fill.
Each rule also pins expected values independently of that comparison.
Read-only rule variants share one database and finish inside the synchronous `read-only variants` subtest group before one final writer uses it.
Other writing variants use their own databases.
The enclosing group must remain synchronous: it is the completion barrier even if a reader later calls `t.Parallel`.

## Bind benchmark inputs

`benchmarkStatements` keeps its SQL text fixed rather than rebuilding it from routes whose SQL can change between benchmark commits.
`testdata/bind-statements.txt` also holds that text, checked by `TestTheBindStatementCorpusHoldsEveryBindStatement`.
In slice order the ten statements come from:

1. Open asks in `TestTheShadowsUseTheirIndexes`.

2. The reduced issue listing in the same index test.

3. The person lookup in `api/issue_assignee.go`, which names no shadowed table.

4. Issue priority standing, with `refs.IssuePriorityTerms`, `refs.IssuePriorityColumns`, and `refs.IssuePriorityJoin` expanded.

5. Agent conversations, with `agentConversationRootsCTE`, `unreadDirectRepliesCTE`, and `messageColumns` expanded.

6. A message thread root with the synthetic `SEARCH` and `CYCLE` clauses from `TestBindKeepsTheStatementsOwnWithList`.

7. An open ask's waiting person, with `waitingOnExpression` and `lastReplyJoin` expanded.

8. The WITH-list literal case in `TestBindKeepsTheStatementsOwnWithList`.

9. The quoted table-name and comment case in `TestBindWritesOnlyTheShadowsAStatementNames`.

10. The Inbox transaction's `SET LOCAL statement_timeout`, as `boundInboxStatements` sends it.

The recursive-list parser in `bind.go` consumes `SEARCH` as direction, `FIRST`, `BY`, a column list, `SET`, and the sequence-column name.
It consumes `CYCLE` as a column list, `SET`, the mark-column name, optional mark/default expressions through `USING`, and the path-column name.
The unnamed `next` calls consume these grammar tokens, not arbitrary SQL tokens to ignore.
