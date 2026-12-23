package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// UnmarshalJSON reads one entry of a node type's content_versions, for every decoder of a
// manifest: the embedded file's, Install's and the store's (graphstore, through
// encoding/json/v2). A missing since or creatable_since is refused, never read as 0 or 1: null is
// how a manifest keeps the shape uncreatable at every version, so a default would make it
// creatable at the next raise of the version for another element. A member a later release adds
// is ignored, even under a decoder that refuses unknown members, which reaches no custom
// decoder: a build put back over a store that release migrated still reads the entry.
func (v *BlockContentVersions) UnmarshalJSON(data []byte) error {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		return fmt.Errorf("content_versions entry: %w", err)
	}
	if _, ok := members["since"]; !ok {
		return errors.New("content_versions entry: since is required")
	}
	if _, ok := members["creatable_since"]; !ok {
		return errors.New("content_versions entry: creatable_since is required; null means creation is off")
	}
	// known has BlockContentVersions' fields without this method, so decoding into it reads the
	// two members and does not come back here.
	type known BlockContentVersions
	if err := json.Unmarshal(data, (*known)(v)); err != nil {
		return fmt.Errorf("content_versions entry: %w", err)
	}
	return nil
}

// ContentVersions is the content_versions entry of e, a content element, in the installed
// manifest, and false when the manifest does not declare e. A nil CreatableSince is a shape no
// version creates. Callers must not modify what CreatableSince points to.
func (e Element) ContentVersions() (BlockContentVersions, bool) {
	entry, declared := active.Load().contentVersions[e]
	return entry, declared
}

// contentRules is the wider rules entries, the content_versions of the node type name whose own
// rule is base, declares, narrowest first (blockContentRules), or the refusal of the first entry
// that cannot stand, naming its field: a key that is no content rule or is base, a since below 1
// or after version, a creatable_since below 1 or before since. The entries pass neither
// normalizeVersions nor validateElementVersions, whose 0-to-1 default would read a missing value
// as creatable, and a store row reaches compileManifest with no JSON Schema check, so this is the
// store's guard too. owner is the kind of element name is.
func contentRules(owner ElementKind, name string, base BlockContentRule, entries map[string]BlockContentVersions, version int) ([]BlockContentRule, error) {
	for _, key := range slices.Sorted(maps.Keys(entries)) {
		field := fmt.Sprintf("%s %q content_versions %q", owner, name, key)
		entry := entries[key]
		switch {
		case !validBlockContentRule(BlockContentRule(key)):
			return nil, fmt.Errorf("%s: its key is no content rule", field)
		case BlockContentRule(key) == base:
			return nil, fmt.Errorf("%s: its key is the type's own content rule, which needs no entry", field)
		case entry.Since < 1:
			return nil, fmt.Errorf("%s has since %d; it must be 1 or more", field, entry.Since)
		case entry.Since > version:
			return nil, fmt.Errorf("%s has since %d, after the manifest's version %d", field, entry.Since, version)
		case entry.CreatableSince != nil && *entry.CreatableSince < 1:
			return nil, fmt.Errorf("%s has creatable_since %d; it must be null or 1 or more", field, *entry.CreatableSince)
		case entry.CreatableSince != nil && *entry.CreatableSince < entry.Since:
			return nil, fmt.Errorf("%s has creatable_since %d, before its since %d", field, *entry.CreatableSince, entry.Since)
		}
	}
	var rules []BlockContentRule
	for _, rule := range blockContentRules {
		if _, declared := entries[string(rule)]; declared {
			rules = append(rules, rule)
		}
	}
	return rules, nil
}

// contentVersionsAsOf is entries, a node type's content_versions, as a build of version reads them:
// each entry whose since is at or below version, with its creatable_since as stored, so a shape a
// later release creates, above version, stays one that build reads and does not create; nil where
// none is left. It writes nothing of entries' own.
func contentVersionsAsOf(entries map[string]BlockContentVersions, version int) map[string]BlockContentVersions {
	var kept map[string]BlockContentVersions
	for rule, entry := range entries {
		if entry.Since > version {
			continue
		}
		if kept == nil {
			kept = make(map[string]BlockContentVersions, len(entries))
		}
		kept[rule] = entry
	}
	return kept
}

// ContentCreatable reports whether this build may write e, a content element (ContentElement): its
// entry's creatable_since is a version at or below SchemaVersion, as compileManifest compiled it
// (declareContent), or this test process creates what its manifest stages (CreateStagedForTest).
// A null creatable_since is creatable at no version, whatever raises the manifest's version for
// another element.
func ContentCreatable(e Element) bool {
	if createStaged.Load() {
		return true
	}
	manifest := active.Load()
	_, declared := manifest.contentVersions[e]
	return declared && !manifest.uncreatable[e]
}

