# Past-time reads: the benchmark's inputs

## Bind benchmark inputs

`benchmarkStatements` keeps its SQL text fixed rather than rebuilding it from routes whose SQL can change between benchmark commits.
`testdata/bind-statements.txt` also holds that text, checked by `TestTheBindStatementCorpusHoldsEveryBindStatement`.
In slice order the ten statements come from:

1. Open asks in `TestTheShadowsUseTheirIndexes`.

2. The reduced issue listing in the same index test.

3. The person lookup in `api/core/workkit/issue_assignee.go`, which names no shadowed table.

4. Issue priority standing, with `refs.IssuePriorityTerms`, `refs.IssuePriorityColumns`, and `refs.IssuePriorityJoin` expanded.

5. Agent conversations, read from `messages`, the table that a server of the release before this one keeps them in.

6. A message thread root with the synthetic `SEARCH` and `CYCLE` clauses from `TestBindKeepsTheStatementsOwnWithList`.

7. An open ask's waiting person, with `askrows.WhoseTurn` and `askrows.NewestReply` expanded.

8. The WITH-list literal case in `TestBindKeepsTheStatementsOwnWithList`.

9. The quoted table-name and comment case in `TestBindWritesOnlyTheShadowsAStatementNames`.

10. The Inbox transaction's `SET LOCAL statement_timeout`, as `boundInboxStatements` sends it.

The recursive-list parser in `bind.go` consumes `SEARCH` as direction, `FIRST`, `BY`, a column list, `SET`, and the sequence-column name.
It consumes `CYCLE` as a column list, `SET`, the mark-column name, optional mark/default expressions through `USING`, and the path-column name.
The unnamed `next` calls consume these grammar tokens, not arbitrary SQL tokens to ignore.
