package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// compareTable puts the uploads of a table through both readers, in parts and as whole texts, and
// holds the text that each gives against the one that the table says Dispatch stores.
func compareTable(engine *mdengine.Engine, file string) {
	var uploads []struct {
		Name     string `json:"name"`
		Stored   string `json:"stored"`
		Uploaded string `json:"uploaded"`
		Document string `json:"document"`
		Refusal  string `json:"refusal"`
	}
	text, err := os.ReadFile(file)
	check(err)
	check(json.Unmarshal(text, &uploads))
	holdersFrom = 1
	for _, r := range []reader{goReader{}, engineReader{engine}} {
		unread, unlike, otherwise, refused := 0, 0, 0, 0
		for _, one := range uploads {
			s := newSubjectOf(r, one.Stored)
			if s == nil {
				unread++
				fmt.Printf("TABLE %s: no stored text: %s\n", r.name(), one.Name)
				continue
			}
			whole := s.uploadWhole(r, one.Uploaded, newClock())
			for _, letterFrom := range []int{1 << 30, 0} {
				if difference := sameUpload(whole, s.uploadParts(r, one.Uploaded, letterFrom, "", newClock())); difference != "" {
					unlike++
					fmt.Printf("TABLE %s: the parts differ from the whole text (%s): %s\n", r.name(), difference, one.Name)
				}
			}
			if whole.err != nil {
				refused++
				if one.Refusal == "" {
					otherwise++
					fmt.Printf("TABLE %s: refuses what the table stores (%v): %s\n", r.name(), whole.err, one.Name)
				}
				continue
			}
			got := strings.Join(whole.texts, "\n\n") + "\n"
			if one.Refusal != "" || withoutIDs(got) != one.Document {
				otherwise++
				fmt.Printf("TABLE %s: %s\n--- uploaded\n%q\n--- the table: %q%s\n--- gives\n%q\n", r.name(), one.Name, one.Uploaded, one.Document, one.Refusal, got)
			}
		}
		fmt.Printf("TABLE %s: uploads %d, no stored text %d, parts unlike the whole text %d, refused %d, otherwise than the table %d\n", r.name(), len(uploads), unread, unlike, refused, otherwise)
	}
}
