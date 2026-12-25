package catalogstore_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/catalogstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEveryViewSequenceAndTypeHasOneOwner(t *testing.T) {
	t.Run("scratch schema", func(t *testing.T) {
		ctx := testwait.Context(t)
		db := storetest.OpenFrom(t, "schema-object-owner-fixture", func(dsn string) error {
			conn, err := pgx.Connect(ctx, dsn)
			if err != nil {
				return err
			}
			defer conn.Close(ctx)
			_, err = conn.Exec(ctx, `
				create extension if not exists vector;
				create table entries (id bigserial, counter bigint generated always as identity);
				create view plain_view as select id from entries;
				create materialized view materialized_view as select id from entries;
				create sequence free_sequence;
				-- An extension's sequence needs no owner file. The test role owns this extension, so it
				-- can add a sequence to it.
				create schema extension_objects;
				create extension tsm_system_rows schema extension_objects;
				create sequence extension_sequence;
				alter extension tsm_system_rows add sequence extension_sequence;
				create sequence attached_sequence owned by entries.id;
				create type entry_kind as enum ('first');
				create type entry_pair as (id bigint, label text);
				create domain entry_name as text check (length(value) > 0);
				create domain entry_labels as text[];`)
			return err
		})
		live := readObjectInventory(t, ctx, db.Pool)
		const views = "views: [materialized_view, plain_view]\n"
		const sequences = "sequences: [free_sequence]\n"
		const types = "types: [entry_kind, entry_labels, entry_name, entry_pair]\n"
		const all = views + sequences + types
		for _, row := range []struct{ name, alpha, beta, diagnostic string }{
			{"all listed", all, "", ""},
			{"view listed by a different owner than its table", "views: [materialized_view]\n" + sequences + types, "views: [plain_view]\n",
				`view "plain_view" is listed by "beta" but reads tables owned by "alpha"`},
			{"missing owner for domain over an array", views + sequences + "types: [entry_kind, entry_name, entry_pair]\n", "",
				"types and domains without owner files: entry_labels"},
			{"missing view owner", sequences + types, "", "views without owner files: materialized_view, plain_view"},
			{"missing sequence owner", views + types, "", "sequences without owner files: free_sequence"},
			{"missing type and domain owners", views + sequences, "", "types and domains without owner files: entry_kind, entry_labels, entry_name, entry_pair"},
			{"view absent from catalog", "views: [gone_view, materialized_view, plain_view]\n" + sequences + types, "", "owner entries without catalog views: gone_view"},
			{"sequence absent from catalog", views + "sequences: [free_sequence, gone_sequence]\n" + types, "", "owner entries without catalog sequences: gone_sequence"},
			{"type absent from catalog", views + sequences + "types: [entry_kind, entry_labels, entry_name, entry_pair, gone_type]\n", "", "owner entries without catalog types and domains: gone_type"},
			{"column already owns the sequence", views + "sequences: [attached_sequence, entries_counter_seq, entries_id_seq, free_sequence]\n" + types, "", "sequences listed in owner files but owned by a column: attached_sequence, entries_counter_seq, entries_id_seq"},
			{"duplicate view", all, "views: [plain_view]\n", `owners/beta.yaml: view "plain_view" is already named in owners/alpha.yaml`},
			{"duplicate sequence", all, "sequences: [free_sequence]\n", `owners/beta.yaml: sequence "free_sequence" is already named in owners/alpha.yaml`},
			{"duplicate type", all, "types: [entry_name]\n", `owners/beta.yaml: type "entry_name" is already named in owners/alpha.yaml`},
			{"unknown owner field", all + "roles: []\n", "", "field roles not found"},
		} {
			t.Run(row.name, func(t *testing.T) {
				owners := fstest.MapFS{
					"alpha.yaml": {Data: []byte("owner: alpha\n" + row.alpha)},
					"beta.yaml":  {Data: []byte("owner: beta\n" + row.beta)},
				}
				set, err := tables.LoadRecords(fstest.MapFS{}, owners)
				if err == nil {
					set.Records["entries"] = tables.Record{Table: "entries", Owner: "alpha"}
					err = live.check(set)
				}
				wantError(t, err, row.diagnostic)
			})
		}
	})
	t.Run("migrated schema", func(t *testing.T) {
		db := storetest.Open(t)
		live := readObjectInventory(t, testwait.Context(t), db.Pool)
		set := loadRecords(t)
		if err := live.check(set); err != nil {
			t.Fatal(err)
		}
		if owner := set.ViewOwners["graph_edges"]; owner != "graph" {
			t.Errorf("graph_edges owner = %q, want graph", owner)
		}
		for _, view := range live.views {
			t.Logf("view %s: %s", view.Name, set.ViewOwners[view.Name])
		}
		for _, seq := range live.sequences {
			if !seq.TableOwned {
				t.Logf("free sequence %s: %s", seq.Name, set.SequenceOwners[seq.Name])
			}
		}
		for _, typ := range live.types {
			t.Logf("type or domain %s: %s", typ.Name, set.TypeOwners[typ.Name])
		}
		t.Logf("%d types and domains", len(live.types))
	})
}

type objectInventory struct {
	views     []catalogstore.View
	sequences []catalogstore.Sequence
	types     []catalogstore.Type
}

func readObjectInventory(t *testing.T, ctx context.Context, db catalogstore.DB) objectInventory {
	t.Helper()
	views, err := catalogstore.ReadViews(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	sequences, err := catalogstore.ReadSequences(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	types, err := catalogstore.ReadTypes(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	return objectInventory{views, sequences, types}
}

func (live objectInventory) check(set *tables.Set) error {
	var viewOwnershipErrors []error
	views := make(map[string]bool, len(live.views))
	for _, view := range live.views {
		views[view.Name] = true
		listed := set.ViewOwners[view.Name]
		if owner := viewTableOwner(view.Tables, set.Records); listed != "" && owner != "" && owner != listed {
			viewOwnershipErrors = append(viewOwnershipErrors, fmt.Errorf("view %q is listed by %q but reads tables owned by %q", view.Name, listed, owner))
		}
	}
	sequences := make(map[string]bool, len(live.sequences))
	for _, seq := range live.sequences {
		sequences[seq.Name] = !seq.TableOwned
	}
	types := make(map[string]bool, len(live.types))
	for _, typ := range live.types {
		types[typ.Name] = true
	}
	return errors.Join(checkObjectOwnerList("views", views, set.ViewOwners),
		checkObjectOwnerList("sequences", sequences, set.SequenceOwners),
		checkObjectOwnerList("types and domains", types, set.TypeOwners), errors.Join(viewOwnershipErrors...))
}

func viewTableOwner(names []string, records map[string]tables.Record) string {
	var owner string
	for _, name := range names {
		next := records[name].Owner
		if next == "" || owner != "" && next != owner {
			return ""
		}
		owner = next
	}
	return owner
}

// A false catalog entry is a sequence with a column owner, not a missing sequence.
func checkObjectOwnerList(kind string, live map[string]bool, listed map[string]string) error {
	var missing, extra, attached []string
	for name, needsOwner := range live {
		if needsOwner && listed[name] == "" {
			missing = append(missing, name)
		}
	}
	for name := range listed {
		if needsOwner, exists := live[name]; !exists {
			extra = append(extra, name)
		} else if !needsOwner {
			attached = append(attached, name)
		}
	}
	return errors.Join(inventoryErrors(kind+" without owner files", missing, "owner entries without catalog "+kind, extra),
		inventoryErrors(kind+" listed in owner files but owned by a column", attached, "", nil))
}
