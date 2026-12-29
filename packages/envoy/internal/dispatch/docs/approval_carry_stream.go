package docs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type approvedCarry struct {
	number          int
	storedSum       [sha256.Size]byte
	schema          pmdoc.Schema
	text            string
	layout          *pmdoc.Layout
	rendersAsStored bool
	otherRenderer   bool
	checkMarks      map[string]pmdoc.CheckMarks
	closing         map[string]bool
	asks            map[string]*pmdoc.Node
}

type approvedCarryCache struct {
	mu    sync.Mutex
	entry *approvedCarry
}

func (c *approvedCarryCache) get(number int, schema pmdoc.Schema) *approvedCarry {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entry == nil || c.entry.number != number || c.entry.schema != schema {
		return nil
	}
	return c.entry
}

func (c *approvedCarryCache) keep(entry *approvedCarry) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.entry = entry
	c.mu.Unlock()
}

func approvedCarryRoom(ctx context.Context, artifactID string) *approvedCarryCache {
	ledger := ledgerFrom(ctx)
	if ledger == nil || ledger.service == nil || ledger.service.srv == nil {
		return nil
	}
	live := ledger.service.srv.GetDoc(artifactID)
	if live == nil {
		return nil
	}
	if room := ledger.service.renderingOf(live); room != nil {
		return &room.approvedCarry
	}
	return nil
}

func buildApprovedCarry(number int, stored string, stamp *int) (*approvedCarry, error) {
	schema := pmdoc.ServedSchema()
	tree, err := pmdoc.ParseRendering(stored)
	if err != nil {
		return nil, err
	}
	rendering, _, layout, err := pmdoc.RenderWithLayout(tree)
	countDocumentRender(rendering)
	if err != nil {
		return nil, err
	}
	if layout.Schema() != schema || pmdoc.ServedSchema() != schema {
		schema = pmdoc.Schema{}
	}
	entry := &approvedCarry{
		number:          number,
		storedSum:       sha256.Sum256([]byte(stored)),
		schema:          schema,
		text:            rendering,
		layout:          layout,
		rendersAsStored: rendering == stored,
		otherRenderer:   pmdoc.OtherRenderer(stamp),
		checkMarks:      approvedCheckMarks(tree),
	}
	if entry.rendersAsStored {
		entry.text = stored
	}
	nodes, _ := layout.CarryAskNodes()
	entry.asks = nodes
	for id, node := range nodes {
		if closesWithReadings(node) {
			if entry.closing == nil {
				entry.closing = make(map[string]bool)
			}
			entry.closing[id] = true
		}
	}
	return entry, nil
}

var approvedCarryRead = `select ` + versions.IsDocument("v") + `, v.renderer_version, coalesce(` + versions.SchemaVersionOf("v") + `, 0),
		case when $3::boolean then sha256(convert_to(` + versions.TextOf("v") + `, 'UTF8')) end
	from artifact_versions v where v.artifact_id = $1 and v.number = $2`

func approvedCarryOf(ctx context.Context, logger *slog.Logger, tx pgx.Tx, artifactID string, number int) (*approvedCarry, bool, error) {
	if number < 1 {
		return nil, false, nil
	}
	room := approvedCarryRoom(ctx, artifactID)
	held := room.get(number, pmdoc.ServedSchema())
	var document bool
	var stamp *int
	var declared int
	var sum []byte
	if err := tx.QueryRow(ctx, approvedCarryRead, artifactID, number, held != nil).Scan(&document, &stamp, &declared, &sum); err != nil {
		return nil, false, fmt.Errorf("read document version %d: %w", number, err)
	}
	if !document {
		return nil, false, nil
	}
	if err := pmdoc.AdmitDeclared(declared); err != nil {
		return nil, false, skipUnreadableVersion(logger, artifactID, number, err)
	}
	if held != nil && bytes.Equal(sum, held.storedSum[:]) {
		return held, true, nil
	}
	stored, err := versions.Text(ctx, tx, artifactID, number)
	if err != nil {
		return nil, false, fmt.Errorf("read document version %d: %w", number, err)
	}
	entry, err := buildApprovedCarry(number, stored.Text, stored.RendererVersion)
	if err != nil {
		return nil, false, skipUnreadableVersion(logger, artifactID, number, err)
	}
	room.keep(entry)
	return entry, true, nil
}

