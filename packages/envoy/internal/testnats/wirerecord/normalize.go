//go:build unix

package wirerecord

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Position is what Normalize writes for a sequence or a count the server reports (positionFields,
// positionHeaders): how far a stream or a consumer stood when it answered, which writes the program
// makes on a timer move however fixed its input is. A snapshot, not a capture, compares positions
// (CompareSnapshots).
const Position = "<position>"

// positionFields are the JSON fields whose number Normalize writes as Position: the sequences and
// counts of JetStream's answers (a publish acknowledgement's seq, a stream's or a consumer's state,
// a stored message's seq, an account's usage and its API counts).
var positionFields = []string{
	"seq", "stream_seq", "consumer_seq", "first_seq", "last_seq", "messages", "bytes",
	"num_pending", "num_ack_pending", "num_redelivered", "num_waiting", "num_deleted",
	"num_subjects", "consumer_count", "memory", "storage", "streams", "consumers", "total", "errors",
}

// positionHeaders are the headers whose value Normalize writes as Position: a stored message's
// sequence and the sequences JetStream and Envoy name beside it, and a publish's expected last
// sequence, which the stream's sequence at the publish decides.
var positionHeaders = []string{
	"Nats-Sequence", "Nats-Last-Sequence", "Nats-Num-Pending", "Nats-Last-Consumer", "Nats-Last-Stream",
	"Nats-Pending-Messages", "Nats-Pending-Bytes", "Nats-Expected-Last-Sequence",
	"Nats-Expected-Last-Subject-Sequence", "Envoy-Stream-Seq",
}

var (
	positionPattern = regexp.MustCompile(`"(` + strings.Join(positionFields, "|") + `)"(\s*):(\s*)\d+`)
	timePattern     = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)
	inboxPattern    = regexp.MustCompile(`_INBOX\.[0-9A-Za-z]+(?:\.[0-9A-Za-z*>]+)*`)
	encodedPattern  = regexp.MustCompile(`"(data|hdrs)"(\s*):(\s*)"([A-Za-z0-9+/]*={0,2})"`)
	numberedPattern = regexp.MustCompile(`<([a-z]+)#\d+>`)
)

// Normalize is capture with each header block's lines in a fixed order and every run-local token
// in a placeholder, so two runs of one program on one input write the same operations.
//
// A header block keeps its NATS/1.0 line first; its other lines are ordered by name, the values of
// one name in the order they came, since nats.go writes a header map's names in Go's map order.
//
// A run-local token takes the placeholder <kind#n>, numbered by its first appearance in the
// capture (its programs by name, each program's operations in order), so one token keeps one
// placeholder everywhere it appears: inbox, the token after _INBOX. of a subject, and reply, each
// token after it; nuid, any other token of 22 letters and digits that holds an upper-case letter,
// a lower-case letter and a digit (nats.go's nuid); id, 32 lower-case hex digits (internal/id's
// id.New); commit, 40 lower-case hex digits (a build's commit); consumer, a consumer name the
// server made (a consumer's info whose config names no durable); time, an RFC 3339 time or a Unix
// time in nanoseconds or milliseconds of this decade; server, a server's 56-character id; and
// nonce, a CONNECT's nonce or signature. A token is a whole run of letters and digits, so one
// inside a longer run is none. A $JS.ACK reply's stream and consumer sequences and pending count
// are positions and its time a time; what follows $JS.FC. and a stream is <flow>. A stored
// message's base64 data and headers (data, hdrs) are decoded first, so the tokens in them are read.
// Sequences and counts the server reports are written Position.
func Normalize(capture Capture) Capture {
	n := &normalizer{placeholders: map[string]string{}, numbers: map[string]int{}, consumers: map[string]bool{}}
	names := programNames(capture.Programs)
	for _, name := range names {
		for _, operation := range capture.Programs[name] {
			n.learnConsumer(operation)
		}
	}
	programs := make(map[string][]Operation, len(capture.Programs))
	for _, name := range names {
		operations := make([]Operation, len(capture.Programs[name]))
		for i, operation := range capture.Programs[name] {
			operations[i] = n.operation(operation)
		}
		programs[name] = operations
	}
	return Capture{Programs: programs}
}

