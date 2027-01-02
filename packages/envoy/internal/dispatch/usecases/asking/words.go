package asking

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const questionRefPrefix = "\n\nRef: "

var questionPictureLine = regexp.MustCompile(`^!\[(?:\\[\\\[\]\x60]|[^\\\[\]\x60\r\n])*\]\((dispatch://[^[:space:]()]+/artifact/[^[:space:]()]+@v[1-9][0-9]*)\)$`)

// RenderQuestion is the question that Dispatch stores for wording and its attachments: the wording
// as written, then a footer for a reference that the wording does not cite, then a paragraph of the
// attached pictures that it does not show. Where the wording ends inside a fenced code block, what
// Dispatch adds first closes the block, so the footer and the pictures are not code. The record it
// returns says where it rendered each.
func RenderQuestion(wording, ref string, pictures []string) (string, *model.AskAttachments) {
	attached := &model.AskAttachments{Ref: ref, Pictures: slices.Clone(pictures)}
	if attached.Pictures == nil {
		attached.Pictures = []string{}
	}
	question := wording
	if ref != "" && !citesRef(question, ref) {
		attached.FooterAt = new(len(question))
		question += footerAfter(question, ref)
	}
	shown := shownPictures(question)
	var missing []string
	for _, line := range pictures {
		if !shown[pictureAddress(line)] {
			missing = append(missing, line)
		}
	}
	if len(missing) > 0 {
		attached.PicturesAt = new(len(question))
		question += picturesAfter(question, strings.Join(missing, "\n"))
	}
	return question, attached
}

// footerAfter is what Dispatch adds after question for a reference footer.
func footerAfter(question, ref string) string {
	return fenceCloser(question) + questionRefPrefix + ref
}

// picturesAfter is what Dispatch adds after question for a paragraph of pictures.
func picturesAfter(question, paragraph string) string {
	if question == "" {
		return paragraph
	}
	return fenceCloser(question) + "\n\n" + paragraph
}

// fenceCloser is the closing fence of the fenced code block that question ends inside, on a line
// of its own, or "" where a paragraph after question is not code.
func fenceCloser(question string) string {
	probe := question + "\n\nx"
	at := len(probe) - 1
	for _, span := range text.CodeRanges(probe) {
		if !span.Block || span.Start > at || span.End <= at {
			continue
		}
		opener, _, _ := strings.Cut(probe[span.Start:], "\n")
		opener = strings.TrimLeft(opener, " ")
		if opener == "" || opener[0] != '`' && opener[0] != '~' {
			return ""
		}
		fence := opener[:len(opener)-len(strings.TrimLeft(opener, opener[:1]))]
		if len(fence) < 3 {
			return ""
		}
		if strings.HasSuffix(question, "\n") {
			return fence
		}
		return "\n" + fence
	}
	return ""
}

func citesRef(question, ref string) bool {
	for _, span := range text.DispatchSpans(question) {
		if question[span[0]:span[1]] == ref {
			return true
		}
	}
	return false
}

// wordingOf is question without what Dispatch added to it as attached records: first the
// paragraph of pictures, then the reference footer, each only where question still ends with
// exactly what Dispatch added there. Text that no longer ends so is the author's, and stays.
func wordingOf(question string, attached *model.AskAttachments) string {
	if attached == nil {
		return question
	}
	if at := attached.PicturesAt; at != nil && *at >= 0 && *at <= len(question) {
		body := question[:*at]
		paragraph, added := strings.CutPrefix(question[*at:], fenceCloser(body)+"\n\n")
		if !added && body == "" {
			paragraph, added = question, true
		}
		if added && paragraph != "" && picturesAttached(paragraph, attached.Pictures) {
			question = body
		}
	}
	if at := attached.FooterAt; at != nil && *at >= 0 && *at <= len(question) && question[*at:] == footerAfter(question[:*at], attached.Ref) {
		question = question[:*at]
	}
	return question
}

// picturesAttached says that each line of paragraph is a picture line that the ask has attached.
func picturesAttached(paragraph string, pictures []string) bool {
	for line := range strings.SplitSeq(paragraph, "\n") {
		if !slices.Contains(pictures, line) {
			return false
		}
	}
	return true
}

