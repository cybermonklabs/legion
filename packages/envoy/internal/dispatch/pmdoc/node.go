package pmdoc

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
)

type Mark struct {
	Type  string
	Attrs MarkAttrs
}

// Node is one node of a document tree. The two fields after its content are a stand-in's
// (sparse.go): their zero value is an ordinary node, which every node a parse, a read or a copy
// makes is, and they fit in the bytes Go's size class for the content holds past it (136 bytes of
// content in the 144-byte class), so no node costs a larger class for them
// (TestANodeStaysInItsSizeClass).
type Node struct {
	Type     string
	Attrs    Attrs
	Text     string
	Marks    []Mark
	Children []*Node

	// live is a stand-in's top-level index in the live document plus one, filled or not, and 0
	// for every other node: a node of a sparse document that stands for no live block.
	live int32
	// span is an unfilled stand-in's size in ProseMirror positions plus one, and 0 for a filled
	// stand-in and for every other node: a node whose content is the node's own.
	span int32
}

var ErrSchema = errors.New("outside Proof schema")

var ErrBlockHTML = fmt.Errorf("%w: block HTML is not accepted by Proof", ErrSchema)

var ErrUnknownElement = errors.New("element this build does not know")

type unknownElementError struct {
	err      error
	elements []string
}

func (e *unknownElementError) Error() string { return e.err.Error() }

func (e *unknownElementError) Is(target error) bool { return target == ErrUnknownElement }

func (e *unknownElementError) Unwrap() error { return e.err }

func unknownElement(err error, names ...string) error {
	return &unknownElementError{err: err, elements: names}
}

func UnknownElements(err error) []string {
	var unknown *unknownElementError
	if errors.As(err, &unknown) {
		return unknown.elements
	}
	return nil
}

func sortMarks(marks []Mark) {
	slices.SortFunc(marks, func(left, right Mark) int {
		switch {
		case markLess(left, right):
			return -1
		case markLess(right, left):
			return 1
		}
		return 0
	})
}

func markLess(left, right Mark) bool {
	if left.Type != right.Type {
		return left.Type < right.Type
	}
	leftID, rightID := left.Attrs.ID().Value(), right.Attrs.ID().Value()
	if leftID != rightID {
		return leftID < rightID
	}
	leftJSON, _ := json.Marshal(canonicalAttrs(left.Attrs.asMap(left.Type, false)))
	rightJSON, _ := json.Marshal(canonicalAttrs(right.Attrs.asMap(right.Type, false)))
	return string(leftJSON) < string(rightJSON)
}

func marksEqual(left, right []Mark) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if !sameMark(left[i], right[i]) {
			return false
		}
	}
	return true
}

func sortNodeMarks(n *Node) {
	sortMarks(n.Marks)
	for _, child := range n.Children {
		sortNodeMarks(child)
	}
}

func yattrToMarkName(name string) string {
	const suffix = len("--") + 8
	if len(name) < suffix || name[len(name)-suffix:len(name)-8] != "--" {
		return name
	}
	for index := len(name) - 8; index < len(name); index++ {
		if !isMarkKeyDigestByte(name[index]) {
			return name
		}
	}
	if prefix := name[:len(name)-suffix]; !strings.Contains(prefix, "\n") {
		return prefix
	}
	return name
}

func isMarkKeyDigestByte(b byte) bool {
	return isASCIIAlphaNumeric(b) || b == '+' || b == '/' || b == '='
}

func (n *Node) Validate() error {
	return validateNode(n, 0)
}

func (m *compiledManifest) validateWithin(doc *Node, parent string) error {
	if parent == "" {
		return m.validateNode(doc, 0)
	}
	for _, child := range doc.Children {
		if err := m.validateNode(child, 1); err != nil {
			return err
		}
		if m.isBlockNodeType(child.Type) || m.admitted[parent][child.Type] {
			continue
		}
		if err := m.misplacedBlock([]*Node{child}); err != nil {
			return err
		}
		return fmt.Errorf("%w: %s cannot hold %s", ErrSchema, blockName(parent), blockName(child.Type))
	}
	return nil
}

