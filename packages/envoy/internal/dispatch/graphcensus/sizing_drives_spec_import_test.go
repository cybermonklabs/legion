package graphcensus

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
	"github.com/sjawhar/envoy/internal/dispatch/specstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// specImportDrive is the drive of the import of an approved level (specstore.Import).
const specImportDrive = "specstore/import.go#Import"

// specImport imports level into the approved spec of drive/spec in SPEC, in a transaction of its
// own, as api's importLevel runs it, and answers what it wrote and held.
func specImport(t *testing.T, database *store.Store, level specstore.Level) specstore.Imported {
	t.Helper()
	ctx := context.Background()
	const issue = "<level>"
	var imported specstore.Imported
	specTx(t, database, "import the level of "+specRepo, func(tx pgx.Tx) error {
		var err error
		imported, err = specstore.Import(ctx, tx, specstore.ImportInput{
			Project: specProject, Repo: specRepo, Issue: issue, Level: level, Who: specAuthor,
			Provenance: specstore.Provenance{Act: specstore.ActImport, Issue: issue, Person: specAuthor},
		})
		return err
	})
	return imported
}

// specImportDrives is the drive of the import of an approved level (specstore.Import) of
// drive/spec in SPEC, over a database of its own. Its Ready imports the level as its first approval
// read it: the component billing, and the statement a-bill-is-owned, whose notes give no kind, so
// the import holds it. Its drive imports the level again once the person approved its notes, as an
// import run again after a failure reads it: billing, left as the approved spec holds it, the
// component invoicing, a-bill-is-owned, whose notes now give its kind, and an-invoice-is-owned,
// whose notes give none.
func specImportDrives(t *testing.T) []StoreDrive {
	t.Helper()
	database := storetest.Open(t)
	billing := specgraph.Component{ID: "billing", Name: "Billing", Purpose: "It bills each order."}
	return []StoreDrive{{
		// invoicing's first version, which the term spec_component counts; a-bill-is-owned's,
		// which spec_node and spec_version count, with its hold stated gone, which
		// spec_hold_cleared counts; and the hold of an-invoice-is-owned, its node with its
		// visibility, state and project and its hold value, which spec_hold counts.
		Name: specImportDrive, Database: database, Sites: []string{specImportDrive},
		Ready: func(t *testing.T) {
			if imported := specImport(t, database, specstore.Level{
				Statements: []specstore.LevelStatement{{ID: "a-bill-is-owned", Text: "A bill is owned."}},
				Components: []specgraph.Component{billing},
			}); len(imported.Written) != 1 || len(imported.Held) != 1 {
				t.Fatalf("the first import wrote %+v and held %+v, want billing written and a-bill-is-owned held",
					imported.Written, imported.Held)
			}
		},
		Drive: func(t *testing.T) {
			if imported := specImport(t, database, specstore.Level{
				Statements: []specstore.LevelStatement{
					{ID: "a-bill-is-owned", Text: "A bill is owned.", Kind: "behavior", About: []string{"billing"}, Noted: true},
					{ID: "an-invoice-is-owned", Text: "An invoice is owned."},
				},
				Components: []specgraph.Component{billing, {ID: "invoicing", Name: "Invoicing", Purpose: "It invoices each bill."}},
			}); len(imported.Written) != 2 || len(imported.Held) != 1 {
				t.Fatalf("the import wrote %+v and held %+v, want invoicing and a-bill-is-owned written and an-invoice-is-owned held",
					imported.Written, imported.Held)
			}
		},
		Counts: map[StoredKind][]string{
			{specstore.KindNode, graphstore.AttributeVisibility}: {"spec_node", "spec_component"},
			{specstore.KindNode, graphstore.AttributeState}:      {"spec_node", "spec_component"},
			{specstore.KindNode, graphstore.AttributeProject}:    {"spec_node", "spec_component"},
			{specstore.KindNode, specstore.AttributeVersion}:     {"spec_version", "spec_component"},
			{specstore.KindHold, graphstore.AttributeVisibility}: {"spec_hold"},
			{specstore.KindHold, graphstore.AttributeState}:      {"spec_hold", "spec_hold_cleared"},
			{specstore.KindHold, graphstore.AttributeProject}:    {"spec_hold"},
			{specstore.KindHold, specstore.AttributeHold}:        {"spec_hold"},
		},
	}}
}
