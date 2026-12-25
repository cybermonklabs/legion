package api

// seedMessage inserts a message, a listed site, and a second message.
func seedMessage(t tx, id string) {
	t.Exec("insert into messages (id) values ($1)", id)                 // allowed: a listed site
	t.Exec("insert into messages (id, reply) values ($1, $2)", id, "r") // want `^threadwrites: api/messages\.go#seedMessage insert messages writes into a thread a second time \(its first write is at line 5\): one site names one write, so give each write a function of its own and each its entry in threadwrites\.Sites$`
}

// copyThread inserts a comment and a message in one statement, with no entry.
func copyThread(t tx) {
	t.Exec("insert into comments (id) values ($1); insert into messages (id) values ($1)", "c") // want `^threadwrites: api/messages\.go#copyThread insert comments writes into a thread, and` `^threadwrites: api/messages\.go#copyThread insert messages writes into a thread, and`
}
