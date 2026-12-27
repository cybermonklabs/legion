package docs

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // It installs a process-wide schema with an unwritten attribute.
func TestSchemaHistoricalRenderingNeedsOriginalWrittenAttributes(t *testing.T) {
	schema := installedSchema(t)
	for typeIndex := range schema.Types {
		if schema.Types[typeIndex].Name != "callout" {
			continue
		}
		for attributeIndex := range schema.Types[typeIndex].Attributes {
			attribute := &schema.Types[typeIndex].Attributes[attributeIndex]
			if attribute.Name == "title" {
				visible := false
				attribute.Markdown, attribute.Default = &visible, "old"
			}
		}
	}
	pmdoctest.UseBlockSchema(t, schema)
	service, artifactID := editCostCreatedRoom(t, ":::callout{#box}\nKeep.\n:::\n\n:::plan_task{#task}\nWork.\n:::\n\nUnrelated.\n")
	service.settle = time.Hour
	if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
		t.Fatal(err)
	}
	source := liveTree(t, service, artifactID)
	live := service.srv.GetDoc(artifactID)
	room := service.renderingOf(live)
	if live == nil || room == nil || room.rendering == nil {
		t.Fatal("the warm room retained no source rendering")
	}
	if err := room.rendering.currentLayout().MeasureBlocks(room.rendering.markdown, func(index int) (*pmdoc.Node, error) {
		return source.Children[index], nil
	}); err != nil {
		t.Fatal(err)
	}
	tx, err := service.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	ctx, ledger := service.Join(t.Context(), tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Unrelated.", With: "First."}}, editingSession, nil); err != nil {
		t.Fatal(err)
	}
	write := ledger.liveWriteFor(artifactID)
	if write == nil || len(write.renderings) != 1 || write.renderings[0].rendered == nil {
		t.Fatal("the first warm operation retained no publication rendering")
	}
	historical := write.renderings[0].rendered
	original, err := service.readWriteState(ctx, write)
	if err != nil {
		t.Fatal(err)
	}
	if original.Node().Children[0].Attrs.Block["title"] != "old" || strings.Contains(historical.markdown, "title=") {
		t.Fatal("the historical source fixture did not omit its original title")
	}
	if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "First.", With: "Second."}}, editingSession, nil); err != nil {
		t.Fatal(err)
	}
	if len(write.renderings) != 2 || write.renderings[0].rendered != historical || write.markdown == historical.markdown {
		t.Fatal("the second operation did not leave a distinct historical publication rendering")
	}
	if !write.tree.Children[0].Unfilled() {
		t.Fatal("the unrelated sparse edit unexpectedly retained the callout's original tree")
	}
	for typeIndex := range schema.Types {
		if schema.Types[typeIndex].Name != "callout" {
			continue
		}
		for attributeIndex := range schema.Types[typeIndex].Attributes {
			attribute := &schema.Types[typeIndex].Attributes[attributeIndex]
			if attribute.Name == "title" {
				attribute.Default = "new"
			}
		}
	}
	candidate, err := pmdoc.CompileSchemaContext(schema)
	if err != nil {
		t.Fatal(err)
	}
	refreshed, err := candidate.RefreshLayoutForSchema(historical.currentLayout(), historical.markdown, func(index int) (*pmdoc.Node, error) {
		return original.Node().Children[index], nil
	})
	if err != nil {
		t.Fatal(err)
	}
	verdict, cause := refreshed.StoredVerdictFromBlocks(refreshed, original.Node(), original.Node())
	if cause != "" || len(verdict.Excused) != 1 || verdict.Excused[0].Block != "box" || verdict.Excused[0].Kind != "callout title" {
		t.Fatalf("original-written candidate comparison = %+v, cause=%q; want the retained callout title difference", verdict, cause)
	}
	if _, err := candidate.RefreshLayoutForSchema(historical.currentLayout(), historical.markdown, nil); err == nil {
		t.Fatal("the historical measured layout accepted a refresh with no original source")
	}
}

func TestSchemaLedgerDiscardPreservesExecutedSQLForCallerCommit(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	queueProbe(t, service)
	tx, ledger := joinProbe(t, service)
	if _, err := tx.Exec(t.Context(), `insert into ledger_queue_probe (step) values (1)`); err != nil {
		t.Fatal(err)
	}
	var ran []int
	if err := ledger.Queue(probeStep(2, &ran)); err != nil {
		t.Fatal(err)
	}
	ledger.Discard()
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit SQL executed before discard: %v", err)
	}
	if len(ran) != 0 || !slices.Equal(probedSteps(t, service), []int{1}) {
		t.Fatalf("discard changed already-executed SQL or ran queued closures: ran=%v", ran)
	}
}

//nolint:paralleltest // It publishes a process-wide schema between two finite ledgers.
func TestSchemaInstallDoesNotRequireOverlappingLedgersToEnd(t *testing.T) {
	original := installedSchema(t)
	pmdoctest.UseBlockSchema(t, original)
	service, _ := newTestService(t)
	queueProbe(t, service)
	firstTx, first := joinProbe(t, service)
	secondTx, second := joinProbe(t, service)
	var firstRan, secondRan []int
	if _, err := firstTx.Exec(t.Context(), `insert into ledger_queue_probe (step) values (1)`); err != nil {
		t.Fatal(err)
	}
	if err := first.Queue(probeStep(2, &firstRan)); err != nil {
		t.Fatal(err)
	}
	if err := second.Queue(probeStep(3, &secondRan)); err != nil {
		t.Fatal(err)
	}
	changed := installedSchema(t)
	for index := range changed.Types {
		if changed.Types[index].Name == "callout" {
			changed.Types[index].Content = pmdoc.BlockContentParagraphs
		}
	}
	if err := pmdoc.InstallContext(t.Context(), changed); err != nil {
		t.Fatal(err)
	}
	first.Discard()
	if err := firstTx.Commit(t.Context()); err != nil {
		t.Fatalf("commit already-executed SQL after discard: %v", err)
	}
	if err := second.Commit(t.Context()); err != nil {
		t.Fatalf("commit the overlapping queued ledger: %v", err)
	}
	if len(firstRan) != 0 || !slices.Equal(secondRan, []int{3}) || !slices.Equal(probedSteps(t, service), []int{1, 3}) {
		t.Fatalf("installation changed ledger effects: discarded=%v committed=%v", firstRan, secondRan)
	}
	if err := secondTx.Rollback(t.Context()); err == nil {
		t.Fatal("the committed second ledger still owns an open transaction")
	}
}

