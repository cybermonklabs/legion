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
// The importer reads a source when an event says it may have changed: a push of its branch
// (Importer.Pushed), a save of it in Settings (Importer.Saved), a person's sync (the Refresh button
// or `dispatch architecture-sync`), a grant of the App's access, which reads every source of its
// installation or account (Importer.Granted), and an end of that access, which reads each source it
// reaches so the source records GitHub's refusal (Importer.Revoked). A push, a grant or an end of
// access the delivery intake hands to the importer marks each source it reaches in the database
// before the intake acknowledges it, and the import that covers it clears the mark; a push's mark
// is written with the claim of its delivery, so a delivery the intake receives again imports
// nothing. A process makes a pass as it starts and one each hour (Run), and a pass reads each
// source with a mark no import cleared (one never read, one saved again, one an event marked whose
// import a stopped process never finished) and each source no read has reached for 24 hours; the
// hourly pass asks GitHub nothing while every source was read within the day. A push import that
// GitHub fails with a 5xx, a rate limit or a network error tries again 4 times, 30 seconds apart,
// before it records the failure, and keeps the source marked while it waits. An event that never
// reaches the importer, because GitHub's webhook delivery failed for longer than its redelivery
// sweep keeps asking, the delivery durable lost it, or the intake gave up handing it over, and a
// GitHub outage longer than an import's tries, leave a source stale for 25 hours at most.
package architecture
