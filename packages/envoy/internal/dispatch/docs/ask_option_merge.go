package docs

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func editedOptionList(schema pmdoc.SchemaContext, list *pmdoc.Node, options []model.AskOption, budget *pmdoc.WriteBudget, lines lineWriter) (*pmdoc.Node, error) {
	merged := mergeAskOptions(schema, list, options, lines)
	if len(merged) == 0 {
		return nil, nil
	}
	texts := make([]string, 0, 2*len(options))
	for _, option := range options {
		texts = append(texts, option.Label, option.Description)
	}
	if err := budget.RefusePlainText(texts...); err != nil {
		return nil, err
	}
	if sent := callerSentItems(merged); len(sent.Children) > 0 {
		if _, refusal, err := parsedBlockBody(schema, []*pmdoc.Node{sent}, budget); err != nil {
			return nil, err
		} else if refusal != "" {
			return nil, &ErrAskBlockUnrepresentable{Field: "options", Reason: refusal}
		}
	}
	written := &pmdoc.Node{Type: "bullet_list", Children: make([]*pmdoc.Node, 0, len(merged))}
	if list != nil {
		written.Attrs = list.Attrs
	}
	for _, option := range merged {
		written.Children = append(written.Children, option.written)
	}
	rebuilt, refusal, err := parsedBlockBody(schema, []*pmdoc.Node{written}, pmdoc.NewWriteBudget())
	if err != nil {
		return nil, err
	}
	if refusal != "" {
		return nil, &ErrAskBlockUnrepresentable{Field: "options", Reason: refusal}
	}
	if len(rebuilt) != 1 || rebuilt[0].Type != "bullet_list" {
		return nil, &ErrAskBlockUnrepresentable{
			Field:  "options",
			Reason: "the options do not read back as one bullet list",
		}
	}
	return restoreOptionItems(rebuilt[0], list, merged)
}

func callerSentItems(merged []mergedOption) *pmdoc.Node {
	sent := &pmdoc.Node{Type: "bullet_list", Children: make([]*pmdoc.Node, 0, len(merged))}
	for _, option := range merged {
		switch {
		case option.held == nil:
			sent.Children = append(sent.Children, option.written)
		case !option.whole:
			sent.Children = append(sent.Children, withChildren(option.written, []*pmdoc.Node{option.line}))
		}
	}
	return sent
}

type mergedOption struct {
	written *pmdoc.Node
	held    *pmdoc.Node
	whole   bool
	line    *pmdoc.Node
}

func mergeAskOptions(schema pmdoc.SchemaContext, list *pmdoc.Node, options []model.AskOption, lines lineWriter) []mergedOption {
	var items []*pmdoc.Node
	if list != nil {
		items = list.Children
	}
	held, stored := heldAskOptions(items), heldOptionLines(schema, items)
	merged := make([]mergedOption, 0, len(options))
	for sent, match := range pairedAskOptions(held, stored, options) {
		option := options[sent]
		if match < 0 {
			merged = append(merged, mergedOption{written: optionItem(option, lines)})
			continue
		}
		item := items[match]
		if held[match].Description == option.Description || stored[match] == optionLine(option) {
			merged = append(merged, mergedOption{written: item, held: item, whole: true})
			continue
		}
		line := optionParagraph(option, lines)
		merged = append(merged, mergedOption{
			written: withChildren(item, append([]*pmdoc.Node{line}, itemContent(item)...)),
			held:    item,
			line:    line,
		})
	}
	return merged
}

func pairedAskOptions(held []model.AskOption, lines []string, options []model.AskOption) []int {
	pairs := make([]int, len(options))
	for index := range pairs {
		pairs[index] = -1
	}
	taken := make([]bool, len(held))
	for _, whole := range []bool{true, false} {
		for sent, option := range options {
			if pairs[sent] >= 0 {
				continue
			}
			for index, item := range held {
				same := item == option || lines[index] != "" && lines[index] == optionLine(option)
				if taken[index] || whole && !same || !whole && item.Label != option.Label {
					continue
				}
				pairs[sent], taken[index] = index, true
				break
			}
		}
	}
	return pairs
}

func heldAskOptions(items []*pmdoc.Node) []model.AskOption {
	held := make([]model.AskOption, len(items))
	for index, item := range items {
		held[index] = optionOfItem(item)
	}
	return held
}

func heldOptionLines(schema pmdoc.SchemaContext, items []*pmdoc.Node) []string {
	lines := make([]string, len(items))
	for index, item := range items {
		if len(item.Children) == 0 || item.Children[0].Type != "paragraph" {
			continue
		}
		if markdown, err := renderBlock(schema, item.Children[0]); err == nil {
			lines[index] = strings.TrimSpace(markdown)
		}
	}
	return lines
}

func refuseLostOptionWords(current askBlock, edit AskBlockEdit) error {
	edit = withoutUnchanged(current, edit)
	if edit.Options == nil {
		return nil
	}
	list := optionListOf(askBlockLists(current.node))
	if list == nil {
		return nil
	}
	merged := mergeAskOptions(current.schema, list, normalizeAskOptions(*edit.Options), edit.lines())
	paired := make(map[*pmdoc.Node]struct{}, len(merged))
	for _, option := range merged {
		if option.held == nil {
			continue
		}
		paired[option.held] = struct{}{}
		if option.whole || len(option.held.Children) == 0 {
			continue
		}
		if line := option.held.Children[0]; !writesNothingButItsText(current.schema, line) {
			return refuseRewrittenOptionLine(current.schema, line, optionOfItem(option.held))
		}
	}
	for _, item := range list.Children {
		if _, held := paired[item]; held || holdsOnlyItsOptionLine(current.schema, item) {
			continue
		}
		return refuseDroppedOptionItem(current.schema, list, item, optionOfItem(item))
	}
	return nil
}

