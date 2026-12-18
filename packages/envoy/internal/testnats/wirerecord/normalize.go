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

var (
	timePattern  = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)
	inboxPattern = regexp.MustCompile(`(?:_INBOX\.|_INBOX_|_R_\.)[0-9A-Za-z_]+(?:\.[0-9A-Za-z_*>]+)*`)
	// pendingPattern is the due minute in a key of Dispatch's webhook redelivery index,
	// pending.<YYYYMMDD>.<HH>.<MM> (internal/dispatch/redeliver), or the day or hour its sweep filters
	// by: a wall-clock time that a payload or a subject spells in digits of its own.
	pendingPattern     = regexp.MustCompile(`\bpending\.(\d{8}(?:\.\d{2}){0,2})\b`)
	encodedPattern     = regexp.MustCompile(`"(data|hdrs)"(\s*):(\s*)"([A-Za-z0-9+/]*={0,2})"`)
	numberedPattern    = regexp.MustCompile(`<([a-z]+)#\d+>`)
	numericTimePattern = regexp.MustCompile(`((?:\\*")(?:issued_at|expires_at|kept_at|at|updated_at|created_at|last_seen|last_seen_at|last_probe_at|claimed_at|renewed_at|until)(?:\\*")\s*:\s*)([0-9]{13}|[0-9]{19})\b`)
	requestRTTPattern  = regexp.MustCompile(`("rtt"\s*:\s*)(\d+)`)
)

// Normalize is capture with each header block's lines in a fixed order and every value local to
// the run in a placeholder, so two runs of one program on one input write the same operations.
//
// A header block keeps its NATS/1.0 line first; its other lines are ordered by name, the values of
// one name in the order they came, since nats.go writes a header map's names in Go's map order.
//
// A value local to the run takes the placeholder <kind#n>, numbered by its first appearance in the
// capture (its programs by name, each program's operations in order), so one value keeps one
// placeholder everywhere it appears and two values never share one, except one time: where the
// listener's role wake and refusal exception of the refused-role step, each established by its own
// event_id, both hold a time that no other operation holds, each keeps its own placeholder for it
// in every copy of its envelope (learnClockOrigins). The kinds: inbox, the token after _INBOX.,
// a custom inbox prefix's nuid or _R_. of a subject, and reply, each token after it; nuid, any other
// token of 22 letters and digits that holds an upper-case letter, a lower-case letter and a digit
// (nats.go's nuid); id, 32 lower-case hex digits (internal/id's id.New); commit, 40 lower-case hex
// digits (a build's commit); consumer, a consumer name the server made (a consumer's info whose
// config names no durable); time, an RFC 3339 time, a Unix time in nanoseconds or milliseconds of
// this decade, the time of a $JS.ACK subject or a redelivery index's due minute; flow, what follows
// $JS.FC. and a stream; server, a server's 56-character id; and nonce, a CONNECT's nonce or
// signature. A token is a whole run of letters and digits, so one inside a longer run is none.
//
// A value capture.FixedValues names is the fixture's, never the run's, and stays as recorded, as
// do every count and sequence. A stored message's base64 data and headers (data, hdrs) are decoded
// first, so the values in them are read.
func Normalize(capture Capture) Capture {
	n := &normalizer{placeholders: map[string]string{}, numbers: map[string]int{}, consumers: map[string]bool{}, fixed: map[string]bool{}, commits: map[string]string{}, uuids: map[string]bool{}}
	for _, value := range capture.FixedValues {
		n.fixed[value] = true
	}
	names := programNames(capture.Programs)
	for _, name := range names {
		for _, operation := range capture.Programs[name] {
			n.learnConsumer(operation)
			n.learnRunFields(operation)
		}
	}
	n.learnClockOrigins(names, capture.Programs)
	programs := make(map[string][]Operation, len(capture.Programs))
	for _, name := range names {
		operations := make([]Operation, len(capture.Programs[name]))
		for i, operation := range capture.Programs[name] {
			operations[i] = n.operation(operation)
		}
		programs[name] = operations
	}
	return Capture{Programs: programs, FixedValues: slices.Clone(capture.FixedValues)}
}

// normalizer is one Normalize: the placeholder of each value it has met, the last number it gave
// each kind, the consumer names the server made, and the fixture's values, which it keeps.
type normalizer struct {
	placeholders map[string]string
	numbers      map[string]int
	consumers    map[string]bool
	fixed        map[string]bool
	// commits maps a full CONNECT build stamp's abbreviation to that full commit. An abbreviation
	// shared by two full commits is ambiguous and therefore stays literal.
	commits map[string]string
	// uuids are primary artifact ids established by a generated field.
	uuids map[string]bool
	// origins are the event ids of the two clock origins while they share a time, or nil.
	origins map[string]bool
	// origin is the clock origin whose envelope the operation being written carries, or "".
	origin string
	// clockOrigins holds, while learnClockOrigins reads, the origins of each time's operations.
	clockOrigins map[string]map[string]bool
	// sharedClocks are the times both origins hold and no other operation holds.
	sharedClocks map[string]bool
}

