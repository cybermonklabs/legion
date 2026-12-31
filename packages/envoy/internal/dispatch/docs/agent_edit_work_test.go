//go:build testhooks

package docs

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func editWork(t *testing.T, service *Service) (work blockWorkJSON, causes []string) {
	t.Helper()
	if err := json.Unmarshal(service.BlockWorkForTest(), &work); err != nil {
		t.Fatalf("decode the edit's block work: %v", err)
	}
	for _, whole := range work.Whole {
		causes = append(causes, whole.Cause)
	}
	slices.Sort(causes)
	return work, slices.Compact(causes)
}

func TestEachAgentEditRendersWholeForItsCauseAlone(t *testing.T) {
	t.Parallel()
	service := newTestServiceOnTo(t, storetest.Open(t), nil)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	number := 0
	for _, room := range []string{"warm", "cold"} {
		for _, row := range agentEditRows(t) {
			number++
			artifactID := row.seed(t, service, number)
			want := map[string]bool{row.cause: true, row.check: true}
			if room == "cold" {
				closeDocumentRoom(t, service, artifactID)
				loaded := wholeCauseLoad
				if row.cause == "content the transaction reader refuses" {
					loaded = "no held rendering"
				}
				want[loaded] = true
			}
			delete(want, "")
			service.startBlockWork()
			_ = row.edit(service, artifactID)
			work, causes := editWork(t, service)
			if !slices.Equal(causes, slices.Sorted(maps.Keys(want))) {
				t.Errorf("%s room, %s: whole renders %+v, want the causes %q", room, row.name, work.Whole, slices.Sorted(maps.Keys(want)))
			}
			loads := 0
			for _, whole := range work.Whole {
				if whole.Cause == wholeCauseLoad {
					loads++
				}
			}
			if loads > 1 {
				t.Errorf("%s room, %s: %d whole renders for the load, want one", room, row.name, loads)
			}
		}
	}
}

func TestAnAgentEditOfAMebibyteDocumentReadsAndRendersItsBlockAlone(t *testing.T) {
	t.Parallel()
	service := newTestServiceOnTo(t, storetest.Open(t), nil)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	artifactID := createIssueDocument(t, service.store, 1, "# First")
	seedSettledDocument(t, service, artifactID, strings.TrimSuffix(proseMarkdown(t, 1<<20), "\n"))
	tree := liveTree(t, service, artifactID)
	edited := tree.Children[len(tree.Children)/2]
	for edited.Type != "paragraph" {
		edited = tree.Children[slices.Index(tree.Children, edited)+1]
	}
	before, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatalf("render the document: %v", err)
	}
	found := strings.TrimSpace(edited.Children[0].Text)
	if strings.Count(before, found) != 1 {
		t.Fatalf("the document holds %q %d times, want once", found, strings.Count(before, found))
	}
	for _, room := range []string{"indexing", "warm", "cold"} {
		after := strings.Replace(before, found, room+" "+found, 1)
		edit := agentEditRow{ops: []model.EditOp{{Op: "replace", Find: found, With: room + " " + found}}}
		if room == "cold" {
			settleNow(service, artifactID)
			closeDocumentRoom(t, service, artifactID)
		}
		reads := readForkReads(service).read
		service.startBlockWork()
		if answer := edit.edit(service, artifactID); answer.err != nil || !answer.wrote {
			t.Fatalf("%s room: the edit answered %v and wrote a version: %t", room, answer.err, answer.wrote)
		}
		before = after
		if room == "indexing" {
			continue
		}
		work, _ := editWork(t, service)
		if got := readForkReads(service).read - reads; got != 1 {
			t.Errorf("%s room: the edit read the document's tree %d times, want once", room, got)
		}
		touched := map[string]bool{}
		read := work.Read
		if room == "cold" {
			read = map[string]int{edited.ID(): read[edited.ID()]}
			for id, times := range work.Read {
				if times != 1 && id != edited.ID() {
					t.Fatalf("cold room: the edit read block %s %d times, want once for the load", id, times)
				}
			}
			if len(work.Read) != len(tree.Children) {
				t.Errorf("cold room: the load read %d blocks, want the document's %d", len(work.Read), len(tree.Children))
			}
		}
		for _, ids := range []map[string]int{read, work.Copied, work.ReadBackRendered} {
			for id := range ids {
				touched[id] = true
			}
		}
		for _, rendered := range work.Rendered {
			touched[rendered.Block] = true
		}
		if want := map[string]bool{edited.ID(): true}; !maps.Equal(touched, want) {
			t.Errorf("%s room: the edit read, copied or rendered the blocks %v, want %v", room, slices.Sorted(maps.Keys(touched)), slices.Sorted(maps.Keys(want)))
		}
		var want []blockWorkWholeRow
		if room == "cold" {
			want = []blockWorkWholeRow{{Site: "batch rendering", Cause: wholeCauseLoad}}
		}
		if !slices.Equal(work.Whole, want) {
			t.Errorf("%s room: the edit rendered whole %+v, want %+v", room, work.Whole, want)
		}
		if got := latestVersionMarkdown(t, service, artifactID); got != after {
			t.Errorf("%s room: the latest version is not the document with its one edit (%d bytes, want %d)", room, len(got), len(after))
		}
	}
}