func validateNode(n *Node, depth int) error {
	return active.Load().validateNode(n, depth)
}

func (m *compiledManifest) validateNode(n *Node, depth int) error {
	if n == nil {
		return fmt.Errorf("%w: nil node", ErrSchema)
	}
	if n.Unfilled() {
		if depth == 1 {
			return nil
		}
		return fmt.Errorf("%w: a stand-in stands only for a document's own top-level block", ErrSchema)
	}
	if err := treeDepthError(depth); err != nil {
		return err
	}
	manifest := m
	if !manifest.nodes[n.Type] {
		if _, typed := manifest.types[n.Type]; !typed {
			return unknownElement(fmt.Errorf("%w: node %q", ErrSchema, n.Type), n.Type)
		}
	}
	if n.Attrs.Core != nil {
		c, ok := nodeAttrCodecs[n.Type]
		if !ok || !c.accepts(n.Attrs.Core) {
			return fmt.Errorf("%w: node %q cannot hold %T", ErrSchema, n.Type, n.Attrs.Core)
		}
	}
	if manifest.nodes[n.Type] && n.Attrs.Block != nil {
		return fmt.Errorf("%w: core node %q cannot hold typed block attributes", ErrSchema, n.Type)
	}
	if n.Type != "text" && len(n.Marks) != 0 {
		return fmt.Errorf("%w: node %q cannot have marks", ErrSchema, n.Type)
	}
	for _, m := range n.Marks {
		if !manifest.marks[m.Type] {
			return unknownElement(fmt.Errorf("%w: mark %q", ErrSchema, m.Type), m.Type)
		}
		if m.Attrs.Core != nil {
			c, ok := markAttrCodecs[m.Type]
			if !ok || !c.accepts(m.Attrs.Core) {
				return fmt.Errorf("%w: mark %q cannot hold %T", ErrSchema, m.Type, m.Attrs.Core)
			}
		}
		if err := attrNestingError("mark", m.Type, maxMarkAttrNesting, nil, m.Attrs.carried); err != nil {
			return err
		}
	}
	if err := attrNestingError("node", n.Type, maxNodeAttrNesting, n.Attrs.Block, n.Attrs.carried); err != nil {
		return err
	}
	for _, child := range n.Children {
		if err := m.validateNode(child, depth+1); err != nil {
			return err
		}
	}

	switch n.Type {
	case "doc", "blockquote", "footnote_definition":
		if m.contentBreak(BlockContentBlocks, n.Children) != "" {
			if err := m.misplacedBlock(n.Children); err != nil {
				return err
			}
			return fmt.Errorf("%w: %s requires block children", ErrSchema, n.Type)
		}
	case "paragraph", "heading":
		if !childrenAreInline(n.Children) {
			return fmt.Errorf("%w: %s requires inline children", ErrSchema, n.Type)
		}
	case "bullet_list", "ordered_list":
		if len(n.Children) == 0 || !childrenAre(n.Children, "list_item") {
			return fmt.Errorf("%w: %s requires list items", ErrSchema, n.Type)
		}
	case "list_item":
		if m.contentBreak(listItemContentRule, n.Children) != "" {
			if err := m.misplacedBlock(n.Children); err != nil {
				return err
			}
			return fmt.Errorf("%w: list item requires a paragraph followed by blocks", ErrSchema)
		}
	case "code_block":
		if !childrenAre(n.Children, "text") {
			return fmt.Errorf("%w: code block requires text children", ErrSchema)
		}
		for _, child := range n.Children {
			for _, mark := range child.Marks {
				if mark.Type != "proofAuthored" && mark.Type != "proofSuggestion" && mark.Type != "proofComment" && mark.Type != "proofFlagged" && mark.Type != "proofApproved" {
					return fmt.Errorf("%w: code block cannot contain mark %q", ErrSchema, mark.Type)
				}
			}
		}
	case "table":
		if len(n.Children) < 2 || n.Children[0].Type != "table_header_row" || !childrenAre(n.Children[1:], "table_row") {
			return fmt.Errorf("%w: table requires a header row followed by rows", ErrSchema)
		}
	case "table_header_row":
		if !childrenAre(n.Children, "table_header") {
			return fmt.Errorf("%w: table header row requires header cells", ErrSchema)
		}
	case "table_row":
		if !childrenAre(n.Children, "table_cell") {
			return fmt.Errorf("%w: table row requires cells", ErrSchema)
		}
	case "table_header", "table_cell":
		if !childrenAre(n.Children, "paragraph") || len(n.Children) != 1 {
			return fmt.Errorf("%w: %s requires one paragraph", ErrSchema, n.Type)
		}
	case "frontmatter":
		if !childrenAre(n.Children, "text") {
			return fmt.Errorf("%w: frontmatter requires text children", ErrSchema)
		}
	case "text", "hr", "hardbreak", "image", "html", "footnote_reference":
		if len(n.Children) != 0 {
			return fmt.Errorf("%w: %s cannot have children", ErrSchema, n.Type)
		}
	default:
		if typ, typed := m.typedBlock(n.Type); typed {
			return m.validateTypedBlock(n, typ)
		}
	}
	return nil
}

