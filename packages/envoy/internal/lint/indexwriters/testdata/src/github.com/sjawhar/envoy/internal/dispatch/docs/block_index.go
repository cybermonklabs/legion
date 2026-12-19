package docs

import (
	"regexp"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// indexStoredVersion is a listed pass that writes by a statement of its own.
func indexStoredVersion(exec func(string, ...any)) {
	exec(`insert into document_blocks (artifact_id, block_id) values ($1, $2)`) // allowed: a listed pass
}

// stampVersionEvent calls the store's writer, and the register names it no more.
func stampVersionEvent() {
	graphstore.QueueCaused() // want `^indexwriters: docs/block_index\.go#stampVersionEvent writes "graphstore\.QueueCaused" and is in no register of the index passes \(indexwriters\.IndexPasses\); it reads neither side of a projection`
}

// settler runs a settlement's passes.
type settler struct{}

// settleBlocks is a method that writes through the store's writer, keyed by its own name.
func (s *settler) settleBlocks() {
	graphstore.Write() // want `^indexwriters: docs/block_index\.go#settleBlocks writes "graphstore\.Write" and is in no register of the index passes`
}

// plantedIndexWrite is the plant: a pass in no register.
func plantedIndexWrite() string {
	return `delete from block_refs where artifact_id = $1` // want `^indexwriters: docs/block_index\.go#plantedIndexWrite writes "delete from block_refs" and is in no register of the index passes \(indexwriters\.IndexPasses\); it reads neither side of a projection: say what it reads, so a reader can tell a writer from a repair$`
}

// repairComments reads the store to write a projected table: a repair, whose message names what it
// reads.
func repairComments(exec func(string, ...any)) {
	exec(`select n.id from graph_nodes n join graph_tuples_current t on t.from_id = n.id`) // allowed: a read is no write
	exec("UPDATE comments\n\t\tSET body = $2 WHERE id = $1")                               // want `^indexwriters: docs/block_index\.go#repairComments writes "update comments" and is in no register of the index passes \(indexwriters\.IndexPasses\); it reads graph_nodes \(the store\), graph_tuples_current \(the store\): say what it reads`
}

// passesTheWriterOn passes the store's writer on as a value.
func passesTheWriterOn() func() string {
	return graphstore.WriteArms // want `^indexwriters: docs/block_index\.go#passesTheWriterOn writes "graphstore\.WriteArms" and is in no register`
}

// callsAMethod calls a method of a writer's name, which is no writer of the store.
func callsAMethod(batch *graphstore.Batch) {
	batch.Write() // allowed: a method of another type of a writer's name
}

// datesTheWrite calls a function of graphstore that graphstoretest.WriteFunctions does not list,
// which is no writer of the store.
func datesTheWrite() {
	graphstore.StatementTime() // allowed: a function of graphstore the writers' list leaves out
}

// readsAndWritesElsewhere reads a projected table and writes another table.
func readsAndWritesElsewhere(exec func(string, ...any)) {
	exec(`select body from document_blocks where artifact_id = $1`)                  // allowed: a read
	exec(`insert into document_blocks_archive (artifact_id) values ($1)`)            // allowed: another table whose name starts the same way
	exec(`delete from block_refs_owed where artifact_id = $1 returning artifact_id`) // allowed: another table
	// A comment that spells out an update of comments is no statement.
}

// purgeRefs is a statement a constant holds outside any function, which is no pass; the function
// that runs it is.
const purgeRefs = "DELETE FROM block_refs WHERE artifact_id = $1" // allowed: a constant is no pass

// purge runs it, in another case and over a line break.
func purge(exec func(string, ...any)) {
	exec(purgeRefs)                                                              // want `^indexwriters: docs/block_index\.go#purge writes "delete from block_refs" and is in no register`
	exec("insert into\n\tgraph_tuples (from_id) select id from document_blocks") // want `^indexwriters: docs/block_index\.go#purge writes "insert into graph_tuples" and is in no register of the index passes \(indexwriters\.IndexPasses\); it reads document_blocks \(a projected table\): say what it reads`
}

// writeByValue is a pass a package-level variable holds.
var writeByValue = func(exec func(string, ...any)) {
	exec(`insert into block_refs (artifact_id) values ($1)`) // want `^indexwriters: docs/block_index\.go#writeByValue writes "insert into block_refs" and is in no register of the index passes`
}

// writers names a writer of the store outside any function.
var writers = []func(){graphstore.Write} // want `^indexwriters: docs/block_index\.go#writers writes "graphstore\.Write" and is in no register of the index passes`

// projectedWritePattern returns the rule's own pattern, its words apart by \s+.
func projectedWritePattern() *regexp.Regexp {
	return regexp.MustCompile(`(?is)\b(?:insert\s+into|update|delete\s+from)\s+(?:document_blocks|block_refs|comments|graph_nodes|graph_tuples)\b`) // allowed: the pattern folds to no write of a projected table or the store
}

// purgeStatements holds a statement a function runs through a range, which folds no text, so the
// variable is the pass, keyed by its own name.
var purgeStatements = []string{
	"insert into graph_tuples (from_id) select id from comments", // want `^indexwriters: docs/block_index\.go#purgeStatements writes "insert into graph_tuples" and is in no register of the index passes \(indexwriters\.IndexPasses\); it reads comments \(a projected table\): say what it reads`
}

// purgeAll runs them, and is no pass of its own.
func purgeAll(exec func(string, ...any)) {
	for _, statement := range purgeStatements { // allowed: the statement is purgeStatements', reported where it holds it
		exec(statement)
	}
}
