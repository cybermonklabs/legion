//go:build testhooks

package docs

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newExcerptSchemaRetryService(t *testing.T, markdown string) (*Service, string, int, *clocktest.Fake, *storetest.LockedLog) {
	t.Helper()
	database := storetest.Open(t)
	id := createDocument(t, database, "# First")
	fake := clocktest.New(time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC))
	logs, logger := testLogger(slog.LevelWarn)
	deps := testServiceDeps(database)
	deps.Clock, deps.Logger, deps.Settle = fake, logger, time.Hour
	service := newSeamService(t, deps)
	service.SetFormGate(formKept)
	holdRoomsResident(t, service)
	seedServiceText(t, service, id, markdown)
	newRoomPeer(t, service, id, 1, reuseAlice, nil)
	settleCurrentGeneration(t, service, id)
	version, _ := newestVersion(t, service, id)
	for _, statement := range []string{
		`update refs set excerpt_version = null where from_kind = 'artifact' and from_id = $1`,
		`delete from reference_excerpt_freshness where artifact_id = $1::uuid`,
		`delete from reference_excerpt_backoff where artifact_id = $1::uuid`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement, id); err != nil {
			t.Fatalf("leave the document's excerpts owed: %v", err)
		}
	}
	if drifted, err := refs.DriftedExcerptsAt(t.Context(), database.Pool, referenceExcerptBatch, service.excerptMoment()); err != nil || len(drifted) != 1 || drifted[0].FromID != id || drifted[0].Version != version {
		t.Fatalf("the excerpt drift = %+v (%v), want only %s at version %d", drifted, err, id, version)
	}
	return service, id, version, fake, logs
}

