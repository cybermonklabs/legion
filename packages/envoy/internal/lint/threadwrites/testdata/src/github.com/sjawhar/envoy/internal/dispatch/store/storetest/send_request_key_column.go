// Package storetest writes a message as the release before did.
package storetest

// previousSend inserts a message in a package-level constant, a listed site.
const previousSend = "insert into messages (id) values ($1)" // allowed: a listed site, named by its constant

// previousReply inserts a message in another package-level constant, a site of its own.
const previousReply = "insert into messages (id, in_reply_to) values ($1, $2)" // allowed: a listed site, named apart from previousSend
