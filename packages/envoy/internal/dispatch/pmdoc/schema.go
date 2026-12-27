package pmdoc

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

//go:embed schema/blocks.json
var blockSchemaJSON []byte

func LinkKinds() []string {
	return slices.Clone(active.Load().linkKinds)
}

func HasLinkKinds() bool {
	return len(active.Load().linkKinds) > 0
}

func SchemaJSON() []byte {
	return append([]byte(nil), active.Load().json...)
}

func IsTypedBlock(name string) bool {
	_, ok := typedBlock(name)
	return ok
}

func BlockTypeAttributes(name string) (BlockAttributes, bool) {
	typ, ok := typedBlock(name)
	return typ.Attributes, ok
}

func ServerAttributes(name string) []string {
	return active.Load().serverAttributes[name]
}

func ServerAttributesInMarkdown(name string) []string {
	return active.Load().markdownServerAttributes[name]
}

func typedBlock(name string) (BlockTypeSchema, bool) {
	return active.Load().typedBlock(name)
}

func (m *compiledManifest) typedBlock(name string) (BlockTypeSchema, bool) {
	typ, ok := m.types[name]
	return typ, ok
}

func typedBlockNames() []string {
	return active.Load().typedBlockNames()
}

func (m *compiledManifest) typedBlockNames() []string {
	types := m.schema.Types
	names := make([]string, 0, len(types))
	for _, typ := range types {
		names = append(names, typ.Name)
	}
	sort.Strings(names)
	return names
}

func validateBlockSchema(value BlockSchema) error {
	if value.Version <= 0 {
		return fmt.Errorf("version must be positive")
	}
	if len(value.Types) == 0 {
		return fmt.Errorf("must declare at least one type")
	}
	seenTypes := make(map[string]struct{}, len(value.Types))
	for _, typ := range value.Types {
		if !directiveName(typ.Name) {
			return fmt.Errorf("type %q is not a directive name", typ.Name)
		}
		if _, duplicate := seenTypes[typ.Name]; duplicate {
			return fmt.Errorf("type %q is declared twice", typ.Name)
		}
		seenTypes[typ.Name] = struct{}{}
		if !validBlockContentRule(typ.Content) {
			return fmt.Errorf("type %q has unsupported content %q", typ.Name, typ.Content)
		}
		if typ.Render != "host" {
			return fmt.Errorf("type %q has unsupported render %q", typ.Name, typ.Render)
		}
		seenAttributes := make(map[string]struct{}, len(typ.Attributes))
		for _, attr := range typ.Attributes {
			name := attr.Name
			if !directiveName(name) {
				return fmt.Errorf("type %q attribute %q is invalid", typ.Name, name)
			}
			if _, duplicate := seenAttributes[name]; duplicate {
				return fmt.Errorf("type %q attribute %q is declared twice", typ.Name, name)
			}
			seenAttributes[name] = struct{}{}
			if name == "id" || name == BlockIDAttr {
				return fmt.Errorf("type %q attribute %q names the block id, which no attribute may", typ.Name, name)
			}
			if err := validateAttributeSchema(typ.Name, name, attr.BlockAttributeSchema); err != nil {
				return err
			}
		}
	}
	for _, typ := range value.Types {
		for _, attr := range typ.Attributes {
			for _, target := range attr.Targets {
				if _, typed := seenTypes[target]; !typed && !builtInBlockNode(value, target) {
					return fmt.Errorf("type %q attribute %q targets %q, which is neither a type the schema declares nor a built-in block the link graph holds", typ.Name, attr.Name, target)
				}
			}
		}
		if err := validateParents(typ, seenTypes); err != nil {
			return err
		}
	}
	return nil
}

func validateParents(typ BlockTypeSchema, declared map[string]struct{}) error {
	seen := make(map[string]struct{}, len(typ.Parents))
	for _, parent := range typ.Parents {
		if _, typed := declared[parent]; !typed {
			return fmt.Errorf("type %q names the parent %q, which is no type the schema declares", typ.Name, parent)
		}
		if parent == typ.Name {
			return fmt.Errorf("type %q names itself as its parent", typ.Name)
		}
		if _, repeated := seen[parent]; repeated {
			return fmt.Errorf("type %q names the parent %q twice", typ.Name, parent)
		}
		seen[parent] = struct{}{}
	}
	return nil
}