func requireOvertakenExcerptUncounted(t *testing.T, service *Service, id string, logs *storetest.LockedLog) {
	t.Helper()
	if !isOwed(t, service.store, id) || excerptFreshnessOf(t, service.store, id) != nil {
		t.Error("the overtaken excerpt attempt cleared its owed mention or recorded freshness")
	}
	if version, attempts := backoffAttempts(t, service.store, id); version != 0 || attempts != 0 {
		t.Errorf("the overtaken excerpt attempt left backoff version %d, attempts %d, want no backoff", version, attempts)
	}
	if logged := linesHolding(logs.String(), "dispatch: reference excerpt reconciliation"); logged != "" {
		t.Errorf("the overtaken excerpt attempt logged a reconciliation failure, want none:\n%s", logged)
	}
}

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestTheExcerptWorkerRetriesAnOvertakenOnlyDocumentWithoutAnotherWake(t *testing.T) {
	for _, stage := range []string{"during_read", "before_commit"} {
		t.Run(stage, func(t *testing.T) {
			useCalloutKindUncreatable(t)
			service, id, version, fake, logs := newExcerptSchemaRetryService(t, "Read dispatch://DOC-1 here.\n")
			creatable := pmdoctest.CalloutKindCreatableSince(t, 1)
			uncreatable := pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)
			builds := 0
			if stage == "during_read" {
				if err := pmdoc.Install(creatable); err != nil {
					t.Fatalf("invalidate the resident read: %v", err)
				}
				service.OnResidentBuildForTest(func(room string) {
					if room != id {
						return
					}
					builds++
					schema := uncreatable
					if builds == 2 {
						schema = creatable
					}
					if builds <= 2 {
						if err := pmdoc.Install(schema); err != nil {
							t.Errorf("overtake resident read %d: %v", builds, err)
						}
					}
				})
				testcleanup.Add(t, func() { service.OnResidentBuildForTest(nil) })
			} else {
				var install sync.Once
				service.beforeIndexCheck = func(owner string) {
					if owner == id {
						install.Do(func() {
							if err := pmdoc.Install(creatable); err != nil {
								t.Errorf("overtake the excerpt commit: %v", err)
							}
						})
					}
				}
			}
			waits := observeExcerptLoop(t, service)
			retry := fake.Now().Add(referenceExcerptSchedule.minGap)
			if report := testwait.Receive(t, "the overtaken only document's worker retry deadline", waits); !report.armed || !report.at.Equal(retry) {
				t.Fatalf("the overtaken only document's worker retry deadline = %+v, want a deadline at %v without another wake", report, retry)
			}
			requireOvertakenExcerptUncounted(t, service, id, logs)
			if stage == "during_read" && builds != 3 {
				t.Fatalf("the overtaken read built %d times, want its read and one more after each of two installs", builds)
			}
			service.OnResidentBuildForTest(nil)
			served := pmdoc.ServedSchema()
			requireDueAt(t, fake, "the overtaken document's worker retry", retry)
			fake.Advance(time.Nanosecond)
			if report := testwait.Receive(t, "the worker's retry to complete without another wake", waits); report.armed {
				t.Fatalf("after its retry the excerpt worker waits at %+v, want no remaining work", report)
			}
			if isOwed(t, service.store, id) {
				t.Error("the worker's retry left the only document owed")
			}
			if freshness := excerptFreshnessOf(t, service.store, id); freshness == nil || *freshness != version {
				t.Errorf("the worker's retry recorded freshness %v, want version %d", freshness, version)
			}
			var text string
			var recorded int
			if err := service.store.Pool.QueryRow(t.Context(), `select excerpt_text, excerpt_version from refs where from_kind = 'artifact' and from_id = $1`, id).Scan(&text, &recorded); err != nil || text != "Read dispatch://DOC-1 here." || recorded != version {
				t.Errorf("the worker's retry stored excerpt %q at version %d (%v), want the mention at version %d", text, recorded, err, version)
			}
			if schema, held := residentEntrySchema(t, service, service.srv.GetDoc(id)); !held || schema != served {
				t.Errorf("the worker's retry read under schema %d (held %t), want installed schema %d", schema.Serial(), held, served.Serial())
			}
			if backoff, attempts := backoffAttempts(t, service.store, id); backoff != 0 || attempts != 0 {
				t.Errorf("the worker's retry left backoff version %d, attempts %d, want none", backoff, attempts)
			}
		})
	}
}

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAnExcerptReadAnInstallRespellsCountsNoFailureBeforeTheStablePass(t *testing.T) {
	for _, renderer := range []struct {
		name  string
		stamp int
	}{
		{name: "current_renderer", stamp: pmdoc.RendererVersion},
		{name: "older_renderer", stamp: pmdoc.RendererVersion - 1},
	} {
		t.Run(renderer.name, func(t *testing.T) {
			useCalloutKindUncreatable(t)
			service, id, version, fake, logs := newExcerptSchemaRetryService(t, ":::callout{#c1}\nRead dispatch://DOC-1 here.\n:::\n")
			if _, err := service.store.Pool.Exec(t.Context(), `update artifact_versions set renderer_version = $2 where artifact_id = $1 and number = $3`, id, renderer.stamp, version); err != nil {
				t.Fatalf("set the stored renderer stamp: %v", err)
			}
			var stored string
			var stamp int
			if err := service.store.Pool.QueryRow(t.Context(), `select markdown, renderer_version from artifact_versions where artifact_id = $1 and number = $2`, id, version).Scan(&stored, &stamp); err != nil || stamp != renderer.stamp || strings.Contains(stored, calloutKindDefault) {
				t.Fatalf("the version before the install = %q, renderer %d (%v), want the old spelling with renderer %d", stored, stamp, err, renderer.stamp)
			}
			creatable := pmdoctest.CalloutKindCreatableSince(t, 1)
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+2)); err != nil {
				t.Fatalf("invalidate the resident read without changing its spelling: %v", err)
			}
			builds := 0
			service.OnResidentBuildForTest(func(room string) {
				if room != id {
					return
				}
				builds++
				if builds == 1 {
					if err := pmdoc.Install(creatable); err != nil {
						t.Errorf("respell the excerpt's document during its read: %v", err)
					}
				}
			})
			testcleanup.Add(t, func() { service.OnResidentBuildForTest(nil) })
			if next := service.reconcileExcerptPass(t.Context(), referenceExcerptSchedule); !next.Equal(fake.Now()) {
				t.Errorf("the respelled excerpt attempt requests its next pass at %v, want now, %v", next, fake.Now())
			}
			if builds != 2 {
				t.Fatalf("the respelled excerpt read built %d times, want its first spelling and its installed spelling", builds)
			}
			requireOvertakenExcerptUncounted(t, service, id, logs)
			service.OnResidentBuildForTest(nil)
			markdown, _, err := service.TextWithBlocks(t.Context(), id)
			if err != nil || !strings.Contains(markdown, calloutKindDefault) || markdown == stored {
				t.Fatalf("the installed schema reads %q (%v), want a callout spelling different from stored %q", markdown, err, stored)
			}
			if documents, full, err := service.ReconcileReferenceExcerpts(t.Context()); err != nil || documents != 1 || full {
				t.Fatalf("the stable-schema excerpt pass = %d documents, full %t (%v), want 1", documents, full, err)
			}
			if isOwed(t, service.store, id) {
				t.Error("the stable-schema excerpt pass left the document owed")
			}
			if freshness := excerptFreshnessOf(t, service.store, id); freshness == nil || *freshness != version {
				t.Errorf("the stable-schema excerpt pass recorded freshness %v, want version %d", freshness, version)
			}
			var text string
			if err := service.store.Pool.QueryRow(t.Context(), `select excerpt_text from refs where from_kind = 'artifact' and from_id = $1`, id).Scan(&text); err != nil || text != "Read dispatch://DOC-1 here." {
				t.Errorf("the stable-schema excerpt pass stored excerpt %q (%v), want the installed schema's mention", text, err)
			}
			if backoff, attempts := backoffAttempts(t, service.store, id); backoff != 0 || attempts != 0 {
				t.Errorf("the stable-schema excerpt pass left backoff version %d, attempts %d, want none", backoff, attempts)
			}
		})
	}
}

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAVersionThatNamesTheServedSchemaKeepsItsExcerptMismatch(t *testing.T) {
	const content = ":::callout{#c1}\nRead dispatch://DOC-1 here.\n:::\n"
	for _, row := range []struct {
		name, stored string
		holds        bool
	}{
		{"the document in the spelling of another schema", content, true},
		{"another document", ":::callout{#c1}\nRead dispatch://DOC-1 now.\n:::\n", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			useCalloutKindUncreatable(t)
			writer, id, version, _, _ := newExcerptSchemaRetryService(t, content)
			var stored string
			var stamp int
			if err := writer.store.Pool.QueryRow(t.Context(), `update artifact_versions set markdown = $3 where artifact_id = $1 and number = $2 returning markdown, renderer_version`, id, version, row.stored).Scan(&stored, &stamp); err != nil || stamp != pmdoc.RendererVersion || strings.Contains(stored, calloutKindDefault) {
				t.Fatalf("the cold oracle's stored version = %q, renderer %d (%v), want the old spelling with current renderer %d", stored, stamp, err, pmdoc.RendererVersion)
			}
			installRespellingSchema(t)
			if tag, err := writer.store.Pool.Exec(t.Context(), `update artifact_version_forms f set schema_digest = $3
				from artifact_versions v where v.id = f.version_id and v.artifact_id = $1 and v.number = $2`,
				id, version, pmdoc.ServedSchema().Digest()); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("make the version name the served schema: %v, %v", tag, err)
			}
			cold := newExcerptService(t, writer.store, nil)
			if cold.srv.GetDoc(id) != nil {
				t.Fatal("the cold oracle already has a resident document")
			}
			if markdown, _, err := cold.TextWithBlocks(t.Context(), id); err != nil || markdown == stored || !strings.Contains(markdown, calloutKindDefault) {
				t.Fatalf("the cold oracle reads %q (%v), want the installed callout spelling, not stored %q", markdown, err, stored)
			}
			recorded := 0
			if row.holds {
				recorded = 1
			}
			if documents, full, err := cold.ReconcileReferenceExcerpts(t.Context()); err != nil || documents != recorded || full {
				t.Fatalf("the cold stable-schema excerpt pass = %d documents, full %t (%v), want %d", documents, full, err, recorded)
			}
			freshness := excerptFreshnessOf(t, cold.store, id)
			backoff, attempts := backoffAttempts(t, cold.store, id)
			if row.holds {
				if isOwed(t, cold.store, id) || freshness == nil || *freshness != version || attempts != 0 {
					t.Errorf("the version's own document left freshness %v and %d attempts, want version %d recorded and nothing owed", freshness, attempts, version)
				}
			} else {
				if !isOwed(t, cold.store, id) || freshness != nil {
					t.Error("the mismatch under the served schema cleared its debt or recorded freshness")
				}
				if backoff != version || attempts != 1 {
					t.Errorf("the mismatch under the served schema left backoff version %d, attempts %d, want version %d, one attempt", backoff, attempts, version)
				}
			}
			if cold.srv.GetDoc(id) != nil {
				t.Error("the cold oracle opened a resident document")
			}
		})
	}
}

