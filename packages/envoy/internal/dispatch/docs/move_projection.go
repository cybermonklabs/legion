package docs

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/reearth/ygo/crdt"
)

const moveProjectionRoot = "prosemirror"

type moveItemID struct {
	Client crdt.ClientID `json:"client"`
	Clock  uint64        `json:"clock"`
}

type moveTextRun struct {
	Start  moveItemID `json:"start"`
	Length uint64     `json:"length"`
}

type moveTextSlot struct {
	Index int           `json:"index"`
	Owner moveItemID    `json:"owner"`
	Runs  []moveTextRun `json:"runs"`
}

type moveElement struct {
	BlockID   string         `json:"blockId"`
	Owner     moveItemID     `json:"owner"`
	Kind      string         `json:"kind"`
	Children  []moveItemID   `json:"children"`
	TextSlots []moveTextSlot `json:"textSlots"`
}

type moveRecord struct {
	Source      []moveElement `json:"source"`
	Destination []moveElement `json:"destination"`
}

type moveElementLink struct {
	Source      moveItemID `json:"source"`
	Destination moveItemID `json:"destination"`
	BlockID     string     `json:"blockId"`
	Kind        string     `json:"kind"`
	Empty       bool       `json:"empty"`
}

type moveSlotLink struct {
	Source             moveItemID `json:"source"`
	Destination        moveItemID `json:"destination"`
	SourceElement      moveItemID `json:"sourceElement"`
	DestinationElement moveItemID `json:"destinationElement"`
}

type moveCharacterLink struct {
	Source      moveTextRun `json:"source"`
	Destination moveTextRun `json:"destination"`
}

type moveCorrespondence struct {
	Elements   []moveElementLink   `json:"elements,omitempty"`
	Slots      []moveSlotLink      `json:"slots,omitempty"`
	Characters []moveCharacterLink `json:"characters,omitempty"`
	Tombstones []moveTextRun       `json:"tombstones,omitempty"`
	Moves      [][sha256.Size]byte `json:"moves,omitempty"`
	Closed     []moveItemID        `json:"closed,omitempty"`
}

func (c moveCorrespondence) empty() bool {
	return len(c.Elements)+len(c.Slots)+len(c.Characters)+len(c.Tombstones)+len(c.Moves)+len(c.Closed) == 0
}

type moveProjection struct {
	Update         []byte
	Shadow         *moveShadow
	Correspondence moveCorrespondence
	Changes        moveCorrespondence
}

type moveFrameKind uint8

const (
	moveOriginalFrame moveFrameKind = iota
	moveStateTransfer
)

var (
	errMoveProjection   = errors.New("document move projection")
	errMovePrerequisite = errors.New("document move prerequisite unavailable")
	errMoveEmptySlot    = fmt.Errorf("%w: cannot identify the text slot of a moved empty paragraph", errMoveProjection)
)

type moveShadow struct {
	doc      *crdt.Doc
	root     *crdt.YXmlFragment
	elements map[moveItemID]*crdt.YXmlElement
	texts    map[moveItemID]*crdt.YXmlText
	owners   map[crdt.SharedType]moveItemID
	landed   *crdt.IDSet
}

func loadMoveShadow(checkpoint []byte) (*moveShadow, error) {
	s := &moveShadow{
		elements: make(map[moveItemID]*crdt.YXmlElement),
		texts:    make(map[moveItemID]*crdt.YXmlText),
		owners:   make(map[crdt.SharedType]moveItemID),
	}
	s.doc = crdt.New(crdt.WithGC(false), crdt.WithFormatCleanup(false), crdt.WithApplyCheck(s.indexApply))
	s.root = s.doc.GetXmlFragment(moveProjectionRoot)
	if len(checkpoint) != 0 {
		if err := s.apply(checkpoint); err != nil {
			s.doc.Destroy()
			return nil, err
		}
	}
	return s, nil
}

func (s *moveShadow) indexApply(_ any, view *crdt.ApplyView) error {
	view.EachInserted(func(item crdt.InsertedItem) bool {
		id := moveItemID(item.ID)
		if s.landed != nil {
			length := max(1, uint64(len(item.Values)))
			if content, ok := item.Content.(crdt.Content); ok {
				length = content.Len()
			}
			s.landed.Add(item.ID.Client, item.ID.Clock, length)
		}
		switch node := item.Type.(type) {
		case *crdt.YXmlElement:
			s.elements[id], s.owners[node] = node, id
		case *crdt.YXmlText:
			s.texts[id], s.owners[node] = node, id
		}
		return true
	})
	return nil
}

func (s *moveShadow) apply(raw []byte) error {
	if err := crdt.ApplyUpdateV1(s.doc, raw, nil); err != nil {
		return err
	}
	if p := s.doc.PendingStats(); p.Items != 0 || p.Guarded != 0 {
		return fmt.Errorf("%w: %d parked items, missing clients %v", errMovePrerequisite, p.Items+p.Guarded, p.MissingFor)
	}
	return nil
}

func projectMoveFrame(live *crdt.Doc, shadow *moveShadow, prior moveCorrespondence, raw []byte, record *moveRecord) (moveProjection, error) {
	return projectMoveFrameWithKind(live, shadow, prior, raw, record, moveOriginalFrame)
}

