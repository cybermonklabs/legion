### (b) Exempt statements outside api and outbox

Each of these reads attempts or intents for display, diagnostics, history or a graph. None sends, settles, claims, defers or waits, and none feeds a choice of a sender. A release-1 row reaching one changes what a reader sees, never what a sender does. The reason holds on every path, so no row is needed.

| pointer (audit v3) | statement | path a release-1 row takes to it | reason holds? |
| --- | --- | --- | --- |
| `model/model.go:3164` `mentionLaterAttemptSQL` | per-row probe inside the mention predicates | through every statement it expands in; each of those has its own row above or below | yes: the statements it expands in carry the class |
| `model/model.go:3221` `OwedMessageAttemptSQL` | owed-message predicate | its one non-test expansion is `readOwedAttempts`' message arm, which applies Message beside it (C6, C7, C8b) | yes |
| `model/model.go:3279` `intentNamesSQL` | the predicates' own probe | inside Intent, Comment and Message | yes |
| `deliveryaudit/comments.sql:9`, `trace.sql:44` | read-only diagnostics | an operator's `delivery-audit` command | yes |
| `asof/shadows_posts.go:312`, `:366` | history at a cut | an as-of read | yes |
| `docs/anchor_refresh.go:481` | hydration of comments a refresh moved | a document refresh | yes: hydration only |
| `graphcensus/census_authors.go:364`, `:422`; `sizing_kinds.go:152`, `:199`, `:322` | census, backfill and sizing | taken attempts (sent or queued) and counts | yes: writes graph nodes from taken attempts only, and counts |
| `inbox/inboxsql/agents.go:95`, `threads_of_asks.go:66` | Inbox filters and comment hydration | display; the comment DELETE hydrates through `commentSideTables` and then drops each pending attempt that `laterReleasePending` names before it settles (C32, P09) | yes |
| `sessionanswers/sessionanswers.go:243`, `:272`, `:413`, `:421` | a session's answers list | display | yes |
