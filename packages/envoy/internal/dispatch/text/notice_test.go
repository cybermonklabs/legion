package text

import (
	"encoding/json"
	"os"
	"testing"
)

func TestEscapeNoticePartiesPreservesTheSharedBodyTable(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/cases/body-parties.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Name    string `json:"name"`
		Body    string `json:"body"`
		Escaped string `json:"escaped"`
	}
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("the body-party fixture is empty")
	}
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			if got := EscapeNoticeParties(row.Body); got != row.Escaped {
				t.Fatalf("escaped source = %q, want %q", got, row.Escaped)
			}
			if got := EscapeNoticeParties(row.Escaped); got != row.Escaped {
				t.Fatalf("escaping an escaped source = %q, want unchanged %q", got, row.Escaped)
			}
		})
	}
}

func TestNoticePartyEscapeOffsetsDiscountOnlyGeneratedSource(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		body string
		want []int
	}{
		{`dispatch\://agent/ses_a`, []int{8}},
		{`é dispatch\://role/a`, []int{11}},
		{`[@O'Connor](dispatch\://person/o'connor@example.co.uk)`, []int{len("[@O'Connor](dispatch")}},
		{`dispatch\://agent/ses_a/artifact/notes-md`, nil},
		{`dispatch\://person/not-a-login`, nil},
		{`dispatch\\://agent/ses_a`, nil},
		{`a\ b dispatch://agent/ses_a`, nil},
		{`[a](dispatch\://agent/ses_a)dispatch\://role/r`, []int{12, len(`[a](dispatch\://agent/ses_a)dispatch`)}},
		{`dispatch\://nobody)dispatch\://role/r`, []int{len(`dispatch\://nobody)dispatch`)}},
		{`dispatch\://agent/ses_a)dispatch\://role/r`, []int{len(`dispatch\://agent/ses_a)dispatch`)}},
		{`https://example.test/next?to=dispatch\://agent/ses_a`, nil},
		{`[n](dispatch://agent/ses_a/artifact/notes-md)dispatch\://role/r`, nil},
		{`http://[::1]/next?to=dispatch\://agent/ses_a`, nil},
		{`http://[not-ip]dispatch\://role/a`, []int{len(`http://[not-ip]dispatch`)}},
		{`dispatch://[dispatch\://role/a`, []int{len(`dispatch://[dispatch`)}},
		{"https://\u00a0dispatch\\://role/a", []int{len("https://\u00a0dispatch")}},
		{"https://x\u0085dispatch\\://role/a", nil},
	} {
		got := NoticePartyEscapeOffsets(row.body)
		if len(got) != len(row.want) {
			t.Errorf("offsets of %q = %v, want %v", row.body, got, row.want)
			continue
		}
		for index := range got {
			if got[index] != row.want[index] {
				t.Errorf("offsets of %q = %v, want %v", row.body, got, row.want)
				break
			}
		}
	}
}