// normalizer is one Normalize: the placeholder of each token it has met, and the last number it
// gave each kind.
type normalizer struct {
	placeholders map[string]string
	numbers      map[string]int
	// consumers are the consumer names the server made, which are run-local tokens of kind consumer.
	consumers map[string]bool
}

// placeholder is token's placeholder, of kind where token has none yet.
func (n *normalizer) placeholder(kind, token string) string {
	if placeholder, ok := n.placeholders[token]; ok {
		return placeholder
	}
	n.numbers[kind]++
	placeholder := fmt.Sprintf("<%s#%d>", kind, n.numbers[kind])
	n.placeholders[token] = placeholder
	return placeholder
}

// learnConsumer adds the name of a consumer the server made to n.consumers, where operation is the
// server's answer with a consumer's info whose config names no durable.
func (n *normalizer) learnConsumer(operation Operation) {
	if operation.Direction != "server" || !strings.Contains(operation.Payload, `"stream_name"`) {
		return
	}
	var info struct {
		Stream string `json:"stream_name"`
		Name   string `json:"name"`
		Config *struct {
			Durable string `json:"durable_name"`
		} `json:"config"`
	}
	if json.Unmarshal([]byte(operation.Payload), &info) != nil || info.Stream == "" || info.Name == "" || info.Config == nil {
		return
	}
	if info.Config.Durable == "" {
		n.consumers[info.Name] = true
	}
}

func (n *normalizer) operation(operation Operation) Operation {
	operation.Subject = n.subject(operation.Subject)
	operation.Reply = n.subject(operation.Reply)
	operation.Queue = n.text(operation.Queue)
	if operation.Header != nil {
		operation.Header = n.header(operation.Header)
	}
	if operation.Verb == "CONNECT" {
		operation.Payload = n.connect(operation.Payload)
	} else {
		operation.Payload = n.text(decoded(operation.Payload))
	}
	return operation
}

// subject is subject with each of its run-local tokens in its placeholder.
func (n *normalizer) subject(subject string) string {
	if subject == "" {
		return ""
	}
	tokens := strings.Split(subject, ".")
	switch {
	case tokens[0] == "_INBOX" && len(tokens) > 1:
		for i := 1; i < len(tokens); i++ {
			if tokens[i] == "*" || tokens[i] == ">" {
				continue
			}
			kind := "reply"
			if i == 1 {
				kind = "inbox"
			}
			tokens[i] = n.placeholder(kind, tokens[i])
		}
		return strings.Join(tokens, ".")
	case len(tokens) == 9 && tokens[0] == "$JS" && tokens[1] == "ACK":
		// $JS.ACK.<stream>.<consumer>.<delivered>.<stream seq>.<consumer seq>.<time>.<pending>
		tokens[3] = n.text(tokens[3])
		tokens[5], tokens[6], tokens[8] = Position, Position, Position
		tokens[7] = n.placeholder("time", tokens[7])
		return strings.Join(tokens, ".")
	case len(tokens) > 3 && tokens[0] == "$JS" && tokens[1] == "FC":
		return strings.Join(append(tokens[:3:3], "<flow>"), ".")
	}
	return n.text(subject)
}

