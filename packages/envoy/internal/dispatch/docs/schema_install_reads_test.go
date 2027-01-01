//go:build testhooks

package docs

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	calloutsDocument = ":::callout{#c1}\nInside the first callout.\n:::\n\nOutside paragraph.\n\n" +
		":::callout{#c2}\nInside the second callout.\n:::\n\nLast paragraph.\n"
	calloutKindDefault = ` kind="note"`
	calloutKindThird   = ` kind="warning"`
)

type schemaInstallReading struct {
	markdown string
	token    string
	blocks   []model.ArtifactBlock
}

func setCalloutKindCreatableSince(t *testing.T, database *store.Store, since int) {
	t.Helper()
	statement := `update graph_nodes set attributes = attributes - 'creatable_since'
		where kind = $1 and id = 'callout/kind' and state = 'live'`
	args := []any{schemanodes.KindAttribute}
	if since > 0 {
		statement = `update graph_nodes set attributes = attributes || jsonb_build_object('creatable_since', $2::int)
			where kind = $1 and id = 'callout/kind' and state = 'live'`
		args = append(args, since)
	}
	tag, err := database.Pool.Exec(context.Background(), statement, args...)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set creatable_since %d on the attribute node callout/kind: %v, %v", since, tag, err)
	}
}

func serveCalloutKindUncreatable(t *testing.T) *store.Store {
	t.Helper()
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	database := storetest.Open(t)
	setCalloutKindCreatableSince(t, database, pmdoc.BuiltSchemaVersion()+1)
	if err := schemanodes.InstallFromStore(context.Background(), database.Pool); err != nil {
		t.Fatalf("install the store's schema at boot, with callout's kind not creatable: %v", err)
	}
	return database
}

func installCreatableCalloutKind(t *testing.T, service *Service, database *store.Store) {
	t.Helper()
	switched := make(chan struct{}, 1)
	wake := make(chan struct{}, 1)
	installing, stopInstalling := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		(&schemanodes.Installer{
			Store: database.Pool,
			Wake:  wake,
			OnSwitch: func() {
				service.CloseDocumentSockets()
				select {
				case switched <- struct{}{}:
				default:
				}
			},
		}).Run(installing)
	}()
	testcleanup.Add(t, func() {
		stopInstalling()
		<-stopped
	})
	setCalloutKindCreatableSince(t, database, 0)
	wake <- struct{}{}
	testwait.Receive(t, "the installer's switch (OnSwitch) to the schema that makes callout's kind creatable", switched)
}

func wholeSchemaInstallReading(t *testing.T, stage string, tree *pmdoc.Node) schemaInstallReading {
	t.Helper()
	rendered, err := renderDocumentTree(tree)
	if err == nil {
		err = rendered.tokenErr
	}
	if err != nil {
		t.Fatalf("%s: render the tree whole: %v", stage, err)
	}
	return schemaInstallReading{markdown: rendered.markdown, token: rendered.token, blocks: rendered.blocks}
}

func readSchemaInstallReading(t *testing.T, service *Service, id, stage string) schemaInstallReading {
	t.Helper()
	markdown, token, blocks, err := service.TextWithTokenAndBlocks(t.Context(), id)
	if err != nil {
		t.Fatalf("%s: read the document: %v", stage, err)
	}
	return schemaInstallReading{markdown: markdown, token: token, blocks: blocks}
}

func requireInstallRespellsCallouts(t *testing.T, tree *pmdoc.Node, before schemaInstallReading) {
	t.Helper()
	after := wholeSchemaInstallReading(t, "the tree read before the install, rendered after it", tree)
	if after.markdown == before.markdown {
		t.Fatalf("the install changed nothing in the whole rendering: %q", before.markdown)
	}
	if previous := strings.ReplaceAll(after.markdown, calloutKindDefault, ""); previous != before.markdown {
		t.Fatalf("the two schemas' whole renderings differ by more than callout's kind: before %q, after %q", before.markdown, after.markdown)
	}
}

func requireWholeSchemaInstallReading(t *testing.T, stage string, got, want schemaInstallReading) {
	t.Helper()
	if got.markdown != want.markdown {
		t.Errorf("%s: the read answered markdown %q; want the installed schema's whole rendering %q", stage, got.markdown, want.markdown)
	}
	if got.token != want.token {
		t.Errorf("%s: the read answered document token %s; want the installed schema's %s", stage, got.token, want.token)
	}
	if !reflect.DeepEqual(got.blocks, want.blocks) {
		t.Errorf("%s: the read answered blocks %+v; want the installed schema's whole rendering's %+v", stage, got.blocks, want.blocks)
	}
}