func undeclaredAttributes(typeName string, attrs BlockValues, declared BlockAttributes) error {
	var names []string
	for name := range attrs {
		if !declared.Has(name) && name != BlockIDAttr {
			names = append(names, name)
		}
	}
	switch len(names) {
	case 0:
		return nil
	case 1:
		return unknownElement(fmt.Errorf("%w: typed block %q does not declare attribute %q", ErrSchema, typeName, names[0]), names[0])
	}
	sort.Strings(names)
	quoted := make([]string, len(names))
	for index, name := range names {
		quoted[index] = fmt.Sprintf("%q", name)
	}
	return unknownElement(fmt.Errorf("%w: typed block %q does not declare attributes %s", ErrSchema, typeName, strings.Join(quoted, ", ")), names...)
}

func validateTypedBlock(n *Node, typ BlockTypeSchema) error {
	return active.Load().validateTypedBlock(n, typ)
}

func (m *compiledManifest) validateTypedBlock(n *Node, typ BlockTypeSchema) error {
	if m.keepsAnyOrder(n.Type) {
		held := len(n.Children) > 0
		for _, child := range n.Children {
			held = held && child != nil && (m.isBlockNodeType(child.Type) || m.admitted[n.Type][child.Type])
		}
		if !held {
			return fmt.Errorf("%w: typed block %q requires block children", ErrSchema, n.Type)
		}
	} else if err := m.typedContentError(n, typ); err != nil {
		return err
	}
	if err := undeclaredAttributes(n.Type, n.Attrs.Block, typ.Attributes); err != nil {
		return err
	}
	if _, malformed := n.Attrs.carried[BlockIDAttr]; malformed || n.Attrs.BlockID.state == attrNull {
		return fmt.Errorf("%w: typed block %q blockId must be a string", ErrSchema, n.Type)
	}
	for name, value := range n.Attrs.Block {
		definition := typ.Attributes.Get(name)
		if m.nullReadsAbsent(typ, BlockAttribute{Name: name, BlockAttributeSchema: definition}, value) {
			continue
		}
		if err := validateAttributeValue(n.Type, name, definition, value); err != nil {
			return fmt.Errorf("%w: typed block %q attribute %q: %w", ErrSchema, n.Type, name, err)
		}
	}
	return nil
}

func keepsAnyOrder(name string) bool {
	return active.Load().keepsAnyOrder(name)
}

func (m *compiledManifest) keepsAnyOrder(name string) bool {
	return m.waitingTypes[name] || len(m.admitted[name]) > 0
}

func admitsBlocksAfterContent(name string) bool {
	return len(active.Load().admitted[name]) > 0
}