// header is lines, a header block, with its lines after the first ordered by name and each value
// with its run-local tokens in their placeholders, or Position for a position's header.
func (n *normalizer) header(lines []string) []string {
	if len(lines) == 0 {
		return lines
	}
	normalized := slices.Clone(lines)
	fields := normalized[1:]
	for i, line := range fields {
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			fields[i] = n.text(line)
			continue
		}
		if slices.Contains(positionHeaders, name) {
			fields[i] = name + ": " + Position
			continue
		}
		fields[i] = name + ":" + n.text(value)
	}
	slices.SortStableFunc(fields, func(a, b string) int {
		nameA, _, _ := strings.Cut(a, ":")
		nameB, _, _ := strings.Cut(b, ":")
		return strings.Compare(nameA, nameB)
	})
	return normalized
}

// connect is a CONNECT's JSON object with its nonce and signature placeholders and every other
// field's run-local tokens in theirs.
func (n *normalizer) connect(payload string) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(payload), &fields) != nil {
		return n.text(payload)
	}
	for _, name := range []string{"nonce", "sig"} {
		if value, ok := fields[name]; ok {
			fields[name] = json.RawMessage(fmt.Sprintf("%q", n.placeholder("nonce", string(value))))
		}
	}
	written, err := json.Marshal(fields)
	if err != nil {
		return n.text(payload)
	}
	return n.text(string(written))
}

// text is s, a payload, a header value or a part of a subject, with each run-local token in its
// placeholder and each position Position.
func (n *normalizer) text(s string) string {
	s = inboxPattern.ReplaceAllStringFunc(s, n.subject)
	s = timePattern.ReplaceAllStringFunc(s, func(match string) string { return n.placeholder("time", match) })
	s = positionPattern.ReplaceAllString(s, `"$1"$2:$3`+Position)
	var out strings.Builder
	for len(s) > 0 {
		start := strings.IndexFunc(s, alphanumeric)
		if start < 0 {
			out.WriteString(s)
			break
		}
		end := start + strings.IndexFunc(s[start:], func(r rune) bool { return !alphanumeric(r) })
		if end < start {
			end = len(s)
		}
		out.WriteString(s[:start])
		out.WriteString(n.token(s[start:end]))
		s = s[end:]
	}
	return out.String()
}

// token is word, a whole run of letters and digits, or its placeholder where it is a run-local
// token.
func (n *normalizer) token(word string) string {
	switch kind := tokenKind(word); {
	case n.consumers[word]:
		return n.placeholder("consumer", word)
	case kind != "":
		return n.placeholder(kind, word)
	}
	return word
}

// tokenKind is the kind of run-local token word is by its form alone, or "".
func tokenKind(word string) string {
	switch {
	case len(word) == 40 && lowerHex(word):
		return "commit"
	case len(word) == 32 && lowerHex(word):
		return "id"
	case len(word) == 22 && strings.ContainsAny(word, "0123456789") &&
		strings.ContainsAny(word, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") && strings.ContainsAny(word, "abcdefghijklmnopqrstuvwxyz"):
		return "nuid"
	case len(word) == 56 && word[0] == 'N' && strings.Trim(word, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") == "":
		return "server"
	case (len(word) == 19 || len(word) == 13) && strings.HasPrefix(word, "17") && strings.Trim(word, "0123456789") == "":
		return "time"
	}
	return ""
}

func lowerHex(word string) bool { return strings.Trim(word, "0123456789abcdef") == "" }

// alphanumeric reports whether r is an ASCII letter or digit, of which a token is a run.
func alphanumeric(r rune) bool {
	return r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z'
}

// decoded is payload with each stored message's base64 data and headers (a stream message get's
// answer) in place of their encoding, where they decode to UTF-8.
func decoded(payload string) string {
	return encodedPattern.ReplaceAllStringFunc(payload, func(match string) string {
		parts := encodedPattern.FindStringSubmatch(match)
		raw, err := base64.StdEncoding.DecodeString(parts[4])
		if err != nil || !utf8.Valid(raw) {
			return match
		}
		quoted, err := json.Marshal(string(raw))
		if err != nil {
			return match
		}
		return fmt.Sprintf(`"%s"%s:%s%s`, parts[1], parts[2], parts[3], quoted)
	})
}