func requireResidentInstallReading(t *testing.T, service *Service, id, stage string, room *crdt.Doc) {
	t.Helper()
	got := readSchemaInstallReading(t, service, id, stage)
	if service.srv.GetDoc(id) != room {
		t.Fatalf("%s: the room is no longer the one resident before the install", stage)
	}
	tree, err := service.liveTree(room)
	if err != nil {
		t.Fatalf("%s: read the room's tree: %v", stage, err)
	}
	requireWholeSchemaInstallReading(t, stage, got, wholeSchemaInstallReading(t, stage, tree))
}

// After the schema installer switches the served schema to one that makes callout's kind
// creatable, a read of a resident room answers the installed schema's whole rendering: right after
// the install, on a second read, after a browser commit beside the callouts, after a browser commit
// inside one of them, and after an agent's edit beside them.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAResidentReadAfterARuntimeSchemaInstallAnswersTheInstalledSchemasRendering(t *testing.T) {
	database := serveCalloutKindUncreatable(t)
	service, server := newTestServiceInstance(t, database)
	holdRoomsResident(t, service)
	id := createDocument(t, database, "# First")
	seedServiceText(t, service, id, calloutsDocument)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	room := peer.room()
	socket := admitSocket(t, server.URL, id, "a socket opened under the schema before the install")

	tree, err := service.liveTree(room)
	if err != nil {
		t.Fatalf("read the room's tree before the install: %v", err)
	}
	before := wholeSchemaInstallReading(t, "before the install", tree)
	if strings.Contains(before.markdown, calloutKindDefault) {
		t.Fatalf("the schema before the install already writes callout's kind: %q", before.markdown)
	}
	requireWholeSchemaInstallReading(t, "before the install", readSchemaInstallReading(t, service, id, "before the install"), before)
	if !residentEntryHeld(t, service, room) {
		t.Fatal("the read before the install left the room no resident entry")
	}

	installCreatableCalloutKind(t, service, database)
	requireClosedForTheSchema(t, socket, "the socket opened before the install")
	requireInstallRespellsCallouts(t, tree, before)

	requireResidentInstallReading(t, service, id, "the first read after the install", room)
	requireResidentInstallReading(t, service, id, "a second read after the install", room)

	peer.sync()
	outside := peer.text("Outside paragraph.")
	peer.send(func(tx *crdt.Transaction) {
		outside.Insert(tx, len("Outside paragraph"), ", edited by a browser", nil)
	})
	waitForLandedAppends(t, service, id)
	requireResidentInstallReading(t, service, id, "after a browser commit beside the callouts", room)

	peer.sync()
	inside := peer.text("Inside the first callout.")
	peer.send(func(tx *crdt.Transaction) {
		inside.Insert(tx, len("Inside the first callout"), ", edited by a browser", nil)
	})
	waitForLandedAppends(t, service, id)
	requireResidentInstallReading(t, service, id, "after a browser commit inside the first callout", room)

	if err := joinedWrite(service, applyOps(service, id, reuseAgent,
		model.EditOp{Op: "replace", Find: "Last paragraph.", With: "Last paragraph, edited by an agent."})); err != nil {
		t.Fatalf("the agent's edit beside the callouts: %v", err)
	}
	waitForLandedAppends(t, service, id)
	requireResidentInstallReading(t, service, id, "after an agent's edit beside the callouts", room)
}

func residentEntryHeld(t *testing.T, service *Service, room *crdt.Doc) bool {
	t.Helper()
	rendering := service.renderingOf(room)
	if rendering == nil {
		t.Fatal("the resident room keeps no rendering state")
	}
	rendering.resident.mu.Lock()
	defer rendering.resident.mu.Unlock()
	return rendering.resident.entry != nil
}

// After the schema installer switches the served schema to one that makes callout's kind
// creatable, a cold read of a document whose rendering the cold reads' cache kept answers the
// installed schema's whole rendering of the stored document.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAColdReadAfterARuntimeSchemaInstallAnswersTheInstalledSchemasRendering(t *testing.T) {
	database := serveCalloutKindUncreatable(t)
	versioned := NewPgVersioned(database)
	service := newReadCacheService(t, database, versioned)
	id := createDocument(t, database, "# First")
	seedServiceText(t, service, id, calloutsDocument)
	tree := storedSchemaInstallTree(t, versioned, id)

	before := wholeSchemaInstallReading(t, "before the install", tree)
	if strings.Contains(before.markdown, calloutKindDefault) {
		t.Fatalf("the schema before the install already writes callout's kind: %q", before.markdown)
	}
	requireWholeSchemaInstallReading(t, "a cold read before the install", readColdSchemaInstallReading(t, service, id, "a cold read before the install"), before)
	if cacheEntry(t, service, id) == nil {
		t.Fatal("the cold read before the install left the cold reads' cache no entry")
	}

	installCreatableCalloutKind(t, service, database)
	requireInstallRespellsCallouts(t, tree, before)

	for _, stage := range []string{"the first cold read after the install", "a second cold read after the install"} {
		want := wholeSchemaInstallReading(t, stage, storedSchemaInstallTree(t, versioned, id))
		requireWholeSchemaInstallReading(t, stage, readColdSchemaInstallReading(t, service, id, stage), want)
	}
}

