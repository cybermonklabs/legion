package text

import "strings"

// EscapeNoticeParties escapes party addresses without changing document references.
func EscapeNoticeParties(body string) string {
	for {
		var escaped strings.Builder
		last := 0
		for _, span := range ReferenceSpans(body) {
			if !noticePartyAddress(body, span[0], span[1]) {
				continue
			}
			escaped.WriteString(body[last : span[0]+len("dispatch")])
			escaped.WriteByte('\\')
			last = span[0] + len("dispatch")
		}
		if last == 0 {
			return body
		}
		escaped.WriteString(body[last:])
		body = escaped.String()
	}
}

func noticePartyAddress(body string, start, end int) bool {
	if noticePartyReference(SpanReference(body, start, end)) {
		return true
	}
	if raw := personPickerApostropheAddress(body, start, end); raw != "" {
		return noticePartyReference(SpanReference(body, start, start+len(raw)))
	}
	return false
}

func noticePartyReference(raw string) bool {
	if !strings.HasPrefix(raw, "dispatch://") {
		return false
	}
	ref, ok := LocateSpan(raw, Origins{}, true)
	return ok && ref.IsParty()
}

const escapedDispatchScheme = `dispatch\://`

// NoticePartyEscapeOffsets returns, in order, the byte offset in body of each backslash that
// EscapeNoticeParties would insert again were that backslash alone removed.
func NoticePartyEscapeOffsets(body string) []int {
	start := strings.Index(body, escapedDispatchScheme)
	if start < 0 {
		return nil
	}
	spans := ReferenceSpans(body)
	var offsets []int
	for start >= 0 {
		next, end := -1, len(body)
		if after := start + len(escapedDispatchScheme); after < len(body) {
			if found := strings.Index(body[after:], escapedDispatchScheme); found >= 0 {
				next = after + found
				end = next + len(escapedDispatchScheme)
			}
		}
		for len(spans) > 0 && spans[0][1] <= start {
			spans = spans[1:]
		}
		insideEarlier := len(spans) > 0 && spans[0][0] < start
		if backslash := start + len("dispatch"); !insideEarlier && escapesWithout(body, start, backslash, end) {
			offsets = append(offsets, backslash)
		}
		start = next
	}
	return offsets
}

func escapesWithout(body string, start, backslash, end int) bool {
	from := max(start-len("]("), 0)
	window := body[from:backslash] + body[backslash+1:end]
	span := referencePattern.FindStringIndex(window)
	return span != nil && span[0] == start-from && noticePartyAddress(window, span[0], span[1])
}