func builtInBlockNode(value BlockSchema, name string) bool {
	switch name {
	case "doc", "list_item", "table_header_row", "table_row", "table_header", "table_cell":
		return false
	}
	if isInlineNodeType(name) {
		return false
	}
	return slices.ContainsFunc(value.Nodes, func(node BlockSchemaElement) bool { return node.Name == name })
}

func validBlockContentRule(rule BlockContentRule) bool {
	switch rule {
	case BlockContentParagraphs, BlockContentBlocks, BlockContentParagraphsOptionalBulletList:
		return true
	default:
		return false
	}
}

func normalizeSchemaDefaults(value *BlockSchema) error {
	for typeIndex := range value.Types {
		attributes := value.Types[typeIndex].Attributes
		for attrIndex := range attributes {
			attr := &attributes[attrIndex]
			if (attr.Kind != BlockAttributeStringList && attr.Kind != BlockAttributeBlockList) || attr.Default == nil {
				continue
			}
			items, ok := attr.Default.([]any)
			if !ok {
				continue
			}
			normalized := make([]string, len(items))
			for index, item := range items {
				text, ok := item.(string)
				if !ok {
					return fmt.Errorf("type %q attribute %q default contains %T", value.Types[typeIndex].Name, attr.Name, item)
				}
				normalized[index] = text
			}
			attr.Default = normalized
		}
	}
	return nil
}

var linkKindPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

const ParentAttribute = "parent"

func validateAttributeSchema(typeName, name string, attr BlockAttributeSchema) error {
	switch attr.Kind {
	case BlockAttributeString, BlockAttributeBool, BlockAttributeEnum, BlockAttributeStringList,
		BlockAttributeBlockList, BlockAttributeActor, BlockAttributeTimestamp, BlockAttributeAsk, BlockAttributeMinutes, BlockAttributeIssue:
	default:
		return fmt.Errorf("type %q attribute %q has unknown kind %q", typeName, name, attr.Kind)
	}
	if attr.Kind == BlockAttributeBlockList {
		if !linkKindPattern.MatchString(name) {
			return fmt.Errorf("type %q attribute %q is a block[] attribute, whose name is the kind of the links it makes and must match %s", typeName, name, linkKindPattern)
		}
		if slices.Contains(blockwire.GraphEdgeKinds, name) {
			return fmt.Errorf("type %q attribute %q is a block[] attribute named after a structural edge kind (%s)", typeName, name, strings.Join(blockwire.GraphEdgeKinds, ", "))
		}
	} else if attr.Targets != nil {
		return fmt.Errorf("type %q attribute %q has targets, which only a block[] attribute may carry", typeName, name)
	}
	if name == ParentAttribute && attr.Kind != BlockAttributeBlockList {
		return fmt.Errorf("type %q attribute %q places a block in its tree, so it must be a block[] attribute", typeName, name)
	}
	if attr.Kind == BlockAttributeEnum {
		if len(attr.Choices) == 0 {
			return fmt.Errorf("type %q attribute %q enum has no choices", typeName, name)
		}
		seen := make(map[string]struct{}, len(attr.Choices))
		for _, choice := range attr.Choices {
			if choice == "" {
				return fmt.Errorf("type %q attribute %q enum has an empty choice", typeName, name)
			}
			if _, duplicate := seen[choice]; duplicate {
				return fmt.Errorf("type %q attribute %q enum repeats %q", typeName, name, choice)
			}
			seen[choice] = struct{}{}
		}
	}
	if attr.Default != nil {
		if err := validateAttributeValue(typeName, name, attr, attr.Default); err != nil {
			return fmt.Errorf("type %q attribute %q default: %w", typeName, name, err)
		}
		if _, ok := minutesAttributeValue(attr.Default); attr.Kind == BlockAttributeMinutes && !ok {
			return fmt.Errorf("type %q attribute %q default: %w", typeName, name, minutesRefusal(name))
		}
		if items, _ := stringSlice(attr.Default); attr.Kind == BlockAttributeBlockList && len(items) > 0 {
			return fmt.Errorf("type %q attribute %q default must be absent or [], since a block[] default would point every new block at the same blocks", typeName, name)
		}
	}
	return nil
}