// placeholder is value's placeholder, of kind where value has none yet, or value itself where it
// is the fixture's.
func (n *normalizer) placeholder(kind, value string) string {
	if n.fixed[value] {
		return value
	}
	key := value
	if kind == "time" {
		key = n.clockKey(value)
	}
	if placeholder, ok := n.placeholders[key]; ok {
		return placeholder
	}
	n.numbers[kind]++
	placeholder := fmt.Sprintf("<%s#%d>", kind, n.numbers[kind])
	n.placeholders[key] = placeholder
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
		payload := decodedPayload(operation.Payload)
		if operation.Subject == "notifications.dispatch.server.started" {
			payload = n.buildSummary(payload)
		}
		n.origin = n.originOf(operation)
		operation.Payload = n.text(payload)
	}
	n.origin = ""
	return operation
}

// subject is subject with each of its run-local values in its placeholder.
func (n *normalizer) subject(subject string) string {
	if subject == "" || n.fixed[subject] {
		return subject
	}
	tokens := strings.Split(subject, ".")
	switch {
	case (tokens[0] == "_INBOX" || tokens[0] == "_R_") && len(tokens) > 1:
		// _R_. is the reply subject nats-server gives a request that crossed a service import: a
		// token of the importing account's, then one of the request's.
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
	case strings.HasPrefix(tokens[0], "_INBOX_") && len(tokens) > 1:
		// A custom inbox prefix (nats.go's CustomInboxPrefix) is the program's; the nuid nats.go
		// appends to it is the inbox, and each token after the nuid a reply.
		replying := false
		for i := 1; i < len(tokens); i++ {
			switch {
			case tokens[i] == "*" || tokens[i] == ">":
			case replying:
				tokens[i] = n.placeholder("reply", tokens[i])
			case tokenKind(tokens[i]) == "nuid":
				tokens[i], replying = n.placeholder("inbox", tokens[i]), true
			}
		}
		return strings.Join(tokens, ".")
	case len(tokens) == 9 && tokens[0] == "$JS" && tokens[1] == "ACK":
		// $JS.ACK.<stream>.<consumer>.<delivered>.<stream seq>.<consumer seq>.<time>.<pending>
		tokens[3] = n.text(tokens[3])
		tokens[7] = n.placeholder("time", tokens[7])
		return strings.Join(tokens, ".")
	case len(tokens) > 3 && tokens[0] == "$JS" && tokens[1] == "FC":
		return strings.Join(append(tokens[:3:3], n.placeholder("flow", strings.Join(tokens[3:], "."))), ".")
	}
	return n.text(subject)
}

// header is lines, a header block, with its lines after the first ordered by name and each value
// with its run-local values in their placeholders.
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
		if name == "Nats-Request-Info" {
			value = requestRTTPattern.ReplaceAllStringFunc(value, func(match string) string {
				parts := requestRTTPattern.FindStringSubmatch(match)
				return parts[1] + n.placeholder("duration", "rtt:"+parts[2])
			})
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
// field's run-local values in theirs.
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

// text is s, a payload, a header value or a part of a subject, with each run-local value in its
// placeholder.
func (n *normalizer) text(s string) string {
	s = n.artifactUUIDs(s)
	s = inboxPattern.ReplaceAllStringFunc(s, n.subject)
	s = timePattern.ReplaceAllStringFunc(s, func(match string) string { return n.placeholder("time", match) })
	s = pendingPattern.ReplaceAllStringFunc(s, func(match string) string {
		return "pending." + n.placeholder("time", strings.TrimPrefix(match, "pending."))
	})
	s = numericTimePattern.ReplaceAllStringFunc(s, func(match string) string {
		parts := numericTimePattern.FindStringSubmatch(match)
		return parts[1] + n.placeholder("time", parts[2])
	})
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
// value.
func (n *normalizer) token(word string) string {
	switch kind := tokenKind(word); {
	case n.fixed[word]:
		return word
	case n.consumers[word]:
		return n.placeholder("consumer", word)
	case kind != "":
		return n.placeholder(kind, word)
	}
	return word
}

// tokenKind is the kind of run-local value word is by its form alone, or "".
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
	}
	return ""
}

func lowerHex(word string) bool { return strings.Trim(word, "0123456789abcdef") == "" }

// alphanumeric reports whether r is an ASCII letter or digit, of which a token is a run.
func alphanumeric(r rune) bool {
	return r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z'
}

// decodedPayload is payload with each stored message's base64 data and headers (a stream message
// get's answer) in place of their encoding, where they decode to UTF-8.
func decodedPayload(payload string) string {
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
