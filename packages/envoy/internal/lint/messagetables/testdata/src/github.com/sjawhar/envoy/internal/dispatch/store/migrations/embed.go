// Package migrations holds the migrations, whose triggers alone write the message tables.
package migrations

// mirrorStatement is a migration's own text, which the rule does not read.
const mirrorStatement = "insert into messages (id, issue_key, author, body) select id, issue_key, author, body from comments" // allowed: the migrations