func restoreOptionItems(parsed, list *pmdoc.Node, merged []mergedOption) (*pmdoc.Node, error) {
	if len(parsed.Children) != len(merged) {
		return nil, &ErrAskBlockUnrepresentable{
			Field:  "options",
			Reason: fmt.Sprintf("the options read back as %d items, not the %d sent", len(parsed.Children), len(merged)),
		}
	}
	for index, option := range merged {
		switch {
		case option.held == nil:
		case option.whole:
			parsed.Children[index] = option.held
		default:
			line := parsed.Children[index].Children
			if len(line) == 0 || line[0].Type != "paragraph" {
				return nil, &ErrAskBlockUnrepresentable{
					Field:  "options",
					Reason: fmt.Sprintf("option %d does not read back as a plain line", index+1),
				}
			}
			parsed.Children[index] = withChildren(option.held, append([]*pmdoc.Node{line[0]}, itemContent(option.held)...))
		}
	}
	if list != nil {
		if id := list.ID(); id != "" {
			parsed.Attrs.BlockID = pmdoc.Some(id)
		}
	}
	return parsed, nil
}

func refuseDroppedOptionItem(schema pmdoc.SchemaContext, list, item *pmdoc.Node, option model.AskOption) error {
	markdown, err := renderBlock(schema, &pmdoc.Node{Type: "bullet_list", Attrs: list.Attrs, Children: []*pmdoc.Node{item}})
	if err != nil {
		return fmt.Errorf("render the list item of a dropped option: %w", err)
	}
	return &ErrAskBlockUnrepresentable{
		Field: "options",
		Reason: fmt.Sprintf("the edit drops the option %s, whose list item holds more than its plain line, "+
			"and the ask-edit route does not delete what a person wrote under an option; its item reads %s; "+
			"send that option back with this edit, or remove what the item holds with a document edit first "+
			"(dispatch doc-edit, deleting a block by its id)",
			strconv.Quote(option.Label), strconv.Quote(strings.TrimSpace(markdown))),
	}
}

func optionOfItem(item *pmdoc.Node) model.AskOption {
	if len(item.Children) == 0 {
		return model.AskOption{}
	}
	label, description, found := strings.Cut(strings.TrimSpace(pmdoc.LineFeeds(pmdoc.TextContent(item.Children[0]))), ": ")
	if !found {
		description = ""
	}
	return model.AskOption{Label: strings.TrimSpace(label), Description: strings.TrimSpace(description)}
}

func itemContent(item *pmdoc.Node) []*pmdoc.Node {
	if len(item.Children) == 0 {
		return nil
	}
	return item.Children[1:]
}

func holdsOnlyItsOptionLine(schema pmdoc.SchemaContext, item *pmdoc.Node) bool {
	if len(item.Children) != 1 || item.Children[0].Type != "paragraph" {
		return false
	}
	attrs := item.Attrs.WithoutTaskChecked()
	return rendersTheSame(schema, itemInAListOfItsOwn(item), itemInAListOfItsOwn(&pmdoc.Node{
		Type:     "list_item",
		Attrs:    attrs,
		Children: []*pmdoc.Node{{Type: "paragraph", Children: textAndBreaksOf(item.Children[0])}},
	}))
}

func itemInAListOfItsOwn(item *pmdoc.Node) *pmdoc.Node {
	return &pmdoc.Node{Type: "bullet_list", Children: []*pmdoc.Node{item}}
}

func rendersTheSame(schema pmdoc.SchemaContext, left, right *pmdoc.Node) bool {
	leftMarkdown, err := renderBlock(schema, left)
	if err != nil {
		return false
	}
	rightMarkdown, err := renderBlock(schema, right)
	if err != nil {
		return false
	}
	return leftMarkdown == rightMarkdown
}

func refuseRewrittenOptionLine(schema pmdoc.SchemaContext, line *pmdoc.Node, option model.AskOption) error {
	markdown, err := renderBlock(schema, line)
	if err != nil {
		return fmt.Errorf("render the line of a rewritten option: %w", err)
	}
	return &ErrAskBlockUnrepresentable{
		Field: "options",
		Reason: fmt.Sprintf("the edit rewrites the line of the option %s, which holds more than its plain "+
			"text, and the ask-edit route does not delete the markup a person wrote in a line; its line reads "+
			"%s; send that option back unchanged with this edit, or rewrite the line with a document edit "+
			"(dispatch doc-edit, replacing quoted text with replace)",
			strconv.Quote(option.Label), strconv.Quote(strings.TrimSpace(markdown))),
	}
}

func optionLine(option model.AskOption) string {
	if option.Description == "" {
		return option.Label
	}
	return option.Label + ": " + option.Description
}

func optionParagraph(option model.AskOption, lines lineWriter) *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: lines(optionLine(option))}
}

func optionItem(option model.AskOption, lines lineWriter) *pmdoc.Node {
	return &pmdoc.Node{Type: "list_item", Children: []*pmdoc.Node{optionParagraph(option, lines)}}
}
