package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	probeDocument = ":::callout{#c1}\nInside the first callout.\n:::\n\nOutside paragraph.\n\n" +
		":::callout{#c2}\nInside the second callout.\n:::\n\nLast paragraph.\n"
	probeKindDefault = ` kind="note"`
)

type probeRendering struct {
	markdown string
	callouts string
}

type probePaths struct {
	reused, whole, spliced, untouched, builds uint64
}

func probePathsOf(service *Service) probePaths {
	paths := &service.renderPaths
	return probePaths{
		reused:    paths.noteReused.Load(),
		whole:     paths.noteRendered.Load(),
		spliced:   paths.noteIncremental.Load(),
		untouched: paths.noteUntouched.Load(),
		builds:    paths.residentReadBuilds.Load(),
	}
}

func (p probePaths) since(before probePaths) string {
	return fmt.Sprintf("commit notes since the last stage: %d took the write's rendering, %d rendered whole, %d spliced, %d untouched; resident entries built: %d",
		p.reused-before.reused, p.whole-before.whole, p.spliced-before.spliced, p.untouched-before.untouched, p.builds-before.builds)
}

func probeCallouts(t *testing.T, stage string, blocks []model.ArtifactBlock) string {
	t.Helper()
	var callouts []string
	for _, block := range blocks {
		if block.Type == "callout" {
			callouts = append(callouts, fmt.Sprintf("%s [%d:%d] token %s attributes %+v", block.ID, block.From, block.To, block.Token, block.Attributes))
		}
	}
	if len(callouts) != 2 {
		t.Fatalf("%s: %d callout blocks among the %d blocks, want 2", stage, len(callouts), len(blocks))
	}
	return strings.Join(callouts, "; ")
}

func probeVerdict(answered, installed, previous string) string {
	switch answered {
	case installed:
		return "the installed schema's rendering"
	case previous:
		return "the previous schema's rendering"
	}
	var current, earlier int
	for line := range strings.Lines(answered) {
		if strings.HasPrefix(line, ":::callout{") {
			if strings.Contains(line, probeKindDefault) {
				current++
			} else {
				earlier++
			}
		}
	}
	return fmt.Sprintf("a mix: %d callout(s) as the installed schema renders them, %d as the previous one did", current, earlier)
}

func setProbeCalloutKindCreatableSince(t *testing.T, database *store.Store, since int) {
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

func probeLiveTree(t *testing.T, service *Service, id, stage string) *pmdoc.Node {
	t.Helper()
	tree, err := service.liveTree(service.srv.GetDoc(id))
	if err != nil {
		t.Fatalf("%s: read the room's tree: %v", stage, err)
	}
	return tree
}

func probeWhole(t *testing.T, stage string, tree *pmdoc.Node) probeRendering {
	t.Helper()
	markdown, _, _, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatalf("%s: render the tree whole: %v", stage, err)
	}
	whole, err := renderDocumentTree(tree)
	if err != nil {
		t.Fatalf("%s: render the tree's blocks whole: %v", stage, err)
	}
	if whole.markdown != markdown {
		t.Fatalf("%s: RenderWithLayout wrote %q and the blocks' whole rendering %q", stage, markdown, whole.markdown)
	}
	return probeRendering{markdown: markdown, callouts: probeCallouts(t, stage, whole.blocks)}
}

func probeResidentRead(t *testing.T, service *Service, id, stage string) probeRendering {
	t.Helper()
	markdown, blocks, err := service.TextWithBlocks(t.Context(), id)
	if err != nil {
		t.Fatalf("%s: the resident read: %v", stage, err)
	}
	return probeRendering{markdown: markdown, callouts: probeCallouts(t, stage, blocks)}
}

func probeHoldsEntry(t *testing.T, service *Service, room *crdt.Doc) bool {
	t.Helper()
	rendering := service.renderingOf(room)
	if rendering == nil {
		t.Fatal("the resident room keeps no rendering state")
	}
	rendering.resident.mu.Lock()
	defer rendering.resident.mu.Unlock()
	return rendering.resident.entry != nil
}

func requireProbeAnswer(t *testing.T, service *Service, id, stage string, room *crdt.Doc, before probePaths) probePaths {
	t.Helper()
	held := probeHoldsEntry(t, service, room)
	answered := probeResidentRead(t, service, id, stage)
	after := probePathsOf(service)
	installed := probeWhole(t, stage, probeLiveTree(t, service, id, stage))
	previous := strings.ReplaceAll(installed.markdown, probeKindDefault, "")
	verdict := probeVerdict(answered.markdown, installed.markdown, previous)
	t.Logf("%s: the room held a resident entry before the read: %t; the read answered %s; %s\n"+
		"  answered markdown:          %q\n  answered callouts:          %s\n"+
		"  installed schema, whole:    %q\n  installed schema, callouts: %s\n"+
		"  previous schema, whole:     %q",
		stage, held, verdict, after.since(before),
		answered.markdown, answered.callouts, installed.markdown, installed.callouts, previous)
	if service.srv.GetDoc(id) != room {
		t.Errorf("%s: the room is no longer the one resident before the install", stage)
	}
	if answered != installed {
		t.Errorf("%s: the resident read answered %s, %q with callouts %s; want the installed schema's whole rendering %q with callouts %s",
			stage, verdict, answered.markdown, answered.callouts, installed.markdown, installed.callouts)
	}
	return after
}

