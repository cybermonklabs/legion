package graphstore

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func typesBlocks(ends []pointerEnd) bool {
	return slices.ContainsFunc(ends, func(end pointerEnd) bool { return end.blockType != "" })
}

func storedKindOf(kind string) string {
	if kind == KindLensBlock {
		return blockKind
	}
	return kind
}

type pointerTarget struct{ kind, id string }

type pointerEnds struct {
	blockTypes    map[string]string
	blockProjects map[string]string
	blockRetired  map[string]bool
	nodeProjects  map[pointerTarget]string
	lensKinds     map[string][]pointerTarget
	held          map[string]int
	invoked       map[string]invocation
}

type invocation struct {
	seq     int64
	written int
}

func (a invocation) before(b invocation) bool {
	if a.seq > 0 || b.seq > 0 {
		return a.seq > 0 && (b.seq == 0 || a.seq < b.seq)
	}
	return a.written >= 0 && (b.written < 0 || a.written < b.written)
}

type pointerCheck struct {
	tuples                          []Tuple
	ruled, placed                   []int
	ends                            pointerEnds
	reserved                        map[pointerTarget]bool
	blocks, invoked, locked, lenses []string
	stated                          []string
	projectKinds, projectIDs        []string
	visibilityKinds, visibilityIDs  []string
}

func planPointerCheck(nodes []Node, tuples []Tuple, written bool) (*pointerCheck, error) {
	var ruled, placed []int
	for index := range tuples {
		tuple := &tuples[index]
		if tuple.ToKind == KindValue {
			continue
		}
		if pointerRuleOf(tuple.Kind, tuple.FromKind) != nil {
			ruled = append(ruled, index)
		}
		if tuple.Asserted && placesUnderAuthorOnly(tuple.Kind, tuple.ToKind, tuple.ToID) {
			placed = append(placed, index)
		}
	}
	if len(ruled) == 0 && len(placed) == 0 {
		return nil, nil
	}
	check := &pointerCheck{tuples: tuples, ruled: ruled, placed: placed}
	check.planEnds(nodes)
	check.planPlaces(nodes, written)
	if len(check.blocks)+len(check.invoked)+len(check.projectIDs)+len(check.locked)+len(check.lenses)+len(check.visibilityIDs) == 0 {
		return nil, check.decide()
	}
	return check, nil
}

func (c *pointerCheck) planEnds(nodes []Node) {
	if len(c.ruled) == 0 {
		return
	}
	c.ends.lensKinds, c.ends.held = map[string][]pointerTarget{}, map[string]int{}
	var near []pointerTarget
	for _, index := range c.ruled {
		tuple := &c.tuples[index]
		rule := pointerRuleOf(tuple.Kind, tuple.FromKind)
		if tuple.Asserted && tuple.FromKind == blockKind && typesBlocks(rule.from) {
			c.blocks = append(c.blocks, tuple.FromID)
		}
		if tuple.Asserted && tuple.ToKind == blockKind && typesBlocks(rule.to) {
			c.blocks = append(c.blocks, tuple.ToID)
		}
		if tuple.Asserted && rule.ownProject {
			near = append(near, pointerTarget{kind: tuple.FromKind, id: tuple.FromID})
		}
		switch {
		case rule.single && tuple.FromKind == KindLens:
			c.lenses, c.stated = append(c.lenses, tuple.FromID), append(c.stated, tuple.FromID)
			if !slices.ContainsFunc(nodes, func(node Node) bool { return node.Kind == KindLens && node.ID == tuple.FromID }) {
				c.locked = append(c.locked, tuple.FromID)
			}
		case rule.underKind != "" && tuple.Asserted && tuple.ToKind == KindLens:
			c.lenses = append(c.lenses, tuple.ToID)
		case rule.earlier && tuple.Asserted && tuple.FromKind == KindLens && tuple.ToKind == KindLens:
			c.invoked = append(c.invoked, tuple.FromID, tuple.ToID)
		}
	}
	if len(c.blocks) > 0 {
		c.ends.blockTypes, c.ends.blockProjects, c.ends.blockRetired = map[string]string{}, map[string]string{}, map[string]bool{}
	}
	if len(near) > 0 {
		c.ends.nodeProjects = make(map[pointerTarget]string, len(near))
		for _, end := range near {
			if _, stated := c.ends.nodeProjects[end]; stated {
				continue
			}
			if at := slices.IndexFunc(nodes, func(node Node) bool {
				return node.Kind == end.kind && node.ID == end.id && node.Project != ""
			}); at >= 0 {
				c.ends.nodeProjects[end] = nodes[at].Project
				continue
			}
			c.projectKinds, c.projectIDs = append(c.projectKinds, end.kind), append(c.projectIDs, end.id)
		}
	}
	for _, list := range []*[]string{&c.invoked, &c.locked, &c.lenses, &c.stated} {
		slices.Sort(*list)
		*list = slices.Compact(*list)
	}
}

