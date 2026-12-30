package sidebyside

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// ComparisonChange is one row a statement wrote, as the change log of side_by_side holds it: the table, the
// operation (INSERT, UPDATE, DELETE or TRUNCATE) and the row before and after it.
type ComparisonChange struct {
	Table string         `json:"table"`
	Op    string         `json:"op"`
	Old   map[string]any `json:"old,omitempty"`
	New   map[string]any `json:"new,omitempty"`
	// Xact is the transaction that wrote the row.
	Xact string `json:"xact,omitempty"`
	// steps are the changes this one stands for (ends).
	steps []ComparisonChange
}

// ComparisonTable is what the catalog says of a table: its primary key, and each column that holds a
// sequence's number, its own or the one a foreign key names, by the sequence's column.
type ComparisonTable struct {
	Name   string            `json:"name,omitempty"`
	Key    []string          `json:"key,omitempty"`
	Serial map[string]string `json:"serial,omitempty"`
}

const eventsTable = "events"

var opWords = map[string]string{"INSERT": "inserted", "UPDATE": "updated", "DELETE": "deleted", "TRUNCATE": "truncated"}

// rows compares the rows each side wrote while it served request at, the work its settle waited for
// included. A row pairs with a row of the other side that the same operation wrote to the same
// table. Rows both sides name by the same key pair first. Then, round by round across all tables, a
// row pairs where one row of the other side fits it best and it fits that row best, its ids still
// unknown counting as fitting; each pair teaches the ids its columns name, which can settle the
// pairing of rows alike but for those ids, such as rows that each side wrote in the order of its
// own random ids. Rows still unsettled then pair where they fit best. A row that pairs with none is
// named by its table and key, an event by its type, number and owner.
func (c *ComparisonContext) rows(at int, shapes map[string]ComparisonTable, left, right []ComparisonChange) []ComparisonDifference {
	return c.unlike(c.pairUp(at, shapes, c.opened(left), c.opened(right)))
}