type excerptInstallingReadStore struct {
	VersionedStore
	schema  pmdoc.BlockSchema
	failure error
	install sync.Once
}

func (s *excerptInstallingReadStore) DocumentStamp(context.Context, string) (DocumentStamp, error) {
	var installErr error
	s.install.Do(func() { installErr = pmdoc.Install(s.schema) })
	return DocumentStamp{}, errors.Join(s.failure, installErr)
}

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAnOvertakenExcerptReadErrorCountsNoFailure(t *testing.T) {
	for _, row := range []struct {
		name string
		err  error
	}{
		{name: "newer_content", err: ErrDocNewerContent},
		{name: "unloadable", err: ErrDocumentUnloadable},
		{name: "outside_schema", err: ErrDocOutsideSchema},
		{name: "read_error", err: errors.New("injected: the document read failed")},
	} {
		t.Run(row.name, func(t *testing.T) {
			useCalloutKindUncreatable(t)
			database := storetest.Open(t)
			id := owedDocuments(t, database, 1)[0]
			logs, logger := testLogger(slog.LevelWarn)
			persistence := &excerptInstallingReadStore{
				VersionedStore: NewPgVersioned(database),
				schema:         pmdoctest.CalloutKindCreatableSince(t, 1),
				failure:        row.err,
			}
			service := newExcerptServiceTo(t, database, persistence, logger)
			documents, full, _, overtaken, err := service.reconcileReferenceExcerpts(t.Context(), time.Minute)
			if err != nil || documents != 0 || full || !overtaken {
				t.Fatalf("the overtaken read failure = %d documents, full %t, overtaken %t (%v), want no record and a new pass", documents, full, overtaken, err)
			}
			requireOvertakenExcerptUncounted(t, service, id, logs)
		})
	}
}

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAnOvertakenExcerptVersionWriterReadCountsNoFailure(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id, version, fake, logs := newExcerptSchemaRetryService(t, "Read dispatch://DOC-1 here.\n")
	var authors []byte
	if err := service.store.Pool.QueryRow(t.Context(), `select authors from artifact_versions where artifact_id = $1 and number = $2`, id, version).Scan(&authors); err != nil {
		t.Fatalf("read the version's authors: %v", err)
	}
	if _, err := service.store.Pool.Exec(t.Context(), `alter table artifact_versions disable trigger artifact_versions_authors_shape`); err != nil {
		t.Fatalf("permit an unreadable writer fixture: %v", err)
	}
	creatable := pmdoctest.CalloutKindCreatableSince(t, 1)
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+2)); err != nil {
		t.Fatalf("invalidate the resident read: %v", err)
	}
	var corrupt sync.Once
	service.OnResidentBuildForTest(func(room string) {
		if room == id {
			corrupt.Do(func() {
				if _, err := service.store.Pool.Exec(t.Context(), `update artifact_versions set authors = '{}'::jsonb where artifact_id = $1 and number = $2`, id, version); err != nil {
					t.Errorf("make the version writer unreadable: %v", err)
				}
				if err := pmdoc.Install(creatable); err != nil {
					t.Errorf("overtake the version-writer read: %v", err)
				}
			})
		}
	})
	testcleanup.Add(t, func() { service.OnResidentBuildForTest(nil) })
	if next := service.reconcileExcerptPass(t.Context(), referenceExcerptSchedule); !next.Equal(fake.Now()) {
		t.Errorf("the overtaken version-writer failure requests a pass at %v, want now, %v", next, fake.Now())
	}
	requireOvertakenExcerptUncounted(t, service, id, logs)
	service.OnResidentBuildForTest(nil)
	if _, _, err := service.ReconcileReferenceExcerpts(t.Context()); err != nil {
		t.Fatalf("the stable version-writer failure: %v", err)
	}
	if backoff, attempts := backoffAttempts(t, service.store, id); backoff != version || attempts != 1 {
		t.Errorf("the stable version-writer failure left backoff version %d, attempts %d, want version %d, one attempt", backoff, attempts, version)
	}
	if _, err := service.store.Pool.Exec(t.Context(), `update artifact_versions set authors = $3::jsonb where artifact_id = $1 and number = $2`, id, version, authors); err != nil {
		t.Fatalf("restore the version's authors: %v", err)
	}
}

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAnOvertakenExcerptRecordErrorCountsNoFailure(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id, version, fake, logs := newExcerptSchemaRetryService(t, "Read dispatch://DOC-1 here.\n")
	if _, err := service.store.Pool.Exec(t.Context(), `
		create function refuse_schema_excerpt() returns trigger language plpgsql as $$
		begin
			raise exception 'injected: the excerpt record failed';
		end $$;
		create trigger refuse_schema_excerpt before update on refs for each row
		execute function refuse_schema_excerpt()`); err != nil {
		t.Fatalf("refuse the excerpt record: %v", err)
	}
	creatable := pmdoctest.CalloutKindCreatableSince(t, 1)
	var install sync.Once
	service.afterExcerptLock = func(owner string) {
		if owner == id {
			install.Do(func() {
				if err := pmdoc.Install(creatable); err != nil {
					t.Errorf("overtake the failed excerpt record: %v", err)
				}
			})
		}
	}
	if next := service.reconcileExcerptPass(t.Context(), referenceExcerptSchedule); !next.Equal(fake.Now()) {
		t.Errorf("the overtaken record failure requests a pass at %v, want now, %v", next, fake.Now())
	}
	requireOvertakenExcerptUncounted(t, service, id, logs)
	if documents, full, err := service.ReconcileReferenceExcerpts(t.Context()); err != nil || documents != 0 || full {
		t.Fatalf("the stable excerpt-record failure = %d documents, full %t (%v), want no record", documents, full, err)
	}
	if backoff, attempts := backoffAttempts(t, service.store, id); backoff != version || attempts != 1 {
		t.Errorf("the stable excerpt-record failure left backoff version %d, attempts %d, want version %d, one attempt", backoff, attempts, version)
	}
}
