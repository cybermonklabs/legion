//go:build testhooks

package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func latestVersionDigest(t *testing.T, service *Service, id string) string {
	t.Helper()
	var digest string
	if err := service.store.Pool.QueryRow(context.Background(), `select f.schema_digest from artifact_version_forms f
		join artifact_versions v on v.id = f.version_id where v.artifact_id = $1 order by v.number desc limit 1`, id).Scan(&digest); err != nil {
		t.Fatalf("read the stored spelling's schema: %v", err)
	}
	return digest
}

//nolint:paralleltest // it installs block schemas for the whole process.
func TestAfterAnInstallTheStoredTextReadAndAResidentReadAgree(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	settleCurrentGeneration(t, service, id)
	closeDocumentRoom(t, service, id)
	if storedDigest := latestVersionDigest(t, service, id); storedDigest != pmdoc.ServedSchema().Digest() {
		t.Fatalf("the version's schema is %q, want the rendering's %q", storedDigest, pmdoc.ServedSchema().Digest())
	}
	installRespellingSchema(t)
	if err := service.warmLiveDocument(context.Background(), id); err != nil {
		t.Fatalf("load the room after the install: %v", err)
	}
	resident, _, err := service.TextWithBlocks(context.Background(), id)
	if err != nil {
		t.Fatalf("the resident read: %v", err)
	}
	text, _, err := service.TextWithToken(context.Background(), id)
	if err != nil {
		t.Fatalf("the text read: %v", err)
	}
	if !strings.Contains(resident, calloutKindDefault) {
		t.Fatalf("the install did not respell the resident text: %q", resident)
	}
	if text != resident {
		t.Errorf("the stored text read answered %q, resident %q; want one answer", text, resident)
	}
}

// An install that overtakes an agent's edit after it rendered stamps the version the edit stores
// with the installed schema, whose whole render the version holds, and not with the schema the
// edit started under.
//
//nolint:paralleltest // it installs block schemas for the whole process.
func TestAVersionAcrossAnInstallNamesTheSchemaThatProducedItsText(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	newRoomPeer(t, service, id, 1, reuseAlice, nil)
	waitForLandedAppends(t, service, id)
	started := pmdoc.ServedSchema()
	installAtFirstWriteCheck(t, service)
	if err := joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
		op := model.EditOp{Op: "replace", Find: "Last paragraph.", With: "Last paragraph, edited by an agent."}
		if _, err := service.ApplyOps(ctx, id, []model.EditOp{op}, reuseAgent, nil); err != nil {
			return err
		}
		_, err := service.SnapshotVersion(ctx, id, reuseAgent)
		return err
	}); err != nil {
		t.Fatalf("an edit an install overtook answered %v, want it taken", err)
	}
	installed := pmdoc.ServedSchema()
	if installed == started {
		t.Fatal("no install overtook the edit")
	}
	stored, digest := latestVersionMarkdown(t, service, id), latestVersionDigest(t, service, id)
	if strings.Count(stored, calloutKindDefault) != 2 || !strings.Contains(stored, "edited by an agent") {
		t.Fatalf("the edit stored %q, want the edit in the installed schema's spelling", stored)
	}
	if digest != installed.Digest() || digest == started.Digest() {
		t.Errorf("the version holding the installed schema's spelling names schema %q; want the installed %q, not the edit's first %q",
			digest, installed.Digest(), started.Digest())
	}
}

const legacyVersionStamp = `update artifact_version_forms f set schema_digest = ''
	from artifact_versions v
	where v.id = f.version_id and v.artifact_id = $1 and f.schema_digest = $2
		and v.number = (select max(number) from artifact_versions where artifact_id = $1)`

const laterSchemaStatement = `update graph_nodes
	set attributes = (attributes - 'creatable_since') || jsonb_build_object('default', 'warning')
	where kind = 'attribute' and id = 'callout/kind' and state = 'live'`

