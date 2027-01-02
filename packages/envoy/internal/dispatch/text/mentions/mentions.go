package mentions

import (
	"iter"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type Resolver interface {
	Issues(keys []string) (map[string]bool, error)
	Questions() (Questions, error)
	Items(prefixes []Prefix) (map[int]string, error)
}

type Prefix struct {
	Ref   text.Ref
	Block bool
}

// Code answers the ranges of a text that are code.
type Code func() ([]text.CodeRange, error)

// Mentions is MentionsByCode with the code that the server's Go reader finds.
func Mentions(body string, origins text.Origins, r Resolver) ([]text.Located, error) {
	return MentionsByCode(body, origins, r, nil)
}

// MentionsByCode is the references of body. It asks code only for a bare key or a `#id` that leads
// somewhere, and passes its error on. The InCode of an address is the Go reader's: an address is a
// reference in code too (text.Indexed).
func MentionsByCode(body string, origins text.Origins, r Resolver, code Code) ([]text.Located, error) {
	spans := text.ReferenceSpans(body)
	located, ranges := text.ExtractSpans(body, origins, spans, true)
	if r == nil {
		return located, nil
	}
	if err := resolvePrefixes(located, r); err != nil {
		return nil, err
	}

	candidates, keys, hasID := bareCandidates(body, spans)
	if len(candidates) == 0 {
		return located, nil
	}
	var issues map[string]bool
	if len(keys) > 0 {
		var err error
		if issues, err = r.Issues(keys); err != nil {
			return nil, err
		}
	}
	var questions Questions
	if hasID {
		var err error
		if questions, err = r.Questions(); err != nil {
			return nil, err
		}
	}

	resolved := make([]text.Located, 0, len(candidates))
	for _, item := range candidates {
		if item.key != "" {
			if issues[item.key] {
				resolved = append(resolved, text.Located{
					Ref:    text.Ref{Kind: "issue", IssueKey: item.key, ID: item.key},
					Offset: item.offset,
				})
			}
			continue
		}
		if ref, count := questions.named(item.id); count == 1 {
			resolved = append(resolved, text.Located{Ref: ref, Offset: item.offset})
		}
	}
	if len(resolved) == 0 {
		return located, nil
	}
	if code != nil {
		var err error
		if ranges, err = code(); err != nil {
			return nil, err
		}
	}
	for index := range resolved {
		resolved[index].InCode = text.InCode(ranges, resolved[index].Offset)
	}

	merged := make([]text.Located, 0, len(located)+len(resolved))
	for len(located) > 0 && len(resolved) > 0 {
		if located[0].Offset < resolved[0].Offset {
			merged, located = append(merged, located[0]), located[1:]
		} else {
			merged, resolved = append(merged, resolved[0]), resolved[1:]
		}
	}
	merged = append(merged, located...)
	return append(merged, resolved...), nil
}

// CitesQuestion is CitesQuestionByCode with the code that the server's Go reader finds.
func CitesQuestion(body string, origins text.Origins, questions Questions) bool {
	cites, _ := CitesQuestionByCode(body, origins, questions, nil)
	return cites
}

// CitesQuestionByCode says whether body writes a `#id`, outside code, that leads to one of questions, or
// would if that question had no other beside it: a short name that two of them begin with counts, though
// it leads to neither. It asks code only where body writes such a `#id`, and passes its error on.
func CitesQuestionByCode(body string, origins text.Origins, questions Questions, code Code) (bool, error) {
	if questions.Len() == 0 {
		return false, nil
	}
	spans := text.ReferenceSpans(body)
	candidates, _, hasID := bareCandidates(body, spans)
	if !hasID {
		return false, nil
	}
	cited := slices.DeleteFunc(candidates, func(item bareMention) bool {
		if item.key != "" {
			return true
		}
		_, count := questions.named(item.id)
		return count == 0
	})
	if len(cited) == 0 {
		return false, nil
	}
	if code == nil {
		code = func() ([]text.CodeRange, error) {
			_, ranges := text.ExtractSpans(body, origins, spans, true)
			return ranges, nil
		}
	}
	ranges, err := code()
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(cited, func(item bareMention) bool { return !text.InCode(ranges, item.offset) }), nil
}

type bareMention struct {
	offset int
	key    string
	id     string
}

// WritesBare says whether body writes a bare key or a `#id`, which decides whether a reader of its
// references can need its code.
func WritesBare(body string) bool {
	candidates, _, _ := bareCandidates(body, text.ReferenceSpans(body))
	return len(candidates) > 0
}

// BareIssueKeys is each key that Mentions asks its resolver about when it reads the bodies.
func BareIssueKeys(bodies []string) []string {
	var all []string
	for _, body := range bodies {
		_, keys, _ := bareCandidates(body, text.ReferenceSpans(body))
		all = append(all, keys...)
	}
	slices.Sort(all)
	return slices.Compact(all)
}

func bareCandidates(body string, spans [][]int) (candidates []bareMention, keys []string, hasID bool) {
	seen := map[string]struct{}{}
	scan := func(from, to int) {
		for i := from; i < to; i++ {
			c := body[i]
			if c != '#' && (c < 'A' || c > 'Z') || !mentionStart(body, i) {
				continue
			}
			if c == '#' {
				end := i + 1
				for end < len(body) && IsBlockIDByte(body[end]) {
					end++
				}
				if end > i+1 {
					candidates = append(candidates, bareMention{offset: i, id: body[i+1 : end]})
					hasID = true
				}
				i = end - 1
				continue
			}
			end, ok := keyAt(body, i)
			if !ok {
				continue
			}
			key := body[i:end]
			candidates = append(candidates, bareMention{offset: i, key: key})
			if _, found := seen[key]; !found {
				seen[key] = struct{}{}
				keys = append(keys, key)
			}
			i = end - 1
		}
	}
	from := 0
	for _, span := range spans {
		scan(from, span[0])
		from = span[1]
	}
	scan(from, len(body))
	return candidates, keys, hasID
}

func resolvePrefixes(located []text.Located, r Resolver) error {
	var prefixes []Prefix
	var at []int
	for index, item := range located {
		if IsIDPrefix(item.Block) {
			prefixes = append(prefixes, Prefix{Ref: item.Ref, Block: true})
			at = append(at, index)
		}
		if (isItemKind(item.Kind) || item.Kind == "block" && isItemKind(item.Item)) && IsIDPrefix(item.ID) {
			prefixes = append(prefixes, Prefix{Ref: item.Ref})
			at = append(at, index)
		}
	}
	if len(prefixes) == 0 {
		return nil
	}
	resolved, err := r.Items(prefixes)
	if err != nil {
		return err
	}
	for index, whole := range resolved {
		if index < 0 || index >= len(at) || whole == "" {
			continue
		}
		ref := located[at[index]].Ref
		if prefixes[index].Block {
			ref.Block = whole
		} else {
			ref.ID = whole
		}
		if text.InBound(ref) {
			located[at[index]].Ref = ref
		}
	}
	return nil
}

func isItemKind(kind string) bool {
	return kind == "ask" || kind == "comment" || kind == "message"
}

func IsIDPrefix(value string) bool {
	if len(value) < 8 || !isHexByte(value[0]) {
		return false
	}
	for index := 1; index < len(value); index++ {
		if c := value[index]; c != '-' && !isHexByte(c) {
			return false
		}
	}
	return !isUUID(value)
}

func isUUID(value string) bool {
	switch len(value) {
	case 32:
		return isHexRun(value)
	case 36:
		return value[8] == '-' && value[13] == '-' && value[18] == '-' && value[23] == '-' &&
			isHexRun(value[:8]) && isHexRun(value[9:13]) && isHexRun(value[14:18]) &&
			isHexRun(value[19:23]) && isHexRun(value[24:])
	}
	return false
}

func isHexRun(value string) bool {
	for index := range len(value) {
		if !isHexByte(value[index]) {
			return false
		}
	}
	return true
}

func isHexByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// Questions holds the questions of a document by their names, ready for any number of lookups: it sorts
// the names once, at the first lookup that needs their order. Make one for a whole pass over many texts, so
// that the sort is paid once and not for each text. The zero value holds no question.
type Questions struct {
	refs   map[string]text.Ref
	sorted func() []questionName
}

type questionName struct {
	folded string
	ref    text.Ref
}

// NewQuestions holds refs, what each name leads to. The caller leaves the map as it is from then on.
func NewQuestions(refs map[string]text.Ref) Questions {
	return Questions{refs: refs, sorted: sync.OnceValue(func() []questionName {
		names := make([]questionName, 0, len(refs))
		for name, ref := range refs {
			names = append(names, questionName{folded: strings.ToLower(name), ref: ref})
		}
		slices.SortFunc(names, func(a, b questionName) int { return strings.Compare(a.folded, b.folded) })
		return names
	})}
}

// QuestionsNamed holds names alone, for CitesQuestion, which asks no name where it leads.
func QuestionsNamed(names iter.Seq[string]) Questions {
	refs := map[string]text.Ref{}
	for name := range names {
		refs[name] = text.Ref{}
	}
	return NewQuestions(refs)
}

// Len is the number of questions that q holds.
func (q Questions) Len() int { return len(q.refs) }

func (q Questions) named(id string) (text.Ref, int) {
	values := []string{id}
	if shortened := strings.TrimRight(id, "_-"); shortened != id && shortened != "" {
		values = append(values, shortened)
	}
	for _, value := range values {
		if ref, ok := q.refs[value]; ok {
			return ref, 1
		}
	}
	for _, value := range values {
		if ref, count := q.beginning(value); count > 0 {
			return ref, count
		}
	}
	return text.Ref{}, 0
}

func (q Questions) beginning(value string) (text.Ref, int) {
	if q.Len() == 0 || !IsIDPrefix(value) {
		return text.Ref{}, 0
	}
	value = strings.ToLower(value)
	names := q.sorted()
	first, _ := slices.BinarySearchFunc(names, value, func(name questionName, value string) int {
		return strings.Compare(name.folded, value)
	})
	count := 0
	for count < 2 && first+count < len(names) && strings.HasPrefix(names[first+count].folded, value) {
		count++
	}
	if count == 0 {
		return text.Ref{}, 0
	}
	return names[first].ref, count
}

func keyAt(body string, start int) (end int, ok bool) {
	length := text.IssueKeyPrefix(body[start:])
	if length == 0 {
		return 0, false
	}
	end = start + length
	return end, keyEnds(body, end)
}

func keyEnds(body string, end int) bool {
	if end == len(body) {
		return true
	}
	next, size := utf8.DecodeRuneInString(body[end:])
	switch next {
	case '-', '/', '#', '@':
		return false
	case '.', ',', ':', ';', '_', '*', '~':
		after, _ := utf8.DecodeRuneInString(body[end+size:])
		return end+size == len(body) || !isLetterOrDigit(after)
	}
	return !isLetterOrDigit(next)
}

func mentionStart(body string, offset int) bool {
	if offset == 0 || offset == len(text.ByteOrderMark) && strings.HasPrefix(body, text.ByteOrderMark) {
		return true
	}
	before, _ := utf8.DecodeLastRuneInString(body[:offset])
	switch before {
	case '(', '[', '"', '\'', '*', '_', '>', '`', '~', '|':
		return true
	case ';':
		return endsWithWhitespaceReference(body[:offset])
	}
	return isReferenceSpace(before)
}

func endsWithWhitespaceReference(prefix string) bool {
	window := prefix[max(0, len(prefix)-11) : len(prefix)-1]
	amp := strings.LastIndex(window, "&#")
	if amp < 0 {
		return false
	}
	digits, base, limit := window[amp+2:], 10, 7
	if len(digits) > 0 && (digits[0] == 'x' || digits[0] == 'X') {
		digits, base, limit = digits[1:], 16, 6
	}
	if digits == "" || len(digits) > limit {
		return false
	}
	value, err := strconv.ParseUint(digits, base, 32)
	if err != nil || value > unicode.MaxRune {
		return false
	}
	return isReferenceSpace(rune(value))
}

func isReferenceSpace(r rune) bool {
	return r == '\t' || r == '\n' || r == '\f' || r == '\r' || unicode.Is(unicode.Z, r)
}

func isLetterOrDigit(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func IsBlockIDByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || text.IsDigitByte(c) || c == '_' || c == '-'
}
