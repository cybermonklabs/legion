package pmdoc

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func TestReadBodyReferencesReadsTheSharedBodyPartyTable(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../text/testdata/cases/body-parties.json")
	if err != nil {
		t.Fatal(err)
	}
	type party struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	}
	var rows []struct {
		Name    string  `json:"name"`
		Body    string  `json:"body"`
		Escaped string  `json:"escaped"`
		Parties []party `json:"parties"`
	}
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("the body-party fixture is empty")
	}
	read := func(body string) []party {
		parties := []party{}
		for _, ref := range ReadBodyReferences(body, text.Origins{}) {
			if !ref.InCode && ref.IsParty() && (ref.Kind != "person" || ref.PersonMention) {
				parties = append(parties, party{Kind: ref.Kind, ID: ref.ID})
			}
		}
		return parties
	}
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			if got := read(row.Body); !reflect.DeepEqual(got, row.Parties) {
				t.Errorf("delivering body parties = %#v, want %#v", got, row.Parties)
			}
			if got := read(row.Escaped); len(got) != 0 {
				t.Errorf("independently escaped source still delivers to %#v", got)
			}
			if got := read(text.EscapeNoticeParties(row.Body)); len(got) != 0 {
				t.Errorf("transformed source still delivers to %#v", got)
			}
		})
	}
}
