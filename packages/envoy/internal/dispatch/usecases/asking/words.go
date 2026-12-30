package asking

import (
	"fmt"
	"regexp"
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

// QuestionWithRef attaches a reference and marks where it added a footer, if the question did not cite it.
func QuestionWithRef(question, target string) (string, *model.AskQuestionRef) {
	if target == "" {
		return question, nil
	}
	ref := &model.AskQuestionRef{Target: target}
	for _, span := range text.DispatchSpans(question) {
		if question[span[0]:span[1]] == target {
			return question, ref
		}
	}
	ref.FooterAt = new(len(question))
	return question + questionRefPrefix + target, ref
}

func questionWithoutRef(question string, ref *model.AskQuestionRef) string {
	if ref == nil || ref.FooterAt == nil {
		return question
	}
	at := *ref.FooterAt
	if at < 0 || at >= len(question) {
		return question
	}
	rest, found := strings.CutPrefix(question[at:], questionRefPrefix+ref.Target)
	if !found || (rest != "" && !strings.HasPrefix(rest, "\n\n![")) {
		return question
	}
	return question[:at] + rest
}

func legacyRefFooter(question string) *model.AskQuestionRef {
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
	return &model.AskQuestionRef{Target: target, FooterAt: &at}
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

func withQuestionPictures(question, pictures string) string {
	if question == "" {
		return pictures
	}
	if pictures == "" {
		return question
	}
	return question + "\n\n" + pictures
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

// withPictures ends question with a paragraph of the picture lines, in order, but for a line whose
// picture question already shows, which it does not show twice. question is kept as written.
func withPictures(question string, lines []string) string {
	shown := shownPictures(question)
	var missing []string
	for _, line := range lines {
		if !shown[pictureAddress(line)] {
			missing = append(missing, line)
		}
	}
	return withQuestionPictures(question, strings.Join(missing, "\n"))
}

func keepQuestionPictures(question, pictures string) string {
	if pictures == "" {
		return question
	}
	shown := shownPictures(question)
	var missing []string
	for line := range strings.SplitSeq(pictures, "\n") {
		if !shown[pictureAddress(line)] {
			missing = append(missing, line)
		}
	}
	if len(missing) == 0 {
		return question
	}
	body, supplied := splitQuestionPictures(question)
	if supplied != "" {
		missing = append([]string{supplied}, missing...)
	}
	return withQuestionPictures(body, strings.Join(missing, "\n"))
}

func questionWithRefBeforePictures(question, target string) (string, *model.AskQuestionRef) {
	rendered, ref := QuestionWithRef(question, target)
	if ref == nil || ref.FooterAt == nil {
		return rendered, ref
	}
	body, pictures := splitQuestionPictures(question)
	if pictures == "" {
		return rendered, ref
	}
	*ref.FooterAt = len(body)
	return withQuestionPictures(body+questionRefPrefix+target, pictures), ref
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