func projectMoveFrameWithKind(live *crdt.Doc, shadow *moveShadow, prior moveCorrespondence, raw []byte, record *moveRecord, kind moveFrameKind) (moveProjection, error) {
	if live == nil || shadow == nil || kind > moveStateTransfer {
		return moveProjection{}, fmt.Errorf("%w: invalid input", errMoveProjection)
	}
	clock := shadow.doc.StateVector()
	beforeDeletes := crdt.DeleteSetFromDoc(shadow.doc)
	if !maps.Equal(live.StateVector(), clock) || !sameMoveIDs(crdt.DeleteSetFromDoc(live), beforeDeletes) {
		return moveProjection{}, fmt.Errorf("%w: live and archive disagree at the durable head", errMovePrerequisite)
	}
	wire, err := crdt.ContentIDsFromUpdateV1(raw)
	if err != nil {
		return moveProjection{}, err
	}
	seen := crdt.NewIDSet()
	for client, next := range clock {
		seen.Add(client, 0, next)
	}
	fresh := crdt.ExcludeIDSet(wire.Inserts, seen)
	staged, err := loadMoveShadow(crdt.EncodeStateAsUpdateV1(shadow.doc, nil))
	if err != nil {
		return moveProjection{}, err
	}
	keep := false
	defer func() {
		if !keep {
			staged.doc.Destroy()
		}
	}()
	staged.landed = crdt.NewIDSet()
	if err := staged.apply(raw); err != nil {
		return moveProjection{}, err
	}
	planner, err := newMovePlanner(prior, shadow, staged, beforeDeletes, wire.Deletes, fresh, kind)
	if err != nil {
		return moveProjection{}, err
	}
	untraced := crdt.ExcludeIDSet(crdt.ExcludeIDSet(fresh, staged.landed), planner.tombstones)
	if !untraced.IsEmpty() && (record != nil || planner.possibleRetiredCollection()) {
		return moveProjection{}, fmt.Errorf("%w: frame contains new collected clocks that may belong to a retired owner", errMovePrerequisite)
	}
	staged.landed = nil
	afterClocks := crdt.NewIDSet()
	for client, next := range staged.doc.StateVector() {
		afterClocks.Add(client, 0, next)
	}
	futureDeletes := crdt.ExcludeIDSet(wire.Deletes, afterClocks)
	if kind == moveStateTransfer && !futureDeletes.IsEmpty() {
		return moveProjection{}, fmt.Errorf("%w: state transfer deletes clocks whose owners are unavailable", errMovePrerequisite)
	}
	planner.noteDeletes(futureDeletes)
	if record != nil {
		if err := planner.acceptMove(record); err != nil {
			return moveProjection{}, err
		}
	}
	planner.closeRemovedElements()
	if err := planner.acceptLate(); err != nil {
		return moveProjection{}, err
	}
	var projected []byte
	stop := staged.doc.OnUpdate(func(update []byte, _ any) { projected = slices.Clone(update) })
	var planErr error
	staged.doc.Transact(func(txn *crdt.Transaction) { planErr = planner.apply(txn) })
	stop()
	if planErr != nil {
		return moveProjection{}, planErr
	}
	update := raw
	if len(projected) != 0 {
		update, err = crdt.MergeUpdatesV1(raw, projected)
		if err != nil {
			return moveProjection{}, err
		}
	}
	keep = true
	return moveProjection{Update: update, Shadow: staged, Correspondence: prior.with(planner.changes), Changes: planner.changes}, nil
}

func (p *movePlanner) possibleRetiredCollection() bool {
	if p.kind != moveStateTransfer {
		return len(p.elements) != 0
	}
	for id := range p.elements {
		if p.wireDeletes.HasID(crdt.ID(id)) {
			return true
		}
	}
	return false
}

func sameMoveIDs(a, b *crdt.IDSet) bool {
	return crdt.ExcludeIDSet(a, b).IsEmpty() && crdt.ExcludeIDSet(b, a).IsEmpty()
}

func (c moveCorrespondence) with(delta moveCorrespondence) moveCorrespondence {
	return moveCorrespondence{
		Elements:   slices.Concat(c.Elements, delta.Elements),
		Slots:      slices.Concat(c.Slots, delta.Slots),
		Characters: slices.Concat(c.Characters, delta.Characters),
		Tombstones: slices.Concat(c.Tombstones, delta.Tombstones),
		Moves:      slices.Concat(c.Moves, delta.Moves),
		Closed:     slices.Concat(c.Closed, delta.Closed),
	}
}

func (id moveItemID) advance(units uint64) moveItemID {
	return moveItemID{Client: id.Client, Clock: id.Clock + units}
}

func (r moveTextRun) valid() bool {
	return r.Length != 0 && r.Length <= ^uint64(0)-r.Start.Clock
}

func (r moveTextRun) addTo(set *crdt.IDSet) {
	set.Add(r.Start.Client, r.Start.Clock, r.Length)
}

func (r moveTextRun) intersects(set *crdt.IDSet) (any, whole bool) {
	first := sortMoveRange(set.Ranges(r.Start.Client), r.Start.Clock)
	if first.Len == 0 || first.Clock >= r.Start.Clock+r.Length {
		return false, false
	}
	return true, first.Clock <= r.Start.Clock && first.Clock+first.Len >= r.Start.Clock+r.Length
}

func sortMoveRange(ranges []crdt.IDRange, clock uint64) crdt.IDRange {
	left, right := 0, len(ranges)
	for left < right {
		mid := left + (right-left)/2
		if ranges[mid].Clock+ranges[mid].Len <= clock {
			left = mid + 1
		} else {
			right = mid
		}
	}
	if left == len(ranges) {
		return crdt.IDRange{}
	}
	return ranges[left]
}

type movePlanner struct {
	before, after          *moveShadow
	beforeDeleted, deleted *crdt.IDSet
	wireDeletes, fresh     *crdt.IDSet
	tombstones             *crdt.IDSet
	kind                   moveFrameKind
	prior                  moveCorrespondence
	changes                moveCorrespondence
	elements               map[moveItemID]moveElementLink
	slots                  map[moveItemID]moveSlotLink
	closed                 map[moveItemID]bool
	retiring               map[moveItemID]bool
	characters             map[crdt.ClientID][]moveCharacterLink
	jobs                   []moveTextJob
}