func validateAttributeValue(typeName, name string, attr BlockAttributeSchema, value any) error {
	switch attr.Kind {
	case BlockAttributeString, BlockAttributeActor:
		if _, ok := value.(string); !ok {
			return fmt.Errorf("must be a string, got %T", value)
		}
	case BlockAttributeTimestamp:
		text, ok := value.(string)
		if !ok {
			return fmt.Errorf("must be an RFC 3339 timestamp string, got %T", value)
		}
		if _, err := time.Parse(time.RFC3339, text); err != nil {
			return fmt.Errorf("must be an RFC 3339 timestamp: %w", err)
		}
	case BlockAttributeBool:
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("must be a bool, got %T", value)
		}
	case BlockAttributeMinutes:
		if _, ok := heldMinutesValue(value); !ok {
			return heldMinutesRefusal(name)
		}
	case BlockAttributeEnum:
		text, ok := value.(string)
		if !ok {
			return fmt.Errorf("must be one of %s, got %T", strings.Join(attr.Choices, ", "), value)
		}
		for _, choice := range attr.Choices {
			if text == choice {
				return nil
			}
		}
		return unknownElement(fmt.Errorf("must be one of %s, got %q", strings.Join(attr.Choices, ", "), text), Element{Kind: ChoiceElement, Block: typeName, Attribute: name}.unknownName())
	case BlockAttributeStringList:
		switch items := value.(type) {
		case []string:
			for _, item := range items {
				if item == "" {
					return fmt.Errorf("must not contain an empty string")
				}
			}
		case []any:
			for _, item := range items {
				text, ok := item.(string)
				if !ok || text == "" {
					return fmt.Errorf("must be a string array")
				}
			}
		default:
			return fmt.Errorf("must be a string array, got %T", value)
		}
	case BlockAttributeBlockList:
		items, ok := stringSlice(value)
		if !ok {
			return fmt.Errorf("must be an array of block references, got %T", value)
		}
		if err := validateBlockPointerValues(items); err != nil {
			return err
		}
		return parentCount(name, items)
	case BlockAttributeAsk:
		reference, ok := value.(string)
		if !ok {
			return fmt.Errorf("must be an ask reference, got %T", value)
		}
		return validateAskReference(reference)
	case BlockAttributeIssue:
		reference, ok := value.(string)
		if !ok {
			return fmt.Errorf("must be an issue reference, got %T", value)
		}
		return validateIssueReference(reference)
	}
	return nil
}

func validateAskReference(value string) error {
	ref, ok := text.ParseRef(value, text.Origins{})
	if ok && ref.Kind == "block" && ref.Item == "ask" {
		return fmt.Errorf("%q is a part of an ask: an ask attribute names the ask itself, dispatch://<ISSUE>/ask/<id>", value)
	}
	if !ok || ref.Kind != "ask" || ref.IssueKey == "" || "dispatch://"+ref.IssueKey+"/ask/"+ref.ID != value {
		return fmt.Errorf("%q is not an ask of an issue as Dispatch writes one: dispatch://<ISSUE>/ask/<id>", value)
	}
	return nil
}

func validateIssueReference(value string) error {
	ref, ok := text.ParseRef(value, text.Origins{})
	if !ok || ref.Kind != "issue" || ref.IssueKey == "" || "dispatch://"+ref.IssueKey != value {
		return fmt.Errorf("%q is not an issue as Dispatch writes one: dispatch://<KEY>", value)
	}
	return nil
}

func ParseBlockPointerValue(raw string) ([]string, error) {
	if raw == "" {
		return []string{}, nil
	}
	if strings.HasPrefix(raw, " ") || strings.HasSuffix(raw, " ") || strings.Contains(raw, "  ") {
		return nil, fmt.Errorf("%q must be block references separated by exactly one space, with none leading or trailing", raw)
	}
	values := strings.Split(raw, " ")
	if err := validateBlockPointerValues(values); err != nil {
		return nil, err
	}
	return values, nil
}

func validateBlockPointerValues(values []string) error {
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if ref, ok := text.ParseRef(value, text.Origins{}); ok && ref.Kind == "block" && ref.Item != "" {
			article := "a"
			if ref.Item == "ask" {
				article = "an"
			}
			return fmt.Errorf("%q is a block of %s %s: a block[] attribute points only at a block of a document", value, article, ref.Item)
		}
		if _, ok := text.CanonicalBlockRef(value); !ok {
			return fmt.Errorf("%q is not a block reference as Dispatch writes one: dispatch://<ISSUE>/spec#b-<id>, or dispatch://<ISSUE or PROJECT>/artifact/<slug>#b-<id>, the id percent-encoded in upper-case hex except ASCII letters, digits and -, optionally pinned @v<N>", value)
		}
		if _, repeated := seen[value]; repeated {
			return fmt.Errorf("names %q twice", value)
		}
		seen[value] = struct{}{}
	}
	return nil
}