// A version that a build before the deployment stored names no schema. The deployment's schema
// serves it from its stored text. A later schema, on a room loaded under it, reads the room
// instead and answers what the resident read answers; once a write stores a version that the
// later schema produced, the later schema serves the stored text again.
//
//nolint:paralleltest // it installs block schemas for the whole process.
func TestOnlyTheDeploymentsSchemaServesALegacyVersionsStoredText(t *testing.T) {
	ctx := context.Background()
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	database := storetest.Open(t)
	if err := schemanodes.InstallFromStore(ctx, database.Pool); err != nil {
		t.Fatalf("install the database's schema at the deployment: %v", err)
	}
	deployment := pmdoc.ServedSchema()
	if deployment.StorageIdentity() != "" || !deployment.MatchesStoredDigest("") {
		t.Fatal("the deployment's schema does not own the legacy versions")
	}
	id := createDocument(t, database, "# First")
	service := newTestServiceOnTo(t, database, nil)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	seedSettledDocument(t, service, id, calloutsDocument)
	legacy := latestVersionMarkdown(t, service, id)
	if tag, err := database.Pool.Exec(ctx, legacyVersionStamp, id, deployment.Digest()); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("make the latest version a legacy one: %v, %v; the write stamped it with another schema than the deployment's", tag, err)
	}
	stored, token, served, err := service.storedText(ctx, id)
	if err != nil || !served || stored.Text != legacy {
		t.Fatalf("under the deployment's schema the stored text read %q, served %t (%v), want the legacy version %q", stored.Text, served, err, legacy)
	}
	if live, err := nodeToken(liveTree(t, service, id)); err != nil || token != live {
		t.Fatalf("the legacy stored text answered token %q, want the room's %q (%v)", token, live, err)
	}

	if _, err := database.Pool.Exec(ctx, laterSchemaStatement); err != nil {
		t.Fatalf("install a later schema in the database: %v", err)
	}
	if err := schemanodes.InstallFromStore(ctx, database.Pool); err != nil {
		t.Fatalf("install the later schema: %v", err)
	}
	later := pmdoc.ServedSchema()
	if later.Digest() == deployment.Digest() || later.StorageIdentity() == "" || later.MatchesStoredDigest("") {
		t.Fatal("the later schema claimed the deployment's legacy versions")
	}
	closeDocumentRoom(t, service, id)
	if err := service.warmLiveDocument(ctx, id); err != nil {
		t.Fatalf("load the room under the later schema: %v", err)
	}
	if stored, _, served, err := service.storedText(ctx, id); err != nil || served {
		t.Fatalf("the later schema served the legacy version's stored text %q (%v)", stored.Text, err)
	}
	resident, _, err := service.TextWithBlocks(ctx, id)
	if err != nil {
		t.Fatalf("the resident read under the later schema: %v", err)
	}
	text, _, err := service.TextWithToken(ctx, id)
	if err != nil || text != resident {
		t.Fatalf("the text read under the later schema answered %q (%v), the resident read %q", text, err, resident)
	}

	if err := joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
		op := model.EditOp{Op: "replace", Find: "Last paragraph.", With: "Last paragraph, edited under the later schema."}
		if _, err := service.ApplyOps(ctx, id, []model.EditOp{op}, reuseAgent, nil); err != nil {
			return err
		}
		_, err := service.SnapshotVersion(ctx, id, reuseAgent)
		return err
	}); err != nil {
		t.Fatalf("an edit under the later schema: %v", err)
	}
	settleCurrentGeneration(t, service, id)
	if digest := latestVersionDigest(t, service, id); digest != later.Digest() {
		t.Fatalf("the version the later schema produced names schema %q, want %q", digest, later.Digest())
	}
	written := latestVersionMarkdown(t, service, id)
	if stored, _, served, err := service.storedText(ctx, id); err != nil || !served || stored.Text != written {
		t.Errorf("control: the later schema's own version read %q, served %t (%v), want its stored text %q", stored.Text, served, err, written)
	}
	t.Logf("legacy version %q; read under the later schema %q; later version %q", legacy, text, written)
}