func (c *pointerCheck) planPlaces(nodes []Node, written bool) {
	if len(c.placed) == 0 {
		return
	}
	c.reserved = map[pointerTarget]bool{}
	if written {
		for index := range nodes {
			if node := &nodes[index]; !node.Restates {
				c.reserved[pointerTarget{kind: storedKindOf(node.Kind), id: node.ID}] = node.Visibility == VisibilityAuthor
			}
		}
	}
	for _, index := range c.placed {
		tuple := &c.tuples[index]
		child := pointerTarget{kind: storedKindOf(tuple.FromKind), id: tuple.FromID}
		if c.reserved[child] {
			continue
		}
		for _, end := range [...]pointerTarget{child, {kind: storedKindOf(tuple.ToKind), id: tuple.ToID}} {
			if _, decided := c.reserved[end]; !decided {
				c.visibilityKinds, c.visibilityIDs = append(c.visibilityKinds, end.kind), append(c.visibilityIDs, end.id)
			}
		}
	}
}

type pointerRead struct {
	what, sql string
	args      []any
	queued    func(b *store.WriteBatch) store.Queued
	fill      func(pgx.Rows) error
}

func (c *pointerCheck) queue(b *store.WriteBatch) {
	if c == nil {
		return
	}
	var reads []pointerRead
	if len(c.blocks) > 0 {
		reads = append(reads, c.readBlocks())
	}
	if len(c.invoked) > 0 {
		reads = append(reads, c.readInvocations())
	}
	if len(c.projectIDs) > 0 {
		reads = append(reads, c.readNodeProjects())
	}
	if len(c.locked) > 0 {
		locked := c.locked
		reads = append(reads, pointerRead{
			what:   lensLockWhat,
			queued: func(b *store.WriteBatch) store.Queued { return lockLenses(b, locked) },
			fill:   func(pgx.Rows) error { return nil },
		})
	}
	if len(c.stated) > 0 {
		reads = append(reads, c.countLensKinds())
	}
	if len(c.lenses) > 0 {
		reads = append(reads, c.readLensKinds())
	}
	if len(c.visibilityIDs) > 0 {
		reads = append(reads, c.readVisibility())
	}
	for index, read := range reads {
		last := index == len(reads)-1
		var queued store.Queued
		if read.queued != nil {
			queued = read.queued(b)
		} else {
			queued = b.Queue(read.what, read.sql, read.args...)
		}
		queued.Query(func(rows pgx.Rows) error {
			if err := read.fill(rows); err != nil {
				return fmt.Errorf("%s: %w", read.what, err)
			}
			if last {
				return c.decide()
			}
			return nil
		})
	}
}

const lensLockWhat = "lock the lenses whose kind the write states"

func lockLenses(b *store.WriteBatch, ids []string) store.Queued {
	return b.QueueLockWait(lensLockWhat, `select 1 from graph_nodes held
		where held.kind = $1 and held.id = any($2::text[])
		order by held.id
		for no key update of held`, KindLens, ids)
}

func (c *pointerCheck) decide() error {
	if len(c.ruled) > 0 {
		if err := c.ends.check(c.tuples, c.ruled); err != nil {
			return err
		}
	}
	for _, index := range c.placed {
		tuple := &c.tuples[index]
		if c.reserved[pointerTarget{kind: storedKindOf(tuple.ToKind), id: tuple.ToID}] &&
			!c.reserved[pointerTarget{kind: storedKindOf(tuple.FromKind), id: tuple.FromID}] {
			return &VisibilityWiderThanParentError{
				ChildKind: AddressKind(tuple.FromKind, tuple.FromID), ChildID: tuple.FromID,
				ParentKind: AddressKind(tuple.ToKind, tuple.ToID), ParentID: tuple.ToID,
			}
		}
	}
	return nil
}

