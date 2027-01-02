# Migration runner

## How long a migration may hold a read or a save up

`Locking.HoldLimit` bounds how long a read or a save may wait for the statements of a transactional migration, and its zero value sets no bound.
Only Dispatch's `migrationOptions` (`packages/envoy/cmd/dispatchd/startup_database.go`) sets it, and the broker's runner does not.

Past the limit, the lock watch cancels the migration.
One that was at work ends as a `*HeldSavesError`, which `RetryLockTimeouts` does not try again, because it would hold the same sessions up again.
One that waited for a lock of its own while that read or save waited ends as a `*LockTimeoutError` with `Held` set, and is tried again.
The limit is on the wait and not on the migration's own time, so a long migration that holds nobody up runs on within its `statement_timeout`.

The watch cancels only a statement that its reading before saw too, which it tells by the statement's start time.
A cancel that reaches PostgreSQL late would otherwise end the runner's next statement, or its commit.
The runner waits up to 1 s (`deadlineCancelTimeout`) for the answer of a reading in flight, because that answer alone says why the statement was cancelled.

The [store's README](../dispatch/store/README.md#migration-guardrails) says what the limit does not see and how to repair a migration that was broken off.

# SQL lexer driver and upstream `scan.l` mapping

`scanl.go` transcribes PostgreSQL 18's `scan.l` lexer.
`lexSQL` and `TokenReader` share the same rule table (`lexRules`) and candidate driver (`scanl_driver.go`).

## Driver dispatch and token return

In `lexer.step`, `<xqs>` has no rows in `lexRules`: `<xqs>{quotecontinue}` is the only rule of that state with an action of its own (`actQuotecontinue`).
`<xqs>{quotecontinuefail}`, `<xqs>{other}`, and `<xqs><<EOF>>` all return the literal via `yyless(0)` (`actQuoteStopFail`), so `step` branches directly on `matchQuotecontinue`.

In the main candidate loop, `{identifier}`, `{whitespace}`, and `{self}` dispatch directly to their match and action functions instead of calling through `lexMatcher.match` and `lexAction.act`, allowing `actOneToken` to inline.

`lexer.ret` assigns `l.tok`'s fields individually rather than building a struct literal and copying it in.
A whole struct literal makes word-sized stores followed by wider loads, which prevents store-to-load forwarding.

## Reference driver in tests

`lexSQLReference` in `scanl_driver_test.go` evaluates every rule of the active state at every byte and takes the longest match, breaking ties by earliest rule.
It shares `lexRules`, matchers, and actions with `lexSQL`, so the two differ in candidate pruning alone.
`TestFastDriverMatchesReferenceOnEveryMigrationAndBindStatement` verifies token-for-token equality and `begins`/`oneByte`/`follows` invariants over every Dispatch and broker migration, every statement in `asof/testdata/bind-statements.txt`, and the exhaustive 3-piece alphabet corpus.

## `scan.l` pattern table for `lexMatcher.begins` and `lexMatcher.follows`

Matchers backed by `lexLiterals` check `s[0]` in `begins` and `s[1]` in `follows`.
Every other matcher corresponds to PostgreSQL's `scan.l` patterns as follows:

| Matcher(s) | `scan.l` pattern(s) |
| --- | --- |
| `matcherWhitespace` | `({space}+\|{comment})`, `comment = "--"{non_newline}*` |
| `matcherXcstart` | `\/\*{op_chars}*` |
| `matcherXbstart` | `[bB]{quote}` |
| `matcherXhstart` | `[xX]{quote}` |
| `matcherXnstart` | `[nN]{quote}` |
| `matcherXestart` | `[eE]{quote}` |
| `matcherQuote` | `'` |
| `matcherXusstart`, `matcherXuistart`, `matcherXufailed` | `[uU]&{quote}`, `[uU]&{dquote}`, `[uU]&` |
| `matcherDolqdelim` | `\$({dolq_start}{dolq_cont}*)?\$` |
| `matcherDolqfailed` | `\${dolq_start}{dolq_cont}*` |
| `matcherParam`, `matcherParamJunk` | `\${decdigit}+`, `\${decdigit}+{identifier}` |
| `matcherDquote` | `\"` |
| `matcherSelf` | `[,()\[\].;\:\+\-\*\/\%\^\<\>\=]` |
| `matcherOperator` | `{op_chars}+` |
| `matcherOpChar` | `{op_chars}` |
| `matcherDecinteger` | `{decdigit}(_?{decdigit})*` |
| `matcherIntegerJunk` | `{decinteger}{identifier}` |
| `matcherHexinteger`, `matcherHexfail` | `0[xX](_?{hexdigit})+`, `0[xX]_?` |
| `matcherOctinteger`, `matcherOctfail` | `0[oO](_?{octdigit})+`, `0[oO]_?` |
| `matcherBininteger`, `matcherBinfail` | `0[bB](_?{bindigit})+`, `0[bB]_?` |
| `matcherNumeric`, `matcherNumericfail`, `matcherNumericJunk` | `(({decinteger}\.{decinteger}?)\|(\.{decinteger}))`, `{decinteger}\.\.`, `{numeric}{identifier}` |
| `matcherReal`, `matcherRealfail`, `matcherRealJunk` | `({decinteger}\|{numeric})[Ee][-+]?{decinteger}`, `({decinteger}\|{numeric})[Ee][-+]`, `{real}{identifier}` |
| `matcherIdentifier` | `{ident_start}{ident_cont}*` |
| `matcherOther`, `matcherDot` | `.` (flex `[^\n]`) |
| `matcherXcstop` | `\*+\/` |
| `matcherStars` | `\*+` |
| `matcherXcinside` | `[^*/]+` |
| `matcherXbinside`, `matcherXhinside`, `matcherXqinside` | `[^']*`, `[^']*`, `[^']+` |
| `matcherXeinside` | `[^\\']+` |
| `matcherXeunicode`, `matcherXeunicodefail` | `[\\](u[0-9A-Fa-f]{4}\|U[0-9A-Fa-f]{8})`, `[\\](u[0-9A-Fa-f]{0,3}\|U[0-9A-Fa-f]{0,7})` |
| `matcherXeescape` | `[\\][^0-7]` |
| `matcherXeoctesc` | `[\\][0-7]{1,3}` |
| `matcherXehexesc` | `[\\]x[0-9A-Fa-f]{1,2}` |
| `matcherNewlineByte` | `\n` |
| `matcherDolqinside` | `[^$]+` |
| `matcherXdinside` | `[^"]+` |
