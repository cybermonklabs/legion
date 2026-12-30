// Package architecture is the importer of the architecture notes of a project. For each source of
// the project, the importer reads the notes (.dispatch/architecture/*.md) from the repository of
// the source on GitHub. It checks the note set as a whole (notes.Parse), and an invalid note set
// gives one error that names each problem. It refuses an invalid note set whole, and the previous
// model of the source stays in place. It stores a valid note set as a snapshot of its commit,
// which no later import changes, and in the component tables. A failure of GitHub or of the notes is
// recorded on the source's row; a failure of the database is returned with nothing recorded, so the
// next sync imports the source. While a source's architecture tree
// keeps its SHA, the importer reads notes that do not parse, or are over a size limit, once: the
// source's row records the tree with the failure, and a later sync of that tree by any process of
// the same build records the failure again without reading the notes. A failure that another
// build, or a later write of the source's sync, recorded does not count.
//
// A read of GitHub starts only from a read the source's row says is owed (read_owed_at). An event
// that says the source may have changed marks it owed in the transaction that claims the event: a
// push of its branch (Importer.Pushed), a save in Settings during a read, and a person's sync
// (the Refresh button or `dispatch architecture-sync`).
// A grant (Importer.MarkGranted) leaves a separate mark for the next read already due. Adding
// repositories to an installation marks only the repositories the event names. A person's
// sync writes its mark and claims the read in one statement, and takes the source from a read that
// holds it: that read was claimed before the mark, so its head may be older than the person's call,
// and it stores nothing. A person's sync answers with what its own read stored. When its read
// stored nothing (a later person's sync or a save in Settings took the source, or its claim was too
// old to begin), it answers with an answer stored for a mark at or after its own, read in the same
// statement that finds it, and claims the read again only while no read holds the source and no
// stored answer covers its mark. A save in Settings sets answered_marks to 0, so only an answer for
// the settings in force covers a mark. A person's
// sync reads a source turned off in Settings too; no other mark reaches one, and no claim takes one.
// Each process marks, as it starts and each hour, each source no answer of GitHub reached for a day
// (Run). It asks GitHub nothing to do so.
//
// Each process claims owed sources, oldest mark first, with up to four reads at once: after a mark
// it wrote commits, and each minute. A claim holds the source for 5 minutes in the database's time.
// Before a read asks GitHub anything it checks that its claim is still its own, that no save in
// Settings came after the claim, and that the claim has 3 minutes or more left. Its requests end when
// 3 minutes are left and its writes when the claim ends, both counted from a reading of the clock
// before that check. Every store of the read fences on the claim, on the claim's end by the
// database's clock and on the count of saves in Settings the claim read. So a read whose claim
// another read took (after a stopped process, or a person's sync), whose claim ended, or whose
// settings a save replaced, stores nothing: no answer, no failure and no retry time. A save leaves a
// live claim in place, so no read starts beside it. Marks of several sources lock their rows in the
// order a store locks a project's rows. A read GitHub answered (the notes stored, the notes refused
// for what they hold, or the App's access refused) clears the owed read, unless an event marked the
// source again during the read, and stamps answered_at and answered_marks. A read GitHub did not
// answer anywhere (a 5xx, a rate limit, a network failure, the deadline, the default branch's lookup
// for the CI checks map included) records the failure and keeps the source owed until
// read_retry_at, 1 minute after the first such read, doubling to an hour. A read that a failure of
// the database stopped records nothing, not even a failed read or a retry time, and does not give
// its claim back: the source stays owed, and the first claim after the claim's 5 minutes reads it,
// with no person's sync. A give-back would let the same reader claim the source again at once. So
// one read of a source runs at a time, but for a person's sync and the read it took the source from,
// whose further GitHub requests store nothing; a lost event leaves a source stale for 24 hours after
// its last answer, plus the hour to the next mark, the minute to the next claim and the read's 2
// minutes, once GitHub answers; and a quiet source costs one read a day.
package architecture
