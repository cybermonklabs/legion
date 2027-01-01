//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

const (
	sizedTaskDocument = "First paragraph.\n\n:::plan_task{#task size=\"30\"}\nWork.\n:::\n\n" +
		":::check{#c-first " + firstCheck + "}\n" + firstWords + "\n:::\n"
	versionStep      = 2
	editsCarryStep   = 3
	uploadsCarryStep = 1
)

func taskSizeSpelling(creatable bool) string {
	if creatable {
		return ` size="30"}`
	}
	return ` size="30m"}`
}

func installDuringOrBefore(t *testing.T, service *Service, overtaken bool, step int, schema pmdoc.BlockSchema) func(later int) {
	t.Helper()
	if !overtaken {
		installNow(t, service, schema)
		return func(int) {}
	}
	steps, installed := 0, false
	service.OnWriteStepForTest(func(*Ledger) { steps++ })
	service.OnWriteSchemaCheckForTest(func() {
		if steps == step && !installed {
			installed = true
			if err := pmdoc.Install(schema); err != nil {
				t.Errorf("install the schema at the check of step %d: %v", step, err)
			}
		}
	})
	clearHooks := func() {
		service.OnWriteStepForTest(nil)
		service.OnWriteSchemaCheckForTest(nil)
	}
	testcleanup.Add(t, clearHooks)
	return func(later int) {
		t.Helper()
		clearHooks()
		if !installed || steps != step+later {
			t.Fatalf("the write ran %d steps and the install landed = %t, want it in step %d with %d steps after it", steps, installed, step, later)
		}
	}
}

func requireRoomLoaded(t *testing.T, service *Service, id string, resident bool) {
	t.Helper()
	if resident {
		if err := service.warmLiveDocument(context.Background(), id); err != nil {
			t.Fatalf("load the room: %v", err)
		}
	}
	if held := service.roomHeld(id); held != resident {
		t.Fatalf("the document's room is loaded = %t before the write, want %t", held, resident)
	}
}

func approvedSizedTask(t *testing.T, approvedCreatable bool) (*store.Store, *Service, string, string) {
	t.Helper()
	pmdoctest.UseBlockSchema(t, sizeSchema(t, true))
	database, service, id := seededChecksDocument(t, sizedTaskDocument)
	installNow(t, service, sizeSchema(t, approvedCreatable))
	if err := editAndName(service, id, model.EditOp{Op: "replace", Find: "First paragraph.", With: "First paragraph, approved."}); err != nil {
		t.Fatalf("write the version that is approved: %v", err)
	}
	number, approved := newestVersion(t, service, id)
	if number != 2 || !strings.Contains(approved, taskSizeSpelling(approvedCreatable)) {
		t.Fatalf("version %d holds %q, want version 2 with the task spelled%s", number, approved, taskSizeSpelling(approvedCreatable))
	}
	approveStoredVersion(t, database, id, number, "alice")
	return database, service, id, approved
}

func withMarksGained(approved string, approvedCreatable, creatable bool) string {
	spelled := strings.Replace(approved, taskSizeSpelling(approvedCreatable), taskSizeSpelling(creatable), 1)
	return strings.Replace(spelled, "{#c-first "+firstCheck+"}", "{#c-first "+firstCheck+gainedMarks+"}", 1)
}

type writeRecord struct {
	versions, updates int
	events, reviews   string
}

func readWriteRecord(t *testing.T, service *Service, id string) writeRecord {
	t.Helper()
	var rows writeRecord
	rows.versions, rows.updates = documentRowCounts(t, service, id)
	if err := service.store.Pool.QueryRow(context.Background(), `
		select coalesce((select string_agg(type || ' ' || stored, ', ' order by type)
		                 from (select type, count(*) as stored from events group by type) counted), ''),
		       coalesce((select string_agg(concat_ws(' ', version, state, actor->>'id', 'carries', coalesce(carries_version::text, 'none'), reason), '; ' order by version, created_at)
		                 from artifact_reviews where artifact_id = $1), '')
	`, id).Scan(&rows.events, &rows.reviews); err != nil {
		t.Fatalf("read the stored events and reviews: %v", err)
	}
	return rows
}

func requireRowsOfTheWriteMadeAfterTheInstall(t *testing.T, write func(t *testing.T, overtaken bool) writeRecord) {
	t.Helper()
	var overtaken, later writeRecord
	t.Run("the install overtakes the write", func(t *testing.T) { overtaken = write(t, true) })
	t.Run("the write follows the install", func(t *testing.T) { later = write(t, false) })
	if overtaken != later {
		t.Errorf("the overtaken write left\n  %+v\nwant what the same write leaves after the install\n  %+v", overtaken, later)
	}
}

func formChecksOf(carries bool) int {
	if carries {
		return 1
	}
	return 0
}