func newMovePlanner(prior moveCorrespondence, before, after *moveShadow, beforeDeleted, wireDeletes, fresh *crdt.IDSet, kind moveFrameKind) (*movePlanner, error) {
	p := &movePlanner{
		before: before, after: after, beforeDeleted: beforeDeleted, deleted: crdt.DeleteSetFromDoc(after.doc),
		wireDeletes: wireDeletes, fresh: fresh, tombstones: crdt.NewIDSet(), kind: kind, prior: prior,
		elements: make(map[moveItemID]moveElementLink), slots: make(map[moveItemID]moveSlotLink),
		retiring: make(map[moveItemID]bool), characters: make(map[crdt.ClientID][]moveCharacterLink),
	}
	p.closed = make(map[moveItemID]bool, len(prior.Closed))
	for _, id := range prior.Closed {
		p.closed[id] = true
	}
	for _, link := range prior.Elements {
		if _, duplicate := p.elements[link.Source]; duplicate {
			return nil, fmt.Errorf("%w: ambiguous retained element %v", errMoveProjection, link.Source)
		}
		p.elements[link.Source] = link
	}
	for _, link := range prior.Slots {
		if _, duplicate := p.slots[link.Source]; duplicate {
			return nil, fmt.Errorf("%w: ambiguous retained slot %v", errMoveProjection, link.Source)
		}
		p.slots[link.Source] = link
	}
	for _, link := range prior.Characters {
		if err := p.linkCharacters(link); err != nil {
			return nil, err
		}
	}
	for _, r := range prior.Tombstones {
		if !r.valid() {
			return nil, fmt.Errorf("%w: invalid retained tombstone %+v", errMoveProjection, r)
		}
		r.addTo(p.tombstones)
	}
	return p, nil
}

func (p *movePlanner) noteDeletes(deletes *crdt.IDSet) {
	newIDs := crdt.ExcludeIDSet(deletes, p.tombstones)
	for _, client := range newIDs.Clients() {
		for _, r := range newIDs.Ranges(client) {
			p.tombstone(moveTextRun{Start: moveItemID{client, r.Clock}, Length: r.Len})
		}
	}
}

func (p *movePlanner) tombstone(r moveTextRun) {
	if _, held := r.intersects(p.tombstones); !held {
		r.addTo(p.tombstones)
		p.changes.Tombstones = append(p.changes.Tombstones, r)
	}
}

func (p *movePlanner) linkCharacters(link moveCharacterLink) error {
	from, to := link.Source, link.Destination
	if !from.valid() || !to.valid() || from.Length != to.Length || from.Start == to.Start {
		return fmt.Errorf("%w: invalid character correspondence %+v", errMoveProjection, link)
	}
	client := from.Start.Client
	links := p.characters[client]
	i, _ := slices.BinarySearchFunc(links, from.Start.Clock, func(l moveCharacterLink, clock uint64) int {
		if l.Source.Start.Clock < clock {
			return -1
		}
		if l.Source.Start.Clock > clock {
			return 1
		}
		return 0
	})
	if i > 0 && links[i-1].Source.Start.Clock+links[i-1].Source.Length > from.Start.Clock ||
		i < len(links) && from.Start.Clock+from.Length > links[i].Source.Start.Clock {
		return fmt.Errorf("%w: overlapping character correspondence at %+v", errMoveProjection, from)
	}
	p.characters[client] = slices.Insert(links, i, link)
	return nil
}

func (p *movePlanner) mapCharacters(from, to moveTextRun) error {
	link := moveCharacterLink{Source: from, Destination: to}
	if err := p.linkCharacters(link); err != nil {
		return err
	}
	changes := p.changes.Characters
	if n := len(changes); n > 0 {
		last := &changes[n-1]
		if last.Source.Start.advance(last.Source.Length) == from.Start &&
			last.Destination.Start.advance(last.Destination.Length) == to.Start {
			last.Source.Length += from.Length
			last.Destination.Length += to.Length
			return nil
		}
	}
	p.changes.Characters = append(p.changes.Characters, link)
	return nil
}

func (p *movePlanner) followCharacter(r moveTextRun) (moveTextRun, bool, error) {
	original := r.Start
	for steps := 0; ; steps++ {
		if steps > len(p.prior.Characters)+len(p.changes.Characters) {
			return r, false, fmt.Errorf("%w: character cycle at %v", errMoveProjection, original)
		}
		links := p.characters[r.Start.Client]
		left, right := 0, len(links)
		for left < right {
			mid := left + (right-left)/2
			from := links[mid].Source
			if from.Start.Clock+from.Length <= r.Start.Clock {
				left = mid + 1
			} else {
				right = mid
			}
		}
		if left == len(links) || r.Start.Clock+r.Length <= links[left].Source.Start.Clock {
			return r, r.Start != original, nil
		}
		link := links[left]
		if r.Start.Clock < link.Source.Start.Clock || r.Start.Clock+r.Length > link.Source.Start.Clock+link.Source.Length {
			return r, false, fmt.Errorf("%w: partial character correspondence at %+v", errMoveProjection, r)
		}
		r.Start = link.Destination.Start.advance(r.Start.Clock - link.Source.Start.Clock)
	}
}

type moveGlyph struct {
	run     moveTextRun
	text    string
	marks   crdt.Attributes
	index   int
	deleted bool
}

type moveTextJob struct {
	sourceSlot, sourceElement moveItemID
	targetSlot, targetElement moveItemID
	allocate                  bool
	glyphs                    []moveGlyph
	carry, erase              map[moveItemID]bool
	remark                    map[moveItemID]crdt.Attributes
}

