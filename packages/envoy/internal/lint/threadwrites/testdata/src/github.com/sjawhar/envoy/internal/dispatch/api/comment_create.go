package api

// queueCommentRow inserts a comment, a listed site.
func queueCommentRow(t tx, id string) {
	t.Exec("insert into comments (id) values ($1)", id) // allowed: a listed site
}

// writeComment writes a comment through queueCommentRow, a listed site.
func (s *server) writeComment(t tx, id string) {
	queueCommentRow(t, id) // allowed: a listed site
}

// plantedThreadWrite inserts a comment, with no entry (the plant's shape).
func plantedThreadWrite() string { return "insert into comments (id) values ($1)" } // want `^threadwrites: api/comment_create\.go#plantedThreadWrite insert comments writes into a thread, and threadwrites\.Sites does not list it`

// seedReplies inserts a message in capitals across lines, written with escapes so the line it
// starts on can hold its row, with no entry.
func seedReplies(t tx) {
	t.Exec("INSERT\n\t  INTO Messages (id) VALUES ($1)", "m") // want `^threadwrites: api/comment_create\.go#seedReplies insert messages writes into a thread, and`
}

// settleAnswer sets an ask's answer, with no entry.
func settleAnswer(t tx) {
	t.Exec("update asks set state = 'answered', answer = $2 where id = $1", "a", "Yes") // want `^threadwrites: api/comment_create\.go#settleAnswer set asks\.answer writes into a thread, and`
}

// readComments reads comments and writes rows that hold no thread.
func readComments(t tx) {
	t.Exec("select id from comments where issue_key = $1", "A-1")                        // allowed: a read
	t.Exec("update asks set state = 'open' where id = $1", "a")                          // allowed: an ask's state, with no answer
	t.Exec("insert into comment_reads (id) values ($1)", "c")                            // allowed: another table
	t.Exec("update asks set state = 'open' where id = $1; select answer = $2", "a", "b") // allowed: the answer is set by no update of asks
}

// pendingAsk inserts an ask outside any function, with no entry: its site is the variable's name.
var pendingAsk = "insert into asks (id) values ($1)" // want `^threadwrites: api/comment_create\.go#pendingAsk insert asks writes into a thread, and`

// forwardComment writes a comment through queueCommentRow, with no entry.
func forwardComment(t tx) {
	queueCommentRow(t, "c") // want `^threadwrites: api/comment_create\.go#forwardComment queueCommentRow writes into a thread, and`
}

// relayMessage stores a message through createStoredMessage, with no entry.
func (s *server) relayMessage(t tx) {
	s.createStoredMessage(t, "m") // want `^threadwrites: api/comment_create\.go#relayMessage createStoredMessage writes into a thread, and`
}
