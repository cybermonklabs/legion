package comparison

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// Change is one row a statement wrote, as the change log of side_by_side holds it: the table, the operation
// (INSERT, UPDATE, DELETE or TRUNCATE) and the row before and after it. A row that Fold answers keeps the
// writes it folded.
type Change struct {
	Table string         `json:"table"`
	Op    string         `json:"op"`
	Old   map[string]any `json:"old,omitempty"`
	New   map[string]any `json:"new,omitempty"`
	Xact  string         `json:"xact,omitempty"`
	steps []Change
}

// Table is what the catalog says of a table: its primary key, and each column that holds a sequence's
// number, its own or the one a foreign key names, by the sequence's column, or TransactionIDs.
type Table struct {
	Name   string            `json:"name,omitempty"`
	Key    []string          `json:"key,omitempty"`
	Serial map[string]string `json:"serial,omitempty"`
}

// TransactionIDs is what Table.Serial gives for a column that holds a transaction id.
const TransactionIDs = "a transaction id"

// EventsTable is the table of the events a reader of the feed gets in the order of their ids.
const EventsTable = "events"

var opWords = map[string]string{"INSERT": "inserted", "UPDATE": "updated", "DELETE": "deleted", "TRUNCATE": "truncated"}

// Rows compares the rows each side wrote at the request.
func (c *Context) Rows(shapes map[string]Table, left, right []Change) []Difference {
	return c.RowDifferences(c.PairRows(shapes, c.OpenRows(left), c.OpenRows(right)))
}

// PairRows finds for each row of the base the row of the head it stands for, and learns their ids.
func (c *Context) PairRows(shapes map[string]Table, left, right []Change) []*Pairing {
	lefts, rights := byTable(left), byTable(right)
	tables := map[string]bool{}
	for table := range lefts {
		tables[table] = true
	}
	for table := range rights {
		tables[table] = true
	}
	var pairings []*Pairing
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		if why, out := sidebyside.ProcessTables[table]; out {
			c.leave(table, "table "+table, why)
			continue
		}
		pairings = append(pairings, newPairing(table, shapes[table], lefts[table], rights[table]))
	}
	for _, p := range pairings {
		p.sameKeys(c)
	}
	for settled := true; settled; {
		settled = false
		for _, p := range pairings {
			settled = p.certain(c) || settled
		}
	}
	for _, p := range pairings {
		p.rest(c)
	}
	return pairings
}

// RowDifferences compares the paired rows once every pair is known, whose ids a column can name.
func (c *Context) RowDifferences(pairings []*Pairing) []Difference {
	var found []Difference
	for _, p := range pairings {
		differences := p.differences(c)
		p.parted = len(differences) > 0
		found = append(found, differences...)
	}
	return found
}

// ByWrite compares every single write of the tables whose last states are alike: such a write differs only
// in what its own transaction replaced later. ended are the pairings of the last states.
func (c *Context) ByWrite(shapes map[string]Table, ended []*Pairing, left, right []Change) []Difference {
	c.quiet = true
	defer func() { c.quiet = false }()
	parted := map[string]bool{}
	for _, p := range ended {
		parted[p.table] = p.parted
	}
	var found []Difference
	writes := slices.DeleteFunc(c.PairRows(shapes, left, right), func(p *Pairing) bool { return parted[p.table] })
	for _, one := range c.RowDifferences(writes) {
		one.Passing = true
		found = append(found, one)
	}
	return found
}

func byTable(changes []Change) map[string][]Change {
	grouped := map[string][]Change{}
	for _, written := range changes {
		grouped[written.Table] = append(grouped[written.Table], written)
	}
	return grouped
}

// Pairing pairs one table's rows: for each row of the base, the row of the head it stands for, or -1.
// parted says whether RowDifferences found any difference in the table.
type Pairing struct {
	table       string
	shape       Table
	identity    []string
	left, right []Change
	pair        []int
	paired      []bool
	parted      bool
}

func newPairing(table string, shape Table, left, right []Change) *Pairing {
	p := &Pairing{table: table, shape: shape, identity: rowIdentity(table, shape), left: left, right: right,
		pair: make([]int, len(left)), paired: make([]bool, len(right))}
	for k := range p.pair {
		p.pair[k] = -1
	}
	return p
}