func storedSchemaInstallTree(t *testing.T, versioned *PgVersioned, id string) *pmdoc.Node {
	t.Helper()
	tree, err := treeOf(loadDocument(t, versioned, id).Doc)
	if err != nil {
		t.Fatalf("read the stored document's tree: %v", err)
	}
	return tree
}

func readColdSchemaInstallReading(t *testing.T, service *Service, id, stage string) schemaInstallReading {
	t.Helper()
	if service.srv.GetDoc(id) != nil {
		t.Fatalf("%s: the document is resident, want a cold read", stage)
	}
	reading := readSchemaInstallReading(t, service, id, stage)
	if service.srv.GetDoc(id) != nil {
		t.Fatalf("%s: the cold read loaded the document's room", stage)
	}
	return reading
}

func sizeSchema(t *testing.T, creatable bool) pmdoc.BlockSchema {
	t.Helper()
	schema := installedSchema(t)
	for index := range schema.Types {
		if schema.Types[index].Name != "plan_task" {
			continue
		}
		for attr := range schema.Types[index].Attributes {
			attribute := &schema.Types[index].Attributes[attr]
			if attribute.Name != "size" {
				continue
			}
			attribute.CreatableSince = attribute.Since
			if !creatable {
				attribute.CreatableSince = schema.Version + 1
			}
			return schema
		}
	}
	t.Fatal("the served schema declares no plan_task size attribute")
	return schema
}

func installNow(t *testing.T, service *Service, schema pmdoc.BlockSchema) {
	t.Helper()
	before := string(pmdoc.SchemaJSON())
	if err := pmdoc.Install(schema); err != nil {
		t.Fatalf("install the schema: %v", err)
	}
	if string(pmdoc.SchemaJSON()) != before {
		service.CloseDocumentSockets()
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAReadOfARoomWhoseLoadAnInstallOvertookAnswersTheInstalledSchemasSpelling(t *testing.T) {
	pmdoctest.UseBlockSchema(t, sizeSchema(t, true))
	service, id := newResidentReadService(t, schemaInstallReplayDocument)
	respelling := sizeSchema(t, false)
	rendered, installed := false, false
	service.afterLoadRendered = func(room string) {
		rendered = rendered || room == id
	}
	service.afterLoadDeletesVerified = func(room string) {
		if room != id || !rendered || installed {
			return
		}
		installed = true
		if err := pmdoc.Install(respelling); err != nil {
			t.Errorf("install the schema that respells the task's size: %v", err)
		}
	}
	if err := service.warmLiveDocument(t.Context(), id); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	if !installed {
		t.Fatal("the room loaded with no install after its load's render")
	}
	room := service.srv.GetDoc(id)
	if room == nil {
		t.Fatal("the load left no resident room")
	}
	markdown, _, err := service.TextWithBlocks(t.Context(), id)
	if want := strings.Replace(schemaInstallReplayDocument, `size="30"`, `size="30m"`, 1); err != nil || markdown != want {
		t.Errorf("the read after the install answered %q (%v), want %q", markdown, err, want)
	}
	if service.srv.GetDoc(id) != room {
		t.Error("the read was not of the room the install overtook")
	}
}

// A resident room whose document stood outside the schema a commit was measured under admits a
// socket once an install lets a callout hold a list again: the room's verdict from before the
// install answers nothing after it.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestASocketAfterAnInstallIsAdmittedUnderTheInstalledSchema(t *testing.T) {
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	holdRoomsResident(t, service)
	id := createDocument(t, database, "# First")
	seedServiceText(t, service, id, ":::callout{#c1}\n- the first item\n- the second item\n:::\n\nOutside paragraph.\n")
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	installNow(t, service, pmdoctest.CalloutContentSchema(t, pmdoc.BlockContentParagraphs))
	peer.sync()
	item := peer.text("the first item")
	peer.send(func(tx *crdt.Transaction) {
		item.Insert(tx, len("the first item"), ", edited by a browser", nil)
	})
	waitForLandedAppends(t, service, id)
	if verdict, err := service.residentVerdict(t.Context(), id); err != nil || verdict != verdictOutsideSchema {
		t.Fatalf("under a schema whose callout holds paragraphs alone the room's verdict is %s (%v), want outside", verdict, err)
	}
	installNow(t, service, pmdoctest.CalloutContentSchema(t, pmdoc.BlockContentBlocks))
	admitSocket(t, server.URL, id, "a socket opened after the install that lets a callout hold a list")
}
