package api

type tx struct{}

func (tx) Exec(sql string, args ...any) {}

// move moves an issue to another project with the text of the control's planted update, in
// capitals across lines, written with escapes so the line it starts on can hold its row.
func move(t tx, key string) {
	t.Exec("\n\t\tUPDATE issues\n\t\t   SET project_key = $2, updated_at = now()\n\t\t WHERE key = $1", key, "OTHER") // want `^searchlabel: internal/dispatch/api/issues\.go: move moves an item search_items holds, or its owner, to another owner: " update issues set project_key = \$2, updated_at = now\(\) where key = \$1"\. a search scoped to a project tests the item's project label first, so a move that leaves the label behind hides the item from its new project's searches\. Write a row of search_items_queue for each moved item in the move's transaction, which the worker takes under the search items lock and relabels from: a relabel of search_items in the move would write it in a person's write, outside that lock\. Then name the writer in searchlabel\.Allowed with the reason$`
}

// moves holds a move of each table's owner columns, each with no entry.
func moves(t tx) {
	t.Exec("update artifacts a set project_key = $2 where a.id = $1;")                    // want `^searchlabel: internal/dispatch/api/issues\.go: moves moves an item search_items holds, or its owner, to another owner: "update artifacts a set project_key`
	t.Exec("update artifacts set session_id = $2 where id = $1;")                         // want `^searchlabel: internal/dispatch/api/issues\.go: moves moves an item .*: "update artifacts set session_id`
	t.Exec("update comments set artifact_id = $2 where id = $1;")                         // want `^searchlabel: internal/dispatch/api/issues\.go: moves moves an item .*: "update comments set artifact_id`
	t.Exec("update asks as k set block_artifact_id = $3, block_id = $2 where k.id = $1;") // want `^searchlabel: internal/dispatch/api/issues\.go: moves moves an item .*: "update asks as k set block_artifact_id`
	t.Exec("update only messages set issue_key = $2 where id = $1;")                      // want `^searchlabel: internal/dispatch/api/issues\.go: moves moves an item .*: "update only messages set issue_key`
	t.Exec("update projects set key = 'NEW' where key = 'OLD';")                          // want `^searchlabel: internal/dispatch/api/issues\.go: moves moves an item .*: "update projects set key`
	t.Exec("update public.issues set key = 'B-1' where key = $1;")                        // want `^searchlabel: internal/dispatch/api/issues\.go: moves moves an item .*: "update public\.issues set key`
}

// readdresses holds a write of each column of a document's address, in each form of an update.
func readdresses(t tx) {
	t.Exec("update artifacts set issue_key = $2 where id = $1;")                                                    // want `^searchlabel: internal/dispatch/api/issues\.go: readdresses gives a document another address: "update artifacts set issue_key.*"\. a document keeps its issue and its slug for as long as it lives`
	t.Exec("update artifacts set name = 'from', slug = $2 where id = $1;")                                          // want `^searchlabel: internal/dispatch/api/issues\.go: readdresses gives a document another address: "update artifacts set name = 'from', slug.*"\. a document keeps its issue and its slug for as long as it lives`
	t.Exec("update artifacts set \"slug\" = $2 where id = $1;")                                                     // want `^searchlabel: internal/dispatch/api/issues\.go: readdresses gives a document another address: "update artifacts set \\"slug.*"\. a document keeps its issue and its slug for as long as it lives`
	t.Exec("update artifacts set (issue_key, name) = ($2, $3) where id = $1;")                                      // want `^searchlabel: internal/dispatch/api/issues\.go: readdresses gives a document another address: "update artifacts set \(issue_key, name\).*"\. a document keeps its issue and its slug for as long as it lives`
	t.Exec("insert into artifacts (id, slug) values ($1, $2) on conflict (id) do update set slug = excluded.slug;") // want `^searchlabel: internal/dispatch/api/issues\.go: readdresses gives a document another address: "insert into artifacts .* do update set slug.*"\. a document keeps its issue and its slug for as long as it lives`
	t.Exec("merge into artifacts a using issues i on a.id = $1 when matched then update set issue_key = i.key;")    // want `^searchlabel: internal/dispatch/api/issues\.go: readdresses gives a document another address: "merge into artifacts a .* then update set issue_key.*"\. a document keeps its issue and its slug for as long as it lives`
}

// keeps holds what moves no item: an insert, an update of another column or of a table outside
// Columns, a read, and a column of one table that only another table's rows hold.
func keeps(t tx) {
	t.Exec("insert into issues (key, project_key, title) values ('A-1', 'A', 'x');")                            // allowed: an insert creates an item and moves none
	t.Exec("update issues set title = $2 where key = $1;")                                                      // allowed: another column
	t.Exec("update comments set body = $2, edited_at = now() where id = $1;")                                   // allowed: other columns
	t.Exec("select project_key from issues where key = $1;")                                                    // allowed: a read
	t.Exec("update projects set owner = $2 where key = $1;")                                                    // allowed: another column
	t.Exec("update artifacts set name = $2, slug_locked = true where id = $1;")                                 // allowed: other columns
	t.Exec("insert into issues (key, project_key) values ($1, $2) on conflict (key) do update set title = $3;") // allowed: the upsert's update sets another column
	t.Exec("update users set project_key = $2 where id = $1;")                                                  // allowed: a table outside Columns
	t.Exec("update issues set title = $2 returning project_key = $3")                                           // allowed: the set list ends at returning
}

// moveHead and moveTail split a move between two constants, which the fold joins.
const (
	moveHead = "update issues set "
	moveTail = "project_key = $2 where key = $1"
)

// splitMove runs the move the two constants make.
func splitMove(t tx) {
	t.Exec(moveHead + moveTail) // want `^searchlabel: internal/dispatch/api/issues\.go: splitMove moves an item .*: "update issues set project_key = \$2 where key = \$1"`
}

// rekey is a move outside any function: the fold reads its value and its declaring name, which
// names the value, each a statement.
var rekey = "update issues set key = $2 where key = $1" // want `^searchlabel: internal/dispatch/api/issues\.go: rekey moves an item ` `^searchlabel: internal/dispatch/api/issues\.go: rekey moves an item `

// relabelledKey is a move outside any function, which an entry of Allowed names by the value.
var relabelledKey = "update issues set key = $2 where key = $1" // allowed: an entry of Allowed names the package-level value
