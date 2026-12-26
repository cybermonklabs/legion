package reviewer

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/prompttags"
	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	// aroundLimit is how much of a document the call reads on each side of the place the text
	// stands at, and from the start of a document the text does not stand in.
	aroundLimit = 8000
	// decisionsLimit is how much of the issue's decisions document the call reads, from its
	// start.
	decisionsLimit = 12000
	// entryLimit is how much of one text of a thread the call reads, and writerEntryLimit of
	// one text of the writer's.
	entryLimit       = 4000
	writerEntryLimit = 2000
)

type extra struct {
	// readerWords shows the reader's words but the function words (readerStopWord): the
	// reader_words rule set is on.
	readerWords bool
	// question is the side question Dispatch put to the writer session, and answer its answer;
	// shown where answer is not empty.
	question, answer string
	// words are the words a person asked to define.
	words []string
	// instructions are the reader's own instructions for a rewrite; shown where not empty.
	instructions string
}

func (r Record) input(x extra) (message string, cut int) {
	var b strings.Builder
	b.WriteString(textPart(r.Text))
	if len(r.Thread) > 0 {
		b.WriteString("\n<thread>\n")
		for _, entry := range r.Thread {
			b.WriteString(entryPart(entry, entryLimit))
		}
		b.WriteString("</thread>\n")
	}
	if r.IssueKey != "" {
		fmt.Fprintf(&b, "\n<issue key=%s>\n%s\n</issue>\n", strconv.Quote(embedded(r.IssueKey)), embedded(r.IssueTitle))
	}
	if r.Project != "" {
		fmt.Fprintf(&b, "\n<project>\n%s\n</project>\n", embedded(r.Project))
	}
	if d := r.Document; d != nil && !(d.Holds && r.Text.Kind == KindDocument) {
		place := "primary document of the issue"
		if d.Holds {
			place = "document the text stands in"
		}
		fmt.Fprintf(&b, "\n<document name=%s role=%s>\n%s\n</document>\n", strconv.Quote(embedded(d.Name)), strconv.Quote(place), embedded(d.around()))
	}
	if r.Decisions != "" {
		fmt.Fprintf(&b, "\n<decisions>\n%s\n</decisions>\n", embedded(head(r.Decisions, decisionsLimit)))
	}
	if len(r.WriterTexts) > 0 {
		b.WriteString("\n<writer_texts>\n")
		for _, entry := range r.WriterTexts {
			b.WriteString(entryPart(entry, writerEntryLimit))
		}
		b.WriteString("</writer_texts>\n")
	}
	cut = b.Len()
	if x.readerWords {
		b.WriteString("\n<reader_words>\n")
		shown := r.ShownReaderWords()
		for _, word := range shown {
			b.WriteString("- " + embedded(word) + "\n")
		}
		if len(shown) == 0 {
			b.WriteString("The reader asked about no word before this text.\n")
		}
		b.WriteString("</reader_words>\n")
	}
	if x.instructions != "" {
		fmt.Fprintf(&b, "\n<reader_instructions>\n%s\n</reader_instructions>\n", embedded(x.instructions))
	}
	if x.answer != "" {
		fmt.Fprintf(&b, "\n<question_to_writer>\n%s\n</question_to_writer>\n\n<writer_answer>\n%s\n</writer_answer>\n", embedded(x.question), embedded(x.answer))
	}
	if len(x.words) > 0 {
		b.WriteString("\n<words>\n")
		for _, word := range x.words {
			b.WriteString("- " + embedded(word) + "\n")
		}
		b.WriteString("</words>\n")
	}
	return b.String(), cut
}

var messageTags = prompttags.New(recordTags...)

func embedded(text string) string { return messageTags.Escape(text) }

func unembedded(text string) string { return messageTags.Unescape(text) }

func (t Text) unembedded() Text {
	t.Title, t.Body = unembedded(t.Title), unembedded(t.Body)
	if t.Options != nil {
		options := make([]model.AskOption, len(t.Options))
		for i, option := range t.Options {
			option.Label, option.Description = unembedded(option.Label), unembedded(option.Description)
			options[i] = option
		}
		t.Options = options
	}
	return t
}

func textPart(text Text) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<text kind=%s", strconv.Quote(string(text.Kind)))
	switch {
	case text.Kind.asks():
		choice := "single"
		if text.Multiple {
			choice = "multiple"
		}
		fmt.Fprintf(&b, " choice=%s>\n<question>\n%s\n</question>\n<options>\n", strconv.Quote(choice), embedded(text.Body))
		var options strings.Builder
		encoder := json.NewEncoder(&options)
		encoder.SetEscapeHTML(false)
		_ = encoder.Encode(OptionWords(text.Options)) // Encode ends the JSON with a newline.
		b.WriteString(embedded(options.String()))
		b.WriteString("</options>\n")
	case text.Kind == KindIssue:
		fmt.Fprintf(&b, ">\n<title>\n%s\n</title>\n<spec>\n%s\n</spec>\n", embedded(text.Title), embedded(text.Body))
	default:
		fmt.Fprintf(&b, ">\n%s\n", embedded(text.Body))
	}
	b.WriteString("</text>\n")
	return b.String()
}

func entryPart(entry Entry, limit int) string {
	return fmt.Sprintf("<entry kind=%s author=%s at=%s>\n%s\n</entry>\n",
		strconv.Quote(string(entry.Kind)), strconv.Quote(embedded(entry.Author)),
		strconv.Quote(entry.At.UTC().Format(time.RFC3339)), embedded(head(entry.Text, limit)))
}

func (d Document) around() string {
	at := -1
	if d.Holds {
		at = d.place()
	}
	if at < 0 {
		return head(d.Markdown, 2*aroundLimit)
	}
	return tail(d.Markdown[:at], aroundLimit) + head(d.Markdown[at:], aroundLimit)
}

func (d Document) place() int {
	if d.BlockID != "" {
		first := -1
		for _, opener := range pmdoc.WaitingOpeners(d.BlockID) {
			if at := strings.Index(d.Markdown, "::"+opener); at >= 0 && (first < 0 || at < first) {
				first = at
			}
		}
		if first >= 0 {
			return first
		}
	}
	if d.Quote != "" {
		return strings.Index(d.Markdown, d.Quote)
	}
	return -1
}

const cutMark = "[…]"

func head(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return dispatchtext.HeadRunes(s, limit) + "\n" + cutMark
}

func tail(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return cutMark + "\n" + string(runes[len(runes)-limit:])
}
