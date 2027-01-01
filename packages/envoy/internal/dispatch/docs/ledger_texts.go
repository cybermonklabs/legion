package docs

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

type ledgerSeed struct {
	actor     model.Actor
	rendered  renderedTree
	askBlocks map[string]struct{}
}

func (l *Ledger) seeded(artifactID string, rendered renderedTree, askBlocks map[string]struct{}, actor model.Actor) {
	if l.seeds == nil {
		l.seeds = make(map[string]ledgerSeed)
	}
	l.seeds[artifactID] = ledgerSeed{actor: actor, rendered: rendered, askBlocks: askBlocks}
}

func (l *Ledger) writtenRendering(artifactID string) renderedTree {
	if l == nil {
		return renderedTree{}
	}
	if write := l.liveWriteFor(artifactID); write != nil && write.renderingStored {
		return write.storedRendering()
	}
	return l.seeds[artifactID].rendered
}

func (l *Ledger) wroteReadBack(artifactID string, read pmdoc.WrittenReadBack) {
	if l == nil || read.Tree == nil {
		return
	}
	if l.readBacks == nil {
		l.readBacks = make(map[string]pmdoc.WrittenReadBack)
	}
	l.readBacks[artifactID] = read
}

func (l *Ledger) ReadBackOf(artifactID, markdown string) *pmdoc.Node {
	if l == nil {
		return nil
	}
	read, held := l.readBacks[artifactID]
	if !held || read.Markdown != markdown {
		return nil
	}
	return read.Tree
}

type versionTaskRuns struct {
	number int
	starts map[string]int
}

type wholeText struct {
	markdown      string
	layout        *pmdoc.Layout
	schemaVersion int
	stamp         RenderStamp
	repaired      bool
	taskRuns      versionTaskRuns
}

func planTaskIDs(tree *pmdoc.Node) []string {
	var ids []string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if id := node.ID(); node.Type == versions.PlanTaskBlockType && id != "" {
			ids = append(ids, id)
		}
		return true
	})
	return ids
}

func (l *Ledger) wroteWholeText(ctx context.Context, tx pgx.Tx, artifactID string, written wholeText, tree *pmdoc.Node) error {
	if l == nil {
		return nil
	}
	runs, err := prepareVersionTaskRuns(ctx, tx, artifactID, planTaskIDs(tree))
	if err != nil {
		return err
	}
	if l.wholeTexts == nil {
		l.wholeTexts = make(map[string]wholeText, 1)
	}
	written.taskRuns = runs
	l.wholeTexts[artifactID] = written
	return nil
}

type uploadOrphans struct {
	artifactID string
	orphans    int
}

func (l *Ledger) uploaded(artifactID string, orphans int) {
	if l == nil {
		return
	}
	l.uploads = append(l.uploads, uploadOrphans{artifactID: artifactID, orphans: orphans})
}

func (l *Ledger) logUploads() {
	uploads := l.uploads
	l.uploads = nil
	for _, upload := range uploads {
		l.service.log().Info("dispatch: an upload orphaned the open anchors of blocks its comparisons' bounds left undecided",
			"artifact", upload.artifactID, "orphans", upload.orphans)
	}
}

func (l *Ledger) repairedOf(artifactID, markdown string) bool {
	if l == nil {
		return false
	}
	written, held := l.wholeTexts[artifactID]
	return held && written.markdown == markdown && written.repaired
}
