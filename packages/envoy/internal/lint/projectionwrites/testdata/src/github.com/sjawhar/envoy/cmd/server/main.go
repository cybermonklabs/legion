// Command server is a main package, a root of the rule, whose own functions hold each branch of
// the rule. A runtime site and a comments writer that its census names are gone.
package main // want `^projectionwrites: projectionwrites\.RuntimeTableSites names "cmd/server/main\.go#main\.goneSite: update table", and no statement whose table is built at run time stands there any longer` `^projectionwrites: projectionwrites\.CommentsRowWriters names cmd/server/main\.go#main\.goneWriter, and the rule finds no statement there`

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

func main() {
	api.Serve()
	write()
}

// write writes the store, and so covers each writer it reaches.
func write() {
	graphstore.Write()
	_ = "delete from document_blocks where id = $1" // allowed: the function that writes the store
	insertBlock()
	func() { insertLink() }()
	listedComments()
	unlistedComments()
	pinAnchors("comments")
}

func insertBlock() {
	_ = "insert into document_blocks (node_id, block_id) values ($1, $2)" // allowed: a function a store write reaches
}

func insertLink() {
	_ = "insert into block_refs (from_node) values ($1)" // allowed: a function a store write reaches through a literal
}

// listedComments is a writer of comments the census names.
func listedComments() {
	_ = "insert into comments (id) values ($1)" // allowed: a writer CommentsRowWriters names, which a store write covers
}

// unlistedComments writes a comments row beside the store write, and the census does not name it.
func unlistedComments() {
	_ = "delete from comments where id = $1" // want `^projectionwrites: cmd/server/main\.go#main\.unlistedComments makes, unmakes or sets a projected column of a comments row \(delete from comments at line 43\), and it is none of the 3 writers of comments the rule names`
}

// pinAnchors is a site of RuntimeTableSites whose update sets the anchor's block_id key alone.
func pinAnchors(table string) {
	_ = "update " + table + " set anchor = jsonb_set(anchor, '{block_id}', $1) where id = $2" // allowed: a runtime site the census names, which sets no projected column
}

// uncovered holds each write no store write reaches.
func uncovered(id string) {
	_ = "insert into document_blocks (node_id) values ($1)"             // want `^projectionwrites: insert into document_blocks inside main\.uncovered, which no store write reaches: a row of a projected table is made, unmade or given a column a tuple projects only beside the store write that states it\. Where a caller in a package above covers it, name it in projectionwrites\.CoveredAbove, as \{Writer: cmd/server/main\.go#main\.uncovered, Caller: <the covering caller>\}$`
	_ = "delete from block_refs where id = $1"                          // want `^projectionwrites: delete from block_refs inside main\.uncovered, which no store write reaches`
	_ = "update document_blocks set parent_block_id = $1 where id = $2" // want `^projectionwrites: update document_blocks setting parent_block_id \(the block's part_of tuple\) inside main\.uncovered, which no store write reaches`
	_ = "update document_blocks as d where d.id = $1"                   // want `^projectionwrites: update document_blocks, whose assignments the rule cannot read inside main\.uncovered, which no store write reaches`
	_ = "update document_blocks set f(x) = 1 where id = $1"             // want `^projectionwrites: update document_blocks setting "f\(x\) = 1", which the rule cannot read inside main\.uncovered, which no store write reaches`
	_ = "update document_blocks set seen_at = now() where id = $1"      // allowed: an update of a column no tuple projects
	_ = "update comments set anchor = jsonb_set(anchor, '{quote}', $1)" // allowed: an update of an anchor key its tuple does not state
	_ = "select id from document_blocks where id = $1"                  // allowed: a read
}

// anchorArtifact moves a comment's anchor to another artifact, which its anchored_to tuple states.
func anchorArtifact() {
	_ = "update comments set anchor = jsonb_set(anchor, '{artifact_id}', $1) where id = $2" // want `^projectionwrites: update comments setting the anchor's artifact_id key \(the comment's anchored_to tuple\) inside main\.anchorArtifact, which no store write reaches` `^projectionwrites: cmd/server/main\.go#main\.anchorArtifact makes, unmakes or sets a projected column of a comments row`
}

// viaLiteral writes in a function literal, which the rule reads as its declaring function.
func viaLiteral() {
	purge := func() {
		_ = "delete from block_refs where id = $1" // want `^projectionwrites: delete from block_refs inside main\.viaLiteral, which no store write reaches`
	}
	purge()
}

// runtime holds writes whose table is built at run time.
func runtime(table string) {
	_ = "update " + table + " set block_id = $1 where id = $2" // want `^projectionwrites: update table inside main\.runtime: the statement's table is built at run time, so the rule cannot read which table it writes: projectionwrites\.RuntimeTableSites names each such site, here "cmd/server/main\.go#main\.runtime: update table"`
	_ = fmt.Sprintf("delete from %s where id = $1", table)     // want `^projectionwrites: delete from table inside main\.runtime: the statement's table is built at run time`
	_ = "update " + table + ": " + "failed"                    // allowed: a write's head that goes on as prose is no statement
	_ = fmt.Sprintf("insert into %s values ($1)", "notes")     // allowed: a site the census names that reaches no projected table
}

// rawRuntime builds a write whose table is built at run time in a raw literal, the write's head on
// the literal's second line, where it is reported.
func rawRuntime(table string) {
	_ = `select 1;
	update ` + table + ` set block_id = $1 where id = $2` // want `^projectionwrites: update table inside main\.rawRuntime: the statement's table is built at run time`
}

