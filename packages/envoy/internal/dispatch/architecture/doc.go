// Package architecture is the importer of the architecture notes of a project. For each source of
// the project, the importer reads the notes (.dispatch/architecture/*.md) from the repository of
// the source on GitHub. It checks the note set as a whole (notes.Parse), and an invalid note set
// gives one error that names each problem. It refuses an invalid note set whole, and the previous
// model of the source stays in place. It stores a valid note set as a snapshot of its commit,
// which no later import changes, and in the component tables. While a source's architecture tree
// keeps its SHA, a process reads notes that do not parse, or are over a size limit, once, and
// records the same failure on each later sync. It does not remember a failed GitHub read or a
// failed projection.
package architecture
