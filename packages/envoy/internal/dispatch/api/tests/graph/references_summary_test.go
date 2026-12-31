//go:build testhooks

package graph_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type summaryRow struct {
	model.ReferenceLink
	AlsoReferences bool `json:"also_references"`
}

func readSummaryPart[T any](t *testing.T, client referencesAccessClient, reader, path string) (answer T) {
	t.Helper()
	status, _, body := client.Do(t, http.MethodGet, path, nil, reader, nil)
	if status != http.StatusOK {
		t.Fatalf("GET %s as %s: %d %s", path, reader, status, body)
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode GET %s as %s: %v", path, reader, err)
	}
	return answer
}

// requireSummaryOfTheWholeList holds GET /api/v2/issues/{key}/reference-summary and the pages of
// the relations mentions_out and mentions_in to the whole lists links and linked_from, for each
// reader: every row set on purpose, in the whole list's order; every mention once, on the pages
// joined; each row as the whole list answers it; and each count.
func requireSummaryOfTheWholeList(t *testing.T, full referencesAccessArm) {
	t.Helper()
	type node [2]string
	of := func(row summaryRow) node { return node{row.Node.Kind, row.Node.ID} }
	held := map[string]int{}
	for _, issue := range []string{"X", "Y", "R"} {
		for _, reader := range []string{apitest.ReferencesAccessFirstReader, apitest.ReferencesAccessSecondReader, apitest.ReferencesAccessAgentReader} {
			target, subject := "/api/v2/issues/"+full.world.Key(issue), issue+" as "+reader
			page := func(relation string, limit, offset int) core.PageForTest[summaryRow] {
				return readSummaryPart[core.PageForTest[summaryRow]](t, full.client, reader,
					fmt.Sprintf("%s/references?relation=%s&limit=%d&offset=%d", target, relation, limit, offset))
			}
			whole := [2][]summaryRow{}
			ways, deliberate := map[node][2]bool{}, map[node]bool{}
			for way, relation := range []string{"links", "linked_from"} {
				list := page(relation, 200, 0)
				if list.Total != len(list.Items) {
					t.Fatalf("%s: %s holds %d rows, more than one page", subject, relation, list.Total)
				}
				whole[way] = list.Items
				for _, row := range list.Items {
					joined := ways[of(row)]
					joined[way] = true
					ways[of(row)] = joined
					deliberate[of(row)] = deliberate[of(row)] || !slices.Equal(row.Kinds, []string{"mentions"})
				}
			}
			type direction struct {
				Deliberate []summaryRow                 `json:"deliberate"`
				Mentions   core.PageForTest[summaryRow] `json:"mentions"`
			}
			summary := readSummaryPart[struct {
				Links      direction `json:"links"`
				LinkedFrom direction `json:"linked_from"`
			}](t, full.client, reader, target+"/reference-summary")
			for way, got := range []direction{summary.Links, summary.LinkedFrom} {
				wantDeliberate, mentions := []summaryRow{}, map[node]summaryRow{}
				for _, row := range whole[way] {
					joined := ways[of(row)]
					if way == 1 && joined[0] {
						continue
					}
					row.AlsoReferences = way == 0 && joined[1]
					if row.AlsoReferences {
						held["linked both ways"]++
					}
					if deliberate[of(row)] {
						wantDeliberate = append(wantDeliberate, row)
					} else {
						mentions[of(row)] = row
					}
				}
				relation := []string{"mentions_out", "mentions_in"}[way]
				held["set on purpose"] += len(wantDeliberate)
				held[relation+" of X as "+reader] += len(mentions)
				if !reflect.DeepEqual(got.Deliberate, wantDeliberate) {
					t.Errorf("%s: the summary's rows set on purpose beside %s are\n%+v\nwant\n%+v", subject, relation, got.Deliberate, wantDeliberate)
				}
				if got.Mentions.Total != len(mentions) || got.Mentions.Limit != 50 || got.Mentions.Offset != 0 {
					t.Errorf("%s: the summary counts %d %s in a page of %d, want %d of 50", subject, got.Mentions.Total, relation, got.Mentions.Limit, len(mentions))
				}
				listed := []summaryRow{}
				for offset := 0; offset < len(mentions); offset += 3 {
					list := page(relation, 3, offset)
					if list.Total != len(mentions) || list.Limit != 3 || list.Offset != offset {
						t.Errorf("%s: the page of %s at %d says %d rows, limit %d, offset %d; want %d, 3 and %d",
							subject, relation, offset, list.Total, list.Limit, list.Offset, len(mentions), offset)
					}
					listed = append(listed, list.Items...)
				}
				if !reflect.DeepEqual(got.Mentions.Items, listed[:min(50, len(listed))]) {
					t.Errorf("%s: the summary's %s are\n%+v\nand its first pages\n%+v", subject, relation, got.Mentions.Items, listed)
				}
				for _, row := range listed {
					if want, wanted := mentions[of(row)]; !wanted || !reflect.DeepEqual(row, want) {
						t.Errorf("%s: %s lists\n%+v\nwhere the whole list has (%t)\n%+v", subject, relation, row, wanted, want)
					}
					delete(mentions, of(row))
				}
				for missed := range mentions {
					t.Errorf("%s: no page of %s lists %v", subject, relation, missed)
				}
			}
		}
	}
	t.Logf("compared %v", held)
}
