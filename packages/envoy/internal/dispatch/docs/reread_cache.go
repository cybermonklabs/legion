package docs

import (
	"context"
	"crypto/sha256"
	"sync"
	"unsafe"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const wholeCauseOtherRenderer = "other renderer"

const wholeCauseRespelledVersion = "respelled version"

const wholeCauseApprovedVersion = "approved version"

type rereadEntry struct {
	version         int
	sum             [sha256.Size]byte
	text            string
	offsets         []pmdoc.BlockOffset
	layout          *pmdoc.Layout
	schema          *pmdoc.SchemaRendering
	source          string
	sourceContext   pmdoc.SchemaContext
	sourceIDs       []pmdoc.RereadBlockID
	rendersAsStored bool
	storedSum       [sha256.Size]byte
	checkMarks      map[string]pmdoc.CheckMarks
	typed           map[string]struct{}
	closing         map[string]bool
}

func rereadFactsOfProduction(ctx context.Context, number int, stored, cause string, production *pmdoc.SchemaProduction) (*rereadEntry, error) {
	tree, ids, err := production.Context().ParseRenderingForReread(stored)
	if err != nil {
		return nil, err
	}
	return rereadFactsOfTree(ctx, number, stored, tree, ids, cause, production)
}

func rereadFactsOfTree(ctx context.Context, number int, stored string, tree *pmdoc.Node, ids []pmdoc.RereadBlockID, cause string, production *pmdoc.SchemaProduction) (*rereadEntry, error) {
	defer wholeRenderAt("", cause)()
	rendering, offsets, layout, err := production.Context().RenderWithLayout(tree)
	countDocumentRender(rendering)
	if err != nil {
		return nil, err
	}
	entry := &rereadEntry{
		version:         number,
		sum:             pmdoc.RenderingSum(rendering),
		text:            rendering,
		offsets:         offsets,
		layout:          layout,
		schema:          pmdoc.NewSchemaRendering(rendering, layout, pmdoc.StoredTaskIDs{}),
		source:          stored,
		sourceContext:   production.Context(),
		sourceIDs:       ids,
		rendersAsStored: rendering == stored,
		storedSum:       sha256.Sum256(unsafe.Slice(unsafe.StringData(stored), len(stored))),
		checkMarks:      approvedCheckMarks(tree),
		typed:           production.Context().CarryTypedIDs(offsets),
	}
	if entry.rendersAsStored {
		entry.text = stored
	}
	nodes, _ := layout.CarryAskNodes()
	for id, node := range nodes {
		if closesWithReadingsForSchema(production.Context(), node) {
			if entry.closing == nil {
				entry.closing = make(map[string]bool)
			}
			entry.closing[id] = true
		}
	}
	if err := production.PrepareRendering(ctx, entry.schema, schemaTreeReader(tree)); err != nil {
		entry.schema.Discard()
		return nil, err
	}
	return entry, nil
}

func (entry *rereadEntry) currentLayout() *pmdoc.Layout {
	if entry.schema != nil {
		return entry.schema.Facts().Layout
	}
	return entry.layout
}

func (entry *rereadEntry) originalTree() (*pmdoc.Node, error) {
	return entry.sourceContext.ReplayRendering(entry.source, entry.sourceIDs)
}

func (entry *rereadEntry) originalReader() func(int) (*pmdoc.Node, error) {
	var tree *pmdoc.Node
	return func(index int) (*pmdoc.Node, error) {
		if tree == nil {
			var err error
			tree, err = entry.originalTree()
			if err != nil {
				return nil, err
			}
		}
		return schemaTreeReader(tree)(index)
	}
}

func (entry *rereadEntry) prepareSchema(ctx context.Context, transition *pmdoc.SchemaTransition) error {
	return transition.PrepareRendering(ctx, entry.schema, entry.originalReader())
}

func (entry *rereadEntry) prepareUse(ctx context.Context, production *pmdoc.SchemaProduction) error {
	if !production.NeedsPreparation(entry.schema) {
		return nil
	}
	return production.PrepareRendering(ctx, entry.schema, entry.originalReader())
}

type rereadCache struct {
	mu            sync.Mutex
	latest        *rereadEntry
	approved      *rereadEntry
	latestVersion int
}

func (c *rereadCache) entry(number int) *rereadEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.latest != nil && c.latest.version == number {
		return c.latest
	}
	if c.approved != nil && c.approved.version == number {
		return c.approved
	}
	return nil
}

func (c *rereadCache) keep(entry *rereadEntry, approved bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if approved {
		c.approved = entry
		return
	}
	if entry.version >= c.latestVersion {
		c.latest = entry
	}
}

func (c *rereadCache) advanceLatest(number int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.latestVersion = max(c.latestVersion, number)
	if c.latest != nil && c.latest.version < c.latestVersion {
		c.latest = nil
	}
}

func (s *Service) rereadRoom(artifactID string) *rereadCache {
	if s == nil {
		return nil
	}
	live := s.srv.GetDoc(artifactID)
	if live == nil {
		return nil
	}
	rendering := s.renderingOf(live)
	if rendering == nil {
		return nil
	}
	return &rendering.reread
}

type rereadVersion struct {
	artifactID string
	number     int
	stored     string
	cause      string
	queued     bool
	approved   bool
}

func (v rereadVersion) otherwiseBecause(cause string) rereadVersion {
	if v.cause == "" {
		v.cause = cause
	}
	return v
}

func rereadEntryOf(ctx context.Context, tx pgx.Tx, version rereadVersion) *rereadEntry {
	if entry := queueFor(ctx, tx).reread(version.artifactID, version.number); entry != nil {
		return entry
	}
	if cache := ledgerFrom(ctx).rereadService().rereadRoom(version.artifactID); cache != nil {
		return cache.entry(version.number)
	}
	return nil
}

func rereadKeep(ctx context.Context, tx pgx.Tx, version rereadVersion, entry *rereadEntry) {
	if version.queued {
		queueFor(ctx, tx).keepReread(version.artifactID, entry, version.approved)
		return
	}
	if cache := ledgerFrom(ctx).rereadService().rereadRoom(version.artifactID); cache != nil {
		cache.keep(entry, version.approved)
	}
}

func rereadFacts(ctx context.Context, tx pgx.Tx, version rereadVersion) (*rereadEntry, error) {
	production := pmdoc.BeginSchemaProduction()
	defer production.Close()
	ledgerFrom(ctx).holdSchemaUse()
	if entry := rereadEntryOf(ctx, tx, version); entry != nil {
		if err := entry.prepareUse(ctx, production); err != nil {
			return nil, err
		}
		rereadKeep(ctx, tx, version, entry)
		return entry, nil
	}
	return rereadFactsFromProduction(ctx, tx, version, production)
}

func rereadFactsFromProduction(ctx context.Context, tx pgx.Tx, version rereadVersion, production *pmdoc.SchemaProduction) (*rereadEntry, error) {
	ledgerFrom(ctx).holdSchemaUse()
	entry, err := rereadFactsOfProduction(ctx, version.number, version.stored, version.cause, production)
	if err != nil {
		return nil, err
	}
	if service := ledgerFrom(ctx).rereadService(); service != nil {
		if live := service.srv.GetDoc(version.artifactID); live != nil {
			if room := service.renderingOf(live); room != nil {
				live.View(func(*crdt.ApplyView) {
					if room.rendering != nil && entry.text == room.rendering.markdown {
						entry.text = room.rendering.markdown
					}
				})
			}
		}
	}
	rereadKeep(ctx, tx, version, entry)
	return entry, nil
}