// formatted builds writes whose table a format's verb names as fmt reads it: through an explicit
// index, and past a verb whose width a star takes from an argument of its own. A verb whose index
// fmt refuses (below 1, not digits, or past the last argument) takes no argument, and a plain verb
// past the last argument has none passed: each names no table, so its write is one whose table the
// rule cannot read.
func formatted(id, table string, width, batch int) {
	_ = fmt.Sprintf("update %[2]s set block_id = $1 where id = %[1]s", id, table)        // want `^projectionwrites: update table inside main\.formatted: the statement's table is built at run time`
	_ = fmt.Sprintf("/* batch %*d */ delete from %s where id = $1", width, batch, table) // want `^projectionwrites: delete from table inside main\.formatted: the statement's table is built at run time`
	_ = fmt.Sprintf("update %[0]s set block_id = $1 where id = $2", table)               // want `^projectionwrites: update no argument: fmt refuses the verb's index inside main\.formatted: the statement's table is built at run time`
	_ = fmt.Sprintf("update %[-1]s set block_id = $1 where id = $2", table)              // want `^projectionwrites: update no argument: fmt refuses the verb's index inside main\.formatted: the statement's table is built at run time`
	_ = fmt.Sprintf("update %[9]s set block_id = $1 where id = $2", table)               // want `^projectionwrites: update no argument: fmt refuses the verb's index inside main\.formatted: the statement's table is built at run time`
	_ = fmt.Sprintf("/* %s */ update %s set block_id = $1 where id = $2", id)            // want `^projectionwrites: update an argument the call does not pass inside main\.formatted: the statement's table is built at run time`
}

// blocksAt is a site of RuntimeTableSites that reaches document_blocks, so it is held as a delete
// of document_blocks is.
func blocksAt(table string) {
	_ = "delete from " + table + " where id = $1" // want `^projectionwrites: delete from document_blocks \(its table built at run time: table\) inside main\.blocksAt, which no store write reaches`
}

// misSet is a site of RuntimeTableSites whose census says it sets other than the rule reads.
func misSet(table string) {
	_ = "update " + table + " set anchor = jsonb_set(anchor, '{quote}', $1)" // want `^projectionwrites: update table inside main\.misSet: projectionwrites\.RuntimeTableSites says it sets \["the anchor's block_id key"\] in comments, and the rule reads it setting \["the anchor's quote key"\] there`
}

// staleSite is named by RuntimeTableSites, and builds no table at run time any longer.
func staleSite() { // want `^projectionwrites: projectionwrites\.RuntimeTableSites names "cmd/server/main\.go#main\.staleSite: update table", and no statement whose table is built at run time stands there any longer`
	_ = "update document_blocks set seen_at = now() where id = $1"
}

// staleWriter is named by CommentsRowWriters, and writes no comments row.
func staleWriter() { // want `^projectionwrites: projectionwrites\.CommentsRowWriters names cmd/server/main\.go#main\.staleWriter, and the rule finds no statement there`
	_ = "update comments set seen = true where id = $1"
}

// qualified writes projected tables a schema or ONLY qualifies, each held as the bare table is,
// and tables built at run time after a schema the statement spells or builds, each a site whose
// table carries that schema. A read, another verb and prose after a write's head find nothing.
func qualified(schema, table, reason string) {
	_ = "insert into public.document_blocks (node_id) values ($1)"        // want `^projectionwrites: insert into document_blocks inside main\.qualified, which no store write reaches`
	_ = `delete from only "public".block_refs where id = $1`              // want `^projectionwrites: delete from block_refs inside main\.qualified, which no store write reaches`
	_ = "update public." + table + " set block_id = $1 where id = $2"     // want `^projectionwrites: update public\.table inside main\.qualified: the statement's table is built at run time, so the rule cannot read which table it writes: projectionwrites\.RuntimeTableSites names each such site, here "cmd/server/main\.go#main\.qualified: update public\.table"`
	_ = `delete from "upkeep_proof".` + table + ` where id = $1`          // want `^projectionwrites: delete from "upkeep_proof"\.table inside main\.qualified: the statement's table is built at run time`
	_ = "insert into public." + table + " (id) values ($1)"               // want `^projectionwrites: insert into public\.table inside main\.qualified: the statement's table is built at run time`
	_ = "update " + schema + "." + table + " set block_id = $1"           // want `^projectionwrites: update schema\.table inside main\.qualified: the statement's table is built at run time`
	_ = fmt.Sprintf("update public.%s set block_id = $1", table)          // want `^projectionwrites: update public\.table inside main\.qualified: the statement's table is built at run time`
	_ = fmt.Sprintf("delete from %s.%s where id = $1", schema, table)     // want `^projectionwrites: delete from schema\.table inside main\.qualified: the statement's table is built at run time`
	_ = "select node_id from public.document_blocks where id = $1"        // allowed: a read
	_ = "select id from public." + table + " where id = $1"               // allowed: a read of a table built at run time
	_ = "analyze public." + table                                         // allowed: another verb
	_ = fmt.Sprintf("alter table public.%s set (fillfactor = 90)", table) // allowed: another verb
	_ = "update public." + table + ": " + reason                          // allowed: a write's head that goes on as prose is no statement
}