func (c *ComparisonContext) pairUp(at int, shapes map[string]ComparisonTable, left, right []ComparisonChange) []*ComparisonPairing {
	c.request = at
	lefts, rights := byTable(left), byTable(right)
	tables := map[string]bool{}
	for table := range lefts {
		tables[table] = true
	}
	for table := range rights {
		tables[table] = true
	}
	var pairings []*ComparisonPairing
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		if _, out := ProcessTables[table]; out {
			continue
		}
		pairings = append(pairings, newPairing(at, table, shapes[table], lefts[table], rights[table]))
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

// unlike answers how the paired rows differ, and the rows that pair with none. Two rows that differed as
// they paired are compared again, since a later pair can tell that they do not: an event that holds the size
// of a document's version pairs by its number, before the version whose text has that size.
func (c *ComparisonContext) unlike(pairings []*ComparisonPairing) []ComparisonDifference {
	var found []ComparisonDifference
	for _, p := range pairings {
		for l, r := range p.pair {
			if len(p.found[l]) > 0 {
				p.found[l] = c.columns(p.at, p.table, p.shape, p.left[l], p.right[r])
			}
		}
		differences := p.differences(c)
		p.parted = len(differences) > 0
		found = append(found, differences...)
	}
	return found
}

// byWrite answers how the rows part write by write, where ended are the same rows' pairings by how each
// transaction left them (ends), after unlike.
func (c *ComparisonContext) byWrite(ended, written []*ComparisonPairing) []ComparisonDifference {
	parted := map[string]bool{}
	for _, p := range ended {
		parted[p.table] = p.parted
	}
	var found []ComparisonDifference
	for _, p := range written {
		for _, one := range c.unlike([]*ComparisonPairing{p}) {
			one.Passing = !parted[p.table]
			found = append(found, one)
		}
	}
	return found
}

func byTable(changes []ComparisonChange) map[string][]ComparisonChange {
	grouped := map[string][]ComparisonChange{}
	for _, written := range changes {
		grouped[written.Table] = append(grouped[written.Table], written)
	}
	return grouped
}

// ComparisonPairing is the pairing of one table's rows: for each row of the base, the row of the head it
// pairs with and the differences between them, found when they paired. parted says whether unlike found
// any in the table.
type ComparisonPairing struct {
	at          int
	table       string
	shape       ComparisonTable
	identity    []string
	left, right []ComparisonChange
	pair        []int
	paired      []bool
	found       [][]ComparisonDifference
	parted      bool
}

func newPairing(at int, table string, shape ComparisonTable, left, right []ComparisonChange) *ComparisonPairing {
	p := &ComparisonPairing{at: at, table: table, shape: shape, identity: rowIdentity(table, shape), left: left, right: right,
		pair: make([]int, len(left)), paired: make([]bool, len(right)), found: make([][]ComparisonDifference, len(left))}
	for k := range p.pair {
		p.pair[k] = -1
	}
	return p
}

func (p *ComparisonPairing) join(c *ComparisonContext, l, r int) {
	p.pair[l], p.paired[r] = r, true
	p.found[l] = c.columns(p.at, p.table, p.shape, p.left[l], p.right[r])
}

// sameKeys pairs rows that are alike: each row with the one row of the other side that holds the
// same values in every column, and then with the one that the same operation wrote under the same
// key, where no value of that key is one a side makes (a sequence's number or a generated id), since
// such a key names different rows on the two sides whenever they wrote rows in different orders.
func (p *ComparisonPairing) sameKeys(c *ComparisonContext) {
	p.joinAlike(c, func(written ComparisonChange) (string, bool) {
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
	p.joinAlike(c, func(written ComparisonChange) (string, bool) {
		key := identityOf(p.identity, image(written))
		return written.Op + "\x00" + key, !Generated.MatchString(key)
	})
}

func (p *ComparisonPairing) joinAlike(c *ComparisonContext, keyOf func(ComparisonChange) (string, bool)) {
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

// fits answers the score of each unpaired row of the head that could be the same row as base row
// l, or -1.
func (p *ComparisonPairing) fits(c *ComparisonContext, l int) []int {
	scores := make([]int, len(p.right))
	for r, written := range p.right {
		scores[r] = -1
		if !p.paired[r] && written.Op == p.left[l].Op && c.sameRow(p.identity, p.shape, p.left[l], written) {
			scores[r] = c.score(p.shape, p.left[l], written)
		}
	}
	return scores
}

// certain pairs each unpaired row whose best fit is one row whose best fit it is, and answers
// whether it paired any.
func (p *ComparisonPairing) certain(c *ComparisonContext) bool {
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

// rest pairs each row still unpaired with the row of the other side it fits best, if any.
func (p *ComparisonPairing) rest(c *ComparisonContext) {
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

func (p *ComparisonPairing) differences(c *ComparisonContext) []ComparisonDifference {
	var found []ComparisonDifference
	for l, written := range p.left {
		if p.pair[l] < 0 {
			found = append(found, c.unpaired(p.at, p.table, p.shape, written, base))
			continue
		}
		found = append(found, p.found[l]...)
	}
	for r, written := range p.right {
		if !p.paired[r] && !c.acceptsRow(p.table, written) {
			found = append(found, c.unpaired(p.at, p.table, p.shape, written, head))
		}
	}
	return append(found, p.disordered()...)
}

// UnorderedTables are the tables whose rows one statement of the server's inserts in no order, so that each
// side numbers them by its own random ids, each with that statement and what reads the number: the run
// compares their rows and not their order.
var UnorderedTables = map[string]string{
	"backlink_pending": "backlink_mark_pending and backlink_mark_links insert the distinct keys of a write in no order, and the keys hold random block ids. No stored value or " +
		"event follows the order: the worker of the kept counts takes the rows by number in batches, each as a set, and a read takes them all as a set",
	"backlink_marks": "backlink_mark_links and the worker of the kept counts insert the distinct asks of a write in no order, and an ask's id is " +
		"random. No stored value or event follows the order: the worker takes the marks by the ask they name, and a read asks whether one exists",
}

// ownNumber is the column of the table that its own sequence fills, if it has one.
func (p *ComparisonPairing) ownNumber() (string, bool) {
	for column, domain := range p.shape.Serial {
		if domain == p.table+"."+column {
			return column, true
		}
	}
	return "", false
}

// disordered names each inserted row that the head wrote before a row the base wrote it after, where one
// transaction wrote both on each side. The number a table's sequence gives a row matches through the map
// whatever it is, so the map alone would pass two rows in the other order. Two transactions can commit in
// either order, so the rows of two are held to none.
func (p *ComparisonPairing) disordered() []ComparisonDifference {
	column, numbered := p.ownNumber()
	if _, unordered := UnorderedTables[p.table]; unordered || !numbered {
		return nil
	}
	number := func(written ComparisonChange) int64 {
		n, _ := strconv.ParseInt(render(written.New[column]), 10, 64)
		return n
	}
	type written struct{ base, head ComparisonChange }
	var rows []written
	for l, row := range p.left {
		if r := p.pair[l]; r >= 0 && row.Op == "INSERT" && row.Xact != "" {
			rows = append(rows, written{row, p.right[r]})
		}
	}
	slices.SortFunc(rows, func(a, b written) int { return cmp.Compare(number(a.base), number(b.base)) })
	last := map[[2]string]written{}
	var found []ComparisonDifference
	for _, row := range rows {
		of := [2]string{row.base.Xact, row.head.Xact}
		if before, held := last[of]; held && number(before.head) > number(row.head) {
			where, key, other := "table "+p.table+" column "+column, rowKey(p.shape, row.base.New), render(p.unnumbered(before.base.New))
			if p.table == eventsTable {
				where, key, other = "event "+eventName(row.base.New)+" column "+column, "", eventName(before.base.New)
			}
			found = append(found, ComparisonDifference{Request: p.at, Where: where, Row: key, Base: "after " + other, Head: "before " + other})
		}
		last[of] = row
	}
	return found
}

// unnumbered answers the row without the numbers of sequences, which name it on one side alone.
func (p *ComparisonPairing) unnumbered(row map[string]any) map[string]any {
	row = maps.Clone(row)
	maps.DeleteFunc(row, func(column string, _ any) bool { _, serial := p.shape.Serial[column]; return serial })
	return row
}

func image(written ComparisonChange) map[string]any {
	if written.Op == "DELETE" {
		return written.Old
	}
	return written.New
}

// rowIdentity is what names a row of table: its key, or for an event its owner and number.
func rowIdentity(table string, shape ComparisonTable) []string {
	if table == eventsTable {
		return []string{"issue_key", "artifact_id", "project_key", "seq"}
	}
	return shape.Key
}

func identityOf(columns []string, values map[string]any) string {
	parts := make([]string, len(columns))
	for k, column := range columns {
		parts[k] = render(values[column])
	}
	return strings.Join(parts, "\x00")
}

// sameRow holds two changes to name one row, the ids of the run matched without being learned.
func (c *ComparisonContext) sameRow(identity []string, shape ComparisonTable, l, r ComparisonChange) bool {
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

func (c *ComparisonContext) score(shape ComparisonTable, l, r ComparisonChange) int {
	c.probing = true
	defer func() { c.probing = false }()
	score := 0
	li, ri := image(l), image(r)
	for _, column := range comparedColumns(shape, l, r) {
		if !c.sameColumn(shape, column, li[column], ri[column]) {
			score++
		}
	}
	return score
}

// comparedColumns are the columns two paired changes are held to: every column of a row inserted or
// deleted, and of a row updated, each column either side's update changed, since the rest is what
// the row held before, compared when it was written.
func comparedColumns(shape ComparisonTable, l, r ComparisonChange) []string {
	columns := map[string]bool{}
	for _, written := range []ComparisonChange{l, r} {
		for column, value := range image(written) {
			if written.Op != "UPDATE" || render(written.Old[column]) != render(value) {
				columns[column] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(columns))
}

func (c *ComparisonContext) columns(at int, table string, shape ComparisonTable, l, r ComparisonChange) []ComparisonDifference {
	var found []ComparisonDifference
	li, ri := image(l), image(r)
	for _, column := range comparedColumns(shape, l, r) {
		if c.sameColumn(shape, column, li[column], ri[column]) {
			continue
		}
		where, key := "table "+table+" column "+column, rowKey(shape, li)
		if table == eventsTable {
			where, key = "event "+eventName(li)+" column "+column, ""
		}
		found = append(found, ComparisonDifference{Request: at, Where: where, Row: key, Base: renderColumn(li, column), Head: renderColumn(ri, column)})
	}
	return found
}

func renderColumn(values map[string]any, column string) string {
	value, ok := values[column]
	if !ok {
		return absent
	}
	return render(value)
}

func (c *ComparisonContext) unpaired(at int, table string, shape ComparisonTable, written ComparisonChange, on ComparisonSide) ComparisonDifference {
	values := image(written)
	where, key, word := "table "+table, rowKey(shape, values), opWords[written.Op]
	if table == eventsTable {
		where, key, word = "event "+eventName(values), "", "written"
	}
	found := ComparisonDifference{Request: at, Where: where, Row: key, Base: word, Head: absent}
	if on == head {
		found.Base, found.Head = absent, word
	}
	return found
}

// noRow is what a column that names a row by its number holds where it names none: no sequence gives it.
const noRow = "0"

func (c *ComparisonContext) sameColumn(shape ComparisonTable, column string, l, r any) bool {
	if _, out := LeftOutColumns[shape.Name+"."+column]; out {
		return kindOf(l) == kindOf(r)
	}
	if domain, serial := shape.Serial[column]; serial && l != nil && r != nil {
		if render(l) == noRow || render(r) == noRow {
			return render(l) == render(r)
		}
		return c.match(domain+"#"+render(l), domain+"#"+render(r))
	}
	if spec, ok := SegmentedColumns[shape.Name+"."+column]; ok {
		return c.sameSegments(spec, l, r)
	}
	if MicrosecondColumns[shape.Name+"."+column] != "" {
		return c.sameMicroseconds(l, r)
	}
	if members, ok := LeftOutColumnMembers[shape.Name+"."+column]; ok {
		l, r = withKinds(l, members), withKinds(r, members)
	}
	same := c.sameTokenPart(column, l, r) || c.sameAny(l, r) || ComputedColumns[shape.Name+"."+column] != "" && c.sameComputed(l, r)
	if same && shape.Name+"."+column == "artifact_versions.markdown" {
		left, _ := l.(string)
		right, _ := r.(string)
		c.learnTexts(left, right)
	}
	return same
}

// sameSize answers whether member name holds the sizes of two texts that say the same (textSizes).
func (c *ComparisonContext) sameSize(name string, left, right any) bool {
	return name == "size" && c.textSizes[[2]string{render(left), render(right)}]
}

// sameAny holds two decoded values to be the same once the ids and times in them are matched.
func (c *ComparisonContext) sameAny(left, right any) bool {
	switch l := left.(type) {
	case map[string]any:
		r, ok := right.(map[string]any)
		if !ok || len(l) != len(r) {
			return false
		}
		for _, key := range slices.Sorted(maps.Keys(l)) {
			value, ok := r[key]
			if !ok || !c.sameTokenPart(key, l[key], value) && !c.sameSize(key, l[key], value) && !c.sameAny(l[key], value) {
				return false
			}
		}
		return true
	case []any:
		r, ok := right.([]any)
		if !ok || len(l) != len(r) {
			return false
		}
		for k := range l {
			if !c.sameAny(l[k], r[k]) {
				return false
			}
		}
		return true
	case string:
		r, ok := right.(string)
		return ok && c.sameString(l, r)
	}
	return c.sameScalar(left, right)
}

func plain(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return render(value)
}

func rowKey(shape ComparisonTable, values map[string]any) string {
	var parts []string
	for _, column := range shape.Key {
		parts = append(parts, column+"="+plain(values[column]))
	}
	return strings.Join(parts, " ")
}

func eventName(values map[string]any) string {
	name := fmt.Sprintf("%s #%s", plain(values["type"]), plain(values["seq"]))
	for _, owner := range []struct{ column, word string }{{"issue_key", "issue"}, {"artifact_id", "document"}, {"project_key", "project"}} {
		if key, ok := values[owner.column]; ok && key != nil {
			return name + " of " + owner.word + " " + plain(key)
		}
	}
	return name
}