//nolint:paralleltest // It installs a process-wide schema while one finite write is held.
func TestSchemaLifecycleFirstProofHistoricalWitness(t *testing.T) {
	schema := installedSchema(t)
	for typeIndex := range schema.Types {
		if schema.Types[typeIndex].Name != "callout" {
			continue
		}
		for index := range schema.Types[typeIndex].Attributes {
			attribute := &schema.Types[typeIndex].Attributes[index]
			if attribute.Name == "title" {
				visible := false
				attribute.Markdown, attribute.Default = &visible, "old"
			}
		}
	}
	pmdoctest.UseBlockSchema(t, schema)
	service, artifactID := editCostCreatedRoom(t, ":::callout{#box}\nKeep.\n:::\n\n:::plan_task{#task}\nWork.\n:::\n\nUnrelated.\n")
	if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
		t.Fatal(err)
	}
	requireIndexedEditSeed(t, service, artifactID)
	live := service.srv.GetDoc(artifactID)
	room := service.renderingOf(live)
	source := liveTree(t, service, artifactID)
	if err := room.rendering.currentLayout().MeasureBlocks(room.rendering.markdown, func(index int) (*pmdoc.Node, error) {
		return source.Children[index], nil
	}); err != nil {
		t.Fatal(err)
	}
	unregister := service.RegisterSchemaLifecycle()
	defer unregister()
	tx, err := service.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	ctx, ledger := service.Join(t.Context(), tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Unrelated.", With: "Before publication."}}, editingSession, nil); err != nil {
		t.Fatal(err)
	}
	for typeIndex := range schema.Types {
		if schema.Types[typeIndex].Name != "callout" {
			continue
		}
		for index := range schema.Types[typeIndex].Attributes {
			if schema.Types[typeIndex].Attributes[index].Name == "title" {
				schema.Types[typeIndex].Attributes[index].Default = "new"
			}
		}
	}
	installed := make(chan error, 1)
	installCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { installed <- pmdoc.InstallContext(installCtx, schema) }()
	testwait.UntilBeforeAnswer(t, "candidate preparation with the closed original write cohort", "schema installation", installed, func() (pmdoc.SchemaTransitionState, bool) {
		state, _ := pmdoc.SchemaTransitionStateForTest()
		return state, state.Announced && state.Cohort == 1 && state.Prepared > 0
	})
	select {
	case err := <-installed:
		t.Fatalf("installation published before historical write publication: %v", err)
	default:
	}
	if err := ledger.CommitReading(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "schema publication after the finite write publishes and joins rereads", installed); err != nil {
		t.Fatal(err)
	}
	live = service.srv.GetDoc(artifactID)
	room = service.renderingOf(live)
	var rendering *layoutRendering
	live.View(func(*crdt.ApplyView) { rendering = room.rendering })
	source = liveTree(t, service, artifactID)
	if rendering == nil || source.Children[0].Attrs.Block["title"] != "old" {
		t.Fatal("publication lost the original hidden callout title")
	}
	layout := rendering.currentLayout()
	if !layout.BlocksMeasured() || layout.StoredTaskIDs().Context() != pmdoc.CurrentSchemaContext().Identity() {
		t.Fatal("publication lost measured original evidence or left stale task facts")
	}
	verdict, cause := layout.StoredVerdictFromBlocks(layout, source, source)
	if cause != "" || !slices.Contains(verdict.Excused, pmdoc.StoredMisread{Block: "box", Kind: "callout title"}) {
		t.Fatalf("published original-written verdict %+v, cause %q", verdict, cause)
	}
	if _, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Before publication.", With: "After publication."}}, nil); err != nil {
		t.Fatal(err)
	}
	work, held := readBlockWork(t, service)
	if !held || len(work.Whole) != 0 || len(work.Loaded) != 0 {
		t.Fatalf("post-publication edit selected whole work=%+v loaded=%+v", work.Whole, work.Loaded)
	}
}

//nolint:paralleltest // It cancels a process-wide schema transition held by one finite owner.
func TestSchemaLifecycleFirstProofCancelWaitingOwner(t *testing.T) {
	original := installedSchema(t)
	pmdoctest.UseBlockSchema(t, original)
	service, artifactID := editCostCreatedRoom(t, ":::plan_task{#task}\nWork.\n:::\n\nUnrelated.\n")
	if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
		t.Fatal(err)
	}
	requireIndexedEditSeed(t, service, artifactID)
	unregister := service.RegisterSchemaLifecycle()
	defer unregister()
	tx, err := service.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	joined, ledger := service.Join(t.Context(), tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "Unrelated.", With: "Canceled write."}}, editingSession, nil); err != nil {
		t.Fatal(err)
	}
	room := service.renderingOf(service.srv.GetDoc(artifactID))
	originalLayout := room.rendering.currentLayout()
	before := pmdoc.CurrentSchemaContext()
	changed := installedSchema(t)
	for index := range changed.Types {
		if changed.Types[index].Name == "callout" {
			changed.Types[index].Content = pmdoc.BlockContentParagraphs
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	installed := make(chan error, 1)
	go func() { installed <- pmdoc.InstallContext(ctx, changed) }()
	testwait.UntilChanged(t, "the install to await its original finite owner", func() (bool, bool, <-chan struct{}) {
		state, wake := pmdoc.SchemaTransitionStateForTest()
		ready := state.Announced && state.Cohort == 1 && state.Prepared > 0
		return ready, ready, wake
	})
	cancel()
	if err := testwait.Receive(t, "the canceled install to return with its owner still open", installed); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled transition returned %v", err)
	}
	if !before.EqualEffective(pmdoc.CurrentSchemaContext()) {
		t.Fatal("canceled install changed active context")
	}
	state, _ := pmdoc.SchemaTransitionStateForTest()
	if state.Announced || state.Prepared != 0 {
		t.Fatalf("canceled transition retained candidate state: %+v", state)
	}
	ledger.Discard()
	unregister()
	state, _ = pmdoc.SchemaTransitionStateForTest()
	if room.rendering.currentLayout() != originalLayout || state.Announced || state.Prepared != 0 || state.Uses != 0 || state.Registrations != 0 {
		t.Fatalf("canceled write or registration retained schema state: %+v", state)
	}
}