func readMoveGlyphs(text *crdt.YXmlText, explicit *crdt.IDSet, archived bool) ([]moveGlyph, error) {
	if text == nil {
		return nil, fmt.Errorf("%w: missing XML text owner", errMovePrerequisite)
	}
	var glyphs []moveGlyph
	var err error
	var marks crdt.Attributes
	text.EachTextItem(func(item crdt.TextItem) bool {
		run := moveTextRun{moveItemID(item.ID), item.Len}
		switch content := item.Content.(type) {
		case *crdt.ContentFormat:
			if !item.Deleted || archived && !explicit.HasID(item.ID) {
				marks = maps.Clone(marks)
				if content.Val == nil {
					delete(marks, content.Key)
				} else {
					if marks == nil {
						marks = make(crdt.Attributes)
					}
					marks[content.Key] = content.Val
				}
			}
		case *crdt.ContentString:
			if !utf8.ValidString(content.Str) {
				err = fmt.Errorf("%w: invalid text at %+v", errMoveProjection, run)
				return false
			}
			var offset uint64
			for at, ch := range content.Str {
				bytes := utf8.RuneLen(ch)
				units := uint64(1)
				if ch > 0xffff {
					units = 2
				}
				glyphRun := moveTextRun{run.Start.advance(offset), units}
				gone := item.Deleted
				if archived {
					any, whole := glyphRun.intersects(explicit)
					if any && !whole {
						err = fmt.Errorf("%w: deletion bisects a UTF-16 character at %+v", errMoveProjection, glyphRun)
						return false
					}
					gone = whole
				}
				glyphs = append(glyphs, moveGlyph{glyphRun, content.Str[at : at+bytes], marks, item.Index + int(offset), gone})
				offset += units
			}
			if offset != run.Length {
				err = fmt.Errorf("%w: inconsistent UTF-16 width at %+v", errMoveProjection, run)
				return false
			}
		default:
			if _, collected := content.(*crdt.ContentDeleted); !collected || !item.Deleted {
				err = fmt.Errorf("%w: unsupported text content %T at %+v", errMoveProjection, content, run)
				return false
			}
		}
		return true
	})
	return glyphs, err
}

func moveLiveChildren(element *crdt.YXmlElement) []moveItemID {
	var children []moveItemID
	element.EachChildItem(func(id crdt.ID, _ uint64, deleted bool) bool {
		if !deleted {
			children = append(children, moveItemID(id))
		}
		return true
	})
	return children
}

func (s *moveShadow) contains(node crdt.SharedType) bool {
	for node != nil {
		if node == s.root {
			return true
		}
		switch child := node.(type) {
		case *crdt.YXmlElement:
			node = child.Parent()
		case *crdt.YXmlText:
			node = child.Parent()
		default:
			return false
		}
	}
	return false
}

func checkMoveElement(s *moveShadow, d *crdt.IDSet, item moveElement) (*crdt.YXmlElement, []moveItemID, error) {
	element := s.elements[item.Owner]
	if element == nil || d.HasID(crdt.ID(item.Owner)) || !s.contains(element) {
		return nil, nil, fmt.Errorf("%w: live element owner %v", errMovePrerequisite, item.Owner)
	}
	blockID, _ := element.GetAttribute("blockId")
	if blockID == "" || blockID != item.BlockID || element.NodeName != item.Kind {
		return nil, nil, fmt.Errorf("%w: element %v does not own block %q of kind %q", errMoveProjection, item.Owner, item.BlockID, item.Kind)
	}
	children := moveLiveChildren(element)
	at := -1
	for _, slot := range item.TextSlots {
		if slot.Index <= at || slot.Index >= len(item.Children) || item.Children[slot.Index] != slot.Owner ||
			s.texts[slot.Owner] == nil || s.texts[slot.Owner].Parent() != element || d.HasID(crdt.ID(slot.Owner)) {
			return nil, nil, fmt.Errorf("%w: invalid text slot %v in block %q", errMoveProjection, slot.Owner, item.BlockID)
		}
		at = slot.Index
	}
	for _, child := range item.Children {
		if s.texts[child] != nil && !slices.ContainsFunc(item.TextSlots, func(slot moveTextSlot) bool { return slot.Owner == child }) {
			return nil, nil, fmt.Errorf("%w: text child %v missing from block %q", errMoveProjection, child, item.BlockID)
		}
	}
	return element, children, nil
}

func (p *movePlanner) acceptMove(record *moveRecord) error {
	encoded, err := json.Marshal(record)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(encoded)
	if slices.Contains(p.prior.Moves, digest) {
		if !p.fresh.IsEmpty() {
			return fmt.Errorf("%w: move retry carries new item clocks", errMoveProjection)
		}
		return nil
	}
	if len(record.Source) == 0 || len(record.Source) != len(record.Destination) {
		return fmt.Errorf("%w: incomplete move record", errMoveProjection)
	}
	targets := make(map[string]moveElement, len(record.Destination))
	for _, target := range record.Destination {
		if target.BlockID == "" || targets[target.BlockID].BlockID != "" {
			return fmt.Errorf("%w: duplicate or empty destination block ID %q", errMoveProjection, target.BlockID)
		}
		targets[target.BlockID] = target
	}
	used := make(map[moveItemID]bool)
	sources := make(map[moveItemID]bool, len(record.Source))
	for _, source := range record.Source {
		sources[source.Owner] = true
	}
	for _, from := range record.Source {
		to, ok := targets[from.BlockID]
		if !ok || from.Kind != to.Kind || from.Owner == to.Owner || used[to.Owner] ||
			p.elements[from.Owner].BlockID != "" || p.closed[from.Owner] || !p.deleted.HasID(crdt.ID(from.Owner)) ||
			!p.fresh.HasID(crdt.ID(to.Owner)) {
			return fmt.Errorf("%w: cannot pair block %q owners %v and %v", errMoveProjection, from.BlockID, from.Owner, to.Owner)
		}
		used[to.Owner] = true
		delete(targets, from.BlockID)
		if err := p.acceptElement(from, to); err != nil {
			return err
		}
	}
	for _, from := range record.Source {
		if err := p.requireCapturedDescendants(p.before.elements[from.Owner], sources); err != nil {
			return err
		}
	}
	p.changes.Moves = append(p.changes.Moves, digest)
	return nil
}

func (p *movePlanner) requireCapturedDescendants(parent *crdt.YXmlElement, sources map[moveItemID]bool) error {
	for _, id := range moveLiveChildren(parent) {
		child := p.before.elements[id]
		if child == nil || sources[id] {
			continue
		}
		for _, childID := range moveLiveChildren(child) {
			if p.before.texts[childID] != nil {
				return fmt.Errorf("%w: move omitted text-bearing descendant %v", errMoveProjection, id)
			}
		}
		if err := p.requireCapturedDescendants(child, sources); err != nil {
			return err
		}
	}
	return nil
}