func typedContentError(n *Node, typ BlockTypeSchema) error {
	return active.Load().typedContentError(n, typ)
}

func (m *compiledManifest) typedContentError(n *Node, typ BlockTypeSchema) error {
	var requires string
	switch typ.Content {
	case BlockContentParagraphs:
		requires = "one or more paragraphs"
	case BlockContentBlocks:
		requires = "one or more blocks"
	case BlockContentParagraphsOptionalBulletList:
		requires = "paragraphs followed by an optional bullet list"
	default:
		return fmt.Errorf("%w: typed block %q has unsupported content rule %q", ErrSchema, n.Type, typ.Content)
	}
	content, _ := m.splitAdmitted(n.Type, n.Children)
	if m.contentBreak(typ.Content, content) == "" {
		return nil
	}
	if err := m.misplacedBlock(content); err != nil {
		return err
	}
	return fmt.Errorf("%w: typed block %q content %q requires %s", ErrSchema, n.Type, typ.Content, requires)
}

func writtenContentError(doc *Node) error {
	return active.Load().writtenContentError(doc)
}

func (m *compiledManifest) writtenContentError(doc *Node) error {
	var found error
	walk(doc, func(node *Node, _ []int, _, _ int) bool {
		if found != nil {
			return false
		}
		if !m.waitingTypes[node.Type] && len(m.admitted[node.Type]) > 0 {
			typ, _ := m.typedBlock(node.Type)
			found = m.typedContentError(node, typ)
		}
		return found == nil
	})
	return found
}

func AskContentError(node *Node) error {
	return askContentError(node, false)
}

func AskWrittenContentError(node *Node) error {
	return askContentError(node, true)
}

func askContentError(node *Node, written bool) error {
	var found error
	walk(node, func(ask *Node, _ []int, _, _ int) bool {
		if found != nil {
			return false
		}
		if !TypeWaitsOnPerson(ask.Type) {
			return true
		}
		content, _ := TypedContent(ask)
		broken := askContentBreak(content)
		if broken == "" {
			if written && askWritesNoQuestion(content) {
				id := ask.ID()
				found = fmt.Errorf("ask block %q holds its options and no question, which no one can answer, where its content rule, %s, reads the question as the paragraph before them; write it on the line under the block's opening fence, above its options", id, BlockContentParagraphsOptionalBulletList)
				return false
			}
			return true
		}
		id := ask.ID()
		found = fmt.Errorf("ask block %q%s holds %s where its content rule, %s, allows one or more paragraphs and then at most one bullet list, last", id, askQuestionOpening(ask), broken, BlockContentParagraphsOptionalBulletList)
		return false
	})
	return found
}

func askQuestionOpening(ask *Node) string {
	if len(ask.Children) == 0 || ask.Children[0] == nil || ask.Children[0].Type != "paragraph" {
		return ""
	}
	question := openingWords(oneLineText(ask.Children[0]))
	if question == "" {
		return ""
	}
	return fmt.Sprintf(", asking %q,", question)
}

func openingWords(text string) string {
	const opening = 40
	runes := []rune(text)
	if len(runes) <= opening {
		return text
	}
	return strings.TrimRight(string(runes[:opening]), " ") + "…"
}

func askWritesNoQuestion(children []*Node) bool {
	last := len(children) - 1
	if last < 1 || children[last] == nil || children[last].Type != "bullet_list" {
		return false
	}
	for _, child := range children[:last] {
		if child == nil || child.Type != "paragraph" || len(child.Children) != 0 {
			return false
		}
	}
	return true
}

func askContentBreak(children []*Node) string {
	if len(children) == 0 {
		return "nothing"
	}
	for index, child := range children {
		switch {
		case child == nil:
			return "a missing block"
		case index == 0 && child.Type != "paragraph":
			return blockName(child.Type) + " before its question"
		case child.Type == "paragraph" && index > 0 && children[index-1].Type == "bullet_list":
			return "a paragraph after its options"
		case child.Type == "bullet_list" && index > 0 && children[index-1].Type == "bullet_list":
			return "a second bullet list"
		case child.Type != "paragraph" && child.Type != "bullet_list":
			return blockName(child.Type)
		}
	}
	return ""
}