func parseTypedAttributeValue(typeName, name string, attr BlockAttributeSchema, raw any) (any, error) {
	text, ok := raw.(string)
	if !ok {
		return nil, fmt.Errorf("must be encoded as a string, got %T", raw)
	}
	switch attr.Kind {
	case BlockAttributeString, BlockAttributeEnum, BlockAttributeActor, BlockAttributeTimestamp, BlockAttributeAsk, BlockAttributeIssue:
		if err := validateAttributeValue(typeName, name, attr, text); err != nil {
			return nil, err
		}
		return text, nil
	case BlockAttributeBool:
		value, err := strconv.ParseBool(text)
		if err != nil {
			return nil, fmt.Errorf("must be true or false")
		}
		return value, nil
	case BlockAttributeMinutes:
		parsed, err := strconv.ParseUint(text, 10, 64)
		minutes, ok := heldMinutesValue(float64(parsed))
		if err != nil || !ok {
			return nil, minutesRefusal(name)
		}
		return minutes, nil
	case BlockAttributeStringList:
		var value []string
		if err := json.Unmarshal([]byte(text), &value); err != nil {
			legacy, ok := stringListWrittenWithGoEscapes(text)
			if !ok {
				return nil, fmt.Errorf("must be a JSON string array: %w", err)
			}
			value = legacy
		}
		if err := validateAttributeValue(typeName, name, attr, value); err != nil {
			return nil, err
		}
		return value, nil
	case BlockAttributeBlockList:
		pointers, err := ParseBlockPointerValue(text)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrBlockPointer, err)
		}
		if err := parentCount(name, pointers); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrBlockPointer, err)
		}
		return pointers, nil
	default:
		return nil, fmt.Errorf("has unknown kind %q", attr.Kind)
	}
}

func parseStoredTypedAttributeValue(typeName, name string, attr BlockAttributeSchema, raw any) (any, error) {
	if text, ok := raw.(string); ok && attr.Kind == BlockAttributeMinutes {
		raw = strings.TrimSuffix(text, "m")
	}
	return parseTypedAttributeValue(typeName, name, attr, raw)
}

func parentCount(name string, values []string) error {
	if name == ParentAttribute && len(values) > 1 {
		return fmt.Errorf("holds %d references; a block has one parent, so it holds at most one", len(values))
	}
	return nil
}