func (p *movePlanner) acceptElement(from, to moveElement) error {
	_, sourceChildren, err := checkMoveElement(p.before, p.beforeDeleted, from)
	if err != nil {
		return err
	}
	target, targetChildren, err := checkMoveElement(p.after, p.deleted, to)
	if err != nil {
		return err
	}
	for id, element := range p.after.elements {
		if id == to.Owner || p.deleted.HasID(crdt.ID(id)) || !p.after.contains(element) {
			continue
		}
		if blockID, _ := element.GetAttribute("blockId"); blockID == to.BlockID {
			return fmt.Errorf("%w: multiple live owners of block %q", errMoveProjection, to.BlockID)
		}
	}
	if !slices.Equal(to.Children, targetChildren) {
		return fmt.Errorf("%w: captured destination children for block %q disagree with owner %v", errMoveProjection, to.BlockID, to.Owner)
	}
	link := moveElementLink{Source: from.Owner, Destination: to.Owner, BlockID: from.BlockID, Kind: from.Kind,
		Empty: from.Kind == "paragraph" && len(from.Children) == 0}
	p.elements[link.Source] = link
	p.changes.Elements = append(p.changes.Elements, link)
	if from.Kind == "paragraph" && len(from.Children) == 0 && len(to.Children) == 0 && len(sourceChildren) == 1 &&
		p.before.texts[sourceChildren[0]] != nil {
		return p.acceptSlot(from, to, moveTextSlot{Owner: sourceChildren[0]}, nil, target)
	}
	if from.Kind == "paragraph" && len(from.Children) == 1 && len(from.TextSlots) == 1 && len(from.TextSlots[0].Runs) == 0 &&
		len(to.Children) == 0 && slices.Equal(from.Children, sourceChildren) {
		return p.acceptSlot(from, to, from.TextSlots[0], nil, target)
	}
	if !slices.Equal(from.Children, sourceChildren) || len(from.Children) != len(to.Children) || len(from.TextSlots) != len(to.TextSlots) {
		return fmt.Errorf("%w: XML children changed shape for block %q", errMoveProjection, from.BlockID)
	}
	for i, sourceChild := range from.Children {
		targetChild := to.Children[i]
		left, right := p.before.elements[sourceChild], p.after.elements[targetChild]
		if (left == nil) != (right == nil) || left != nil && left.NodeName != right.NodeName ||
			(p.before.texts[sourceChild] == nil) != (p.after.texts[targetChild] == nil) ||
			left == nil && p.before.texts[sourceChild] == nil {
			return fmt.Errorf("%w: incompatible XML child %d of block %q", errMoveProjection, i, from.BlockID)
		}
	}
	for i, slot := range from.TextSlots {
		destination := &to.TextSlots[i]
		if destination.Index != slot.Index {
			return fmt.Errorf("%w: text slot changed index in block %q", errMoveProjection, from.BlockID)
		}
		if err := p.acceptSlot(from, to, slot, destination, target); err != nil {
			return err
		}
	}
	return nil
}

func (p *movePlanner) acceptSlot(from, to moveElement, old moveTextSlot, next *moveTextSlot, target *crdt.YXmlElement) error {
	source := p.before.texts[old.Owner]
	retired := p.after.texts[old.Owner]
	if source == nil || retired == nil || !p.deleted.HasID(crdt.ID(old.Owner)) || p.slots[old.Owner] != (moveSlotLink{}) {
		return fmt.Errorf("%w: retired text owner %v", errMovePrerequisite, old.Owner)
	}
	p.retiring[old.Owner] = true
	var mixed moveTextRun
	retired.EachTextItem(func(item crdt.TextItem) bool {
		run := moveTextRun{moveItemID(item.ID), item.Len}
		if hit, _ := run.intersects(p.fresh); hit {
			mixed = run
			return false
		}
		return true
	})
	if mixed.Length != 0 {
		return fmt.Errorf("%w: a move also adds new content to its retired source slot %v", errMoveProjection, old.Owner)
	}
	source.EachTextItem(func(item crdt.TextItem) bool {
		if item.Deleted {
			p.tombstone(moveTextRun{moveItemID(item.ID), item.Len})
		}
		return true
	})
	glyphs, err := readMoveGlyphs(source, p.tombstones, false)
	if err != nil {
		return err
	}
	picked, err := capturedMoveGlyphs(glyphs, old.Runs, false)
	if err != nil {
		return fmt.Errorf("source slot %v: %w", old.Owner, err)
	}
	job := moveTextJob{
		sourceSlot: old.Owner, sourceElement: from.Owner, targetElement: to.Owner, glyphs: glyphs,
		carry: make(map[moveItemID]bool), erase: make(map[moveItemID]bool), remark: make(map[moveItemID]crdt.Attributes),
	}
	copied := make(map[moveItemID]bool, len(picked))
	if next == nil {
		if len(picked) != 0 || target.Len() != 0 {
			return fmt.Errorf("%w: move omitted a nonempty destination text slot", errMoveProjection)
		}
		job.allocate = true
	} else {
		job.targetSlot = next.Owner
		link := moveSlotLink{old.Owner, next.Owner, from.Owner, to.Owner}
		p.slots[old.Owner] = link
		p.changes.Slots = append(p.changes.Slots, link)
		destination, err := readMoveGlyphs(p.after.texts[next.Owner], p.tombstones, false)
		if err != nil {
			return err
		}
		pasted, err := capturedMoveGlyphs(destination, next.Runs, true)
		if err != nil {
			return fmt.Errorf("destination slot %v: %w", next.Owner, err)
		}
		if len(picked) != len(pasted) {
			return fmt.Errorf("%w: source and destination copy different character counts", errMoveProjection)
		}
		for i, g := range picked {
			d := pasted[i]
			if g.text != d.text || !p.fresh.HasID(crdt.ID(d.run.Start)) {
				return fmt.Errorf("%w: captured copy differs at source %v and destination %v", errMoveProjection, g.run.Start, d.run.Start)
			}
			copied[g.run.Start] = true
			if err := p.mapCharacters(g.run, d.run); err != nil {
				return err
			}
			if g.deleted {
				job.erase[g.run.Start] = true
			} else if diff := moveMarkDiff(d.marks, g.marks); len(diff) != 0 {
				job.remark[g.run.Start] = diff
			}
		}
	}
	for _, glyph := range glyphs {
		if !glyph.deleted && !copied[glyph.run.Start] {
			job.carry[glyph.run.Start] = true
		}
	}
	p.jobs = append(p.jobs, job)
	return nil
}

