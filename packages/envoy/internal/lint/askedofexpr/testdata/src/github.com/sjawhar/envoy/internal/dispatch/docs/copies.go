// Package docs holds copies of the rule outside inboxsql's asks.go, each reported: a copy in each
// spelling the rule reads, a copy of the join, and a copy in a comment, which the rule reads as the
// file's text.
package docs

import "regexp"

const q1 = "select coalesce(asked_of, assignee) from asks"                                                   // want `^askedofexpr: internal/dispatch/docs/copies\.go spells the rule for which person an ask waits on`
const q2 = "select coalesce( a.asked_of , i.assignee ) from asks a"                                          // want `^askedofexpr: internal/dispatch/docs/copies\.go spells the rule for which person an ask waits on`
const q3 = `select coalesce("a""b".asked_of, 'fallback') from asks as "a""b"`                                // want `^askedofexpr: internal/dispatch/docs/copies\.go spells the rule for which person an ask waits on`
const q4 = `select coalesce(ä.asked_of, 'fallback') from asks as ä`                                          // want `^askedofexpr: internal/dispatch/docs/copies\.go spells the rule for which person an ask waits on`
const q5 = `SELECT COALESCE(PUBLIC.ASKS.asked_of, 'fallback') FROM asks`                                     // want `^askedofexpr: internal/dispatch/docs/copies\.go spells the rule for which person an ask waits on`
const q6 = `select coalesce(a.ASKED_OF, i.assignee) from asks a`                                             // want `^askedofexpr: internal/dispatch/docs/copies\.go spells the rule for which person an ask waits on`
const q7 = `select coalesce(a."asked_of", i.assignee) from asks a`                                           // want `^askedofexpr: internal/dispatch/docs/copies\.go spells the rule for which person an ask waits on`
const q8 = `select coalesce(a.U&"asked_of", i.assignee) from asks a`                                         // want `^askedofexpr: internal/dispatch/docs/copies\.go spells the rule for which person an ask waits on`
const q9 = `select coalesce(U&"\00e4".asked_of, 'fallback') from asks as U&"\00e4"`                          // want `^askedofexpr: internal/dispatch/docs/copies\.go spells the rule for which person an ask waits on`
const q10 = `select coalesce(U&"!00e4" UESCAPE '!'.asked_of, 'fallback') from asks as U&"!00e4" UESCAPE '!'` // want `^askedofexpr: internal/dispatch/docs/copies\.go spells the rule for which person an ask waits on`

const joins = `left join projects p on p.key = coalesce(i.project_key, ar.project_key)`                                              // want `^askedofexpr: internal/dispatch/docs/copies\.go spells the join the rule reads, the project reached through either owner, which is written once, in internal/dispatch/inbox/inboxsql/asks\.go`
const joinsCase = `left join projects p on p.key = (case when i.project_key is not null then i.project_key else ar.project_key end)` // want `^askedofexpr: internal/dispatch/docs/copies\.go spells the join the rule reads, the project reached through either owner, which is written once, in internal/dispatch/inbox/inboxsql/asks\.go`

// The two-step spelling: coalesce(a.asked_of, i.assignee). // want `^askedofexpr: internal/dispatch/docs/copies\.go spells the rule for which person an ask waits on`

const other = `select coalesce(a.asked_ofx, i.assignee) from asks a`             // allowed: another column, the name read whole
const quotedCapitals = `select coalesce(a."ASKED_OF", i.assignee) from asks a`   // allowed: a quoted name keeps its case, so it is another column
const escaped = "select coalesce(\"a\".asked_of, 'fallback') from asks"          // allowed: a quote a Go string escapes is no quote in the file's text
const assignee = `select coalesce(i.assignee, p.default_assignee) from issues i` // allowed: no ask's asked_of

// needle is the rule's own pattern, its parenthesis apart from its word.
var needle = regexp.MustCompile(`(?i)\bcoalesce\s*\(\s*(?:\w+\.)*asked_of\b`) // allowed: the pattern's text spells no copy of the rule