// BlockFacts is the content elements n, one block, holds (ContentElement), each once, in document
// order, read in one walk of it; none for a nil n.
func BlockFacts(n *Node) (shapes []Element) {
	if n == nil {
		return nil
	}
	active.Load().eachElement([]*Node{n}, func(element Element) bool {
		if element.Kind == ContentElement && !slices.Contains(shapes, element) {
			shapes = append(shapes, element)
		}
		return true
	})
	return shapes
}

// WidenedBlocks is the id of each identified block of doc whose own children break its type's own
// rule and keep a wider one, in document order; none for a nil doc. It weighs each block by the
// rule BlockFacts and DocumentSince read a block's shape by (contentElement), one block at a time:
// a block that holds such a block, as a decision holds a reading of a list, is not one, since
// BlockFacts of it would name the shape of its descendant too.
func WidenedBlocks(doc *Node) (ids []string) {
	manifest := active.Load()
	Walk(doc, func(node *Node) bool {
		if _, shaped := manifest.contentElement(node); shaped {
			if id := node.ID(); id != "" {
				ids = append(ids, id)
			}
		}
		return true
	})
	return ids
}

// ContentSince is the highest since among the content elements doc holds (ContentElement), read in
// one walk of it, and 0 where it holds none, a nil doc among them.
func ContentSince(doc *Node) int {
	manifest := active.Load()
	if len(manifest.contentVersions) == 0 {
		return 0
	}
	highest := 0
	Walk(doc, func(node *Node) bool {
		if element, shaped := manifest.contentElement(node); shaped {
			highest = max(highest, manifest.contentVersions[element].Since)
		}
		return true
	})
	return highest
}

// contentElement is the content element node holds: where its children break its own content rule,
// the first wider rule m declares for its type that they keep (widerRuleKept), and false where they
// keep its own rule or none it declares. A typed block's rule weighs its content without the blocks
// it closes with (TypedContent); the one core node that may declare a wider rule is list_item
// (compileManifest), whose own rule is listItemContentRule.
func (m *compiledManifest) contentElement(node *Node) (Element, bool) {
	if len(m.contentRules[node.Type]) == 0 {
		return Element{}, false
	}
	base, children := listItemContentRule, node.Children
	if typ, typed := m.types[node.Type]; typed {
		base = typ.Content
		children, _ = splitAdmitted(node.Type, node.Children)
	}
	if contentBreak(base, children) == "" {
		return Element{}, false
	}
	rule, kept := m.widerRuleKept(node.Type, children)
	if !kept {
		return Element{}, false
	}
	return Element{Kind: ContentElement, Block: node.Type, Name: string(rule)}, true
}

// widerRuleKept is the first of the wider rules m declares for node type typeName (contentRules)
// that children keep, and false where they keep none or it declares none.
func (m *compiledManifest) widerRuleKept(typeName string, children []*Node) (BlockContentRule, bool) {
	for _, rule := range m.contentRules[typeName] {
		if contentBreak(rule, children) == "" {
			return rule, true
		}
	}
	return "", false
}

// creatableRuleKept reports whether children, the children of a block of node type typeName,
// keep a wider rule the installed manifest declares for that type (widerRuleKept), weighed as
// contentElement weighs them, whose content element this build creates (ContentCreatable).
func creatableRuleKept(typeName string, children []*Node) bool {
	manifest := active.Load()
	if _, typed := manifest.types[typeName]; typed {
		children, _ = splitAdmitted(typeName, children)
	}
	rule, kept := manifest.widerRuleKept(typeName, children)
	return kept && ContentCreatable(Element{Kind: ContentElement, Block: typeName, Name: string(rule)})
}

// uncreatableContent is the content element block holds (contentElement) where this build may not
// create it (ContentCreatable) and held, the document the write starts from, holds none of it
// anywhere, as refuseUncreatable judges every element; and false otherwise. A write that changes
// only block's children judges the shape they make by it: InsertInto refuses it, and a splice's
// fit climbs out of block rather than land in it.
func uncreatableContent(block, held *Node) (Element, bool) {
	manifest := active.Load()
	element, shaped := manifest.contentElement(block)
	if !shaped || ContentCreatable(element) {
		return Element{}, false
	}
	holds := false
	Walk(held, func(node *Node) bool {
		found, shaped := manifest.contentElement(node)
		holds = shaped && found == element
		return !holds
	})
	return element, !holds
}
