package blockaddr

import "testing"

// Format writes each kind of document block address, encodes a block id, adds a positive pin and
// refuses a document with no name or without exactly one owner.
func TestFormatWritesEachBlockAddress(t *testing.T) {
	for _, tc := range []struct {
		name, issue, project, document, block string
		pin                                   int
		want                                  string
		ok                                    bool
	}{
		{name: "issue spec", issue: "CORE-1", document: "spec", block: "intro", want: "dispatch://CORE-1/spec#b-intro", ok: true},
		{name: "issue artifact", issue: "CORE-1", document: "notes-md", block: "a b", want: "dispatch://CORE-1/artifact/notes-md#b-a%20b", ok: true},
		{name: "project artifact", project: "CORE", document: "spec", block: "p:4", want: "dispatch://CORE/artifact/spec#b-p%3A4", ok: true},
		{name: "pinned", issue: "CORE-1", document: "spec", block: "r1", pin: 7, want: "dispatch://CORE-1/spec#b-r1@v7", ok: true},
		{name: "refused without a document", issue: "CORE-1", block: "r1"},
		{name: "refused without an owner", document: "spec", block: "r1"},
		{name: "refused with two owners", issue: "CORE-1", project: "CORE", document: "spec", block: "r1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := Format(tc.issue, tc.project, tc.document, tc.block, tc.pin)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("Format(%q, %q, %q, %q, %d) = %q, %v; want %q, %v", tc.issue, tc.project, tc.document, tc.block, tc.pin, got, ok, tc.want, tc.ok)
			}
		})
	}
}
