package schemanodes

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type cancelAfterSchemaRead struct {
	Beginner
	cancel context.CancelFunc
}

func (s cancelAfterSchemaRead) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := s.Beginner.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return cancelAfterSchemaRollback{Tx: tx, cancel: s.cancel}, nil
}

type cancelAfterSchemaRollback struct {
	pgx.Tx
	cancel context.CancelFunc
}

func (tx cancelAfterSchemaRollback) Rollback(ctx context.Context) error {
	err := tx.Tx.Rollback(ctx)
	tx.cancel()
	return err
}

func TestSchemaInstallerCancelsBetweenReadAndPublication(t *testing.T) {
	database := storetest.Open(t)
	original := decodeSchema(t, pmdoc.SchemaJSON())
	pmdoctest.UseBlockSchema(t, original)
	addTheClaimType(t, t.Context(), database.Pool)
	before := bytes.Clone(pmdoc.SchemaJSON())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := InstallFromStore(ctx, cancelAfterSchemaRead{Beginner: database.Pool, cancel: cancel}); !errors.Is(err, context.Canceled) {
		t.Fatalf("store install returned %v, want cancellation after its read", err)
	}
	if !bytes.Equal(before, pmdoc.SchemaJSON()) || pmdoc.IsTypedBlock("claim") {
		t.Fatal("a store read that canceled before publication changed the schema")
	}
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	switches := 0
	installer := &Installer{Store: cancelAfterSchemaRead{Beginner: database.Pool, cancel: cancel}, OnSwitch: func() { switches++ }}
	if installer.reload(ctx) {
		t.Fatal("the installer reported a canceled publication as installed")
	}
	if switches != 0 || !bytes.Equal(before, pmdoc.SchemaJSON()) {
		t.Fatalf("a canceled reload published schema or callback state: switches=%d", switches)
	}
}

func TestSchemaInstallerUsesEffectiveContentForSwitches(t *testing.T) {
	database := storetest.Open(t)
	original := decodeSchema(t, pmdoc.SchemaJSON())
	pmdoctest.UseBlockSchema(t, original)
	stored, err := Read(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := pmdoc.Install(stored); err != nil {
		t.Fatal(err)
	}
	for typeIndex := range stored.Types {
		for attributeIndex := range stored.Types[typeIndex].Attributes {
			attribute := &stored.Types[typeIndex].Attributes[attributeIndex]
			if attribute.Markdown == nil {
				visible := true
				attribute.Markdown = &visible
			}
		}
	}
	if err := pmdoc.Install(stored); err != nil {
		t.Fatal(err)
	}
	before := bytes.Clone(pmdoc.SchemaJSON())
	beforeContext := pmdoc.CurrentSchemaContext()
	switches := 0
	installer := &Installer{Store: database.Pool, OnSwitch: func() { switches++ }}
	if !installer.reload(t.Context()) {
		t.Fatal("an equal-effective store schema failed to install")
	}
	if switches != 0 || !beforeContext.EqualEffective(pmdoc.CurrentSchemaContext()) {
		t.Fatalf("equal-effective reinstall switched validity: callbacks=%d", switches)
	}
	if bytes.Equal(before, pmdoc.SchemaJSON()) {
		t.Fatal("the equal-effective control did not change the served JSON spelling")
	}
	version := pmdoc.SchemaVersion()
	if _, err := database.Pool.Exec(t.Context(), `
		update graph_nodes set attributes = jsonb_set(attributes, '{content}', '"paragraph+"'::jsonb)
		where kind = $1 and id = 'callout'
	`, KindSupertag); err != nil {
		t.Fatal(err)
	}
	if !installer.reload(t.Context()) || switches != 1 || pmdoc.SchemaVersion() != version {
		t.Fatalf("same-integer content switch: callbacks=%d version=%d want one at %d", switches, pmdoc.SchemaVersion(), version)
	}
	if !installer.reload(t.Context()) || switches != 1 {
		t.Fatalf("equal content reinstalled with %d callbacks, want one total", switches)
	}
}
