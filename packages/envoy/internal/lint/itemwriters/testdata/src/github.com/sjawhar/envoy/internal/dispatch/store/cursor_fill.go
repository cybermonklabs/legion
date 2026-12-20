// Package store declares the boot fills on CursorFill, whose batch writes the progress row of a
// table it names at run time: the census admits it for the tables itemwriters.CursorFillTables
// declares alone.
package store

// CursorFill is a boot fill over a progress table.
type CursorFill struct {
	name, table string
}

// batch advances the fill's progress row, whose table it names at run time.
func (f *CursorFill) batch(exec func(string, ...any)) {
	exec(`update ` + f.table + ` set cursor = $1, done = $2`) // allowed: a writer itemwriters.ItemRowWriters names, of a table the rule cannot read
}

// The fills of CursorFillTables, each in a shape the rule reads: a literal of the type, one by
// pointer, and ones whose type a slice or a map literal gives.
var (
	PriorityMembersFill = CursorFill{name: "priority_members", table: "priority_members_fill"} // allowed: a table itemwriters.CursorFillTables declares
	IssueResolvedFill   = &CursorFill{table: "issue_resolved_fill"}                            // allowed: a fill by pointer
	fieldFills          = []CursorFill{{table: "priority_members_fields_fill"}}                // allowed: an element whose type the slice gives
	orderFills          = map[string]*CursorFill{"order": {table: "priority_members_order_fill"}}
)

// The fills the rule refuses: a table the list does not declare, as a literal, as a slice's
// element and as an array's keyed element, a table that is no string literal, and no table at all.
var (
	commentsFill  = CursorFill{table: "comments"}              // want `^itemwriters: a CursorFill on table "comments", which itemwriters\.CursorFillTables does not declare\. CursorFill\.batch updates its fill's progress row by a table it names at run time`
	nestedFills   = [][]CursorFill{{{table: "asks_fill"}}}     // want `^itemwriters: a CursorFill on table "asks_fill"`
	keyedFills    = [2]CursorFill{1: {table: "messages_fill"}} // want `^itemwriters: a CursorFill on table "messages_fill"`
	namedFill     = CursorFill{table: tableName}               // want `^itemwriters: a CursorFill whose table is no string literal`
	tablelessFill = CursorFill{name: "nameless"}               // want `^itemwriters: a CursorFill whose table is no string literal`
)

const tableName = "issue_resolved_fill"

// otherFill is a type of another name, whose literals are no fill the rule reads.
type otherFill struct{ table string }

var unread = otherFill{table: "comments"} // allowed: a literal of another type
