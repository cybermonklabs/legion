package native_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestAStoredCopyOfALaterKindCanBeNamed(t *testing.T) {
	t.Parallel()
	message := native.CopyHeader{
		MailboxID: "mbx-1", MailboxBefore: 40, LogSeq: 900, LogID: "log-1", ListSeq: 7, MessageID: strings.Repeat("a", 64),
		Kind: native.SessionMailCopyKindMessage, LogTime: 1_798_387_200_000_000_000, Change: 2,
	}
	gap := message
	gap.Kind, gap.LogSeq, gap.ListSeq, gap.LogTime = native.SessionLiveGap, 0, 0, 0
	stored := func(h native.CopyHeader) map[string][]string {
		t.Helper()
		lines, err := h.Encode()
		if err != nil {
			t.Fatal(err)
		}
		return lines
	}
	later := message
	later.Kind = "later_kind"
	laterLines := stored(message)
	laterLines[native.HeaderKind] = []string{later.Kind}
	laterLines["Envoy-Later-Header"] = []string{"passed over"}

	for _, row := range []struct {
		lines map[string][]string
		want  native.CopyHeader
		known bool
	}{
		{stored(message), message, true},
		{stored(gap), gap, true},
		{laterLines, later, false},
	} {
		if got, known, err := native.ParseStoredCopy(row.lines); err != nil || got != row.want || known != row.known {
			t.Errorf("ParseStoredCopy of the kind %s = %+v, %t, %v; want %+v, %t", row.want.Kind, got, known, err, row.want, row.known)
		}
	}

	for what, change := range map[string]func(lines map[string][]string){
		"no number before it":    func(lines map[string][]string) { delete(lines, native.HeaderMailboxBefore) },
		"no number in the log":   func(lines map[string][]string) { delete(lines, native.HeaderLogSeq) },
		"no number of its list":  func(lines map[string][]string) { delete(lines, native.HeaderListSeq) },
		"no time in the log":     func(lines map[string][]string) { delete(lines, native.HeaderLogTime) },
		"no kind":                func(lines map[string][]string) { delete(lines, native.HeaderKind) },
		"two kinds":              func(lines map[string][]string) { lines[native.HeaderKind] = []string{"later_kind", "later_kind"} },
		"a kind that is no word": func(lines map[string][]string) { lines[native.HeaderKind] = []string{"Later kind"} },
	} {
		lines := maps.Clone(laterLines)
		change(lines)
		if got, known, err := native.ParseStoredCopy(lines); err == nil || known {
			t.Errorf("ParseStoredCopy with %s = %+v, %t, %v; want a fault", what, got, known, err)
		}
	}
}