const listItemContentRule BlockContentRule = "paragraph block*"

func ContentBreak(block *Node, children []*Node) (rule BlockContentRule, broken string) {
	return active.Load().contentRuleBreak(block, children)
}

func (m *compiledManifest) contentRuleBreak(block *Node, children []*Node) (rule BlockContentRule, broken string) {
	switch block.Type {
	case "list_item":
		rule = listItemContentRule
	case "blockquote":
		rule = BlockContentBlocks
	default:
		typ, typed := m.typedBlock(block.Type)
		if !typed {
			return "", ""
		}
		rule = typ.Content
		children, _ = m.splitAdmitted(block.Type, children)
	}
	return rule, m.contentBreak(rule, children)
}

func IntroducedContentBreak(parent *Node, children func() []*Node) (rule BlockContentRule, broken string) {
	return active.Load().introducedContentBreak(parent, children)
}

func (m *compiledManifest) introducedContentBreak(parent *Node, children func() []*Node) (rule BlockContentRule, broken string) {
	if parent == nil {
		return "", ""
	}
	if rule, broken = m.contentRuleBreak(parent, parent.Children); rule == "" || broken != "" {
		return rule, ""
	}
	return m.contentRuleBreak(parent, children())
}

type RuleBreak struct {
	HolderType, HolderID   string
	Rule                   BlockContentRule
	Broken                 string
	ReadingType, ReadingID string
}

type OuterBlock struct {
	OuterType, OuterID string
}

func OuterOf(boundary Boundary) OuterBlock {
	return active.Load().outerOf(boundary)
}

func (m *compiledManifest) outerOf(boundary Boundary) OuterBlock {
	if boundary.Holder == nil || boundary.Parent == nil || !m.admitted[boundary.Parent.Type][boundary.Holder.Type] {
		return OuterBlock{}
	}
	return OuterBlock{OuterType: boundary.Parent.Type, OuterID: boundary.Parent.ID()}
}

func BreakOf(holder *Node, rule BlockContentRule, broken string, before, written, after []*Node) RuleBreak {
	return active.Load().breakOf(holder, rule, broken, before, written, after)
}

func (m *compiledManifest) breakOf(holder *Node, rule BlockContentRule, broken string, before, written, after []*Node) RuleBreak {
	misfit := RuleBreak{HolderType: holder.Type, HolderID: holder.ID(), Rule: rule, Broken: broken}
	content, closing := m.splitAdmitted(holder.Type, slices.Concat(before, after))
	if len(before) <= len(content) {
		return misfit
	}
	if _, ahead := m.contentRuleBreak(holder, slices.Concat(content, written, closing)); ahead != "" {
		misfit.Broken = ahead
		return misfit
	}
	misfit.ReadingType, misfit.ReadingID = closing[0].Type, closing[0].ID()
	return misfit
}

func (b RuleBreak) Clause() string {
	if b.ReadingType != "" {
		noun := BlockNoun(b.ReadingType)
		return fmt.Sprintf("after its %s %q, and the %ss it closes with stand last, after its content", noun, b.ReadingID, noun)
	}
	return fmt.Sprintf("whose content rule, %s, cannot hold %s there", b.Rule, b.Broken)
}

func contentBreak(rule BlockContentRule, children []*Node) string {
	return active.Load().contentBreak(rule, children)
}

func (m *compiledManifest) contentBreak(rule BlockContentRule, children []*Node) string {
	if rule == BlockContentParagraphsOptionalBulletList {
		return askContentBreak(children)
	}
	if len(children) == 0 {
		return "nothing"
	}
	for index, child := range children {
		switch {
		case child == nil:
			return "a missing block"
		case rule == listItemContentRule && index == 0 && child.Type != "paragraph":
			return blockName(child.Type) + " before its text"
		case rule == BlockContentParagraphs && child.Type != "paragraph", !m.isBlockNodeType(child.Type) && !child.Unfilled():
			return blockName(child.Type)
		}
	}
	return ""
}