// After the schema installer switches the served schema to one that makes callout's kind
// creatable, a read of a resident room whose rendering it kept answers the installed schema's
// whole rendering: right after the install, on a second read, after a browser commit beside the
// callouts, after a browser commit inside one of them, and after an agent's edit beside them.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAResidentReadAfterARuntimeSchemaInstallAnswersTheInstalledSchemasRendering(t *testing.T) {
	ctx := context.Background()
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	database := storetest.Open(t)
	built := pmdoc.BuiltSchemaVersion()
	setProbeCalloutKindCreatableSince(t, database, built+1)
	if err := schemanodes.InstallFromStore(ctx, database.Pool); err != nil {
		t.Fatalf("install the store's schema at boot, with callout's kind not creatable: %v", err)
	}
	service, server := newTestServiceInstance(t, database)
	holdRoomsResident(t, service)
	id := createDocument(t, database, "# First")
	seedServiceText(t, service, id, probeDocument)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	room := peer.room()
	socket := admitSocket(t, server.URL, id, "a socket opened under the schema before the install")

	oldTree := probeLiveTree(t, service, id, "before the install")
	old := probeWhole(t, "before the install", oldTree)
	if strings.Contains(old.markdown, probeKindDefault) {
		t.Fatalf("the schema before the install already writes callout's kind: %q", old.markdown)
	}
	paths := probePathsOf(service)
	first := probeResidentRead(t, service, id, "before the install")
	t.Logf("before the install (schema version %d): the resident read answered %q, callouts %s; the whole rendering is %q, callouts %s; %s",
		pmdoc.SchemaVersion(), first.markdown, first.callouts, old.markdown, old.callouts, probePathsOf(service).since(paths))
	if first != old {
		t.Fatalf("before the install the resident read answered %q, callouts %s; want the whole rendering %q, callouts %s",
			first.markdown, first.callouts, old.markdown, old.callouts)
	}
	if !probeHoldsEntry(t, service, room) {
		t.Fatal("the read before the install left the room no resident entry")
	}
	paths = probePathsOf(service)

	switched := make(chan struct{}, 1)
	wake := make(chan struct{}, 1)
	installing, stopInstalling := context.WithCancel(ctx)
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
	setProbeCalloutKindCreatableSince(t, database, 0)
	wake <- struct{}{}
	testwait.Receive(t, "the installer's switch (OnSwitch) to the schema that makes callout's kind creatable", switched)
	requireClosedForTheSchema(t, socket, "the socket opened before the install")

	oldTreeNow := probeWhole(t, "the tree read before the install, rendered after it", oldTree)
	t.Logf("after the install (schema version %d): the tree read before the install renders whole as %q, callouts %s",
		pmdoc.SchemaVersion(), oldTreeNow.markdown, oldTreeNow.callouts)
	if oldTreeNow.markdown == old.markdown {
		t.Fatalf("the install changed nothing in the rendering: %q", old.markdown)
	}
	if previous := strings.ReplaceAll(oldTreeNow.markdown, probeKindDefault, ""); previous != old.markdown {
		t.Fatalf("the two schemas' renderings differ by more than callout's kind: before %q, after %q", old.markdown, oldTreeNow.markdown)
	}

	paths = requireProbeAnswer(t, service, id, "the first read after the install", room, paths)
	paths = requireProbeAnswer(t, service, id, "a second read after the install", room, paths)

	peer.sync()
	outside := peer.text("Outside paragraph.")
	peer.send(func(tx *crdt.Transaction) {
		outside.Insert(tx, len("Outside paragraph"), ", edited by a browser", nil)
	})
	waitForLandedAppends(t, service, id)
	paths = requireProbeAnswer(t, service, id, "after a browser commit beside the callouts", room, paths)

	peer.sync()
	inside := peer.text("Inside the first callout.")
	peer.send(func(tx *crdt.Transaction) {
		inside.Insert(tx, len("Inside the first callout"), ", edited by a browser", nil)
	})
	waitForLandedAppends(t, service, id)
	paths = requireProbeAnswer(t, service, id, "after a browser commit inside the first callout", room, paths)

	if err := joinedWrite(service, applyOps(service, id, reuseAgent,
		model.EditOp{Op: "replace", Find: "Last paragraph.", With: "Last paragraph, edited by an agent."})); err != nil {
		t.Fatalf("the agent's edit beside the callouts: %v", err)
	}
	waitForLandedAppends(t, service, id)
	requireProbeAnswer(t, service, id, "after an agent's edit beside the callouts", room, paths)
}