// legacyAttachments is what an ask that has no record of its attachments, one written before the
// record was, is taken to have attached: the paragraph of picture lines that ends its question, and
// a reference footer before it (legacyRefFooter).
func legacyAttachments(question string, ref *model.AskAttachments) *model.AskAttachments {
	attached := &model.AskAttachments{Pictures: []string{}}
	if ref != nil {
		attached.Ref, attached.FooterAt = ref.Ref, ref.FooterAt
	}
	if body, paragraph := splitQuestionPictures(question); paragraph != "" {
		attached.Pictures = strings.Split(paragraph, "\n")
		attached.PicturesAt = new(len(body))
	}
	return attached
}

// legacyRefFooter is the reference footer that ends question before its paragraph of pictures, as an
// older CLI wrote it, with its offset: a footer in code, or naming a party, is none.
func legacyRefFooter(question string) *model.AskAttachments {
	body, _ := splitQuestionPictures(question)
	at := strings.LastIndex(body, questionRefPrefix)
	if at < 0 {
		return nil
	}
	target := body[at+len(questionRefPrefix):]
	ref, valid := exactQuestionRef(target)
	if !valid || ref.IsParty() || text.InCode(text.CodeRanges(body), at+2) {
		return nil
	}
	return &model.AskAttachments{Ref: target, FooterAt: &at}
}

func exactQuestionRef(target string) (text.Ref, bool) {
	if !strings.HasPrefix(target, "dispatch://") || text.ReferenceAt(target, 0) != target {
		return text.Ref{}, false
	}
	return text.LocateSpan(target, text.Origins{}, true)
}

func pictureAddress(line string) string {
	match := questionPictureLine.FindStringSubmatch(line)
	if match == nil {
		return ""
	}
	target := match[1]
	ref, valid := exactQuestionRef(target)
	version, pinned := text.DocumentReferenceVersion(target)
	if !valid || ref.Kind != "artifact" || !pinned || version == 0 {
		return ""
	}
	return target
}

func splitQuestionPictures(question string) (body, pictures string) {
	before, after := "", question
	if at := strings.LastIndex(question, "\n\n"); at >= 0 {
		before, after = question[:at], question[at+2:]
	}
	if !strings.HasPrefix(after, "![") {
		return question, ""
	}
	for line := range strings.SplitSeq(after, "\n") {
		if pictureAddress(line) == "" {
			return question, ""
		}
	}
	if text.InCode(text.CodeRanges(question), len(question)-len(after)) {
		return question, ""
	}
	return before, after
}

// shownPictures is the set of image addresses that question shows, wherever in it.
func shownPictures(question string) map[string]bool {
	shown := make(map[string]bool)
	if strings.Contains(question, "![") {
		pmdoc.Walk(pmdoc.ReadForDisplay(question, pmdoc.DisplayLatest), func(node *pmdoc.Node) bool {
			if image, ok := node.Attrs.Core.(pmdoc.ImageAttrs); ok {
				shown[image.Src.Value()] = true
			}
			return true
		})
	}
	return shown
}

// MaxQuestionUnits is the length of a new ask's question, in UTF-16 code units.
const MaxQuestionUnits = 1000

// RefuseEmptyQuestion refuses a question without words.
func RefuseEmptyQuestion(question string) error {
	if strings.TrimSpace(question) == "" {
		return apicode.Refuse(apicode.InvalidAsk, "ask question is required")
	}
	return nil
}

// RefuseOverlong refuses the words of a new ask that are longer than MaxQuestionUnits. field names
// them.
func RefuseOverlong(words, field string) error {
	if len(words) <= MaxQuestionUnits {
		return nil
	}
	if units := text.Units16(words); units > MaxQuestionUnits {
		err := apiform.CapExceeded(field, units, MaxQuestionUnits)
		err.Message += fmt.Sprintf(". Shorten the %s to 1,000 characters or fewer (UTF-16 code units). Put supporting facts in the issue or in a document it links to.", field)
		return err
	}
	return nil
}

// RefuseLongWording refuses a question and options that together are longer than an event may hold.
func RefuseLongWording(question string, options []model.AskOption) error {
	if units := asks.WordingUnits(question, options); units > contracts.DispatchEventBodyMax {
		return apiform.CapExceeded("question and options", units, contracts.DispatchEventBodyMax)
	}
	return nil
}