func requireCarryDecided(t *testing.T, database *store.Store, id string, carries bool) {
	t.Helper()
	wantReviews, wantApprovals := 1, 0
	if carries {
		wantReviews, wantApprovals = 2, 1
	}
	if reviews, approvals := carriedReviews(t, database, id); reviews != wantReviews || approvals != wantApprovals {
		t.Errorf("the carry left %d reviews and %d artifact.approved events, want the %d and %d that the installed schema decides", reviews, approvals, wantReviews, wantApprovals)
		return
	}
	if carries {
		requireCarriesVersion(t, database, id, 3, 2)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnInstallInTheVersionStepStoresTheInstalledSchemasWholeRender(t *testing.T) {
	for _, creatable := range []bool{true, false} {
		for _, resident := range []bool{true, false} {
			t.Run(fmt.Sprintf("size becomes creatable %t, room loaded %t", creatable, resident), func(t *testing.T) {
				requireRowsOfTheWriteMadeAfterTheInstall(t, func(t *testing.T, overtaken bool) writeRecord {
					return editAcrossAVersionStepInstall(t, creatable, resident, overtaken)
				})
			})
		}
	}
}

func editAcrossAVersionStepInstall(t *testing.T, creatable, resident, overtaken bool) writeRecord {
	t.Helper()
	pmdoctest.UseBlockSchema(t, sizeSchema(t, true))
	_, service, id := seededChecksDocument(t, sizedTaskDocument)
	installNow(t, service, sizeSchema(t, !creatable))
	requireRoomLoaded(t, service, id, resident)

	requireLanded := installDuringOrBefore(t, service, overtaken, versionStep, sizeSchema(t, creatable))
	if err := editAndName(service, id, model.EditOp{Op: "replace", Find: "First paragraph.", With: "First paragraph, edited."}); err != nil {
		t.Fatalf("the edit answered %v, want it taken", err)
	}
	requireLanded(0)

	rows := readWriteRecord(t, service, id)
	_, stored := newestVersion(t, service, id)
	tree := liveTree(t, service, id)
	whole, err := documentMarkdown(tree)
	if err != nil {
		t.Fatal(err)
	}
	if stored != whole || !strings.Contains(stored, taskSizeSpelling(creatable)) {
		t.Errorf("the version stored %q, want the whole render under the installed schema %q", stored, whole)
	}
	if parsed, err := pmdoc.ParseRendering(stored); err != nil || !parsed.Equal(tree) {
		t.Errorf("the stored version %q parses back as another document (%v)", stored, err)
	}
	return rows
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnInstallInAnEditsApprovalCarryStoresWhatTheRepeatDecides(t *testing.T) {
	for _, creatable := range []bool{true, false} {
		for _, approvedUnderInstalled := range []bool{true, false} {
			for _, resident := range []bool{true, false} {
				t.Run(fmt.Sprintf("size becomes creatable %t, approved under the installed schema %t, room loaded %t", creatable, approvedUnderInstalled, resident), func(t *testing.T) {
					requireRowsOfTheWriteMadeAfterTheInstall(t, func(t *testing.T, overtaken bool) writeRecord {
						return editAcrossACarryInstall(t, creatable, approvedUnderInstalled, resident, overtaken)
					})
				})
			}
		}
	}
}

func editAcrossACarryInstall(t *testing.T, creatable, approvedUnderInstalled, resident, overtaken bool) writeRecord {
	t.Helper()
	approvedCreatable := creatable == approvedUnderInstalled
	database, service, id, approved := approvedSizedTask(t, approvedCreatable)
	installNow(t, service, sizeSchema(t, !creatable))
	requireRoomLoaded(t, service, id, resident)

	requireLanded := installDuringOrBefore(t, service, overtaken, editsCarryStep, sizeSchema(t, creatable))
	if err := joinedWrite(service, func(ctx context.Context) error {
		if err := service.applyLive(ctx, id, schemaInstallReplayActor, gainCheckMarks); err != nil {
			return err
		}
		_, err := service.SnapshotVersion(ctx, id, schemaInstallReplayActor)
		return err
	}); err != nil {
		t.Fatalf("the edit answered %v, want it taken", err)
	}
	requireLanded(formChecksOf(approvedUnderInstalled))

	want := withMarksGained(approved, approvedCreatable, creatable != overtaken)
	if number, stored := newestVersion(t, service, id); number != 3 || stored != want {
		t.Errorf("version %d holds %q, want version 3 with the text that its own step stored %q", number, stored, want)
	}
	requireCarryDecided(t, database, id, approvedUnderInstalled)
	return readWriteRecord(t, service, id)
}

func gainCheckMarks(doc *crdt.Doc, _ pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) error {
	fragment := doc.GetXmlFragment(fragmentName)
	want, err := pmdoc.Read(fragment)
	if err != nil {
		return err
	}
	attributes := blockByID(want, "c-first").Attrs.Block
	attributes["subject"], attributes["program"] = "production", "dispatch"
	transact(func(txn *crdt.Transaction) { err = pmdoc.Update(txn, fragment, want) })
	return err
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnInstallInAColdUploadsApprovalCarryStoresWhatTheRepeatDecides(t *testing.T) {
	for _, creatable := range []bool{true, false} {
		for _, approvedUnderInstalled := range []bool{true, false} {
			t.Run(fmt.Sprintf("size becomes creatable %t, approved under the installed schema %t", creatable, approvedUnderInstalled), func(t *testing.T) {
				requireRowsOfTheWriteMadeAfterTheInstall(t, func(t *testing.T, overtaken bool) writeRecord {
					return uploadAcrossACarryInstall(t, creatable, approvedUnderInstalled, overtaken)
				})
			})
		}
	}
}

func uploadAcrossACarryInstall(t *testing.T, creatable, approvedUnderInstalled, overtaken bool) writeRecord {
	t.Helper()
	approvedCreatable := creatable == approvedUnderInstalled
	database, service, id, approved := approvedSizedTask(t, approvedCreatable)
	installNow(t, service, sizeSchema(t, !creatable))
	requireRoomLoaded(t, service, id, false)
	uploaded := withMarksGained(approved, approvedCreatable, !creatable)

	requireLanded := installDuringOrBefore(t, service, overtaken, uploadsCarryStep, sizeSchema(t, creatable))
	read, err := pmdoc.ParseRendering(uploaded)
	if err != nil {
		t.Fatalf("read the uploaded text: %v", err)
	}
	if err := joinedCommit(t, service, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1, 3, $2, '[{"kind":"user","id":"alice"}]')
		`, id, uploaded); err != nil {
			t.Fatalf("write the uploaded version: %v", err)
		}
		return CarryUploadedApproval(ctx, tx, service.events, formKept, id, 3, uploaded, read)
	}); err != nil {
		t.Fatalf("the upload answered %v, want it taken", err)
	}
	requireLanded(formChecksOf(approvedUnderInstalled))

	if service.roomHeld(id) {
		t.Error("the upload's carry loaded the document's room")
	}
	if number, stored := newestVersion(t, service, id); number != 3 || stored != uploaded {
		t.Errorf("version %d holds %q, want version 3 with the uploaded text %q", number, stored, uploaded)
	}
	requireCarryDecided(t, database, id, approvedUnderInstalled)
	return readWriteRecord(t, service, id)
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAStepAfterAnInstallInTheVersionStepUsesNoOlderRendering(t *testing.T) {
	for _, resident := range []bool{true, false} {
		t.Run(fmt.Sprintf("room loaded %t", resident), func(t *testing.T) {
			t.Run("another version", func(t *testing.T) {
				service, id := editVersionInstallAnd(t, resident, func(ctx context.Context, service *Service, id string) error {
					_, err := service.NamedVersion(ctx, id, "Named again", schemaInstallReplayActor)
					return err
				})
				if number, stored := newestVersion(t, service, id); number != 3 || !strings.Contains(stored, taskSizeSpelling(true)) {
					t.Errorf("version %d holds %q, want version 3 with the task spelled%s", number, stored, taskSizeSpelling(true))
				}
			})
			t.Run("a comment", func(t *testing.T) {
				service, id := editVersionInstallAnd(t, resident, func(ctx context.Context, service *Service, id string) error {
					_, err := service.MarkQuote(ctx, id, MarkSpec{Kind: MarkComment, ID: "c-after-install", By: schemaInstallReplayActor}, "edited", nil)
					return err
				})
				var changed bool
				if err := service.store.Pool.QueryRow(context.Background(), `
					select content_changed from doc_updates where artifact_id = $1 order by version desc limit 1
				`, id).Scan(&changed); err != nil {
					t.Fatalf("read the comment's update: %v", err)
				}
				if changed {
					t.Error("the comment's update is stored as a change of the content")
				}
			})
		})
	}
}

func editVersionInstallAnd(t *testing.T, resident bool, step func(ctx context.Context, service *Service, id string) error) (*Service, string) {
	t.Helper()
	pmdoctest.UseBlockSchema(t, sizeSchema(t, true))
	_, service, id := seededChecksDocument(t, sizedTaskDocument)
	installNow(t, service, sizeSchema(t, false))
	requireRoomLoaded(t, service, id, resident)

	requireLanded := installDuringOrBefore(t, service, true, versionStep, sizeSchema(t, true))
	if err := joinedWrite(service, func(ctx context.Context) error {
		if err := applyOps(service, id, schemaInstallReplayActor, model.EditOp{Op: "replace", Find: "First paragraph.", With: "First paragraph, edited."})(ctx); err != nil {
			return err
		}
		if _, err := service.NamedVersion(ctx, id, "Named across the install", schemaInstallReplayActor); err != nil {
			return err
		}
		return step(ctx, service, id)
	}); err != nil {
		t.Fatalf("the write answered %v, want it taken", err)
	}
	requireLanded(1)
	return service, id
}