// join pairs two rows, whose columns teach the ids that pair the rows still open.
func (p *Pairing) join(c *Context, l, r int) {
	p.pair[l], p.paired[r] = r, true
	quiet := c.quiet
	c.quiet = true
	c.columns(p.table, p.shape, p.left[l], p.right[r])
	c.quiet = quiet
}

func (p *Pairing) sameKeys(c *Context) {
	p.joinAlike(c, func(written Change) (string, bool) {
		values := image(written)
		return written.Op + "\x00" + identityOf(slices.Sorted(maps.Keys(values)), values), true
	})
	if len(p.identity) == 0 {
		return
	}
	for _, column := range p.identity {
		if _, serial := p.shape.Serial[column]; serial {
			return
		}
	}
	p.joinAlike(c, func(written Change) (string, bool) {
		key := identityOf(p.identity, image(written))
		return written.Op + "\x00" + key, !sidebyside.Generated.MatchString(key)
	})
}

func (p *Pairing) joinAlike(c *Context, keyOf func(Change) (string, bool)) {
	lefts, rights := map[string][]int{}, map[string][]int{}
	for l, written := range p.left {
		if key, ok := keyOf(written); ok && p.pair[l] < 0 {
			lefts[key] = append(lefts[key], l)
		}
	}
	for r, written := range p.right {
		if key, ok := keyOf(written); ok && !p.paired[r] {
			rights[key] = append(rights[key], r)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(lefts)) {
		if len(lefts[key]) == 1 && len(rights[key]) == 1 {
			p.join(c, lefts[key][0], rights[key][0])
		}
	}
}

func (p *Pairing) fits(c *Context, l int) []int {
	scores := make([]int, len(p.right))
	for r, written := range p.right {
		scores[r] = -1
		if !p.paired[r] && written.Op == p.left[l].Op && c.sameRow(p.identity, p.shape, p.left[l], written) {
			scores[r] = c.score(p.shape, p.left[l], written)
		}
	}
	return scores
}

func (p *Pairing) certain(c *Context) bool {
	scores := make([][]int, len(p.left))
	for l := range p.left {
		if p.pair[l] < 0 {
			scores[l] = p.fits(c, l)
		}
	}
	bestOf := func(values func(int) int, count int) (int, bool) {
		best, score, unique := -1, 0, false
		for k := range count {
			value := values(k)
			switch {
			case value < 0:
			case best < 0 || value < score:
				best, score, unique = k, value, true
			case value == score:
				unique = false
			}
		}
		return best, unique
	}
	joined := false
	for l := range p.left {
		if scores[l] == nil {
			continue
		}
		r, unique := bestOf(func(k int) int { return scores[l][k] }, len(p.right))
		if !unique {
			continue
		}
		back, alone := bestOf(func(k int) int {
			if scores[k] == nil {
				return -1
			}
			return scores[k][r]
		}, len(p.left))
		if !alone || back != l || p.paired[r] {
			continue
		}
		p.join(c, l, r)
		joined = true
	}
	return joined
}

func (p *Pairing) rest(c *Context) {
	for l := range p.left {
		if p.pair[l] >= 0 {
			continue
		}
		best, bestScore := -1, 0
		for r, score := range p.fits(c, l) {
			if score >= 0 && (best < 0 || score < bestScore) {
				best, bestScore = r, score
			}
		}
		if best >= 0 {
			p.join(c, l, best)
		}
	}
}

func (p *Pairing) differences(c *Context) []Difference {
	var found []Difference
	for l, written := range p.left {
		if p.pair[l] < 0 {
			found = append(found, c.unpaired(p.table, p.shape, written, Base))
			continue
		}
		found = append(found, c.columns(p.table, p.shape, written, p.right[p.pair[l]])...)
	}
	for r, written := range p.right {
		if !p.paired[r] && (c.acceptRow == nil || !c.acceptRow(p.table, written)) {
			found = append(found, c.unpaired(p.table, p.shape, written, Head))
		}
	}
	return append(found, p.disordered(c)...)
}

func (p *Pairing) ownNumber() (string, bool) {
	for column, domain := range p.shape.Serial {
		if domain == p.table+"."+column {
			return column, true
		}
	}
	return "", false
}

// disordered answers the rows that the head numbered in another order than the base: of one transaction, in
// any table that numbers its rows, and of two, among the events, which a reader of the feed gets in that order.
func (p *Pairing) disordered(c *Context) []Difference {
	column, numbered := p.ownNumber()
	if !numbered {
		return nil
	}
	number := func(written Change) int64 {
		n, _ := strconv.ParseInt(Render(written.New[column]), 10, 64)
		return n
	}
	type pair struct{ base, head Change }
	var rows []pair
	for l, row := range p.left {
		if r := p.pair[l]; r >= 0 && row.Op == "INSERT" && row.Xact != "" {
			rows = append(rows, pair{row, p.right[r]})
		}
	}
	slices.SortFunc(rows, func(a, b pair) int { return cmp.Compare(number(a.base), number(b.base)) })
	last := map[[2]string]pair{}
	var found []Difference
	place := "table " + p.table + " column " + column
	for k, row := range rows {
		of := [2]string{row.base.Xact, row.head.Xact}
		before, together := last[of]
		last[of] = row
		swapped := together && number(before.head) > number(row.head)
		apart := !swapped && k > 0 && number(rows[k-1].head) > number(row.head)
		if !swapped && !apart {
			continue
		}
		if why, unordered := unorderedTables[p.table]; unordered {
			c.leave(p.table, place+" (its order)", why)
			continue
		}
		if apart && p.table != EventsTable {
			c.note(aCommitOrder, p.table, place)
			continue
		}
		another := ""
		if apart {
			before, another = rows[k-1], ", of another transaction"
		}
		where, key, other := place, rowKey(p.shape, row.base.New), Render(p.unnumbered(before.base.New))
		if p.table == EventsTable {
			where, key, other = "event "+eventName(row.base.New)+" column "+column, "", eventName(before.base.New)
		}
		found = append(found, Difference{Request: c.request, Where: where, Row: key, Base: "after " + other + another, Head: "before " + other + another})
	}
	return found
}

func (p *Pairing) unnumbered(row map[string]any) map[string]any {
	row = maps.Clone(row)
	maps.DeleteFunc(row, func(column string, _ any) bool { _, serial := p.shape.Serial[column]; return serial })
	return row
}

func image(written Change) map[string]any {
	if written.Op == "DELETE" {
		return written.Old
	}
	return written.New
}

func rowIdentity(table string, shape Table) []string {
	if table == EventsTable {
		return []string{"issue_key", "artifact_id", "project_key", "seq"}
	}
	return shape.Key
}

func identityOf(columns []string, values map[string]any) string {
	parts := make([]string, len(columns))
	for k, column := range columns {
		parts[k] = Render(values[column])
	}
	return strings.Join(parts, "\x00")
}

func (c *Context) sameRow(identity []string, shape Table, l, r Change) bool {
	c.probing = true
	defer func() { c.probing = false }()
	li, ri := image(l), image(r)
	for _, column := range identity {
		if !c.sameColumn(shape, column, li[column], ri[column]) {
			return false
		}
	}
	return true
}

func (c *Context) score(shape Table, l, r Change) int {
	c.probing = true
	defer func() { c.probing = false }()
	score := len(c.otherKey(shape, l, r))
	li, ri := image(l), image(r)
	for _, column := range comparedColumns(shape, l, r) {
		if !c.sameColumn(shape, column, li[column], ri[column]) {
			score++
		}
	}
	return score
}

// otherKey is the key columns in which two updates changed two rows, though both rows then hold one key.
func (c *Context) otherKey(shape Table, l, r Change) []string {
	if l.Op != "UPDATE" || r.Op != "UPDATE" {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(shape.Key), func(column string) bool { return c.sameColumn(shape, column, l.Old[column], r.Old[column]) })
}

func comparedColumns(shape Table, l, r Change) []string {
	columns := map[string]bool{}
	for _, written := range []Change{l, r} {
		for column, value := range image(written) {
			if written.Op != "UPDATE" || Render(written.Old[column]) != Render(value) {
				columns[column] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(columns))
}

func (c *Context) columns(table string, shape Table, l, r Change) []Difference {
	var found []Difference
	li, ri := image(l), image(r)
	place, key := "table "+table, rowKey(shape, li)
	if table == EventsTable {
		place, key = "event "+eventName(li), ""
	}
	for _, column := range c.otherKey(shape, l, r) {
		found = append(found, Difference{Request: c.request, Where: place + " column " + column + " before the update", Row: key,
			Base: renderColumn(l.Old, column), Head: renderColumn(r.Old, column)})
	}
	for _, column := range comparedColumns(shape, l, r) {
		if c.judged(table, "table "+table+" column "+column, func() bool { return c.sameColumn(shape, column, li[column], ri[column]) }) {
			continue
		}
		found = append(found, Difference{Request: c.request, Where: place + " column " + column, Row: key, Base: renderColumn(li, column), Head: renderColumn(ri, column)})
	}
	return found
}

func renderColumn(values map[string]any, column string) string {
	value, ok := values[column]
	if !ok {
		return Absent
	}
	return Render(value)
}

func (c *Context) unpaired(table string, shape Table, written Change, on Side) Difference {
	values := image(written)
	where, key, word := "table "+table, rowKey(shape, values), opWords[written.Op]
	if table == EventsTable {
		where, key, word = "event "+eventName(values), "", "written"
	}
	found := Difference{Request: c.request, Where: where, Row: key, Base: word, Head: Absent}
	if on == Head {
		found.Base, found.Head = Absent, word
	}
	return found
}

const noRow = "0"

func (c *Context) sameColumn(shape Table, column string, l, r any) bool {
	name := shape.Name + "." + column
	if why, out := leftOutColumns[name]; out {
		return kindOf(l) == kindOf(r) && c.take(leftOut(why))
	}
	if domain, serial := shape.Serial[column]; serial && l != nil && r != nil {
		return c.sameNumber(domain, Render(l), Render(r))
	}
	if spec, ok := segmentedColumns[name]; ok {
		return c.sameSegments(spec, l, r)
	}
	if microsecondColumns[name] != "" {
		return c.sameMicroseconds(l, r)
	}
	if shape.Name == connectionsTable && sealedTokens[column] != "" {
		return c.sameAny(l, r) && (Render(l) == Render(r) || c.take(aSealedToken))
	}
	c.leftOut = leftOutColumnMembers[name]
	same := c.sameTokenPart(column, l, r) || c.sameAny(l, r)
	c.leftOut = nil
	if !same {
		return computedColumns[name] != "" && c.sameComputed(l, r)
	}
	if name == "artifact_versions.markdown" && !c.probing {
		left, _ := l.(string)
		right, _ := r.(string)
		c.learnTexts(left, right)
	}
	return true
}

func (c *Context) sameNumber(domain, left, right string) bool {
	if left == noRow || right == noRow {
		return left == right
	}
	rule := aNumber
	if domain == TransactionIDs {
		rule = aTransaction
	}
	return c.match(domain+"#"+left, domain+"#"+right) && (left == right || c.take(rule))
}

func (c *Context) sameSegments(spec segmented, left, right any) bool {
	l, lok := left.(string)
	r, rok := right.(string)
	if !lok || !rok {
		return c.sameAny(left, right)
	}
	ls, rs := strings.SplitN(l, ":", spec.parts), strings.SplitN(r, ":", spec.parts)
	if len(ls) != len(rs) {
		return false
	}
	for k := range ls {
		same := false
		switch {
		case slices.Contains(spec.transactions, k):
			same = isNumber(ls[k]) == isNumber(rs[k]) && c.take(leftOut(spec.why))
		case slices.Contains(spec.times, k):
			same = c.sameEpoch(ls[k], rs[k])
		default:
			same = c.sameString(ls[k], rs[k])
		}
		if !same {
			return false
		}
	}
	return true
}

func (c *Context) sameEpoch(left, right string) bool {
	l, lerr := epochSeconds(left)
	r, rerr := epochSeconds(right)
	if lerr != nil || rerr != nil {
		return left == right
	}
	return c.sameTime(l, r)
}

func epochSeconds(text string) (time.Time, error) {
	whole, fraction, _ := strings.Cut(text, ".")
	seconds, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	nanos, err := strconv.ParseInt((fraction + "000000000")[:9], 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(seconds, nanos).UTC(), nil
}

func rowKey(shape Table, values map[string]any) string {
	var parts []string
	for _, column := range shape.Key {
		parts = append(parts, column+"="+Plain(values[column]))
	}
	return strings.Join(parts, " ")
}

func eventName(values map[string]any) string {
	name := fmt.Sprintf("%s #%s", Plain(values["type"]), Plain(values["seq"]))
	for _, owner := range []struct{ column, word string }{{"issue_key", "issue"}, {"artifact_id", "document"}, {"project_key", "project"}} {
		if key, ok := values[owner.column]; ok && key != nil {
			return name + " of " + owner.word + " " + Plain(key)
		}
	}
	return name
}
