//go:build testhooks

package graph_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type summaryRow struct {
	model.ReferenceLink
	AlsoReferences bool `json:"also_references"`
}

type summaryDirection struct {
	Deliberate []summaryRow                  `json:"deliberate"`
	Mentions   *core.PageForTest[summaryRow] `json:"mentions"`
}

type referenceSummary struct {
	Links      summaryDirection `json:"links"`
	LinkedFrom summaryDirection `json:"linked_from"`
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

func linkBothWays(t *testing.T, full referencesAccessArm) {
	t.Helper()
	x := "dispatch://" + full.world.Key("X")
	child := apitest.CreateIssue(t, full.client.handler, map[string]any{
		"project": apitest.ReferencesAccessPublicProject, "title": "The public issue whose parent is X", "parent": full.world.Key("X"), "force": true,
	}, "alice").Key
	serves := ":::check{#k1 serves=\"" + x + "/spec#b-xneed\"}\nIt serves X.\n:::\n"
	upload := func(key, name, content string) string {
		t.Helper()
		return "dispatch://" + key + "/artifact/" + apitest.UploadDocument(t, full.client.handler, "/api/v1/issues/"+key, name, content).Artifact.Slug
	}
	upload(child, "serves-x.md", serves)
	upload(full.world.Key("child of X"), "serves-x.md", serves)
	apitest.CreateReferenceAPIComment(t, full.client.handler, full.world.Key("X"),
		"See "+upload(child, "serves-x-too.md", serves)+" and "+upload(full.world.Key("S"), "mentions-x.md", "It mentions "+x+".\n")+".")
}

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
			summary := readSummaryPart[referenceSummary](t, full.client, reader, target+"/reference-summary")
			for way, got := range []summaryDirection{summary.Links, summary.LinkedFrom} {
				if got.Mentions == nil {
					t.Fatalf("%s: the summary answers no page of mentions", subject)
				}
				wantDeliberate, mentions := []summaryRow{}, map[node]summaryRow{}
				for _, row := range whole[way] {
					joined := ways[of(row)]
					if way == 1 && joined[0] {
						continue
					}
					row.AlsoReferences = way == 0 && joined[1]
					part := []string{"mentions_out", "mentions_in"}[way]
					if deliberate[of(row)] {
						part = []string{"links", "linked_from"}[way]
						wantDeliberate = append(wantDeliberate, row)
					} else {
						mentions[of(row)] = row
					}
					held[part+" of "+subject]++
					if row.AlsoReferences {
						held[part+", linked both ways"]++
					}
				}
				relation := []string{"mentions_out", "mentions_in"}[way]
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
	for _, both := range []string{"links, linked both ways", "mentions_out, linked both ways"} {
		if held[both] == 0 {
			t.Errorf("the world holds no row of %s, so the comparison says nothing of one: %v", both, held)
		}
	}
	for _, part := range []string{"linked_from", "mentions_out", "mentions_in"} {
		first, second := held[part+" of X as "+apitest.ReferencesAccessFirstReader], held[part+" of X as "+apitest.ReferencesAccessSecondReader]
		if second == 0 || second >= first {
			t.Errorf("%s of X gives the first reader %d rows and the second %d, so it does not show that a hidden one is left out: %v", part, first, second, held)
		}
	}
}

func requireLinksOnPurposeAlone(t *testing.T, full referencesAccessArm) {
	t.Helper()
	type node [2]string
	type read struct {
		subject, reader, target string
		alone                   referenceSummary
	}
	var reads []read
	differ := map[string]int{}
	for _, issue := range []string{"X", "Y", "R"} {
		for _, reader := range []string{apitest.ReferencesAccessFirstReader, apitest.ReferencesAccessSecondReader, apitest.ReferencesAccessAgentReader} {
			next := read{subject: issue + " as " + reader, reader: reader, target: "/api/v2/issues/" + full.world.Key(issue) + "/reference-summary"}
			whole := readSummaryPart[referenceSummary](t, full.client, reader, next.target)
			next.alone = readSummaryPart[referenceSummary](t, full.client, reader, next.target+"?mentions=false")
			if next.alone.Links.Mentions != nil || next.alone.LinkedFrom.Mentions != nil {
				t.Errorf("%s: the summary with mentions=false answers mentions", next.subject)
			}
			rows := func(summary referenceSummary) map[node]string {
				rows := map[node]string{}
				for way, direction := range []summaryDirection{summary.Links, summary.LinkedFrom} {
					for _, row := range direction.Deliberate {
						rows[node{row.Node.Kind, row.Node.ID}] = fmt.Sprintf("way %d, %v by %v, both %t", way, row.Kinds, row.Via, row.AlsoReferences)
					}
				}
				return rows
			}
			of, alone := rows(whole), rows(next.alone)
			for listed, row := range of {
				got, held := alone[listed]
				if !held {
					t.Errorf("%s: mentions=false leaves out %v, which the summary lists as set on purpose", next.subject, listed)
				}
				if got != row {
					differ[next.subject]++
				}
				delete(alone, listed)
			}
			for listed := range alone {
				t.Errorf("%s: mentions=false lists %v, which the summary does not list as set on purpose", next.subject, listed)
			}
			reads = append(reads, next)
		}
	}
	if len(differ) == 0 {
		t.Errorf("no row of the world joins a mention to a link set on purpose, so the comparison does not show that mentions=false leaves the mention out")
	}
	for _, table := range []string{"refs", "block_refs", "comment_block_refs", "message_block_refs", "ask_block_refs"} {
		if _, err := full.database.Exec(context.Background(), "delete from "+table+" where kind = 'mentions'"); err != nil {
			t.Fatalf("delete the mentions of %s: %v", table, err)
		}
	}
	for _, read := range reads {
		after := readSummaryPart[referenceSummary](t, full.client, read.reader, read.target)
		if after.Links.Mentions.Total != 0 || after.LinkedFrom.Mentions.Total != 0 {
			t.Errorf("%s: the summary counts %d mentions out and %d in after every mention is gone", read.subject, after.Links.Mentions.Total, after.LinkedFrom.Mentions.Total)
		}
		if !reflect.DeepEqual(read.alone.Links.Deliberate, after.Links.Deliberate) || !reflect.DeepEqual(read.alone.LinkedFrom.Deliberate, after.LinkedFrom.Deliberate) {
			t.Errorf("%s: mentions=false lists\n%+v\n%+v\nand the summary without a mention in the database\n%+v\n%+v",
				read.subject, read.alone.Links.Deliberate, read.alone.LinkedFrom.Deliberate, after.Links.Deliberate, after.LinkedFrom.Deliberate)
		}
	}
}