func capturedMoveGlyphs(glyphs []moveGlyph, runs []moveTextRun, destination bool) ([]moveGlyph, error) {
	var selected []moveGlyph
	at := 0
	for _, run := range runs {
		if !run.valid() {
			return nil, fmt.Errorf("%w: invalid captured run %+v", errMoveProjection, run)
		}
		var offset uint64
		for offset < run.Length {
			want := run.Start.advance(offset)
			for at < len(glyphs) && glyphs[at].run.Start != want {
				if destination && !glyphs[at].deleted {
					return nil, fmt.Errorf("%w: destination has an unrecorded character at %v", errMoveProjection, glyphs[at].run.Start)
				}
				at++
			}
			if at == len(glyphs) || glyphs[at].run.Length > run.Length-offset || destination && glyphs[at].deleted {
				return nil, fmt.Errorf("%w: captured character %v is missing or split", errMovePrerequisite, want)
			}
			selected = append(selected, glyphs[at])
			offset += glyphs[at].run.Length
			at++
		}
	}
	if destination {
		for _, g := range glyphs[at:] {
			if !g.deleted {
				return nil, fmt.Errorf("%w: destination has unrecorded characters", errMoveProjection)
			}
		}
	}
	return selected, nil
}

func moveMarkDiff(old, next crdt.Attributes) crdt.Attributes {
	diff := make(crdt.Attributes)
	for key := range old {
		if _, present := next[key]; !present {
			diff[key] = nil
		}
	}
	for key, val := range next {
		if prev, present := old[key]; !present || !reflect.DeepEqual(prev, val) {
			diff[key] = val
		}
	}
	return diff
}

func sortedMoveOwners[V any](owners map[moveItemID]V) []moveItemID {
	ids := slices.Collect(maps.Keys(owners))
	slices.SortFunc(ids, func(a, b moveItemID) int {
		if a.Client < b.Client || a.Client == b.Client && a.Clock < b.Clock {
			return -1
		}
		if a == b {
			return 0
		}
		return 1
	})
	return ids
}

func (p *movePlanner) closeRemovedElements() {
	for _, source := range sortedMoveOwners(p.elements) {
		link := p.elements[source]
		if _, movedAgain := p.elements[link.Destination]; movedAgain || p.closed[link.Destination] {
			continue
		}
		element := moveElement{BlockID: link.BlockID, Kind: link.Kind, Owner: link.Destination}
		if _, _, err := checkMoveElement(p.after, p.deleted, element); err != nil {
			p.closed[link.Destination] = true
			p.changes.Closed = append(p.changes.Closed, link.Destination)
		}
	}
}

func (p *movePlanner) acceptLate() error {
	for _, owner := range sortedMoveOwners(p.after.texts) {
		if p.retiring[owner] {
			continue
		}
		text := p.after.texts[owner]
		parent, ok := p.after.owners[text.Parent()]
		cascade := p.frameDeletesAncestor(text)
		if !ok || p.elements[parent].BlockID == "" {
			if !cascade && (p.beforeDeleted.HasID(crdt.ID(owner)) || ok && p.beforeDeleted.HasID(crdt.ID(parent))) &&
				p.hasNewRetiredText(text) {
				return fmt.Errorf("%w: new text in retired slot %v has no move correspondence", errMovePrerequisite, owner)
			}
			continue
		}
		source, existing := p.slots[owner]
		if !cascade && p.wireDeletes.HasID(crdt.ID(owner)) {
			return fmt.Errorf("%w: deletion of retired XML text owner %v has no character-level intent", errMoveProjection, owner)
		}
		glyphs, carry, erase, remark, err := p.lateTextChanges(owner, text, cascade)
		if err != nil {
			return err
		}
		newOwner := p.fresh.HasID(crdt.ID(owner))
		if !newOwner && len(carry) == 0 && len(erase) == 0 && len(remark) == 0 {
			continue
		}
		element, err := p.currentElement(parent)
		if err != nil {
			return err
		}
		job := moveTextJob{
			sourceSlot: owner, sourceElement: parent, targetElement: element,
			glyphs: glyphs, carry: carry, erase: erase, remark: remark,
		}
		if existing {
			job.targetSlot, err = p.currentSlot(source, element)
			if err != nil {
				return err
			}
		} else {
			if !newOwner || !p.elements[parent].Empty || !p.onlyArchivedChild(parent, owner) {
				return fmt.Errorf("%w: ambiguous first text owner %v in retired element %v", errMoveEmptySlot, owner, parent)
			}
			job.allocate = true
		}
		p.jobs = append(p.jobs, job)
	}
	return nil
}

func (p *movePlanner) hasNewRetiredText(text *crdt.YXmlText) bool {
	unremoved := crdt.ExcludeIDSet(p.fresh, p.wireDeletes)
	hit := false
	text.EachTextItem(func(item crdt.TextItem) bool {
		r := moveTextRun{moveItemID(item.ID), item.Len}
		hit, _ = r.intersects(unremoved)
		return !hit
	})
	return hit
}

