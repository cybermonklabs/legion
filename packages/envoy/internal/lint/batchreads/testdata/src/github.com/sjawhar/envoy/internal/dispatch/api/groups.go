// Package api holds statements of requests on the two batch tables, each reported, and statements beside them that are none.
package api

const groupsTable = "merge_bot_groups"

func read(query func(string, ...any)) {
	query("select id from merge_bot_groups where repo = $1")                                                      // want `^batchreads: read reads merge_bot_groups or merge_bot_queue_reads without`
	query("select id from " + groupsTable + " where repo = $1")                                                   // want `^batchreads: read reads`
	query(`select read_at from public."merge_bot_queue_reads" where repo = $1`)                                   // want `^batchreads: read reads`
	query("select 1 from merge_bot_stagings s join merge_bot_groups g on g.id = s.group_id")                      // want `^batchreads: read reads`
	query("select id from merge_bot_stagings where repo = $1")                                                    // allowed: another table
	query("select id from merge_bot_groups_archive where repo = $1")                                              // allowed: another table
	query("merge_bot_groups holds what the merge bot chose")                                                      // allowed: no statement
	query("select 1 from merge_bot_groups g where repo = $1<admitted> and exists (select from merge_bot_groups)") // want `^batchreads: read reads`
}
