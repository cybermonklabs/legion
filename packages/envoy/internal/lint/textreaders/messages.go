package textreaders

import (
	_ "embed"
	"fmt"
	"regexp"
	"strings"
)

// messagesTxt is the census of the server's messages as this file's directory holds it.
//
//go:embed messages.txt
var messagesTxt string

// Messages are the server's messages of messages.txt, each a message or the start of a family, with
// its writers.
var Messages = parseMessages(messagesTxt)

// Message is one line of messages.txt.
type Message struct {
	// Text is the message, or the start a family of messages shares.
	Text string
	// Writers are the files or directories, within packages/envoy, that write it.
	Writers []string
}

// parseMessages reads messages.txt's form: a line "<message>\t<writer> <writer>..." for each
// message, a line that starts with # a comment. A line it cannot read stops the tool.
func parseMessages(text string) []Message {
	var messages []Message
	for number, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		message, writers, ok := strings.Cut(line, "\t")
		if !ok || strings.TrimSpace(message) != message || message == "" || len(strings.Fields(writers)) == 0 {
			panic(fmt.Sprintf("textreaders: messages.txt line %d is no message, a tab and its writers: %q", number+1, line))
		}
		messages = append(messages, Message{Text: message, Writers: strings.Fields(writers)})
	}
	return messages
}

// alternation is the regular expression of any of messages' texts.
func alternation(messages []Message) string {
	quoted := make([]string, 0, len(messages))
	for _, message := range messages {
		quoted = append(quoted, regexp.QuoteMeta(message.Text))
	}
	return strings.Join(quoted, "|")
}
