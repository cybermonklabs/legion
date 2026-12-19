package api

import "fmt"

// owedClaim is embedqueue's claimOwedStatement's shape: owed rows locked at the update level in one
// WITH query, the issues' embeddings rows locked at the share level of e in another, and issues
// joined in a third that locks nothing.
const owedClaim = "with due as ( select o.issue_key from embeddings_issue_owed o where o.next_attempt_at <= now() " + // allowed: each lock clause's level holds no owner table
	"order by o.next_attempt_at, o.issue_key limit $1 for update skip locked ), " +
	"held as materialized ( select e.id, e.content_hash from embeddings e join due d on e.kind = 'issue' " +
	"and e.id = d.issue_key for share of e skip locked ), " +
	"item as ( select d.issue_key, i.key is not null as live, t.text from due d " +
	"left join issues i on i.key = d.issue_key " +
	"cross join lateral (select issue_embedding_text(i.title, issue_embedding_spec(i.key)) as text) t ) " +
	"select issue_key from item"

// issueText is a statement's part spliced in through a constant.
const issueText = `issue_embedding_text(i.title, issue_embedding_spec(i.key))`

// levels holds a lock clause in each shape of the tables around it: the clause is matched against
// the query level it locks, the closest parenthesised group around it, or the whole statement
// where it stands outside every group or the statement's parentheses or quotes do not pair up.
func levels(query func(string, ...any)) {
	query(owedClaim)
	query("with picked as (select key from issues where key = $1 for update) select key from picked")                                                                  // want `^ownerlocks: the statement in levels locks a row of`
	query("select s.key from (select key from issues) s for share")                                                                                                    // want `^ownerlocks: the statement in levels takes a row lock on`
	query("update embeddings set dead = true where id in (select key from issues where key = $1 for share)")                                                           // want `^ownerlocks: the statement in levels takes a row lock on`
	query("with o as (select key from issues) select d.id from doc_checkpoints d join o on o.key = d.id for share")                                                    // want `^ownerlocks: the statement in levels takes a row lock on`
	query("with due as ( select o.issue_key from embeddings_issue_owed o join issues i on i.key = o.issue_key for share of o skip locked ) select issue_key from due") // want `^ownerlocks: the statement in levels takes a row lock on`
	query("with due as (select key from embeddings_issue_owed where note <> ')' for update) select key from issues where key in (select key from due)")                // allowed: a parenthesis inside a literal is no group's
	query("with due as (select key from issues where note <> '(' for share) select key from due")                                                                      // want `^ownerlocks: the statement in levels takes a row lock on`
	query("with due as (select key from embeddings_issue_owed for update skip locked) select key from issues where key in (select key from due")                       // want `^ownerlocks: the statement in levels locks a row of`
	query("with due as (select key from embeddings_issue_owed for update skip locked)) select key from issues where key in (select key from due)")                     // want `^ownerlocks: the statement in levels locks a row of`
	query("with due as (select key from embeddings_issue_owed where note = ' for update) select key from issues where key in (select key from due)")                   // want `^ownerlocks: the statement in levels locks a row of`
	query("with due as (select key from embeddings_issue_owed where note <> 'it''s (' for update) select key from issues where key in (select key from due)")          // allowed: a doubled quote leaves the pairing as it was
}

// spliced builds its statements through calls the fold cannot resolve, whose literals fill their
// gaps: where they pair up around no clause the statement is read by its levels, and where they
// leave a parenthesis or a quote unpaired the whole statement is the clause's level.
func spliced(query func(string, ...any), quote func(string) string) {
	query(`with due as (select o.issue_key from embeddings_issue_owed o for update skip locked), item as (select d.issue_key, ` + fmt.Sprint("t.text") + ` as hash from due d left join issues i on i.key = d.issue_key cross join lateral (select ` + issueText + ` as text) t) select issue_key from item`) // allowed: each lock clause's level holds no owner table
	query("with due as (select key from embeddings_issue_owed for update) select key from issues where key in " + fmt.Sprint("(") + "select key from due")                                                                                                                                                    // want `^ownerlocks: the statement in spliced locks a row of`
	query("with due as (select key from embeddings_issue_owed where note = " + quote("'") + " for update) select key from issues where key in (select key from due)")                                                                                                                                         // want `^ownerlocks: the statement in spliced locks a row of`
}
