package pmdoc

import (
	"fmt"
	"strings"

	"github.com/reearth/ygo/crdt"
)

// MarkPlaces is where a document holds the marks it was asked for: every place of each mark in
// document order, the block around the first of them, and the block ids that stand in the document.
type MarkPlaces struct {
	Found  map[MarkRef][]MarkFound
	Blocks map[MarkRef]RangeBlock
	IDs    map[string]struct{}
}

// PlaceMarks finds keys in a tree that is read whole. Its IDs are all the block ids of tree.
func PlaceMarks(tree *Node, keys []MarkRef) (MarkPlaces, error) {
	places := MarkPlaces{Found: FindMarkPlaces(tree, keys)}
	refs := make([]MarkRef, 0, len(places.Found))
	ranges := make([]Range, 0, len(places.Found))
	for ref, found := range places.Found {
		refs, ranges = append(refs, ref), append(ranges, found[0].Range)
	}
	blocks, ids, err := BlockIDsForRanges(tree, ranges)
	if err != nil {
		return MarkPlaces{}, err
	}
	places.IDs, places.Blocks = ids, make(map[MarkRef]RangeBlock, len(refs))
	for index, ref := range refs {
		places.Blocks[ref] = blocks[index]
	}
	return places, nil
}

// StreamMarkPlaces is PlaceMarks over the live fragment, in one pass that builds no tree. Its IDs
// are those of held and of the found blocks that stand in the document.
func StreamMarkPlaces(txn *crdt.Transaction, fragment *crdt.YXmlFragment, keys []MarkRef, held []string) (MarkPlaces, error) {
	if txn == nil || fragment == nil {
		return MarkPlaces{}, fmt.Errorf("%w: a streamed search of marks requires a transaction and fragment", ErrSchema)
	}
	stream := newPlaceStream(keys)
	if err := stream.walk().fragment(fragment); err != nil {
		return MarkPlaces{}, err
	}
	stream.census.index(nil)
	places := MarkPlaces{Found: stream.search.found(), Blocks: make(map[MarkRef]RangeBlock), IDs: make(map[string]struct{})}
	for ref := range places.Found {
		places.Blocks[ref] = stream.blockAround(ref)
		held = append(held, places.Blocks[ref].ID)
	}
	for _, id := range held {
		if stream.census.Count(id) > 0 {
			places.IDs[id] = struct{}{}
		}
	}
	return places, nil
}

type placeStream struct {
	search *placeSearch
	types  map[string]struct{}
	census BlockIDCensus
	around []streamedBlock
	first  map[*markSearch][]streamedBlock
	blocks int

	marks []Mark
	value strings.Builder
}

type streamedBlock struct {
	number  int
	id      string
	ordinal int
}

func newPlaceStream(keys []MarkRef) *placeStream {
	stream := &placeStream{
		search: newPlaceSearch(keys, false),
		types:  make(map[string]struct{}),
		first:  make(map[*markSearch][]streamedBlock),
	}
	for _, key := range keys {
		stream.types[key.Type] = struct{}{}
	}
	return stream
}

func (s *placeStream) walk() *liveWalk {
	return &liveWalk{
		enterElement: func(element *crdt.YXmlElement, _ int) error {
			if isTextblock(element.NodeName) {
				s.search.block++
			}
			if !isInlineNodeType(element.NodeName) {
				s.enter(elementView{live: element}.id())
			}
			return nil
		},
		leaveElement: func(element *crdt.YXmlElement, _, _ int) error {
			if !isInlineNodeType(element.NodeName) {
				s.around = s.around[:len(s.around)-1]
			}
			return nil
		},
		openTextNode: func(_ int, attrs crdt.Attributes) error { return s.openText(attrs) },
		textChunk: func(chunk string) error {
			if len(s.marks) > 0 {
				s.value.WriteString(chunk)
			}
			return nil
		},
		closeTextNode: func(pos, end int) error {
			s.search.text(s.marks, s.value.String(), pos, end)
			s.narrow()
			return nil
		},
	}
}

func (s *placeStream) enter(id string) {
	s.blocks++
	block := streamedBlock{number: s.blocks}
	if id != "" && strings.IndexByte(id, 0) < 0 {
		s.census.addID(id)
		block.id, block.ordinal = id, s.census.held
	}
	s.around = append(s.around, block)
}

func (s *placeStream) openText(attrs crdt.Attributes) error {
	s.value.Reset()
	carried, err := marksOfYAttributes(s.marks[:0], attrs, func(markType string) bool {
		_, wanted := s.types[markType]
		return wanted
	})
	if err != nil {
		return err
	}
	s.marks = carried[:0]
	for _, mark := range carried {
		if s.search.wants(mark) != nil {
			s.marks = append(s.marks, Mark{Type: mark.Type, Attrs: cloneMarkAttrs(mark.Attrs)})
		}
	}
	return nil
}

func (s *placeStream) narrow() {
	for _, search := range s.search.open {
		if len(search.places) > 0 {
			continue
		}
		held, seen := s.first[search]
		if !seen {
			s.first[search] = append([]streamedBlock(nil), s.around...)
			continue
		}
		shared := 0
		for shared < len(held) && shared < len(s.around) && held[shared].number == s.around[shared].number {
			shared++
		}
		s.first[search] = held[:shared]
	}
}

func (s *placeStream) blockAround(ref MarkRef) RangeBlock {
	around := s.first[s.search.wanted[ref]]
	block := RangeBlock{InsideBlock: len(around) > 0}
	for index := len(around) - 1; index >= 0; index-- {
		if id := around[index].id; id != "" {
			block.ID = id
			block.FirstHolder = int(s.census.slots[s.census.slotOf(id)]) == around[index].ordinal
			break
		}
	}
	return block
}
