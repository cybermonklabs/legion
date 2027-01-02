package docs

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func (e editedAsk) sentOptions(held *pmdoc.Node) (items, list *sentBody) {
	if len(e.merged) == 0 {
		return nil, nil
	}
	if sent := callerSentItems(e.merged); len(sent.Children) > 0 {
		items = &sentBody{field: "options", blocks: []*pmdoc.Node{sent}}
	}
	written := &pmdoc.Node{Type: "bullet_list", Children: make([]*pmdoc.Node, 0, len(e.merged))}
	if held != nil {
		written.Attrs = held.Attrs
	}
	for _, option := range e.merged {
		written.Children = append(written.Children, option.written)
	}
	return items, &sentBody{field: "options", blocks: []*pmdoc.Node{written}}
}

func optionTexts(options []model.AskOption) []string {
	texts := make([]string, 0, 2*len(options))
	for _, option := range options {
		texts = append(texts, option.Label, option.Description)
	}
	return texts
}

func (e editedAsk) editedOptionList(held *pmdoc.Node, spent int, items, list *sentBody) (*pmdoc.Node, error) {
	if len(e.merged) == 0 {
		return nil, nil
	}
	if err := pmdoc.RefusePlainText(spent, optionTexts(e.options)...); err != nil {
		return nil, err
	}
	if items != nil {
		if _, err := items.read(); err != nil {
			return nil, err
		}
	}
	rebuilt, err := list.read()
	if err != nil {
		return nil, err
	}
	if len(rebuilt) != 1 || rebuilt[0].Type != "bullet_list" {
		return nil, &ErrAskBlockUnrepresentable{
			Field:  "options",
			Reason: "the options do not read back as one bullet list",
		}
	}
	return restoreOptionItems(rebuilt[0], held, e.merged)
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

func mergeAskOptions(items []*pmdoc.Node, stored []string, options []model.AskOption, lines lineWriter) []mergedOption {
	held := heldAskOptions(items)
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

func heldOptionLines(ctx context.Context, codec doctext.Codec, items []*pmdoc.Node) ([]string, error) {
	lines := make([]string, len(items))
	var at []int
	var paragraphs [][]*pmdoc.Node
	for index, item := range items {
		if len(item.Children) > 0 && item.Children[0].Type == "paragraph" {
			at, paragraphs = append(at, index), append(paragraphs, item.Children[:1])
		}
	}
	written, err := writeEach(ctx, codec, paragraphs...)
	if err != nil {
		return nil, err
	}
	for index, line := range written {
		if line.refused == nil {
			lines[at[index]] = strings.TrimSpace(line.markdown)
		}
	}
	return lines, nil
}

func (e editedAsk) refuseLostOptionWords(ctx context.Context) error {
	list := optionListOf(askBlockLists(e.node))
	if e.options == nil || list == nil {
		return nil
	}
	paired := make(map[*pmdoc.Node]struct{}, len(e.merged))
	var rewritten, lines, dropped []*pmdoc.Node
	for _, option := range e.merged {
		if option.held == nil {
			continue
		}
		paired[option.held] = struct{}{}
		if !option.whole && len(option.held.Children) > 0 {
			rewritten, lines = append(rewritten, option.held), append(lines, option.held.Children[0])
		}
	}
	plain, err := writeNothingButTheirText(ctx, e.codec, lines)
	if err != nil {
		return err
	}
	if index := slices.Index(plain, false); index >= 0 {
		return refuseRewrittenOptionLine(ctx, e.codec, lines[index], optionOfItem(rewritten[index]))
	}
	for _, item := range list.Children {
		if _, held := paired[item]; !held {
			dropped = append(dropped, item)
		}
	}
	lost, err := firstHoldingMoreThanItsLine(ctx, e.codec, dropped)
	if err != nil || lost == nil {
		return err
	}
	return refuseDroppedOptionItem(ctx, e.codec, list, lost, optionOfItem(lost))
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

func refuseDroppedOptionItem(ctx context.Context, codec doctext.Codec, list, item *pmdoc.Node, option model.AskOption) error {
	markdown, err := blockMarkdown(ctx, codec, &pmdoc.Node{Type: "bullet_list", Attrs: list.Attrs, Children: []*pmdoc.Node{item}})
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
	label, description, found := strings.Cut(strings.TrimSpace(lineending.ToLF(pmdoc.TextContent(item.Children[0]))), ": ")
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

func firstHoldingMoreThanItsLine(ctx context.Context, codec doctext.Codec, items []*pmdoc.Node) (*pmdoc.Node, error) {
	var single, asWritten, asLines []*pmdoc.Node
	for _, item := range items {
		if len(item.Children) != 1 || item.Children[0].Type != "paragraph" {
			break
		}
		single, asWritten = append(single, item), append(asWritten, itemInAListOfItsOwn(item))
		asLines = append(asLines, itemInAListOfItsOwn(&pmdoc.Node{
			Type:     "list_item",
			Attrs:    item.Attrs.WithoutTaskChecked(),
			Children: []*pmdoc.Node{{Type: "paragraph", Children: textAndBreaksOf(item.Children[0])}},
		}))
	}
	plain, err := writtenAlike(ctx, codec, asWritten, asLines)
	if err != nil {
		return nil, err
	}
	if index := slices.Index(plain, false); index >= 0 {
		return single[index], nil
	}
	if len(single) < len(items) {
		return items[len(single)], nil
	}
	return nil, nil
}

func itemInAListOfItsOwn(item *pmdoc.Node) *pmdoc.Node {
	return &pmdoc.Node{Type: "bullet_list", Children: []*pmdoc.Node{item}}
}

func refuseRewrittenOptionLine(ctx context.Context, codec doctext.Codec, line *pmdoc.Node, option model.AskOption) error {
	markdown, err := blockMarkdown(ctx, codec, line)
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
