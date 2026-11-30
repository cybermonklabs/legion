package refs

import "strings"

// A count definition is the identity of what the stored counts count. Its catalog part is
// backlink_count_fingerprint_of (migration 20261130180342_backlink_counts) over the lists below,
// which are what this build's statement reads: so each build carries the lists of its own
// statement, and a migration that changes a relation's column, a function or a view one build's
// statement reads changes that build's fingerprint, while another build whose statement does not
// read it keeps its own. TestTriggerInventoryFromIssueStatement/fingerprint-covers-the-statement
// holds the three lists to the relations, columns, views and functions the statement's own
// pg_depend rows name, and the SQL functions' and views' bodies recursively.

// backlinkCountRelations is every relation the issue's count reads, with the columns it reads of
// each, in the form backlink_count_fingerprint_of takes them: `relation:column,column,...`, the
// relations by name and the columns sorted. They are the relations the triggers mark
// (backlinkMarkedRelations), whose counted columns are these columns.
var backlinkCountRelations = func() []string {
	relations := make([]string, len(backlinkMarkedRelations))
	for i, relation := range backlinkMarkedRelations {
		relations[i] = relation.name + ":" + strings.Join(relation.counted, ",")
	}
	return relations
}()

// backlinkCountViews is every view the issue's count reads, by name: none, since every arm reads
// its tables and no arm reads graph_edges.
var backlinkCountViews = []string{}

// backlinkCountFunctions is every SQL function the issue's count calls, as `name(argument types)`
// in Postgres's own spelling (oidvectortypes), sorted: the test of a pointer's targets, the
// targets of a block's pointer attribute, and the canonical login a person's author comparison
// folds both sides with.
var backlinkCountFunctions = []string{
	"block_pointer_targets(text, text)",
	"block_ref_listed(text[], text)",
	"user_threads_login(text)",
}
