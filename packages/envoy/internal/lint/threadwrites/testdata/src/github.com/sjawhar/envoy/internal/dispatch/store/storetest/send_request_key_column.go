// Package storetest writes a message as the release before did.
package storetest

// previousSend inserts a message outside any function, a listed site by its own name.
const previousSend = "insert into messages (id) values ($1)" // allowed: a listed site outside any function

// previousReply inserts a reply in the same file, a second listed site by its own name.
const previousReply = "insert into messages (id, in_reply_to) values ($1, $2)" // allowed: a second package-level statement is a site of its own