func (p *movePlanner) lateTextChanges(owner moveItemID, text *crdt.YXmlText, cascade bool) ([]moveGlyph, map[moveItemID]bool, map[moveItemID]bool, map[moveItemID]crdt.Attributes, error) {
	var retained, newlyCollected moveTextRun
	authoredDeletes := crdt.NewIDSet()
	touched := false
	unexplainedDeletes := p.wireDeletes
	if p.kind == moveStateTransfer {
		unexplainedDeletes = crdt.ExcludeIDSet(p.wireDeletes, p.tombstones)
	}
	text.EachTextItem(func(item crdt.TextItem) bool {
		r := moveTextRun{moveItemID(item.ID), item.Len}
		fresh, _ := r.intersects(p.fresh)
		if fresh {
			_, explicitlyGone := r.intersects(p.tombstones)
			if _, lost := item.Content.(*crdt.ContentDeleted); lost && !explicitlyGone {
				newlyCollected = r
				return false
			}
			touched = true
		}
		if hit, _ := r.intersects(unexplainedDeletes); hit {
			if !cascade {
				retained = r
				r.addTo(authoredDeletes)
				touched = true
			} else if p.kind == moveStateTransfer && fresh {
				retained = r
			}
		}
		return true
	})
	if newlyCollected.Length != 0 {
		return nil, nil, nil, nil, fmt.Errorf("%w: collected input for old slot %v at %+v", errMovePrerequisite, owner, newlyCollected)
	}
	if p.kind == moveStateTransfer && retained.Length != 0 {
		return nil, nil, nil, nil, fmt.Errorf("%w: state transfer gives no delete provenance for old slot %v", errMovePrerequisite, owner)
	}
	if !touched {
		return nil, nil, nil, nil, nil
	}
	var before []moveGlyph
	var err error
	if previous := p.before.texts[owner]; previous != nil {
		before, err = readMoveGlyphs(previous, p.tombstones, true)
		if err != nil {
			return nil, nil, nil, nil, err
		}
	}
	authoredDeletes = crdt.IntersectIDSets(authoredDeletes, p.wireDeletes)
	for _, g := range before {
		if hit, whole := g.run.intersects(authoredDeletes); hit && !whole {
			return nil, nil, nil, nil, fmt.Errorf("%w: raw delete bisects a UTF-16 character at %+v", errMoveProjection, g.run)
		}
	}
	p.noteDeletes(authoredDeletes)
	after, err := readMoveGlyphs(text, p.tombstones, true)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	priorGlyphs := indexMoveGlyphs(before)
	carry, erase := make(map[moveItemID]bool), make(map[moveItemID]bool)
	remark := make(map[moveItemID]crdt.Attributes)
	for _, g := range after {
		prior, held := priorGlyphs[g.run.Start]
		fresh, whole := g.run.intersects(p.fresh)
		if fresh && !whole {
			return nil, nil, nil, nil, fmt.Errorf("%w: raw insert bisects a UTF-16 character at %+v", errMoveProjection, g.run)
		}
		switch {
		case g.deleted:
			hit, _ := g.run.intersects(authoredDeletes)
			if hit && (!held || !prior.deleted) {
				erase[g.run.Start] = true
			}
		case fresh:
			carry[g.run.Start] = true
		case held && !prior.deleted:
			if diff := moveMarkDiff(prior.marks, g.marks); len(diff) != 0 {
				remark[g.run.Start] = diff
			}
		}
	}
	return after, carry, erase, remark, nil
}

func (p *movePlanner) frameDeletesAncestor(text *crdt.YXmlText) bool {
	parent := text.Parent()
	for {
		element, ok := parent.(*crdt.YXmlElement)
		if !ok {
			return false
		}
		if id, ok := p.after.owners[element]; ok && p.wireDeletes.HasID(crdt.ID(id)) {
			return true
		}
		parent = element.Parent()
	}
}

func (p *movePlanner) onlyArchivedChild(element, child moveItemID) bool {
	node := p.after.elements[element]
	if node == nil {
		return false
	}
	only := true
	node.EachChildItem(func(id crdt.ID, length uint64, _ bool) bool {
		only = length == 1 && moveItemID(id) == child
		return only
	})
	return only
}

func (p *movePlanner) currentElement(start moveItemID) (moveItemID, error) {
	first := p.elements[start]
	id := start
	for steps := 0; ; steps++ {
		link, retired := p.elements[id]
		if !retired {
			break
		}
		if steps >= len(p.elements) || link.BlockID != first.BlockID || link.Kind != first.Kind {
			return id, fmt.Errorf("%w: inconsistent element chain from %v", errMoveProjection, start)
		}
		id = link.Destination
	}
	if p.closed[id] {
		return id, fmt.Errorf("%w: move chain from %v ends at closed element %v", errMovePrerequisite, start, id)
	}
	if _, _, err := checkMoveElement(p.after, p.deleted, moveElement{BlockID: first.BlockID, Kind: first.Kind, Owner: id}); err != nil {
		return id, err
	}
	return id, nil
}

func (p *movePlanner) currentSlot(link moveSlotLink, element moveItemID) (moveItemID, error) {
	id := link.Destination
	for steps := 0; ; steps++ {
		next, retired := p.slots[id]
		if !retired {
			break
		}
		if steps >= len(p.slots) || next.SourceElement != link.DestinationElement {
			return id, fmt.Errorf("%w: inconsistent slot chain from %v", errMoveProjection, link.Source)
		}
		link, id = next, next.Destination
	}
	target := p.after.texts[id]
	if link.DestinationElement != element || target == nil || target.Parent() != p.after.elements[element] ||
		p.deleted.HasID(crdt.ID(id)) {
		return id, fmt.Errorf("%w: no live mapped destination for slot %v", errMovePrerequisite, link.Source)
	}
	return id, nil
}

func indexMoveGlyphs(glyphs []moveGlyph) map[moveItemID]moveGlyph {
	byID := make(map[moveItemID]moveGlyph, len(glyphs))
	for _, g := range glyphs {
		byID[g.run.Start] = g
	}
	return byID
}

func (p *movePlanner) apply(txn *crdt.Transaction) error {
	for _, job := range p.jobs {
		if job.allocate {
			if err := p.allocateSlot(txn, &job); err != nil {
				return err
			}
		}
		if err := p.applyTextJob(txn, job); err != nil {
			return err
		}
	}
	return nil
}