func (c *pointerCheck) countLensKinds() pointerRead {
	const what = "count the kinds of the lenses whose kind the write states"
	return pointerRead{
		what: what,
		queued: func(b *store.WriteBatch) store.Queued {
			var queued store.Queued
			store.QueueAsOwner(b, store.OwnerStatesDerivedGraph, func(b *store.WriteBatch) {
				queued = b.Queue(what, `select newest.from_id, count(*) from (
			`+CurrentTupleRead(`t.from_id, t.kind, t.to_kind, t.to_id`, `t.from_id, t.asserted`,
					`t.from_kind = $1 and t.from_id = any($2::text[]) and t.kind = $3 and t.to_kind <> '`+KindValue+`'`)+`
			) newest
			where newest.asserted
			group by newest.from_id`, KindLens, c.stated, TupleHasKind)
			})
			return queued
		},
		fill: func(rows pgx.Rows) error {
			for rows.Next() {
				var lens string
				var kinds int
				if err := rows.Scan(&lens, &kinds); err != nil {
					return err
				}
				c.ends.held[lens] = kinds
			}
			return nil
		},
	}
}

func (c *pointerCheck) readLensKinds() pointerRead {
	return pointerRead{
		what: "read the kinds of the lenses a pointer names",
		sql: `select newest.from_id, newest.to_kind, newest.to_id from (
			` + CurrentTupleRead(`t.from_id, t.kind, t.to_kind, t.to_id`, `t.from_id, t.to_kind, t.to_id, t.asserted`,
			`t.from_kind = $1 and t.from_id = any($2::text[]) and t.kind = $3 and t.to_kind <> '`+KindValue+`'`) + `
			) newest
			where newest.asserted
			order by newest.from_id, newest.to_kind, newest.to_id`,
		args: []any{KindLens, c.lenses, TupleHasKind},
		fill: func(rows pgx.Rows) error {
			for rows.Next() {
				var lens string
				var target pointerTarget
				if err := rows.Scan(&lens, &target.kind, &target.id); err != nil {
					return err
				}
				c.ends.lensKinds[lens] = append(c.ends.lensKinds[lens], target)
			}
			return nil
		},
	}
}

func (c *pointerCheck) readInvocations() pointerRead {
	return pointerRead{
		what: "read where the lenses a triggered_by names were invoked",
		sql: `select named.id, coalesce(` + InvokedSeqSQL(`named.id`) + `, 0)
			from unnest($1::text[]) as named(id)`,
		args: []any{c.invoked},
		fill: func(rows pgx.Rows) error {
			c.ends.invoked = make(map[string]invocation, len(c.invoked))
			for rows.Next() {
				var lens string
				at := invocation{written: -1}
				if err := rows.Scan(&lens, &at.seq); err != nil {
					return err
				}
				if at.seq == 0 {
					at.written = slices.IndexFunc(c.tuples, func(tuple Tuple) bool {
						return tuple.Asserted && tuple.FromKind == KindLens && tuple.FromID == lens &&
							tuple.Kind == TuplePartOf && tuple.ToKind != KindValue
					})
				}
				c.ends.invoked[lens] = at
			}
			return nil
		},
	}
}

func (c *pointerCheck) readBlocks() pointerRead {
	return pointerRead{
		what: "read the types of the blocks a pointer names",
		sql: `select d.node_id, d.type, a.project_key, exists (select 1 from artifact_retirements r where r.artifact_id = a.id)
			from document_blocks d join artifacts a on a.id = d.artifact_id
			where d.node_id = any($1::text[])`,
		args: []any{c.blocks},
		fill: func(rows pgx.Rows) error {
			for rows.Next() {
				var id, blockType string
				var project *string
				var retired bool
				if err := rows.Scan(&id, &blockType, &project, &retired); err != nil {
					return err
				}
				c.ends.blockTypes[id] = blockType
				if project != nil {
					c.ends.blockProjects[id] = *project
				}
				if retired {
					c.ends.blockRetired[id] = true
				}
			}
			return nil
		},
	}
}