func blockName(nodeType string) string {
	name := BlockNoun(nodeType)
	if strings.ContainsRune("aeiou", rune(name[0])) {
		return "an " + name
	}
	return "a " + name
}

func BlockNoun(nodeType string) string {
	if nodeType == "hr" {
		return "horizontal rule"
	}
	return strings.ReplaceAll(nodeType, "_", " ")
}

func BlockNames(blocks []*Node) string {
	var names []string
	for start := 0; start < len(blocks); {
		end := start + 1
		for end < len(blocks) && blocks[end].Type == blocks[start].Type {
			end++
		}
		if count := end - start; count > 1 {
			names = append(names, fmt.Sprintf("%s %ss", countWord(count), BlockNoun(blocks[start].Type)))
		} else {
			names = append(names, blockName(blocks[start].Type))
		}
		start = end
	}
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

func countWord(count int) string {
	if words := []string{"two", "three", "four", "five", "six", "seven", "eight", "nine"}; count-2 < len(words) {
		return words[count-2]
	}
	return fmt.Sprint(count)
}

func childrenAre(children []*Node, typeName string) bool {
	for _, child := range children {
		if child == nil || child.Type != typeName {
			return false
		}
	}
	return true
}

func childrenAreInline(children []*Node) bool {
	for _, child := range children {
		if child == nil || !isInlineNodeType(child.Type) {
			return false
		}
	}
	return true
}

//go:embed schema/block-node-types.json
var blockNodeTypesJSON []byte

var blockNodeTypes = func() map[string]struct{} {
	var names []string
	if err := json.Unmarshal(blockNodeTypesJSON, &names); err != nil {
		panic(fmt.Sprintf("pmdoc: decode embedded block node types: %v", err))
	}
	if len(names) == 0 {
		panic("pmdoc: embedded block node types are empty")
	}
	set := make(map[string]struct{}, len(names))
	for _, name := range names {
		set[name] = struct{}{}
	}
	return set
}()

func isBlockNodeType(typeName string) bool {
	return active.Load().isBlockNodeType(typeName)
}

func (m *compiledManifest) isBlockNodeType(typeName string) bool {
	if _, ok := blockNodeTypes[typeName]; ok {
		return true
	}
	manifest := m
	_, typed := manifest.types[typeName]
	return typed && !manifest.placed[typeName]
}

func TypedContent(node *Node) (content, admitted []*Node) {
	return splitAdmitted(node.Type, node.Children)
}

func splitAdmitted(typeName string, children []*Node) (content, admitted []*Node) {
	return active.Load().splitAdmitted(typeName, children)
}

func (m *compiledManifest) splitAdmitted(typeName string, children []*Node) (content, admitted []*Node) {
	admits := m.admitted[typeName]
	end := len(children)
	for end > 0 && children[end-1] != nil && admits[children[end-1].Type] {
		end--
	}
	return children[:end], children[end:]
}

func AdmitsAfterContent(parent, child string) bool {
	return active.Load().admitted[parent][child]
}

func misplacedBlock(children []*Node) error {
	return active.Load().misplacedBlock(children)
}

func (m *compiledManifest) misplacedBlock(children []*Node) error {
	manifest := m
	for _, child := range children {
		if child == nil || !manifest.placed[child.Type] {
			continue
		}
		parents := manifest.types[child.Type].Parents
		named := make([]string, len(parents))
		for index, parent := range parents {
			named[index] = blockName(parent)
		}
		id := child.ID()
		return fmt.Errorf("%w: typed block %q %q stands only at the end of %s, after that block's own content", ErrSchema, child.Type, id, strings.Join(named, " or "))
	}
	return nil
}

func isInlineNodeType(typeName string) bool {
	switch typeName {
	case "text", "hardbreak", "image", "html", "footnote_reference":
		return true
	default:
		return false
	}
}

func (n *Node) Equal(o *Node) bool {
	return equalNode(n, o, func(a, b *Node) bool { return attrsEqualButBlockID(a.Attrs, b.Attrs) })
}

func (n *Node) EqualWithBlockIDs(o *Node) bool {
	return equalNode(n, o, func(a, b *Node) bool { return attrsEqual(a.Attrs, b.Attrs) })
}

func (n *Node) EqualOutsideServerState(o *Node) bool {
	return equalNode(n, o, attrsEqualOutsideServerState)
}

func attrsEqualOutsideServerState(a, b *Node) bool {
	typ, typed := typedBlock(a.Type)
	if !typed {
		return attrsEqual(a.Attrs, b.Attrs)
	}
	return attrsEqualButServerState(a.Attrs, b.Attrs, typ.Attributes, false)
}

func attrsEqualButServerState(a, b Attrs, fields BlockAttributes, ignoreID bool) bool {
	return attrsEqualBut(a, b, func(name string) bool {
		return ignoreID && name == BlockIDAttr || fields.Get(name).Server
	})
}

func equalNode(n, o *Node, attrs func(a, b *Node) bool) bool {
	if n == o {
		return true
	}
	if n == nil || o == nil {
		return false
	}
	// An unfilled stand-in holds no content to compare: it equals a stand-in for the same block
	// of the same live document, and nothing else. Two sparse documents of one live document
	// share their untouched stand-ins, so this answers by pointer for all but a rebuilt one.
	if n.Unfilled() || o.Unfilled() {
		return n.live == o.live && n.span == o.span
	}
	if n.Type != o.Type || n.Text != o.Text || !attrs(n, o) || len(n.Marks) != len(o.Marks) || len(n.Children) != len(o.Children) {
		return false
	}
	for i := range n.Marks {
		if !sameMark(n.Marks[i], o.Marks[i]) {
			return false
		}
	}
	for i := range n.Children {
		if !equalNode(n.Children[i], o.Children[i], attrs) {
			return false
		}
	}
	return true
}

func attrsEqualButBlockID(a, b Attrs) bool {
	return attrsEqualBut(a, b, func(name string) bool { return name == BlockIDAttr })
}

func attrsEqual(a, b Attrs) bool {
	return attrsEqualBut(a, b, func(string) bool { return false })
}

func attrsEqualBut(a, b Attrs, ignored func(name string) bool) bool {
	if !ignored(BlockIDAttr) && !equalAttr(a.BlockID, b.BlockID) {
		return false
	}
	if a.Core == nil {
		a, b = b, a
	}
	return (a.Core == nil || a.Core.equal(b.Core)) &&
		sameAttrMap(a.Block, b.Block, ignored, sameBlockValue) &&
		sameAttrMap(a.carried, b.carried, ignored, sameCarriedValue)
}

type jsonNode struct {
	Type    string         `json:"type"`
	Attrs   map[string]any `json:"attrs,omitempty"`
	Content []*jsonNode    `json:"content,omitempty"`
	Text    string         `json:"text,omitempty"`
	Marks   []jsonMark     `json:"marks,omitempty"`
}

type jsonMark struct {
	Type  string         `json:"type"`
	Attrs map[string]any `json:"attrs,omitempty"`
}

func (n *Node) toJSON() *jsonNode {
	j := &jsonNode{Type: n.Type, Attrs: jsonSafeAttrs(n.Attrs.asMap(n.Type, false)), Text: n.Text}
	for _, m := range n.Marks {
		j.Marks = append(j.Marks, jsonMark{Type: m.Type, Attrs: jsonSafeAttrs(m.Attrs.asMap(m.Type, false))})
	}
	for _, c := range n.Children {
		j.Content = append(j.Content, c.toJSON())
	}
	return j
}

func (n *Node) JSON() ([]byte, error) {
	if err := n.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(n.toJSON())
}
