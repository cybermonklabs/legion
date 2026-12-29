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
