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
// build, or a later write of the source's sync, recorded does not count. It does not remember a
// failed GitHub read or a failed projection. A push the delivery intake hands to the importer marks
// each source of its repository and branch for the next pass in the intake's transaction, which
// also claims the push's delivery and commits before the intake acknowledges the push, and the
// push's import starts only once that transaction has committed (Importer.Pushed); the import that
// covers the push clears the mark. While the delivery intake holds its durable, the five-minute pass
// leaves out a source whose latest sync succeeded for an hour after that sync, and one whose latest
// sync refused its notes, of any build, while no push marks it; so a push that no import covered,
// because the process stopped or was killed or the import failed, is imported by the next pass of
// any process. A push that never reaches the importer, because the delivery durable lost it or
// every try of its transaction failed until the delivery reconcile gave the kept push up, leaves a
// source whose notes were refused as it is until its next push or a person's sync (the Refresh
// button or `dispatch architecture-sync`).
package architecture