func approvedCarryReadsAs(ctx context.Context, artifactID string, number int, stored, markdown string, stamp *int, declared int) bool {
	if pmdoc.AdmitDeclared(declared) != nil {
		return false
	}
	room := approvedCarryRoom(ctx, artifactID)
	entry := room.get(number, pmdoc.ServedSchema())
	if entry == nil || entry.storedSum != sha256.Sum256([]byte(stored)) {
		var err error
		if entry, err = buildApprovedCarry(number, stored, stamp); err != nil {
			return false
		}
		room.keep(entry)
	}
	return pmdoc.SameRendering(entry.text, markdown)
}

func carryLayoutOf(rendered renderedTree) *pmdoc.Layout {
	if rendered.layout == nil || rendered.layout.Schema() != pmdoc.ServedSchema() {
		return nil
	}
	if _, held := rendered.layout.CarryAskNodes(); !held {
		return nil
	}
	return rendered.layout
}

func answeredCarryAskBlocks(ctx context.Context, tx pgx.Tx, shown versionAsks, closing map[string]bool) (map[string]bool, error) {
	var ids []string
	for id, node := range shown.nodes {
		if closing[id] || closesWithReadings(node) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	answers, err := readingAnswers(ctx, tx, ids, shown.rows, shown.sources)
	if err != nil {
		return nil, err
	}
	answered := make(map[string]bool, len(answers))
	for id, answer := range answers {
		if answer.answered {
			answered[id] = true
		}
	}
	return answered, nil
}

func carryVerdictFromBlocks(approved *approvedCarry, layout *pmdoc.Layout, markdown string, input carryInput, cases []carryCase) (string, bool, error) {
	if !approved.otherRenderer && !approved.rendersAsStored {
		return "", false, nil
	}
	compare := func(mask pmdoc.CarryMask) (pmdoc.CarryStream, pmdoc.CarryStream, error) {
		opts := pmdoc.CarryOptions{Mask: mask, ApproverAnswered: input.approverAnswered, Answered: input.answered, ApprovedMarks: approved.checkMarks}
		a, err := approved.layout.CarryStream(approved.text, opts)
		if err != nil {
			return a, pmdoc.CarryStream{}, err
		}
		opts.Version = true
		n, err := layout.CarryStream(markdown, opts)
		return a, n, err
	}
	var mask pmdoc.CarryMask
	for _, carried := range cases {
		mask |= carried.mask
	}
	a, n, err := compare(mask)
	if err != nil {
		return "", false, err
	}
	if !a.Took && !n.Took || !a.Equal(n) {
		return "", false, nil
	}
	standing := n.TypedIDs()
	for id := range a.TypedIDs() {
		if _, stands := standing[id]; !stands {
			return "", false, nil
		}
	}
	var changes []string
	for _, carried := range cases {
		if carried.mask == 0 {
			continue
		}
		a, n, err := compare(mask &^ carried.mask)
		if err != nil {
			return "", false, err
		}
		if a.Equal(n) {
			mask &^= carried.mask
		} else {
			changes = append(changes, carried.change)
		}
	}
	if len(changes) == 0 {
		return "", false, nil
	}
	if input.carriedTo > 0 {
		return strings.Join(changes, ", and ") + fmt.Sprintf(carriedChainReasonEnd, input.carriedTo), true, nil
	}
	return strings.Join(changes, ", and ") + carriedReasonEnd, true, nil
}

func carryNeedsWholeRender(err error) bool {
	var whole *pmdoc.CarryWholeError
	return errors.As(err, &whole)
}