func stringListWrittenWithGoEscapes(text string) ([]string, bool) {
	if !strings.Contains(text, `\`) {
		return nil, false
	}
	unquoted, err := strconv.Unquote(`"` + strings.ReplaceAll(text, `"`, `\"`) + `"`)
	if err != nil {
		return nil, false
	}
	var value []string
	if err := json.Unmarshal([]byte(unquoted), &value); err != nil {
		return nil, false
	}
	return value, true
}

func defaultAttributes(typ BlockTypeSchema) BlockValues {
	return active.Load().defaultAttributes(typ)
}

func (m *compiledManifest) defaultAttributes(typ BlockTypeSchema) BlockValues {
	attrs := make(BlockValues, len(typ.Attributes))
	for _, attr := range typ.Attributes {
		if value, ok := m.writtenDefault(typ, attr); ok {
			attrs[attr.Name] = value
		}
	}
	return attrs
}

func writtenDefault(typ BlockTypeSchema, attr BlockAttribute) (any, bool) {
	return active.Load().writtenDefault(typ, attr)
}

func (m *compiledManifest) writtenDefault(typ BlockTypeSchema, attr BlockAttribute) (any, bool) {
	if !m.hasWrittenDefault(typ, attr) {
		return nil, false
	}
	return cloneSchemaValue(attr.Default), true
}

func hasWrittenDefault(typ BlockTypeSchema, attr BlockAttribute) bool {
	return active.Load().hasWrittenDefault(typ, attr)
}

func (m *compiledManifest) hasWrittenDefault(typ BlockTypeSchema, attr BlockAttribute) bool {
	return attr.Default != nil && !attr.Server && m.creatableElement(Element{Kind: AttributeElement, Block: typ.Name, Name: attr.Name})
}

func nullReadsAbsent(typ BlockTypeSchema, attr BlockAttribute, value any) bool {
	return active.Load().nullReadsAbsent(typ, attr, value)
}

func (m *compiledManifest) nullReadsAbsent(typ BlockTypeSchema, attr BlockAttribute, value any) bool {
	return value == nil && !m.hasWrittenDefault(typ, attr)
}

func withWrittenDefaults(typ BlockTypeSchema, attrs BlockValues) BlockValues {
	return active.Load().withWrittenDefaults(typ, attrs)
}

func (m *compiledManifest) withWrittenDefaults(typ BlockTypeSchema, attrs BlockValues) BlockValues {
	for _, attr := range typ.Attributes {
		if _, present := attrs[attr.Name]; present {
			continue
		}
		if value, ok := m.writtenDefault(typ, attr); ok {
			if attrs == nil {
				attrs = make(BlockValues, len(typ.Attributes))
			}
			attrs[attr.Name] = value
		}
	}
	return attrs
}

func TypedBlockAttributes(node *Node) []blockwire.BlockAttributeValue {
	typ, ok := typedBlock(node.Type)
	if !ok {
		return nil
	}
	values, err := typedAttributeValues(node, typ)
	if err != nil {
		return nil
	}
	return values
}

func (a BlockAttributeSchema) InMarkdown() bool {
	return a.Markdown == nil || *a.Markdown
}

func typedAttributeValues(n *Node, typ BlockTypeSchema) ([]blockwire.BlockAttributeValue, error) {
	return active.Load().typedAttributeValues(n, typ)
}

func (m *compiledManifest) typedAttributeValues(n *Node, typ BlockTypeSchema) ([]blockwire.BlockAttributeValue, error) {
	written := 0
	for _, attribute := range typ.Attributes {
		if m.writesTypedAttribute(n, typ, attribute) {
			written++
		}
	}
	if written == 0 {
		return nil, nil
	}
	values := make([]blockwire.BlockAttributeValue, 0, written)
	for _, attribute := range typ.Attributes {
		name, definition := attribute.Name, attribute.BlockAttributeSchema
		if !definition.InMarkdown() {
			continue
		}
		value, present := n.Attrs.Block[name]
		if !present {
			value, present = m.writtenDefault(typ, attribute)
		}
		if !present || m.nullReadsAbsent(typ, attribute, value) {
			continue
		}
		encoded, err := m.encodeTypedAttribute(n.Type, name, definition, value)
		if err != nil {
			return nil, err
		}
		listed := blockwire.BlockAttributeValue{Name: name, Value: encoded, Kind: string(definition.Kind)}
		if definition.Kind == BlockAttributeMinutes {
			listed.Minutes = minutesDigits(value)
		}
		values = append(values, listed)
	}
	return values, nil
}

func writesTypedAttribute(n *Node, typ BlockTypeSchema, attribute BlockAttribute) bool {
	return active.Load().writesTypedAttribute(n, typ, attribute)
}

func (m *compiledManifest) writesTypedAttribute(n *Node, typ BlockTypeSchema, attribute BlockAttribute) bool {
	if !attribute.InMarkdown() {
		return false
	}
	if value, present := n.Attrs.Block[attribute.Name]; present {
		return !m.nullReadsAbsent(typ, attribute, value)
	}
	return m.hasWrittenDefault(typ, attribute)
}

func renderTypedAttributes(n *Node, typ BlockTypeSchema) (string, []blockwire.BlockAttributeValue, error) {
	return active.Load().renderTypedAttributes(n, typ)
}

func (m *compiledManifest) renderTypedAttributes(n *Node, typ BlockTypeSchema) (string, []blockwire.BlockAttributeValue, error) {
	id := n.ID()
	if id == "" {
		return "", nil, fmt.Errorf("%w: typed block %q is missing blockId", ErrSchema, n.Type)
	}
	values, err := m.typedAttributeValues(n, typ)
	if err != nil {
		return "", nil, err
	}
	parts := make([]string, 0, len(values)+1)
	parts = append(parts, TypedBlockIDAttribute(id))
	for _, value := range values {
		parts = append(parts, formatDirectiveAttribute(value.Name, value.Value))
	}
	return strings.Join(parts, " "), values, nil
}

func RenderTypedDirectiveAttributes(blockType string, attrs BlockValues) string {
	parts := make([]string, 0, len(attrs))
	if id, _ := attrs[BlockIDAttr].(string); id != "" {
		parts = append(parts, TypedBlockIDAttribute(id))
	}
	typ, _ := typedBlock(blockType)
	for _, attribute := range typ.Attributes {
		if value, ok := attrs[attribute.Name].(string); ok {
			parts = append(parts, formatDirectiveAttribute(attribute.Name, value))
		}
	}
	if len(parts) != len(attrs) {
		for _, name := range slices.Sorted(maps.Keys(attrs)) {
			if name != BlockIDAttr && !typ.Attributes.Has(name) {
				if value, ok := attrs[name].(string); ok {
					parts = append(parts, formatDirectiveAttribute(name, value))
				}
			}
		}
	}
	return strings.Join(parts, " ")
}

func formatDirectiveAttribute(name, value string) string {
	return name + `="` + escapeDirectiveAttribute(value) + `"`
}

func (m *compiledManifest) encodeTypedAttribute(blockType, name string, definition BlockAttributeSchema, value any) (string, error) {
	switch definition.Kind {
	case BlockAttributeString, BlockAttributeEnum, BlockAttributeActor, BlockAttributeTimestamp, BlockAttributeAsk, BlockAttributeIssue:
		text, ok := value.(string)
		if !ok {
			return "", fmt.Errorf("%w: typed block %q attribute %q must be a string", ErrSchema, blockType, name)
		}
		return text, nil
	case BlockAttributeBool:
		flag, ok := value.(bool)
		if !ok {
			return "", fmt.Errorf("%w: typed block %q attribute %q must be a bool", ErrSchema, blockType, name)
		}
		return strconv.FormatBool(flag), nil
	case BlockAttributeMinutes:
		minutes, ok := heldMinutesValue(value)
		if !ok {
			return "", fmt.Errorf("%w: typed block %q attribute %q %s", ErrSchema, blockType, name, heldMinutesRule)
		}
		var buffer [17]byte
		encoded := strconv.AppendUint(buffer[:0], uint64(minutes), 10)
		if m.bridgesMinutes(Element{Kind: AttributeElement, Block: blockType, Name: name}) {
			encoded = append(encoded, 'm')
		}
		return string(encoded), nil
	case BlockAttributeStringList:
		items, ok := stringSlice(value)
		if !ok {
			return "", fmt.Errorf("%w: typed block %q attribute %q must be a string array", ErrSchema, blockType, name)
		}
		jsonValue, err := json.Marshal(items)
		if err != nil {
			return "", fmt.Errorf("%w: encode typed block %q attribute %q: %v", ErrSchema, blockType, name, err)
		}
		return string(jsonValue), nil
	case BlockAttributeBlockList:
		items, ok := stringSlice(value)
		if !ok {
			return "", fmt.Errorf("%w: typed block %q attribute %q must be an array of block references", ErrSchema, blockType, name)
		}
		return strings.Join(items, " "), nil
	default:
		return "", fmt.Errorf("%w: typed block %q attribute %q has unknown kind %q", ErrSchema, blockType, name, definition.Kind)
	}
}

func escapeDirectiveAttribute(value string) string {
	value = strings.ReplaceAll(value, "&", "&amp;")
	value = strings.ReplaceAll(value, "\"", "&#x22;")
	value = strings.ReplaceAll(value, "<", "&lt;")
	value = strings.ReplaceAll(value, ">", "&gt;")
	value = strings.ReplaceAll(value, "\n", "&#xA;")
	return strings.ReplaceAll(value, "\r", "&#xD;")
}

func stringSlice(value any) ([]string, bool) {
	switch items := value.(type) {
	case []string:
		return items, true
	case []any:
		out := make([]string, len(items))
		for index, item := range items {
			var ok bool
			out[index], ok = item.(string)
			if !ok {
				return nil, false
			}
		}
		return out, true
	default:
		return nil, false
	}
}

func cloneSchemaValue(value any) any {
	switch current := value.(type) {
	case []string:
		return append([]string(nil), current...)
	default:
		return current
	}
}
