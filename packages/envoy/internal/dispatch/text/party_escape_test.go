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