func (c *pointerCheck) readNodeProjects() pointerRead {
	return pointerRead{
		what: "read the projects of the nodes a pointer starts at",
		sql: `select held.kind, held.id, held.project_key from graph_nodes held
			join unnest($1::text[], $2::text[]) as named(kind, id) on named.kind = held.kind and named.id = held.id
			where held.project_key is not null`,
		args: []any{c.projectKinds, c.projectIDs},
		fill: func(rows pgx.Rows) error {
			for rows.Next() {
				var end pointerTarget
				var project string
				if err := rows.Scan(&end.kind, &end.id, &project); err != nil {
					return err
				}
				c.ends.nodeProjects[end] = project
			}
			return nil
		},
	}
}

func (c *pointerCheck) readVisibility() pointerRead {
	return pointerRead{
		what: "read the visibility of the nodes a part_of places and its parents",
		sql: `select distinct held.kind, held.id from graph_nodes held
			join unnest($1::text[], $2::text[]) as named(kind, id) on named.kind = held.kind and named.id = held.id
			where held.visibility = $3`,
		args: []any{c.visibilityKinds, c.visibilityIDs, VisibilityAuthor},
		fill: func(rows pgx.Rows) error {
			for rows.Next() {
				var end pointerTarget
				if err := rows.Scan(&end.kind, &end.id); err != nil {
					return err
				}
				c.reserved[end] = true
			}
			return nil
		},
	}
}

func (e pointerEnds) check(tuples []Tuple, ruled []int) error {
	var emptied []string
	for _, index := range ruled {
		tuple := &tuples[index]
		rule := pointerRuleOf(tuple.Kind, tuple.FromKind)
		if rule.underKind != "" {
			continue
		}
		if !tuple.Asserted {
			if !rule.single || tuple.FromKind != KindLens {
				continue
			}
			kinds := e.lensKinds[tuple.FromID]
			at := slices.Index(kinds, pointerTarget{kind: tuple.ToKind, id: tuple.ToID})
			if at < 0 {
				continue
			}
			if tuple.ToKind == KindLensKind && tuple.ToID == LensKindPreMortem {
				return ErrLensKindKept
			}
			e.lensKinds[tuple.FromID] = slices.Delete(kinds, at, at+1)
			e.held[tuple.FromID]--
			emptied = append(emptied, tuple.FromID)
			continue
		}
		if err := e.checkEndKinds(rule, tuple); err != nil {
			return err
		}
		if rule.earlier && !e.invoked[tuple.ToID].before(e.invoked[tuple.FromID]) {
			return notInvokedBefore(rule, tuple)
		}
		if rule.ownProject {
			near, far := e.nodeProjects[pointerTarget{kind: tuple.FromKind, id: tuple.FromID}], e.blockProjects[tuple.ToID]
			if near != "" && far != "" && near != far {
				return e.acrossProjects(rule, tuple, near, far)
			}
		}
		if rule.unretired && e.blockRetired[tuple.ToID] {
			return e.inRetiredDocument(rule, tuple)
		}
		if rule.single {
			if e.held[tuple.FromID] > 0 {
				return ErrLensKindAsserted
			}
			e.lensKinds[tuple.FromID] = append(e.lensKinds[tuple.FromID], pointerTarget{kind: tuple.ToKind, id: tuple.ToID})
			e.held[tuple.FromID]++
		}
	}
	for _, lens := range emptied {
		if e.held[lens] == 0 {
			return &InvalidPointerError{Kind: TupleHasKind, From: WithArticle(KindLens), Retracted: true,
				Rule: "a lens holds exactly one kind, so its has_kind tuple is retargeted, never retracted alone"}
		}
	}
	for _, index := range ruled {
		tuple := &tuples[index]
		rule := pointerRuleOf(tuple.Kind, tuple.FromKind)
		if rule.underKind == "" || !tuple.Asserted {
			continue
		}
		if !e.allows(rule.to, tuple.ToKind, tuple.ToID) {
			return e.breach(rule, tuple, e.named(rule.to, tuple.ToKind, tuple.ToID))
		}
		kinds := e.lensKinds[tuple.ToID]
		if !slices.Contains(kinds, pointerTarget{kind: KindLensKind, id: rule.underKind}) {
			return e.breach(rule, tuple, WithArticle(KindLens)+" of "+lensKindWords(kinds))
		}
	}
	return nil
}

