// Package architecture is the importer of the architecture notes of a project. For each source of
// the project, the importer reads the notes (.dispatch/architecture/*.md) from the repository of
// the source on GitHub. It checks the note set as a whole (notes.Parse), and an invalid note set
// gives one error that names each problem. It refuses an invalid note set whole, and the previous
// model of the source stays in place. It stores a valid note set as a snapshot of its commit,
// which no later import changes, and in the component tables. While a source's architecture tree
// keeps its SHA, the importer reads notes that do not parse, or are over a size limit, once: the
// source's row records the tree with the failure, and a later sync of that tree by any process of
// the same build records the failure again without reading the notes. A failure that another
// build, or a later write of the source's sync, recorded does not count.
//
// A read of GitHub starts only from a read the source's row says is owed (read_owed_at). An event
// that says the source may have changed marks it owed in the transaction that claims the event: a
// push of its branch (Importer.Pushed), a grant of the App's access or an end of it
// (Importer.MarkReached, in the delivery's or the authority's own transaction), a save of it in
// Settings, and a person's sync (the Refresh button or `dispatch architecture-sync`). A person's
// sync writes its mark first. It claims the read itself when no read holds the source. It waits out
// a read claimed before its mark, then reads, and answers with what a read claimed after its mark
// stored. A person's sync reads a source turned off in Settings too; no other mark reaches one, and
// no claim takes one. Each process marks, as it starts and each hour, each source no answer of
// GitHub reached for a day (Run). It asks GitHub nothing to do so.
//
// Each process claims owed sources, oldest mark first, with up to four reads at once: after a mark
// it wrote commits, and each minute. A claim holds the source for 5 minutes in the database's time,
// and its read ends 2 minutes after it starts. Every store of the read fences on the claim and on
// the count of saves in Settings the claim read. So a read whose claim another read took (after a
// stopped process), or whose settings a save replaced, stores nothing. A save leaves a live claim in
// place, so no read starts beside it. Marks of several sources lock their rows in the order a
// store locks a project's rows. A read GitHub answered (the notes stored, the notes refused for what
// they hold, or the App's access refused) clears the owed read, unless an event marked the source again
// during the read, and stamps answered_at. A read GitHub did not answer (a 5xx, a rate limit, a
// network failure, the deadline) records the failure and keeps the source owed until read_retry_at,
// 1 minute after the first such read, doubling to an hour. So one read of a source runs at a time; a
// lost event leaves a source stale for 24 hours after its last answer, plus the hour to the next
// mark, the minute to the next claim and the read's 2 minutes, once GitHub answers; and a quiet
// source costs one read a day.
package architecture
