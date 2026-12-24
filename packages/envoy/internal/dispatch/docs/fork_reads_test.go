package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type forkReads struct {
	read, renderingReused uint64
}

func readForkReads(service *Service) forkReads {
	counts := &service.forkTrees
	return forkReads{
		read:            counts.read.Load(),
		renderingReused: counts.renderingReused.Load(),
	}
}

func (r forkReads) minus(base forkReads) forkReads {
	return forkReads{
		read:            r.read - base.read,
		renderingReused: r.renderingReused - base.renderingReused,
	}
}

type renderingChecks struct {
	mu       sync.Mutex
	calls    map[string]int
	failures []string
}

func (c *renderingChecks) check(at string, write *liveWrite) {
	problem := renderingProblem(write)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls[at]++
	if problem != "" {
		c.failures = append(c.failures, at+": "+problem)
	}
}

func (c *renderingChecks) take() (map[string]int, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	calls, failures := c.calls, c.failures
	c.calls, c.failures = map[string]int{}, nil
	return calls, failures
}

func renderingProblem(write *liveWrite) string {
	if write.tree == nil {
		return ""
	}
	if write.fork == nil {
		return "the write holds a rendering but no fork"
	}
	fresh, err := treeOf(write.fork)
	if err != nil {
		return fmt.Sprintf("read the fork: %v", err)
	}
	if !write.tree.EqualWithBlockIDs(fresh) {
		return "the write's tree is not the fork's"
	}
	held, err := json.Marshal(write.tree)
	if err != nil {
		return fmt.Sprintf("encode the write's tree: %v", err)
	}
	read, err := json.Marshal(fresh)
	if err != nil {
		return fmt.Sprintf("encode the fork's tree: %v", err)
	}
	if !bytes.Equal(held, read) {
		return "the write's tree encodes otherwise than the fork's"
	}
	markdown, offsets, err := documentMarkdownWithOffsets(fresh)
	if err != nil {
		return fmt.Sprintf("render the fork: %v", err)
	}
	if write.markdown != markdown {
		return fmt.Sprintf("the write's markdown (%d bytes) is not the fork's (%d bytes)", len(write.markdown), len(markdown))
	}
	if !slices.EqualFunc(write.offsets, offsets, sameBlockOffset) {
		return fmt.Sprintf("the write's %d block offsets are not the fork's %d", len(write.offsets), len(offsets))
	}
	return ""
}

func sameBlockOffset(held, read pmdoc.BlockOffset) bool {
	return held.ID == read.ID && held.Type == read.Type && held.From == read.From &&
		held.To == read.To && slices.Equal(held.Attributes, read.Attributes)
}

type forkReadsMode struct {
	name string
	cold bool
}

func (m forkReadsMode) prepare(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	if !m.cold {
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("load the document's room: %v", err)
		}
		return
	}
	closeDocumentRoom(t, service, artifactID)
	if service.srv.GetDoc(artifactID) != nil {
		t.Fatal("a room still holds the document")
	}
}

func committedAnchor(t *testing.T, tree *pmdoc.Node, kind MarkKind, id string) Anchored {
	t.Helper()
	r, quote, found := pmdoc.FindMark(tree, string(kind), id)
	if !found {
		t.Fatalf("the committed document holds no %s mark %q", kind, id)
	}
	blockID, err := pmdoc.BlockIDForRange(tree, r)
	if err != nil {
		t.Fatalf("the block holding mark %q: %v", id, err)
	}
	return Anchored{Quote: quote, BlockID: blockID}
}
