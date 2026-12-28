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
// No timer reads a source. The importer reads one when an event says it may have changed: a push
// of its branch (Importer.Pushed), a save of it in Settings (Importer.Saved), a person's sync (the
// Refresh button or `dispatch architecture-sync`), and, for a source whose last read GitHub
// refused the App for its access, a grant of that access (Importer.Granted). A push the delivery
// intake hands to the importer marks each source of its repository and branch in the database
// before the intake acknowledges it, and the import that covers the push clears the mark. As a
// process starts, its one pass (Run) reads each source with no successful read and no recorded
// failure: one never read, one saved again, and one whose push mark no import cleared because a
// process stopped. A push import that GitHub fails with a 5xx, a rate limit or a network error
// tries again 4 times, 30 seconds apart, before it records the failure. A source whose last read
// failed otherwise waits for its next push, save, sync or grant. A push that never reaches the
// importer, because GitHub's webhook delivery failed for longer than its redelivery sweep keeps
// asking, the delivery durable lost it, or the intake gave up handing it over after the database
// refused every mark, waits for the source's next push.
package architecture