func (p *movePlanner) allocateSlot(txn *crdt.Transaction, job *moveTextJob) error {
	parent := p.after.elements[job.targetElement]
	if parent == nil || parent.NodeName != "paragraph" {
		return fmt.Errorf("%w: cannot allocate text in destination element %v", errMoveEmptySlot, job.targetElement)
	}
	children := moveLiveChildren(parent)
	switch len(children) {
	case 0:
		text := crdt.NewYXmlText()
		parent.InsertText(txn, 0, text)
		children = moveLiveChildren(parent)
		if len(children) != 1 {
			return fmt.Errorf("%w: new destination text owner is unavailable", errMoveEmptySlot)
		}
		p.after.texts[children[0]], p.after.owners[text] = text, children[0]
	case 1:
		if p.after.texts[children[0]] == nil {
			return fmt.Errorf("%w: destination %v has a non-text child", errMoveEmptySlot, job.targetElement)
		}
	default:
		return fmt.Errorf("%w: destination %v has multiple children", errMoveEmptySlot, job.targetElement)
	}
	job.targetSlot = children[0]
	link := moveSlotLink{job.sourceSlot, job.targetSlot, job.sourceElement, job.targetElement}
	p.slots[job.sourceSlot] = link
	p.changes.Slots = append(p.changes.Slots, link)
	return nil
}

func (p *movePlanner) applyTextJob(txn *crdt.Transaction, job moveTextJob) error {
	target := p.after.texts[job.targetSlot]
	dest, err := readMoveGlyphs(target, p.tombstones, false)
	if err != nil {
		return err
	}
	index := indexMoveGlyphs(dest)
	erase := make(map[moveItemID]bool)
	remark := make(map[moveItemID]crdt.Attributes)
	for _, g := range job.glyphs {
		mapped, linked, err := p.followCharacter(g.run)
		if err != nil {
			return err
		}
		if !linked {
			continue
		}
		end, found := index[mapped.Start]
		if !found || end.run.Length != mapped.Length || !end.deleted && end.text != g.text {
			return fmt.Errorf("%w: character %v cannot reach its text in slot %v", errMovePrerequisite, g.run.Start, job.targetSlot)
		}
		if job.erase[g.run.Start] {
			p.tombstone(mapped)
			erase[mapped.Start] = !end.deleted
		}
		if attrs, ok := job.remark[g.run.Start]; ok {
			remark[mapped.Start] = attrs
		}
	}
	for i := len(dest) - 1; i >= 0; i-- {
		g := dest[i]
		if g.deleted {
			continue
		}
		if erase[g.run.Start] {
			target.Delete(txn, g.index, int(g.run.Length))
		} else if marks := remark[g.run.Start]; len(marks) != 0 {
			target.Format(txn, g.index, int(g.run.Length), marks)
		}
	}
	for start := 0; start < len(job.glyphs); {
		g := job.glyphs[start]
		if !job.carry[g.run.Start] {
			start++
			continue
		}
		if _, linked, err := p.followCharacter(g.run); err != nil {
			return err
		} else if linked {
			start++
			continue
		}
		end := start + 1
		var body strings.Builder
		body.WriteString(g.text)
		length := g.run.Length
		for end < len(job.glyphs) {
			next := job.glyphs[end]
			if !job.carry[next.run.Start] || next.run.Start != g.run.Start.advance(length) || !reflect.DeepEqual(next.marks, g.marks) {
				break
			}
			if _, linked, err := p.followCharacter(next.run); err != nil {
				return err
			} else if linked {
				break
			}
			body.WriteString(next.text)
			length += next.run.Length
			end++
		}
		if err := p.insertRun(txn, target, job, start, body.String(), length); err != nil {
			return err
		}
		start = end
	}
	return nil
}

func (p *movePlanner) insertRun(txn *crdt.Transaction, target *crdt.YXmlText, job moveTextJob, start int, body string, length uint64) error {
	dest, err := readMoveGlyphs(target, p.tombstones, false)
	if err != nil {
		return err
	}
	index := indexMoveGlyphs(dest)
	insertAt, last := -1, -1
	for i, g := range job.glyphs {
		mapped, linked, err := p.followCharacter(g.run)
		if err != nil {
			return err
		}
		if !linked {
			continue
		}
		dst, found := index[mapped.Start]
		if !found || dst.run.Length != mapped.Length {
			return fmt.Errorf("%w: anchor %v is outside destination slot %v", errMovePrerequisite, mapped.Start, job.targetSlot)
		}
		if dst.deleted {
			continue
		}
		if last > dst.index {
			return fmt.Errorf("%w: character anchors reverse in destination slot %v", errMoveProjection, job.targetSlot)
		}
		if i > start && insertAt < 0 {
			insertAt = dst.index
		}
		last = dst.index + int(dst.run.Length)
	}
	if insertAt < 0 {
		insertAt = last
	}
	if insertAt < 0 {
		if target.Len() != 0 {
			return fmt.Errorf("%w: no surviving anchor in populated destination slot %v", errMovePrerequisite, job.targetSlot)
		}
		insertAt = 0
	}
	origin := job.glyphs[start]
	client := p.after.doc.ClientID()
	firstClock := txn.StateVector().Clock(client)
	delta := []crdt.Delta{{Op: crdt.DeltaOpInsert, Insert: body, Attributes: origin.marks}}
	if insertAt > 0 {
		delta = append([]crdt.Delta{{Op: crdt.DeltaOpRetain, Retain: insertAt}}, delta...)
	}
	target.ApplyDelta(txn, delta)
	var newID moveItemID
	found := false
	target.EachTextItem(func(item crdt.TextItem) bool {
		if item.Deleted || item.Index != insertAt || item.ID.Client != client || item.ID.Clock < firstClock {
			return true
		}
		if content, ok := item.Content.(*crdt.ContentString); ok && content.Str == body && item.Len == length {
			newID, found = moveItemID(item.ID), true
			return false
		}
		return true
	})
	if !found {
		return fmt.Errorf("%w: insertion in slot %v produced no identifiable server run", errMoveProjection, job.targetSlot)
	}
	return p.mapCharacters(moveTextRun{origin.run.Start, length}, moveTextRun{newID, length})
}