func (e pointerEnds) allows(ends []pointerEnd, kind, id string) bool {
	return slices.ContainsFunc(ends, func(end pointerEnd) bool {
		return end.kind == kind && (end.blockType == "" || e.blockTypes[id] == end.blockType)
	})
}

func (e pointerEnds) named(ends []pointerEnd, kind, id string) string {
	return WithArticle(e.word(ends, kind, id))
}

func (e pointerEnds) word(ends []pointerEnd, kind, id string) string {
	if kind == blockKind && typesBlocks(ends) && e.blockTypes[id] != "" {
		return e.blockTypes[id] + " block"
	}
	return kind
}

func (e pointerEnds) breach(rule *pointerRule, tuple *Tuple, far string) error {
	return &InvalidPointerError{
		Kind: tuple.Kind, From: e.named(rule.from, tuple.FromKind, tuple.FromID), To: far, Rule: rule.allowed(),
	}
}

func (e pointerEnds) checkEndKinds(rule *pointerRule, tuple *Tuple) error {
	if !e.allows(rule.from, tuple.FromKind, tuple.FromID) || !e.allows(rule.to, tuple.ToKind, tuple.ToID) {
		return e.breach(rule, tuple, e.named(rule.to, tuple.ToKind, tuple.ToID))
	}
	return nil
}

// CheckTupleEnds checks a pointer tuple's endpoint kinds against pointerRules without reading the
// database; rules that require a stored block type are skipped.
func CheckTupleEnds(tuple Tuple) error {
	rule := pointerRuleOf(tuple.Kind, tuple.FromKind)
	if rule == nil || typesBlocks(rule.from) || typesBlocks(rule.to) {
		return nil
	}
	return pointerEnds{}.checkEndKinds(rule, &tuple)
}

func (e pointerEnds) acrossProjects(rule *pointerRule, tuple *Tuple, near, far string) error {
	foreign := e.keyedFar(rule, tuple, " of project "+far)
	return &InvalidPointerError{
		Kind: tuple.Kind, From: e.named(rule.from, tuple.FromKind, tuple.FromID) + " of project " + near,
		To: foreign.named(tuple.ToID), Rule: rule.allowed() + " of the same project", keyed: []keyedEnd{foreign},
	}
}

func (e pointerEnds) inRetiredDocument(rule *pointerRule, tuple *Tuple) error {
	retired := e.keyedFar(rule, tuple, " of a retired document")
	return &InvalidPointerError{
		Kind: tuple.Kind, From: e.named(rule.from, tuple.FromKind, tuple.FromID), To: retired.named(tuple.ToID),
		Rule:  rule.allowed() + " of a document that is not retired, since nobody runs a retired document's checks",
		keyed: []keyedEnd{retired},
	}
}

func (e pointerEnds) keyedFar(rule *pointerRule, tuple *Tuple, after string) keyedEnd {
	return keyedEnd{kind: tuple.ToKind, id: tuple.ToID, far: true,
		before: "the " + e.word(rule.to, tuple.ToKind, tuple.ToID) + " ", after: after}
}

func notInvokedBefore(rule *pointerRule, tuple *Tuple) error {
	near := keyedEnd{kind: tuple.FromKind, id: tuple.FromID, before: "the " + KindLens + " "}
	far := keyedEnd{kind: tuple.ToKind, id: tuple.ToID, far: true, before: "the " + KindLens + " ", after: ", which was not invoked before it,"}
	if tuple.ToID == tuple.FromID {
		far.before, far.after = "that same "+KindLens+" ", ""
	}
	return &InvalidPointerError{
		Kind: tuple.Kind, From: near.named(tuple.FromID), To: far.named(tuple.ToID), Rule: rule.allowed(),
		keyed: []keyedEnd{near, far},
	}
}

func lensKindWords(kinds []pointerTarget) string {
	if len(kinds) == 0 {
		return "no kind"
	}
	words := make([]string, len(kinds))
	for index, kind := range kinds {
		words[index] = kind.id
	}
	return "kind " + strings.Join(words, ", ")
}
