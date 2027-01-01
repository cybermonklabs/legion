//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
)

func servedBlockSchema(t *testing.T) (schema pmdoc.BlockSchema) {
	t.Helper()
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &schema); err != nil {
		t.Fatal(err)
	}
	return schema
}

func reversedCalloutSchema(t *testing.T) pmdoc.BlockSchema {
	t.Helper()
	reversed := servedBlockSchema(t)
	at := slices.IndexFunc(reversed.Types, func(typ pmdoc.BlockTypeSchema) bool { return typ.Name == "callout" })
	if at < 0 {
		t.Fatal("the schema has no callout")
	}
	slices.Reverse(reversed.Types[at].Attributes)
	return reversed
}

//nolint:paralleltest // it installs another block schema, which the whole process reads (pmdoctest.UseBlockSchema), and counts the document renders of the whole process (countRenders).
func TestASpliceDeclinesAfterASchemaInstall(t *testing.T) {
	served, reversed := servedBlockSchema(t), reversedCalloutSchema(t)
	const asServed, asReversed = `kind="note" title="Kept"`, `title="Kept" kind="note"`
	for _, install := range []struct {
		name    string
		schema  pmdoc.BlockSchema
		callout string
		renders int
	}{
		{"another schema", reversed, asReversed, 2},
		{"an equal schema", served, asServed, 0},
	} {
		for _, opened := range []bool{true, false} {
			when := "between two operations of one write"
			if opened {
				when = "while a page has the document open"
			}
			t.Run(fmt.Sprintf("%s installed %s", install.name, when), func(t *testing.T) {
				pmdoctest.UseBlockSchema(t, served)
				if err := pmdoc.Install(served); err != nil {
					t.Fatal(err)
				}
				service, artifactID := newTestService(t)
				service.settle = time.Hour
				holdRoomsResident(t, service)
				seedServiceText(t, service, artifactID, "First paragraph.\n\n:::callout{#kept "+asServed+"}\nBody.\n:::\n\nLast paragraph.\n")
				if !opened {
					closeDocumentRoom(t, service, artifactID)
				} else if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
					t.Fatalf("open the document: %v", err)
				}
				renders := countRenders(t)
				var version int
				if err := joinedWrite(service, func(ctx context.Context) error {
					if !opened {
						if err := applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "Last", With: "Final"})(ctx); err != nil {
							return fmt.Errorf("the operation before the install: %w", err)
						}
					}
					if err := pmdoc.Install(install.schema); err != nil {
						return err
					}
					before := len(renders())
					if err := applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "First", With: "Changed"})(ctx); err != nil {
						return fmt.Errorf("the operation after the install: %w", err)
					}
					if made := renders()[before:]; len(made) != install.renders {
						t.Errorf("the operation after the install rendered %d whole documents, want %d:\n%s", len(made), install.renders, renderedList(made))
					}
					if write := joinedLiveWrite(ctx, artifactID); write.cold == opened {
						t.Errorf("the write forked the stored document: %t, want %t", write.cold, !opened)
					}
					snapshot, err := service.SnapshotVersion(ctx, artifactID, reuseAgent)
					version = snapshot.Version.Number
					return err
				}); err != nil {
					t.Fatalf("commit the write: %v", err)
				}
				if stored := requireVersionIsTheCommittedDocument(t, service, artifactID, version); !strings.Contains(stored, install.callout) {
					t.Errorf("the document renders as %q, want its callout written with %s", stored, install.callout)
				}
			})
		}
	}
}

//nolint:paralleltest // it installs another block schema, which the whole process reads (pmdoctest.UseBlockSchema), and counts the document renders of the whole process (countRenders).
func TestAnEditAfterASchemaInstallTakesTheWholeWay(t *testing.T) {
	served, reversed := servedBlockSchema(t), reversedCalloutSchema(t)
	for _, opened := range []bool{false, true} {
		name := "of a stored document"
		if opened {
			name = "of an open document"
		}
		t.Run(name, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, served)
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			holdRoomsResident(t, service)
			seedServiceText(t, service, artifactID, "First paragraph.\n\n:::callout{#kept kind=\"note\" title=\"Kept\"}\nBody.\n:::\n\nLast paragraph.\n")
			if !opened {
				closeDocumentRoom(t, service, artifactID)
			} else if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
				t.Fatalf("open the document: %v", err)
			}
			prepared, err := loadEdit(context.Background(), service, artifactID)
			if err != nil {
				t.Fatalf("the load before the lock: %v", err)
			}
			pmdoctest.UseBlockSchema(t, reversed)
			renders, reads := countRenders(t), readForkReads(service)
			var version int
			if err := joinedWriteContext(prepared, service, func(ctx context.Context) error {
				if err := applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "First", With: "Changed"})(ctx); err != nil {
					return err
				}
				if got, want := readForkReads(service).minus(reads), (forkReads{read: 2}); got != want {
					t.Errorf("the edit after the install read its document %+v under the lock, want %+v: once before its change and once after", got, want)
				}
				if made := renders(); len(made) != 1 {
					t.Errorf("the edit after the install rendered %d whole documents, want one:\n%s", len(made), renderedList(made))
				}
				if write := joinedLiveWrite(ctx, artifactID); write.cold == opened {
					t.Errorf("the edit took the stored document: %t, want %t", write.cold, !opened)
				}
				snapshot, err := service.SnapshotVersion(ctx, artifactID, reuseAgent)
				version = snapshot.Version.Number
				return err
			}); err != nil {
				t.Fatalf("commit the edit: %v", err)
			}
			const callout = `title="Kept" kind="note"`
			if stored := requireVersionIsTheCommittedDocument(t, service, artifactID, version); !strings.Contains(stored, callout) {
				t.Errorf("the document renders as %q, want its callout written with %s", stored, callout)
			}
		})
	}
}