//nolint:paralleltest // It installs a process-wide schema across finite overlapping writes.
func TestSchemaLifecycleFirstProofWholeProducerAndAlternatingWrites(t *testing.T) {
	original := installedSchema(t)
	pmdoctest.UseBlockSchema(t, original)
	fixture := newCreatedDocuments(t)
	service := fixture.service
	service.settle = time.Hour
	if _, err := fixture.database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, created_by, rank) values
			('DOC-2', 'DOC', 2, 'Two', '{"kind":"user","id":"alice"}', 'V'),
			('DOC-3', 'DOC', 3, 'Three', '{"kind":"user","id":"alice"}', 'W');
	`); err != nil {
		t.Fatal(err)
	}
	firstDoc, _ := fixture.create(t, "DOC-1", "first", ":::plan_task{#first}\nWork.\n:::\n\nFirst.\n")
	secondDoc, _ := fixture.create(t, "DOC-2", "second", ":::plan_task{#second}\nWork.\n:::\n\nSecond.\n")
	thirdDoc, _ := fixture.create(t, "DOC-3", "third", ":::callout{#box}\n- item\n:::\n\n:::plan_task{#third}\nWork.\n:::\n\nThird.\n")
	for range 4 {
		if tick := reconcileBlockIndex(t, service, ""); tick.Documents == 0 {
			break
		}
	}
	if err := service.warmLiveDocument(t.Context(), firstDoc.ID); err != nil {
		t.Fatal(err)
	}
	requireIndexedEditSeed(t, service, firstDoc.ID)
	unregister := service.RegisterSchemaLifecycle()
	defer unregister()
	tx, err := service.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	ctx, first := service.Join(t.Context(), tx)
	defer first.Discard()
	if _, err := service.ApplyOps(ctx, firstDoc.ID, []model.EditOp{{Op: "replace", Find: "First.", With: "First changed."}}, editingSession, nil); err != nil {
		t.Fatal(err)
	}
	changed := installedSchema(t)
	for index := range changed.Types {
		if changed.Types[index].Name == "callout" {
			changed.Types[index].Content = pmdoc.BlockContentParagraphs
		}
	}
	installCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	installed := make(chan error, 1)
	go func() { installed <- pmdoc.InstallContext(installCtx, changed) }()
	testwait.UntilChanged(t, "the single finite pre-announcement write", func() (bool, bool, <-chan struct{}) {
		state, wake := pmdoc.SchemaTransitionStateForTest()
		ready := state.Announced && state.Cohort == 1 && state.Prepared > 0
		return ready, ready, wake
	})
	var observationMu sync.Mutex
	var observations []pmdoc.SchemaPreparationObservation
	restoreObserver := pmdoc.SetSchemaPreparationObserverForTest(func(observation pmdoc.SchemaPreparationObservation) {
		observationMu.Lock()
		observations = append(observations, observation)
		observationMu.Unlock()
	})
	defer restoreObserver()
	beforeWork := pmdoc.SchemaLifecycleWorkForTest()
	secondTx, err := service.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer secondTx.Rollback(t.Context())
	secondCtx, second := service.Join(t.Context(), secondTx)
	defer second.Discard()
	var requestBefore, requestAfter runtime.MemStats
	runtime.ReadMemStats(&requestBefore)
	requestBegan := time.Now()
	requestScan, requestParse := pmdoc.ScanWork(), pmdoc.ParseWork()
	if _, err := service.ReplaceText(secondCtx, secondDoc.ID, ":::plan_task{#second}\nWork.\n:::\n\nWhole replacement.\n", editingSession, nil); err != nil {
		t.Fatal(err)
	}
	thirdTx, err := service.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer thirdTx.Rollback(t.Context())
	thirdCtx, third := service.Join(t.Context(), thirdTx)
	defer third.Discard()
	if _, err := service.ReplaceText(thirdCtx, thirdDoc.ID, ":::callout{#box}\n- item\n:::\n\n:::plan_task{#third}\nWork.\n:::\n\nAnother whole replacement.\n", editingSession, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ReplaceText(secondCtx, secondDoc.ID, ":::plan_task{#second}\nWork.\n:::\n\nSecond alternating replacement.\n", editingSession, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ReplaceText(thirdCtx, thirdDoc.ID, ":::callout{#box}\n- item\n:::\n\n:::plan_task{#third}\nWork.\n:::\n\nThird alternating replacement.\n", editingSession, nil); err != nil {
		t.Fatal(err)
	}
	requestElapsed := time.Since(requestBegan)
	runtime.ReadMemStats(&requestAfter)
	t.Logf("overlapping whole requests: elapsed=%s bytes=%d allocations=%d scanned=%d parsed=%d heap_before=%d heap_after=%d", requestElapsed, requestAfter.TotalAlloc-requestBefore.TotalAlloc, requestAfter.Mallocs-requestBefore.Mallocs, pmdoc.ScanWork()-requestScan, pmdoc.ParseWork()-requestParse, requestBefore.HeapAlloc, requestAfter.HeapAlloc)
	state, _ := pmdoc.SchemaTransitionStateForTest()
	if state.Cohort != 1 {
		t.Fatalf("later finite writes enlarged the old cohort: %+v", state)
	}
	t.Logf("pending whole owner bytes: second=%d third=%d", second.wholeTexts[secondDoc.ID].schema.AddedBytesForTest(), third.wholeTexts[thirdDoc.ID].schema.AddedBytesForTest())
	t.Logf("pending shared schema bytes: owners=%d coordinator=%d", service.SchemaAddedBytesForTest(first, second, third), pmdoc.SchemaLifecycleBytesForTest())
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "installation to publish while both later writes remain open", installed); err != nil {
		t.Fatal(err)
	}
	if pmdoc.SchemaVersion() != original.Version {
		t.Fatal("the fixture did not keep the declared schema integer unchanged")
	}
	afterWork := pmdoc.SchemaLifecycleWorkForTest()
	if afterWork.PreparedByRequest <= beforeWork.PreparedByRequest {
		t.Fatal("post-announcement whole producers recorded no request-attributed candidate work")
	}
	observationMu.Lock()
	captured := slices.Clone(observations)
	observationMu.Unlock()
	requestPreparations := 0
	for _, observation := range captured {
		t.Logf("install preparation: request=%t elapsed=%s bytes=%d allocations=%d scanned=%d parsed=%d", observation.ByRequest, observation.Elapsed, observation.AllocatedBytes, observation.Allocations, observation.ScanBytes, observation.ParseBytes)
		if observation.ByRequest {
			requestPreparations++
		}
	}
	if requestPreparations < 2 {
		t.Fatalf("observed %d request-attributed preparations, want both whole producers", requestPreparations)
	}
	t.Logf("install attribution: prepared_request=%d prepared_install=%d scanned=%d parsed=%d", afterWork.PreparedByRequest-beforeWork.PreparedByRequest, afterWork.PreparedByInstall-beforeWork.PreparedByInstall, afterWork.ScanBytes-beforeWork.ScanBytes, afterWork.ParseBytes-beforeWork.ParseBytes)
	t.Logf("published whole owner bytes: second=%d third=%d", second.wholeTexts[secondDoc.ID].schema.AddedBytesForTest(), third.wholeTexts[thirdDoc.ID].schema.AddedBytesForTest())
	t.Logf("published shared schema bytes: owners=%d coordinator=%d", service.SchemaAddedBytesForTest(second, third), pmdoc.SchemaLifecycleBytesForTest())
	secondWritten := second.wholeTexts[secondDoc.ID]
	if _, err := second.queueWrittenVersion(secondCtx, secondDoc.ID, secondWritten.markdown, nil, nil, second.SchemaVersionOf(secondDoc.ID, secondWritten.markdown)); err != nil {
		t.Fatalf("consume refreshed valid wholeText after publication: %v", err)
	}
	if err := second.Commit(secondCtx); err != nil {
		t.Fatal(err)
	}
	number := latestVersionNumber(t, service, secondDoc.ID)
	starts, legacy, err := versions.ReadTaskRunStarts(t.Context(), service.store.Pool, secondDoc.ID, number)
	if err != nil || legacy || len(starts) != 1 || starts["second"] != 1 {
		t.Fatalf("refreshed valid task continuity = %v legacy=%t error=%v", starts, legacy, err)
	}
	thirdWritten := third.wholeTexts[thirdDoc.ID]
	if _, err := pmdoc.VersionSource(thirdWritten.markdown); !errors.Is(err, pmdoc.ErrSchema) {
		t.Fatalf("tightened stored-parser control returned %v, want schema refusal", err)
	}
	if _, err := third.queueWrittenVersion(thirdCtx, thirdDoc.ID, thirdWritten.markdown, nil, nil, third.SchemaVersionOf(thirdDoc.ID, thirdWritten.markdown)); !errors.Is(err, pmdoc.ErrSchema) {
		t.Fatalf("post-publication tightened wholeText returned %v, want candidate schema refusal", err)
	}
	third.Discard()
	second.Discard()
	unregister()
	endState, _ := pmdoc.SchemaTransitionStateForTest()
	if endState.Announced || endState.Cohort != 0 || endState.Prepared != 0 || endState.Uses != 0 || endState.Registrations != 0 {
		t.Fatalf("completed transition retained lifecycle state: %+v", endState)
	}
}

func lifecycleCalloutSchema(t *testing.T, paragraphs bool) pmdoc.BlockSchema {
	t.Helper()
	schema := installedSchema(t)
	for index := range schema.Types {
		if schema.Types[index].Name == "callout" {
			if paragraphs {
				schema.Types[index].Content = pmdoc.BlockContentParagraphs
			} else {
				schema.Types[index].Content = pmdoc.BlockContentBlocks
			}
		}
	}
	return schema
}

func requireLifecycleFacts(t *testing.T, cell *pmdoc.SchemaRendering) {
	t.Helper()
	if cell == nil {
		t.Fatal("the producer retained no schema rendering")
	}
	facts := cell.Facts()
	if !facts.Context.EqualEffective(pmdoc.CurrentSchemaContext()) || facts.Tasks.Context() != facts.Context.Identity() {
		t.Fatal("the reusable owner published stale or mixed-context facts")
	}
	blocks, wantErr := facts.Context.VersionSource(cell.Markdown())
	ids, gotErr := facts.Tasks.IDsForContext(facts.Context)
	if (wantErr == nil) != (gotErr == nil) {
		t.Fatalf("retained task refusal %v differs from exact stored source %v", gotErr, wantErr)
	}
	if gotErr != nil {
		if gotErr.Error() != wantErr.Error() {
			t.Fatalf("retained refusal %q differs from exact stored refusal %q", gotErr, wantErr)
		}
		return
	}
	var want []string
	for _, block := range blocks {
		if block.Type == "plan_task" && block.SavedID != "" {
			want = append(want, block.SavedID)
		}
	}
	if got := slices.Collect(ids); !slices.Equal(got, want) {
		t.Fatalf("retained task IDs %v differ from exact stored IDs %v", got, want)
	}
}

//nolint:paralleltest // It changes the process-wide content rule without changing its version.
func TestSchemaLifecycleTightenLoosenEqual(t *testing.T) {
	original := installedSchema(t)
	pmdoctest.UseBlockSchema(t, original)
	service, artifactID := editCostCreatedRoom(t, ":::callout{#box}\n- item\n:::\n\n:::plan_task{#task}\nWork.\n:::\n\nUnrelated.\n")
	service.settle = time.Hour
	if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
		t.Fatal(err)
	}
	requireIndexedEditSeed(t, service, artifactID)
	room := service.renderingOf(service.srv.GetDoc(artifactID))
	if service.schemaRegistration.Load() == nil {
		t.Fatal("the real service was not registered automatically")
	}
	if err := pmdoc.Install(lifecycleCalloutSchema(t, true)); err != nil {
		t.Fatal(err)
	}
	requireLifecycleFacts(t, room.rendering.schema)
	if _, err := room.rendering.schema.Facts().Tasks.IDsForContext(pmdoc.CurrentSchemaContext()); !errors.Is(err, pmdoc.ErrSchema) {
		t.Fatalf("tightening retained successful admission: %v", err)
	}
	if err := pmdoc.Install(original); err != nil {
		t.Fatal(err)
	}
	requireLifecycleFacts(t, room.rendering.schema)
	layout := room.rendering.currentLayout()
	before := pmdoc.SchemaLifecycleWorkForTest()
	if err := pmdoc.Install(original); err != nil {
		t.Fatal(err)
	}
	after := pmdoc.SchemaLifecycleWorkForTest()
	if room.rendering.currentLayout() != layout || after.PreparedByInstall != before.PreparedByInstall || after.PreparedByRequest != before.PreparedByRequest {
		t.Fatal("equal-effective installation refreshed retained facts")
	}
	if _, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Unrelated.", With: "After reinstall."}}, nil); err != nil {
		t.Fatal(err)
	}
	work, held := readBlockWork(t, service)
	if !held || len(work.Whole) != 0 || len(work.Loaded) != 0 {
		t.Fatalf("the subsequent paragraph edit added whole work=%v loads=%v", work.Whole, work.Loaded)
	}
	starts, legacy, err := versions.ReadTaskRunStarts(t.Context(), service.store.Pool, artifactID, latestVersionNumber(t, service, artifactID))
	if err != nil || legacy || starts["task"] != 1 {
		t.Fatalf("task continuity after schema cycle: %v legacy=%t error=%v", starts, legacy, err)
	}
}

//nolint:paralleltest // It holds publication while a later warm write produces multiple historical renderings.
func TestSchemaLifecyclePostAnnouncementSparseHistory(t *testing.T) {
	original := installedSchema(t)
	for index := range original.Types {
		if original.Types[index].Name == "callout" {
			for attr := range original.Types[index].Attributes {
				if original.Types[index].Attributes[attr].Name == "title" {
					visible := false
					original.Types[index].Attributes[attr].Markdown = &visible
					original.Types[index].Attributes[attr].Default = "old"
				}
			}
		}
	}
	pmdoctest.UseBlockSchema(t, original)
	service, artifactID := editCostCreatedRoom(t, ":::callout{#box}\nKeep.\n:::\n\n:::plan_task{#task}\nWork.\n:::\n\nUnrelated.\n")
	service.settle = time.Hour
	if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
		t.Fatal(err)
	}
	requireIndexedEditSeed(t, service, artifactID)
	changed := installedSchema(t)
	for index := range changed.Types {
		if changed.Types[index].Name == "callout" {
			for attr := range changed.Types[index].Attributes {
				if changed.Types[index].Attributes[attr].Name == "title" {
					changed.Types[index].Attributes[attr].Default = "new"
				}
			}
		}
	}
	old := pmdoc.BeginSchemaUse()
	defer old.Close()
	installCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	installed := make(chan error, 1)
	go func() { installed <- pmdoc.InstallContext(installCtx, changed) }()
	testwait.UntilBeforeAnswer(t, "the finite original source owner", "schema installation", installed, func() (pmdoc.SchemaTransitionState, bool) {
		state, _ := pmdoc.SchemaTransitionStateForTest()
		return state, state.Announced && state.Cohort == 1 && state.Prepared > 0
	})
	tx, err := service.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	ctx, ledger := service.Join(t.Context(), tx)
	defer ledger.Discard()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	began, scan, parse := time.Now(), pmdoc.ScanWork(), pmdoc.ParseWork()
	if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Unrelated.", With: "First."}}, editingSession, nil); err != nil {
		t.Fatal(err)
	}
	write := ledger.liveWriteFor(artifactID)
	if write == nil || len(write.renderings) != 1 {
		t.Fatal("the first warm edit retained no historical rendering")
	}
	first := write.renderings[0].rendered
	if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "First.", With: "Second."}}, editingSession, nil); err != nil {
		t.Fatal(err)
	}
	if len(write.renderings) != 2 || write.renderings[0].rendered != first || !write.tree.Children[0].Unfilled() {
		t.Fatal("the second sparse operation lost history or retained an untouched full source tree")
	}
	runtime.ReadMemStats(&after)
	t.Logf("inclusive sparse requests: elapsed=%s bytes=%d allocations=%d scanned=%d parsed=%d heap_before=%d heap_after=%d first_owner=%d second_owner=%d",
		time.Since(began), after.TotalAlloc-before.TotalAlloc, after.Mallocs-before.Mallocs, pmdoc.ScanWork()-scan, pmdoc.ParseWork()-parse,
		before.HeapAlloc, after.HeapAlloc, first.schema.AddedBytesForTest(), write.schema.AddedBytesForTest())
	t.Logf("pending sparse shared schema bytes: owners=%d coordinator=%d", service.SchemaAddedBytesForTest(ledger), pmdoc.SchemaLifecycleBytesForTest())
	old.Close()
	if err := testwait.Receive(t, "publication while the later sparse ledger remains open", installed); err != nil {
		t.Fatal(err)
	}
	for _, publication := range write.renderings {
		requireLifecycleFacts(t, publication.rendered.schema)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireLifecycleFacts(t, service.renderingOf(service.srv.GetDoc(artifactID)).rendering.schema)
	if _, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Second.", With: "Third."}}, nil); err != nil {
		t.Fatal(err)
	}
	work, held := readBlockWork(t, service)
	if !held || len(work.Whole) != 0 || len(work.Loaded) != 0 {
		t.Fatalf("historical publication lost incremental admission: %+v", work)
	}
}

//nolint:paralleltest // It holds a real resident flight across schema announcement.
func TestSchemaLifecycleResidentFlightAndSourceOvertake(t *testing.T) {
	original := installedSchema(t)
	pmdoctest.UseBlockSchema(t, original)
	service, artifactID := editCostCreatedRoom(t, ":::plan_task{#task}\nWork.\n:::\n\nUnrelated.\n")
	service.settle = time.Hour
	if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
		t.Fatal(err)
	}
	reached, proceed := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	defer release()
	var once sync.Once
	service.OnResidentBuildForTest(func(room string) {
		if room == artifactID {
			once.Do(func() { close(reached); <-proceed })
		}
	})
	defer service.OnResidentBuildForTest(nil)
	readDone := make(chan error, 1)
	go func() { _, err := service.Blocks(t.Context(), artifactID); readDone <- err }()
	testwait.Receive(t, "the resident flight's publication boundary", reached)
	installCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	installed := make(chan error, 1)
	go func() { installed <- pmdoc.InstallContext(installCtx, lifecycleCalloutSchema(t, true)) }()
	testwait.UntilBeforeAnswer(t, "the original resident flight", "schema installation", installed, func() (pmdoc.SchemaTransitionState, bool) {
		state, _ := pmdoc.SchemaTransitionStateForTest()
		return state, state.Announced && state.Cohort == 1 && state.Prepared > 0
	})
	editAsPeer(t, service, artifactID, replaceRun("Unrelated.", "The newer source."))
	live := service.srv.GetDoc(artifactID)
	room := service.renderingOf(live)
	var newerCell *pmdoc.SchemaRendering
	live.View(func(*crdt.ApplyView) { newerCell = room.rendering.schema })
	release()
	if err := testwait.Receive(t, "the overtaken resident flight", readDone); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "schema publication after the original flight", installed); err != nil {
		t.Fatal(err)
	}
	requireLifecycleFacts(t, newerCell)
	room.resident.mu.Lock()
	entry := room.resident.entry
	room.resident.mu.Unlock()
	if entry != nil {
		t.Fatal("the overtaken flight installed its old-source entry")
	}
	var finalMarkdown string
	live.View(func(*crdt.ApplyView) { finalMarkdown = room.rendering.markdown })
	if !strings.Contains(finalMarkdown, "The newer source.") {
		t.Fatal("schema publication restored an overtaken rendering")
	}
}

//nolint:paralleltest // It crosses the actual preload and room-load handover with a pending install.
func TestSchemaLifecyclePreloadLoadHandover(t *testing.T) {
	original := installedSchema(t)
	pmdoctest.UseBlockSchema(t, original)
	database := storetest.Open(t)
	artifactID := createDocuments(t, database, 1)[0]
	service, server := newTestServiceInstance(t, database)
	reached, proceed := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	defer release()
	var once sync.Once
	var cell *pmdoc.SchemaRendering
	service.afterSocketPreload = func(room string, _ *persistence.LoadResult) {
		if room != artifactID {
			return
		}
		once.Do(func() {
			value, ok := service.preloads.Load(room)
			if !ok {
				return
			}
			preload := value.(*preloadedDocument)
			preload.mu.Lock()
			if preload.rendered.rendering != nil {
				cell = preload.rendered.rendering.schema
			}
			preload.mu.Unlock()
			close(reached)
			<-proceed
		})
	}
	connection := dialSocketAsync(t, server.URL, artifactID)
	testwait.Receive(t, "the source-owning preload offer", reached)
	if cell == nil {
		t.Fatal("the admission retained no rendering")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	installed := make(chan error, 1)
	go func() { installed <- pmdoc.InstallContext(ctx, lifecycleCalloutSchema(t, true)) }()
	testwait.UntilBeforeAnswer(t, "the original preload owner", "schema installation", installed, func() (pmdoc.SchemaTransitionState, bool) {
		state, _ := pmdoc.SchemaTransitionStateForTest()
		return state, state.Announced && state.Cohort > 0 && state.Prepared > 0
	})
	release()
	opened := testwait.Receive(t, "the preload-to-room socket", connection)
	if opened.err != nil {
		t.Fatal(opened.err)
	}
	defer opened.connection.Close()
	if err := opened.connection.SetReadDeadline(time.Now().Add(roomWait(t))); err != nil {
		t.Fatal(err)
	}
	if _, _, err := opened.connection.ReadMessage(); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "publication after preload-to-room handover", installed); err != nil {
		t.Fatal(err)
	}
	requireLifecycleFacts(t, cell)
	live := service.srv.GetDoc(artifactID)
	if live == nil {
		t.Fatal("the preload was not handed to a resident room")
	}
	var residentCell *pmdoc.SchemaRendering
	live.View(func(*crdt.ApplyView) { residentCell = service.renderingOf(live).rendering.schema })
	requireLifecycleFacts(t, residentCell)
	if _, kept := service.preloads.Load(artifactID); kept {
		t.Fatal("the preload retained source after handover")
	}
}

//nolint:paralleltest // It holds the post-SQL publication boundary while installing a schema.
func TestSchemaLifecycleAfterSQLRereadPromotion(t *testing.T) {
	original := installedSchema(t)
	pmdoctest.UseBlockSchema(t, original)
	service, artifactID := editCostCreatedRoom(t, ":::plan_task{#task}\nWork.\n:::\n\nUnrelated.\n")
	service.settle = time.Hour
	if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
		t.Fatal(err)
	}
	tx, err := service.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	ctx, ledger := service.Join(t.Context(), tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Unrelated.", With: "Committed text."}}, editingSession, nil); err != nil {
		t.Fatal(err)
	}
	write := ledger.liveWriteFor(artifactID)
	entry, err := rereadFacts(ctx, tx, rereadVersion{artifactID: artifactID, number: 2, stored: write.markdown, cause: wholeCauseOtherRenderer, queued: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.commit(ctx); err != nil {
		t.Fatal(err)
	}
	installed := make(chan error, 1)
	installCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { installed <- pmdoc.InstallContext(installCtx, lifecycleCalloutSchema(t, true)) }()
	testwait.UntilBeforeAnswer(t, "the committed write's reusable publication", "schema installation", installed, func() (pmdoc.SchemaTransitionState, bool) {
		state, _ := pmdoc.SchemaTransitionStateForTest()
		return state, state.Announced && state.Cohort == 1 && state.Prepared > 0
	})
	ledger.publish()
	ledger.joinRereads()
	ledger.schemaUse.Close()
	if err := testwait.Receive(t, "publication after reread promotion", installed); err != nil {
		t.Fatal(err)
	}
	if got := service.rereadRoom(artifactID).entry(2); got != entry {
		t.Fatal("the committed reread was not promoted into its exact version slot")
	}
	requireLifecycleFacts(t, entry.schema)
	requireLifecycleFacts(t, service.renderingOf(service.srv.GetDoc(artifactID)).rendering.schema)
}

//nolint:paralleltest // It installs between settlement text production and version consumption.
func TestSchemaLifecycleSettlementTextAcrossPublication(t *testing.T) {
	original := installedSchema(t)
	pmdoctest.UseBlockSchema(t, original)
	service, artifactID := editCostCreatedRoom(t, ":::plan_task{#task}\nWork.\n:::\n\nUnrelated.\n")
	service.settle = time.Hour
	if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
		t.Fatal(err)
	}
	editAsPeer(t, service, artifactID, replaceRun("Unrelated.", "Browser text."))
	reached, proceed := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	defer release()
	var once sync.Once
	service.beforeSettleVersionRender = func(room string, _ *pmdoc.Node, _ bool) {
		if room == artifactID {
			once.Do(func() { close(reached); <-proceed })
		}
	}
	defer func() { service.beforeSettleVersionRender = nil }()
	settled := make(chan struct{}, 1)
	go func() { settleCurrentGeneration(t, service, artifactID); settled <- struct{}{} }()
	testwait.Receive(t, "settlement's retained text consumption", reached)
	installed := make(chan error, 1)
	installCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { installed <- pmdoc.InstallContext(installCtx, lifecycleCalloutSchema(t, true)) }()
	testwait.UntilBeforeAnswer(t, "the settlement's final consumption", "schema installation", installed, func() (pmdoc.SchemaTransitionState, bool) {
		state, _ := pmdoc.SchemaTransitionStateForTest()
		return state, state.Announced && state.Cohort > 0 && state.Prepared > 0
	})
	release()
	testwait.Receive(t, "settlement after schema announcement", settled)
	if err := testwait.Receive(t, "publication after settlement handoff", installed); err != nil {
		t.Fatal(err)
	}
	starts, legacy, err := versions.ReadTaskRunStarts(t.Context(), service.store.Pool, artifactID, latestVersionNumber(t, service, artifactID))
	if err != nil || legacy || starts["task"] != 1 {
		t.Fatalf("settlement lost task continuity: %v legacy=%t error=%v", starts, legacy, err)
	}
}

//nolint:paralleltest // It tests queued final server-attribute strip crossing schema publication.
func TestSchemaLifecycleFinalStripCrossingPublication(t *testing.T) {
	original := installedSchema(t)
	pmdoctest.UseBlockSchema(t, original)
	modified := installedSchema(t)
	for index := range modified.Types {
		if modified.Types[index].Name == "ask" {
			modified.Types[index].Attributes = append(slices.Clone(modified.Types[index].Attributes), pmdoc.BlockAttribute{
				Name: "transient",
				BlockAttributeSchema: pmdoc.BlockAttributeSchema{
					Kind:           pmdoc.BlockAttributeEnum,
					Choices:        []string{"\x00"},
					Server:         true,
					Since:          1,
					CreatableSince: 1,
				},
			})
		}
	}
	if err := pmdoc.Install(modified); err != nil {
		t.Fatal(err)
	}
	candidate := installedSchema(t)
	for index := range candidate.Types {
		if candidate.Types[index].Name == "callout" {
			candidate.Types[index].Content = pmdoc.BlockContentParagraphs
		}
	}
	ask := &pmdoc.Node{
		Type:     "ask",
		Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("a"), Block: pmdoc.BlockValues{"urgency": "med", "multiple": false, "transient": "\x00"}},
		Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Which?"}}}},
	}
	code := &pmdoc.Node{
		Type:     "code_block",
		Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("code"), Core: pmdoc.CodeBlockAttrs{Language: pmdoc.Some("&amp;")}},
		Children: []*pmdoc.Node{{Type: "text", Text: "x"}},
	}
	task := &pmdoc.Node{
		Type:     "plan_task",
		Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("kept")},
		Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Keep."}}}},
	}
	tree := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{ask, code, task}}
	markdown, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	sourceCell := pmdoc.NewSchemaRendering(markdown, layout, pmdoc.StoredTaskIDs{})
	defer sourceCell.Discard()
	old := pmdoc.BeginSchemaUse()
	defer old.Close()
	installCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	installed := make(chan error, 1)
	go func() { installed <- pmdoc.InstallContext(installCtx, candidate) }()
	testwait.UntilBeforeAnswer(t, "the announced final-strip candidate", "schema installation", installed, func() (pmdoc.SchemaTransitionState, bool) {
		state, _ := pmdoc.SchemaTransitionStateForTest()
		return state, state.Announced && state.Cohort == 1
	})
	strippedAsk := *ask
	strippedAsk.Attrs = attributesOf(ask).Attrs
	if !withoutStoredAskAttributes(&strippedAsk) {
		t.Fatal("the server attribute was not stripped")
	}
	production := pmdoc.BeginSchemaProduction()
	rendered := renderedTree{tree: tree, markdown: markdown, offsets: offsets, layout: layout, schema: sourceCell}
	stored, err := spliceStrippedBlocksSchema(t.Context(), rendered, map[int]*pmdoc.Node{0: &strippedAsk}, production, func() error {
		return production.PrepareRendering(t.Context(), sourceCell, schemaTreeReader(tree))
	})
	production.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer stored.schema.Discard()
	old.Close()
	if err := testwait.Receive(t, "publication across final strip", installed); err != nil {
		t.Fatal(err)
	}
	requireLifecycleFacts(t, stored.schema)
	_, gotErr := stored.storedTasks().IDsForContext(pmdoc.CurrentSchemaContext())
	if gotErr == nil || !strings.Contains(gotErr.Error(), "backslash escape or a character reference") {
		t.Fatalf("candidate final strip lost stage refusal provenance: %v", gotErr)
	}
}

//nolint:paralleltest // It publishes a process-wide schema across a final server-attribute strip.
func TestSchemaLifecycleFinalStripHoldsNoSpareTaskCapacity(t *testing.T) {
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	original := pmdoc.CurrentSchemaContext()
	candidate := lifecycleCalloutSchema(t, true)
	ask := &pmdoc.Node{
		Type:     "ask",
		Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("a"), Block: pmdoc.BlockValues{"urgency": "med", "multiple": false, "answer": "plan_task"}},
		Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Which?"}}}},
	}
	tree := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{ask}}
	tasks := []string{"one", "two", "three"}
	for _, id := range tasks {
		tree.Children = append(tree.Children, &pmdoc.Node{
			Type:     "plan_task",
			Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some(id)},
			Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Work."}}}},
		})
	}
	markdown, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(markdown, "answer=") || strings.Count(markdown, "plan_task") != 4 {
		t.Fatalf("the source does not spell plan_task in its ask's answer beside three tasks: %q", markdown)
	}
	sourceCell := pmdoc.NewSchemaRendering(markdown, layout, pmdoc.StoredTaskIDs{})
	defer sourceCell.Discard()
	old := pmdoc.BeginSchemaUse()
	defer old.Close()
	installCtx, cancel := context.WithCancel(t.Context())
	installed, ended := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(ended)
		installed <- pmdoc.InstallContext(installCtx, candidate)
	}()
	defer func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the schema installation's end", ended)
	}()
	testwait.UntilBeforeAnswer(t, "the announced candidate with the original use in its cohort", "schema installation", installed, func() (pmdoc.SchemaTransitionState, bool) {
		state, _ := pmdoc.SchemaTransitionStateForTest()
		return state, state.Announced && state.Cohort == 1
	})
	strippedAsk := *ask
	strippedAsk.Attrs = attributesOf(ask).Attrs
	if !withoutStoredAskAttributes(&strippedAsk) {
		t.Fatal("the server answer was not stripped")
	}
	production := pmdoc.BeginSchemaProduction()
	defer production.Close()
	sourcePrepared := 0
	rendered := renderedTree{tree: tree, markdown: markdown, offsets: offsets, layout: layout, schema: sourceCell}
	stored, err := spliceStrippedBlocksSchema(t.Context(), rendered, map[int]*pmdoc.Node{0: &strippedAsk}, production, func() error {
		sourcePrepared++
		return production.PrepareRendering(t.Context(), sourceCell, schemaTreeReader(tree))
	})
	production.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer stored.schema.Discard()
	if sourcePrepared != 1 {
		t.Fatalf("the final strip prepared its announced source %d times, want once", sourcePrepared)
	}
	if !stored.schema.Facts().Context.EqualEffective(original) {
		t.Fatal("the final strip published its candidate facts before installation")
	}
	old.Close()
	if err := testwait.Receive(t, "publication after the final strip's candidate preparation", installed); err != nil {
		t.Fatal(err)
	}
	requireLifecycleFacts(t, sourceCell)
	requireLifecycleFacts(t, stored.schema)
	if stored.storedTasks().Context() == original.Identity() || strings.Contains(stored.markdown, "answer=") || strings.Count(stored.markdown, "plan_task") != 3 {
		t.Fatalf("publication kept the original parser identity or an unstripped answer: %q", stored.markdown)
	}
	ids, err := stored.storedTasks().IDs()
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Collect(ids); !slices.Equal(got, tasks) {
		t.Fatalf("the stripped candidate retained tasks %v, want %v", got, tasks)
	}
	final, _, whole, err := pmdoc.RenderWithLayout(stored.tree)
	if err != nil || final != stored.markdown {
		t.Fatalf("the stripped splice differs from a whole render of its final tree: %v", err)
	}
	if got, want := stored.storedTasks().AddedBytesForTest(), whole.StoredTaskIDs().AddedBytesForTest(); got != want {
		t.Fatalf("the stripped candidate retains %d task bytes, a whole render of its final tree %d", got, want)
	}
}

//nolint:paralleltest // It tests failed room load and service shutdown cleanup around a schema install.
func TestSchemaLifecycleFailedLoadAndShutdownCleanup(t *testing.T) {
	original := installedSchema(t)
	pmdoctest.UseBlockSchema(t, original)
	database := storetest.Open(t)
	artifactID := createDocuments(t, database, 1)[0]
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	stopped := false
	defer func() {
		if !stopped {
			_ = service.Shutdown(context.Background())
		}
	}()
	load := service.beginRoomLoad(artifactID)
	tree, err := pmdoc.Parse(":::plan_task{#task}\nWork.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	rendering, err := layoutRenderingOf(tree)
	if err != nil {
		t.Fatal(err)
	}
	load.read(guardedLoadResult{}, admissionRendering{tree: tree, rendering: rendering})
	old := pmdoc.BeginSchemaUse()
	defer old.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	installed := make(chan error, 1)
	go func() { installed <- pmdoc.InstallContext(ctx, lifecycleCalloutSchema(t, true)) }()
	testwait.UntilBeforeAnswer(t, "the held room load preparation", "schema installation", installed, func() (pmdoc.SchemaTransitionState, bool) {
		state, _ := pmdoc.SchemaTransitionStateForTest()
		return state, state.Announced && state.Cohort == 1 && state.Prepared > 0
	})
	service.failRoomLoad(artifactID, load, errors.New("load failed"))
	old.Close()
	if err := testwait.Receive(t, "publication after failed load cleanup", installed); err != nil {
		t.Fatal(err)
	}
	if err := service.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	stopped = true
	if service.schemaRegistration.Load() != nil {
		t.Fatal("shutdown kept the service registered as a schema participant")
	}
}

//nolint:paralleltest // It crosses the real room note with candidate original-written preparation.
func TestSchemaLifecycleBrowserNoteCounterpart(t *testing.T) {
	for _, prepared := range []bool{true, false} {
		name := "source preparation overtaken"
		if prepared {
			name = "prepared kept source"
		}
		t.Run(name, func(t *testing.T) {
			schema := installedSchema(t)
			for index := range schema.Types {
				if schema.Types[index].Name == "callout" {
					for attr := range schema.Types[index].Attributes {
						if schema.Types[index].Attributes[attr].Name == "title" {
							visible := false
							schema.Types[index].Attributes[attr].Markdown = &visible
							schema.Types[index].Attributes[attr].Default = "old"
						}
					}
				}
			}
			pmdoctest.UseBlockSchema(t, schema)
			service, artifactID := editCostCreatedRoom(t, ":::callout{#gone}\nGone.\n:::\n\n:::callout{#box}\nKeep.\n:::\n\n:::plan_task{#task}\nWork.\n:::\n\nUnrelated.\n")
			service.settle = time.Hour
			if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
				t.Fatal(err)
			}
			requireIndexedEditSeed(t, service, artifactID)
			live := service.srv.GetDoc(artifactID)
			room := service.renderingOf(live)
			box := live.GetXmlFragment(fragmentName).Children()[1].(*crdt.YXmlElement)
			live.Transact(func(txn *crdt.Transaction) { box.DeleteAttribute(txn, "title") })
			if _, present := box.GetAttributeValue("title"); present {
				t.Fatal("the missing-default fixture still holds an explicit title")
			}
			var prior *layoutRendering
			live.View(func(*crdt.ApplyView) { prior = room.rendering })
			peer := crdt.New()
			defer peer.Destroy()
			if err := crdt.ApplyUpdateV1(peer, crdt.EncodeStateAsUpdateV1(live, nil), nil); err != nil {
				t.Fatal(err)
			}
			synced := peer.StateVector()
			fragment := peer.GetXmlFragment(fragmentName)
			text := xmlTextWithPrefix(t, fragment, "Unrelated.")
			peer.Transact(func(txn *crdt.Transaction) {
				fragment.Delete(txn, 0, 1)
				text.Delete(txn, 0, len("Unrelated."))
				text.Insert(txn, 0, "Changed.", nil)
			})
			update := crdt.EncodeStateAsUpdateV1(peer, synced)
			for index := range schema.Types {
				if schema.Types[index].Name == "callout" {
					for attr := range schema.Types[index].Attributes {
						if schema.Types[index].Attributes[attr].Name == "title" {
							schema.Types[index].Attributes[attr].Default = "new"
						}
					}
				}
			}
			use := pmdoc.BeginSchemaUse()
			defer use.Close()
			reached, proceed := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(proceed) })
			defer release()
			if !prepared {
				var once sync.Once
				restore := pmdoc.SetSchemaPreparationObserverForTest(func(observation pmdoc.SchemaPreparationObservation) {
					if !observation.ByRequest {
						once.Do(func() { close(reached); <-proceed })
					}
				})
				defer restore()
			}
			installCtx, cancel := context.WithCancel(t.Context())
			defer cancel()
			installed := make(chan error, 1)
			go func() { installed <- pmdoc.InstallContext(installCtx, schema) }()
			if prepared {
				testwait.UntilChanged(t, "the room's exact prepared counterpart", func() (bool, bool, <-chan struct{}) {
					state, changed := pmdoc.SchemaTransitionStateForTest()
					probe := pmdoc.BeginSchemaProduction()
					ready := state.Announced && !probe.NeedsPreparation(prior.schema)
					probe.Close()
					return ready, ready, changed
				})
			} else {
				testwait.Receive(t, "the original preparation before its counterpart is stored", reached)
			}
			incremental, whole := room.paths.noteIncremental.Load(), room.paths.noteRendered.Load()
			workBefore := pmdoc.SchemaLifecycleWorkForTest()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			began, scan, parse := time.Now(), pmdoc.ScanWork(), pmdoc.ParseWork()
			var applyErr error
			renderedWhole, renderedBlocks, _ := pmdoc.RenderActivityForTest(func() {
				applyErr = crdt.ApplyUpdateV1(live, update, "peer")
			})
			runtime.ReadMemStats(&after)
			if applyErr != nil {
				t.Fatal(applyErr)
			}
			workAfter := pmdoc.SchemaLifecycleWorkForTest()
			t.Logf("inclusive browser note: elapsed=%s bytes=%d allocations=%d scanned=%d parsed=%d heap_before=%d heap_after=%d install_before=%+v install_after=%+v",
				time.Since(began), after.TotalAlloc-before.TotalAlloc, after.Mallocs-before.Mallocs, pmdoc.ScanWork()-scan, pmdoc.ParseWork()-parse,
				before.HeapAlloc, after.HeapAlloc, workBefore, workAfter)
			t.Logf("pending browser shared schema bytes: owners=%d coordinator=%d", service.SchemaAddedBytesForTest(), pmdoc.SchemaLifecycleBytesForTest())
			var committed *layoutRendering
			live.View(func(*crdt.ApplyView) { committed = room.rendering })
			if committed == nil || committed == prior || strings.Contains(committed.markdown, "Gone.") || !strings.Contains(committed.markdown, "Changed.") {
				t.Fatal("the browser note dropped its valid rendering or published an old source")
			}
			if room.paths.noteIncremental.Load()-incremental != 1 || room.paths.noteRendered.Load() != whole || renderedWhole != 0 || renderedBlocks != 1 {
				t.Fatalf("browser note used extra rendering: incremental=%d whole=%d renderer=%d/%d",
					room.paths.noteIncremental.Load()-incremental, room.paths.noteRendered.Load()-whole, renderedWhole, renderedBlocks)
			}
			if workAfter.PreparedByRequest-workBefore.PreparedByRequest != 1 {
				t.Fatalf("the note re-prepared an already-composed counterpart: before=%+v after=%+v", workBefore, workAfter)
			}
			release()
			use.Close()
			if err := testwait.Receive(t, "publication after the source-overtaking browser note", installed); err != nil {
				t.Fatal(err)
			}
			requireLifecycleFacts(t, committed.schema)
			source, err := service.liveTreeForSchema(live, committed.schema.SourceContext())
			if err != nil {
				t.Fatal(err)
			}
			if source.Children[0].Attrs.Block["title"] != "old" {
				t.Fatal("the browser commit lost its original hidden title")
			}
			layout := committed.currentLayout()
			if err := layout.MeasureBlocks(committed.markdown, schemaTreeReader(source)); err != nil {
				t.Fatal(err)
			}
			verdict, cause := layout.StoredVerdictFromBlocks(layout, source, source)
			if cause != "" || !slices.Contains(verdict.Excused, pmdoc.StoredMisread{Block: "box", Kind: "callout title"}) {
				t.Fatalf("the browser counterpart lost original-written evidence: %+v cause=%q", verdict, cause)
			}
			secondPeer := crdt.New()
			defer secondPeer.Destroy()
			if err := crdt.ApplyUpdateV1(secondPeer, crdt.EncodeStateAsUpdateV1(live, nil), nil); err != nil {
				t.Fatal(err)
			}
			secondSynced := secondPeer.StateVector()
			keptText := xmlTextWithPrefix(t, secondPeer.GetXmlFragment(fragmentName), "Keep.")
			secondPeer.Transact(func(txn *crdt.Transaction) {
				keptText.Insert(txn, len("Keep."), " After publication.", nil)
			})
			if err := crdt.ApplyUpdateV1(live, crdt.EncodeStateAsUpdateV1(secondPeer, secondSynced), "peer"); err != nil {
				t.Fatal(err)
			}
			live.View(func(*crdt.ApplyView) { committed = room.rendering })
			if committed == nil {
				t.Fatal("the post-publication browser note dropped its source-default rendering")
			}
			source, err = service.liveTreeForSchema(live, committed.schema.SourceContext())
			if err != nil || source.Children[0].Attrs.Block["title"] != "old" {
				t.Fatalf("the later browser note changed a missing original attribute's default: %v", err)
			}
			layout = committed.currentLayout()
			if err := layout.MeasureBlocks(committed.markdown, schemaTreeReader(source)); err != nil {
				t.Fatal(err)
			}
			verdict, cause = layout.StoredVerdictFromBlocks(layout, source, source)
			if cause != "" || !slices.Contains(verdict.Excused, pmdoc.StoredMisread{Block: "box", Kind: "callout title"}) {
				t.Fatalf("the later browser note used candidate defaults as original writing: %+v cause=%q", verdict, cause)
			}
			if _, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Changed.", With: "After publication."}}, nil); err != nil {
				t.Fatal(err)
			}
			work, held := readBlockWork(t, service)
			if !held || len(work.Whole) != 0 || len(work.Loaded) != 0 {
				t.Fatalf("the later ordinary edit paid for the browser's missing counterpart: %+v", work)
			}
		})
	}
}

//nolint:paralleltest // It injects an invalid retained source while a process-wide candidate is announced.
func TestSchemaRoomNotePreparationFailureDropsFacts(t *testing.T) {
	schema := installedSchema(t)
	pmdoctest.UseBlockSchema(t, schema)
	tree, err := pmdoc.Parse("First.\n\nLast.\n")
	if err != nil {
		t.Fatal(err)
	}
	rendering, err := layoutRenderingOf(tree)
	if err != nil {
		t.Fatal(err)
	}
	live := crdt.New()
	defer live.Destroy()
	room := &roomRendering{
		fragment: live.GetXmlFragment(fragmentName), rendering: rendering,
		blocks: []roomBlock{{node: live.GetMap("invalid-original-source")}},
		asks:   map[string]struct{}{}, paths: &renderPathCounts{},
	}
	room.resident.rendering = rendering
	room.verdict.Store(int32(verdictInsideSchema))
	room.arm(live)
	use := pmdoc.BeginSchemaUse()
	defer use.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	installed := make(chan error, 1)
	go func() { installed <- pmdoc.InstallContext(ctx, lifecycleCalloutSchema(t, true)) }()
	testwait.UntilChanged(t, "the candidate before the invalid-source note", func() (bool, bool, <-chan struct{}) {
		state, changed := pmdoc.SchemaTransitionStateForTest()
		return state.Announced, state.Announced, changed
	})
	workBefore := pmdoc.SchemaLifecycleWorkForTest()
	marks := live.GetMap(marksMapName)
	live.Transact(func(txn *crdt.Transaction) { marks.Set(txn, "note", "committed") })
	workAfter := pmdoc.SchemaLifecycleWorkForTest()
	if room.paths.noteUntouched.Load() != 1 || room.paths.noteRendered.Load() != 0 || workAfter.PreparedByRequest != workBefore.PreparedByRequest {
		t.Fatalf("the genuine preparation failure escaped its recovery path: untouched=%d whole=%d before=%+v after=%+v",
			room.paths.noteUntouched.Load(), room.paths.noteRendered.Load(), workBefore, workAfter)
	}
	if room.rendering != nil || room.resident.rendering != nil || schemaVerdict(room.verdict.Load()) != verdictUnknown || room.asks != nil {
		t.Fatal("the failed note left stale reusable facts published")
	}
	state, _ := pmdoc.SchemaTransitionStateForTest()
	if state.Prepared != 0 {
		t.Fatalf("the failed original reader left a successful candidate counterpart: %+v", state)
	}
	if got, ok := marks.Get("note"); !ok || got != "committed" {
		t.Fatal("schema preparation changed the already-committed margin effect")
	}
	use.Close()
	if err := testwait.Receive(t, "publication after invalid-source recovery", installed); err != nil {
		t.Fatal(err)
	}
}
