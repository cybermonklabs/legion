package docs

import (
	"errors"
	"slices"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A page's part that waits for an edit the room lacks is stored guarded, and judged only when it
// lands (storeParked). The server often cannot tell where such a part's content goes, since Yjs
// names no parent for an item it places after or before another: the parent is the one that item
// has. So a part that inserts any block other than a paragraph may give its document widened
// content, and is stored only once the creation hold allows it, after the document's read floor,
// unless each such block's parent is known and its own content rule holds it: a parent the part
// names, or that an item the part or the room holds names, by the item it is placed beside.

// partBlocks is what partMayHoldBlock reads of a V1 update: each struct it holds, by client and
// clock, with what places it.
type partBlocks struct {
	structs map[crdt.ClientID][]placedStruct
}

// placedStruct is one struct of a V1 update: the clocks it covers, the item it is placed after
// (origin) or before (right), or the parent it names where it names neither - a root type's name
// (root) or the item holding a nested type (parent) - and, for an XML element, its node name.
type placedStruct struct {
	clock, length uint64
	item          bool
	origin, right *crdt.ID
	parent        *crdt.ID
	root          string
	element       string
}

// errUnreadStruct is a struct partBlocks cannot read, which leaves the part's place unknown.
var errUnreadStruct = errors.New("a struct of the part's update does not read")

// The V1 wire of a struct (Yjs's, as ygo's crdt.decodeItem reads it): its info byte's low five bits
// are its content's tag, and its high bits say which of origin, right origin and parent sub follow.
const (
	v1GC      = 0
	v1Deleted = 1
	v1JSON    = 2
	v1Binary  = 3
	v1String  = 4
	v1Embed   = 5
	v1Format  = 6
	v1Type    = 7
	v1Any     = 8
	v1Doc     = 9
	v1Skip    = 10
	v1Move    = 11

	v1HasOrigin    = 0x80
	v1HasRight     = 0x40
	v1HasParentSub = 0x20

	v1XMLElement = 3
	v1XMLHook    = 5
)

// readPartBlocks reads update's structs, and none of its delete set.
func readPartBlocks(update []byte) (partBlocks, error) {
	read := partBlocks{structs: make(map[crdt.ClientID][]placedStruct)}
	decoder := encoding.NewDecoder(update)
	clients, err := decoder.ReadVarUint()
	if err != nil {
		return partBlocks{}, errUnreadStruct
	}
	for range clients {
		count, err := decoder.ReadVarUint()
		if err != nil {
			return partBlocks{}, errUnreadStruct
		}
		start, err := readWireID(decoder)
		if err != nil {
			return partBlocks{}, err
		}
		clock := start.Clock
		for range count {
			placed, err := readPlacedStruct(decoder)
			if err != nil {
				return partBlocks{}, err
			}
			placed.clock = clock
			clock += placed.length
			read.structs[start.Client] = append(read.structs[start.Client], placed)
		}
	}
	for client := range read.structs {
		slices.SortFunc(read.structs[client], func(a, b placedStruct) int { return int(a.clock) - int(b.clock) })
	}
	return read, nil
}

func readWireID(decoder *encoding.Decoder) (crdt.ID, error) {
	client, err := decoder.ReadVarUint()
	if err != nil {
		return crdt.ID{}, errUnreadStruct
	}
	clock, err := decoder.ReadVarUint()
	if err != nil {
		return crdt.ID{}, errUnreadStruct
	}
	return crdt.ID{Client: crdt.ClientID(client), Clock: clock}, nil
}

// readPlacedStruct reads one struct, its clock left to its caller.
func readPlacedStruct(decoder *encoding.Decoder) (placedStruct, error) {
	info, err := decoder.ReadUint8()
	if err != nil {
		return placedStruct{}, errUnreadStruct
	}
	tag := info & 0x1f
	if tag == v1GC || tag == v1Skip {
		length, err := decoder.ReadVarUint()
		if err != nil {
			return placedStruct{}, errUnreadStruct
		}
		return placedStruct{length: length}, nil
	}
	placed := placedStruct{item: true, length: 1}
	if info&v1HasOrigin != 0 {
		id, err := readWireID(decoder)
		if err != nil {
			return placedStruct{}, err
		}
		placed.origin = &id
	}
	if info&v1HasRight != 0 {
		id, err := readWireID(decoder)
		if err != nil {
			return placedStruct{}, err
		}
		placed.right = &id
	}
	if placed.origin == nil && placed.right == nil {
		named, err := decoder.ReadUint8()
		if err != nil {
			return placedStruct{}, errUnreadStruct
		}
		if named == 1 {
			if placed.root, err = decoder.ReadVarString(); err != nil {
				return placedStruct{}, errUnreadStruct
			}
		} else {
			id, err := readWireID(decoder)
			if err != nil {
				return placedStruct{}, err
			}
			placed.parent = &id
		}
		if info&v1HasParentSub != 0 {
			if _, err := decoder.ReadVarString(); err != nil {
				return placedStruct{}, errUnreadStruct
			}
		}
	}
	if err := readPlacedContent(decoder, tag, &placed); err != nil {
		return placedStruct{}, err
	}
	return placed, nil
}

// readPlacedContent reads a struct's content of tag into placed: its length and, for an XML
// element, its node name.
func readPlacedContent(decoder *encoding.Decoder, tag byte, placed *placedStruct) error {
	var err error
	switch tag {
	case v1Deleted:
		placed.length, err = decoder.ReadVarUint()
	case v1JSON:
		if placed.length, err = decoder.ReadVarUint(); err == nil {
			for range placed.length {
				if _, err = decoder.ReadVarString(); err != nil {
					break
				}
			}
		}
	case v1Binary:
		_, err = decoder.ReadVarBytes()
	case v1String:
		var text string
		if text, err = decoder.ReadVarString(); err == nil {
			placed.length = utf16Length(text)
		}
	case v1Embed:
		_, err = decoder.ReadVarString()
	case v1Format:
		if _, err = decoder.ReadVarString(); err == nil {
			_, err = decoder.ReadVarString()
		}
	case v1Type:
		var kind uint8
		if kind, err = decoder.ReadUint8(); err == nil && (kind == v1XMLElement || kind == v1XMLHook) {
			var name string
			if name, err = decoder.ReadVarString(); err == nil && kind == v1XMLElement {
				placed.element = name
			}
		}
	case v1Any:
		if placed.length, err = decoder.ReadVarUint(); err == nil {
			for range placed.length {
				if _, err = decoder.ReadAny(); err != nil {
					break
				}
			}
		}
	case v1Doc:
		if _, err = decoder.ReadVarString(); err == nil {
			_, err = decoder.ReadAny()
		}
	case v1Move:
		if _, err = readWireID(decoder); err == nil {
			_, err = decoder.ReadVarUint()
		}
	default:
		return errUnreadStruct
	}
	if err != nil {
		return errUnreadStruct
	}
	return nil
}

// utf16Length is the length Yjs gives a string struct: its UTF-16 code units.
func utf16Length(text string) uint64 {
	var length uint64
	for _, r := range text {
		length++
		if r > 0xffff {
			length++
		}
	}
	return length
}

// find is the struct of read that covers id, and whether read holds one.
func (read partBlocks) find(id crdt.ID) (placedStruct, bool) {
	structs := read.structs[id.Client]
	at, _ := slices.BinarySearchFunc(structs, id.Clock, func(s placedStruct, clock uint64) int {
		switch {
		case s.clock+s.length <= clock:
			return -1
		case s.clock > clock:
			return 1
		}
		return 0
	})
	if at < len(structs) && structs[at].clock <= id.Clock && id.Clock < structs[at].clock+structs[at].length {
		return structs[at], true
	}
	return placedStruct{}, false
}

// partPlace is the parent of an item, as partBlocks resolves it: the element it is a child of,
// the document's root fragment (fragmentName), another root type, or unknown.
type partPlace struct {
	known   bool
	element string
	root    string
}

// placeOf is the parent of placed, looked up in sources in order: the parent it names, or that of
// the item it is placed after or before, which is the same. An item none of sources holds leaves
// it unknown, and so does a chain longer than any a document's nesting needs.
func placeOf(placed placedStruct, sources []partBlocks) partPlace {
	for range maxPlaceChain {
		switch {
		case placed.root != "":
			return partPlace{known: true, root: placed.root}
		case placed.parent != nil:
			container, found := findIn(sources, *placed.parent)
			if !found || !container.item {
				return partPlace{}
			}
			if container.element == "" {
				return partPlace{known: true}
			}
			return partPlace{known: true, element: container.element}
		}
		beside := placed.origin
		if beside == nil {
			beside = placed.right
		}
		if beside == nil {
			return partPlace{}
		}
		next, found := findIn(sources, *beside)
		if !found || !next.item {
			return partPlace{}
		}
		placed = next
	}
	return partPlace{}
}

// maxPlaceChain bounds placeOf's walk from item to item beside it: one per sibling it passes, so
// a place more siblings from its parent than this is unknown, and stored as one that may hold a
// block.
const maxPlaceChain = 4096

func findIn(sources []partBlocks, id crdt.ID) (placedStruct, bool) {
	for _, source := range sources {
		if placed, found := source.find(id); found {
			return placed, true
		}
	}
	return placedStruct{}, false
}

// partMayHoldBlock reports whether part, the V1 update of a page's guarded structs, inserts a block
// other than a paragraph whose place is not known to hold it by its parent's own content rule: an
// element whose parent neither part nor the room names, or whose parent's own rule does not admit
// it (pmdoc.AdmitsChild), as a list in a requirement. A block of a root type other than the
// document's is in no document, and holds nothing. state is the room's whole state, read only where
// part alone leaves a place unknown. A part that does not read may hold one.
func partMayHoldBlock(part []byte, state func() []byte) bool {
	read, err := readPartBlocks(part)
	if err != nil {
		return true
	}
	sources := []partBlocks{read}
	roomRead := false
	for _, structs := range read.structs {
		for _, placed := range structs {
			if !placed.item || placed.element == "" || placed.element == "paragraph" {
				continue
			}
			place := placeOf(placed, sources)
			if !place.known && !roomRead {
				roomRead = true
				room, err := readPartBlocks(state())
				if err != nil {
					return true
				}
				sources = append(sources, room)
				place = placeOf(placed, sources)
			}
			switch {
			case !place.known:
				return true
			case place.root != "" && place.root != fragmentName:
				continue
			case !pmdoc.AdmitsChild(place.element, placed.element):
				return true
			}
		}
	}
	return false
}
