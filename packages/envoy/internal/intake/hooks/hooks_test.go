package hooks

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// A list keeps a 32-byte webhook id but refuses the entire list at 33 bytes, naming the entry
// rather than returning an accepted prefix of the list.
func TestAHookIdOverItsCapRefusesTheList(t *testing.T) {
	t.Parallel()
	for _, kind := range Kinds() {
		for _, size := range []int{32, 33} {
			t.Run(fmt.Sprintf("%s/%d bytes", kind, size), func(t *testing.T) {
				t.Parallel()
				entries := List{
					{Kind: Organization, Owner: "example-first", ID: "123", Profile: "example-first-hook"},
					{Kind: kind, Owner: "example-owner", ID: strings.Repeat("7", size), AppID: "456", Profile: "example-hook"},
				}
				data, err := json.Marshal(map[string]any{"hooks": entries})
				if err != nil {
					t.Fatal(err)
				}
				got, err := Parse(data)
				if size == 32 {
					if err != nil || !reflect.DeepEqual(got, entries) {
						t.Fatalf("Parse at the cap = (%v, %v), want %v", got, err, entries)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), "entry 2") || !strings.Contains(err.Error(), entries[1].String()) {
					t.Errorf("Parse error = %v, want a refusal naming entry 2 and %s", err, entries[1])
				}
				if got != nil {
					t.Errorf("a refused list returned entries: %v", got)
				}
			})
		}
	}
}
