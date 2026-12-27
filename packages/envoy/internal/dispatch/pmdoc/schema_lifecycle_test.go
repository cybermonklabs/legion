package pmdoc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

type waitingSchemaInstallContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (c *waitingSchemaInstallContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

//nolint:paralleltest // It publishes the process-wide manifest and holds the install serializer.
func TestSchemaInstallContextCancelsInsidePublicationWait(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	var schema BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &schema); err != nil {
		t.Fatal(err)
	}
	for index := range schema.Types {
		if schema.Types[index].Name == "callout" {
			schema.Types[index].Content = BlockContentParagraphs
		}
	}
	before := bytes.Clone(SchemaJSON())
	schemaInstall <- struct{}{}
	held := true
	defer func() {
		if held {
			<-schemaInstall
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	waiting := &waitingSchemaInstallContext{Context: ctx, waiting: make(chan struct{})}
	returned := make(chan error, 1)
	go func() { returned <- InstallContext(waiting, schema) }()
	testwait.Receive(t, "the install to enter its serialized publication wait", waiting.waiting)
	cancel()
	if err := testwait.Receive(t, "the canceled install to return while publication remains held", returned); !errors.Is(err, context.Canceled) {
		t.Fatalf("install returned %v, want context cancellation", err)
	}
	if !bytes.Equal(before, SchemaJSON()) || active.Load() != previous {
		t.Fatal("the canceled waiting install published schema state")
	}
	<-schemaInstall
	held = false
	if err := InstallContext(t.Context(), schema); err != nil {
		t.Fatal(err)
	}
	if active.Load() == previous || bytes.Equal(before, SchemaJSON()) {
		t.Fatal("cancellation left the serializer occupied or the next install unpublished")
	}
}

//nolint:paralleltest // It publishes the process-wide manifest.
func TestSchemaInstallContextKeepsStateOnCompileRefusal(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	var schema BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &schema); err != nil {
		t.Fatal(err)
	}
	schema.Version = 0
	before := bytes.Clone(SchemaJSON())
	if err := InstallContext(t.Context(), schema); err == nil {
		t.Fatal("an invalid schema was accepted")
	}
	if !bytes.Equal(before, SchemaJSON()) || active.Load() != previous {
		t.Fatal("a compile refusal published schema state")
	}
	if err := json.Unmarshal(before, &schema); err != nil {
		t.Fatal(err)
	}
	if err := Install(schema); err != nil {
		t.Fatalf("a compile refusal retained the serializer: %v", err)
	}
}

//nolint:paralleltest // It holds a process-wide candidate behind finite source owners.
func TestSchemaProductionCapturesContextBeforeWork(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	var schema BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &schema); err != nil {
		t.Fatal(err)
	}
	for index := range schema.Types {
		if schema.Types[index].Name == "callout" {
			schema.Types[index].Content = BlockContentParagraphs
		}
	}
	use := BeginSchemaUse()
	defer use.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	returned := make(chan error, 1)
	go func() { returned <- InstallContext(ctx, schema) }()
	testwait.UntilChanged(t, "the announced candidate", func() (bool, bool, <-chan struct{}) {
		state, changed := SchemaTransitionStateForTest()
		return state.Announced, state.Announced, changed
	})
	production := BeginSchemaProduction()
	defer production.Close()
	if !production.Context().EqualEffective(SchemaContext{manifest: previous}) {
		t.Fatal("production did not capture the active parser context")
	}
	state, _ := SchemaTransitionStateForTest()
	if state.Cohort != 1 {
		t.Fatalf("post-announcement production enlarged the finite cohort: %+v", state)
	}
	cell := NewSchemaRendering("Body.\n", nil, production.Context().StoredTaskIDsFromText("Body.\n"))
	defer cell.Discard()
	use.Close()
	if err := testwait.Receive(t, "publication while the post-announcement producer still holds its source", returned); err != nil {
		t.Fatal(err)
	}
	if cell.Facts().Context.EqualEffective(CurrentSchemaContext()) {
		t.Fatal("the late-producer fixture did not cross publication")
	}
	if err := production.PrepareRendering(t.Context(), cell, nil); err != nil {
		t.Fatal(err)
	}
	if !cell.Facts().Context.EqualEffective(CurrentSchemaContext()) {
		t.Fatal("the source handoff left the producer on its old context")
	}
}

//nolint:paralleltest // It holds a process-wide candidate behind one finite source owner.
func TestSchemaTransitionDiscardDropsPreparedFacts(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	var schema BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &schema); err != nil {
		t.Fatal(err)
	}
	for index := range schema.Types {
		if schema.Types[index].Name == "callout" {
			schema.Types[index].Content = BlockContentParagraphs
		}
	}
	use := BeginSchemaUse()
	defer use.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	returned := make(chan error, 1)
	go func() { returned <- InstallContext(ctx, schema) }()
	testwait.UntilChanged(t, "the candidate held behind the finite source owner", func() (bool, bool, <-chan struct{}) {
		state, changed := SchemaTransitionStateForTest()
		return state.Announced, state.Announced, changed
	})
	cell := NewSchemaRendering("Body.\n", nil, StoredTaskIDsFromText("Body.\n"))
	beforeBytes := cell.AddedBytesForTest()
	transition := AnnouncedSchemaTransition()
	if err := transition.PrepareRendering(t.Context(), cell, nil); err != nil {
		t.Fatal(err)
	}
	if cell.AddedBytesForTest() <= beforeBytes {
		t.Fatal("prepared facts are absent from retained owner accounting")
	}
	cell.Discard()
	state, _ := SchemaTransitionStateForTest()
	if state.Prepared != 0 || cell.AddedBytesForTest() != beforeBytes {
		t.Fatalf("discard retained a candidate counterpart: state=%+v bytes=%d before=%d", state, cell.AddedBytesForTest(), beforeBytes)
	}
	cancel()
	if err := testwait.Receive(t, "the canceled transition to return", returned); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled install returned %v", err)
	}
	if active.Load() != previous {
		t.Fatal("cancellation published active schema state")
	}
}

//nolint:paralleltest // It crosses announcement while the original producer still owns its source.
func TestSchemaProductionBeforeAnnouncementHoldsUntilHandoff(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	schema := schemaContextFixture(t)
	for index := range schema.Types {
		if schema.Types[index].Name == "callout" {
			schema.Types[index].Content = BlockContentParagraphs
		}
	}
	production := BeginSchemaProduction()
	defer production.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	returned := make(chan error, 1)
	go func() { returned <- InstallContext(ctx, schema) }()
	testwait.UntilBeforeAnswer(t, "the finite original producer", "schema installation", returned, func() (SchemaTransitionState, bool) {
		state, _ := SchemaTransitionStateForTest()
		return state, state.Announced && state.Cohort == 1
	})
	cell := NewSchemaRendering("Body.\n", nil, production.Context().StoredTaskIDsFromText("Body.\n"))
	defer cell.Discard()
	if err := production.PrepareRendering(t.Context(), cell, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-returned:
		t.Fatalf("installation answered before the reusable source handoff: %v", err)
	default:
	}
	production.Close()
	if err := testwait.Receive(t, "publication after source handoff", returned); err != nil {
		t.Fatal(err)
	}
	if !cell.Facts().Context.EqualEffective(CurrentSchemaContext()) {
		t.Fatal("the handed-off text kept old-context facts")
	}
}

type compatibleSchemaTraffic struct {
	first chan struct{}
	next  chan struct{}
	calls int
}

func (p *compatibleSchemaTraffic) PrepareSchema(context.Context, *SchemaTransition) error {
	p.calls++
	if p.calls == 1 {
		close(p.first)
		<-p.next
	}
	return nil
}

//nolint:paralleltest // It publishes while compatible post-announcement producers remain active.
func TestSchemaInstallIgnoresCompatibleRegistrationChurn(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	schema := schemaContextFixture(t)
	for index := range schema.Types {
		if schema.Types[index].Name == "callout" {
			schema.Types[index].Content = BlockContentParagraphs
		}
	}
	participant := &compatibleSchemaTraffic{first: make(chan struct{}), next: make(chan struct{})}
	registration := RegisterSchemaParticipant(participant)
	defer registration.Close()
	release := sync.OnceFunc(func() { close(participant.next) })
	defer release()
	returned := make(chan error, 1)
	go func() { returned <- InstallContext(t.Context(), schema) }()
	testwait.Receive(t, "the original participant preparation", participant.first)
	production := BeginSchemaProduction()
	defer production.Close()
	later := RegisterSchemaParticipant(&compatibleSchemaTraffic{calls: 1})
	defer later.Close()
	release()
	if err := testwait.Receive(t, "publication without later-producer quiescence", returned); err != nil {
		t.Fatal(err)
	}
	if participant.calls != 1 {
		t.Fatalf("compatible later registration forced %d original preparation passes", participant.calls)
	}
}

//nolint:paralleltest // It composes original-written candidate facts across an announced install.
func TestSchemaCommittedSpliceCounterpart(t *testing.T) {
	for _, prepared := range []bool{true, false} {
		name := "current source only"
		if prepared {
			name = "prepared kept source"
		}
		t.Run(name, func(t *testing.T) {
			previous := active.Load()
			defer previous.install()
			schema := schemaContextFixture(t)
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
			if err := Install(schema); err != nil {
				t.Fatal(err)
			}
			doc, err := Parse(":::callout{#gone}\nGone.\n:::\n\n:::callout{#box}\nKeep.\n:::\n\n:::plan_task{#task}\nWork.\n:::\n\nUnrelated.\n")
			if err != nil {
				t.Fatal(err)
			}
			markdown, offsets, layout, err := RenderWithLayout(doc)
			if err != nil {
				t.Fatal(err)
			}
			from := NewSchemaRendering(markdown, layout, StoredTaskIDs{})
			defer from.Discard()
			for index := range schema.Types {
				if schema.Types[index].Name == "callout" {
					for attr := range schema.Types[index].Attributes {
						if schema.Types[index].Attributes[attr].Name == "title" {
							schema.Types[index].Attributes[attr].Default = "new"
						}
					}
				}
			}
			use := BeginSchemaUse()
			defer use.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			installed := make(chan error, 1)
			go func() { installed <- InstallContext(ctx, schema) }()
			testwait.UntilChanged(t, "the candidate before the browser commit", func() (bool, bool, <-chan struct{}) {
				state, changed := SchemaTransitionStateForTest()
				return state.Announced, state.Announced, changed
			})
			transition := AnnouncedSchemaTransition()
			if prepared {
				if err := transition.PrepareRendering(t.Context(), from, func(index int) (*Node, error) {
					return doc.Children[index], nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			next := &Node{Type: "doc", Children: []*Node{
				doc.Children[1], doc.Children[2], {Type: "paragraph", Children: []*Node{{Type: "text", Text: "Changed."}}},
			}}
			runs := []BlockRun{{Edit: BlockDeleted, Blocks: 1}, {Edit: BlockKept, Blocks: 2}, {Edit: BlockChanged, Blocks: 1}}
			reads := make([]int, len(next.Children))
			read := func(index int) (*Node, error) {
				if index < 0 || index >= len(next.Children) {
					t.Fatalf("read old source index %d after its deletion", index)
				}
				reads[index]++
				if prepared && index == 1 {
					t.Fatal("the prepared splice read its untouched task holder")
				}
				return next.Children[index], nil
			}
			production := BeginSchemaProduction()
			defer production.Close()
			var cell *SchemaRendering
			before := SchemaLifecycleWorkForTest()
			whole, rendered, _ := RenderActivityForTest(func() {
				text, _, own, ok, again := layout.SpliceWithRendered(markdown, offsets, runs, read)
				if !ok {
					t.Fatal("the non-agent room splice declined")
				}
				cell = NewSchemaRendering(text, own, StoredTaskIDs{})
				doc = nil
				if err := production.PrepareCommittedSplicedRendering(t.Context(), cell, from, runs, read, again); err != nil {
					t.Fatal(err)
				}
				refused := errors.New("the retained transaction reader refuses this holder")
				cell = cell.WithLayout(func(held *Layout) *Layout {
					return held.WithTransactionReaderRefusals([]int{1}, []error{refused})
				})
			})
			defer cell.Discard()
			after := SchemaLifecycleWorkForTest()
			if whole != 0 || rendered != 1 || after.PreparedByRequest-before.PreparedByRequest != 1 {
				t.Fatalf("composition work: whole=%d blocks=%d before=%+v after=%+v", whole, rendered, before, after)
			}
			if prepared && reads[1] != 0 {
				t.Fatalf("the prepared kept task was read %d times", reads[1])
			}
			sourceContext := from.SourceContext()
			use.Close()
			if err := testwait.Receive(t, "publication with the later producer still open", installed); err != nil {
				t.Fatal(err)
			}
			facts := cell.Facts()
			if flags := facts.Layout.TransactionReaderFlagsForTest(); !slices.Equal(flags, []int{1}) {
				t.Fatalf("candidate publication lost schema-independent reader flags: %v", flags)
			}
			if !cell.SourceContext().EqualEffective(sourceContext) || cell.SourceContext().EqualEffective(facts.Context) {
				t.Fatal("candidate publication replaced the immutable original source context")
			}
			ids, err := facts.Tasks.IDsForContext(facts.Context)
			if err != nil || !facts.Context.EqualEffective(CurrentSchemaContext()) {
				t.Fatalf("the committed counterpart has stale or missing facts: %v", err)
			}
			if got := slices.Collect(ids); !slices.Equal(got, []string{"task"}) {
				t.Fatalf("the committed task inventory = %v, want task", got)
			}
			if err := facts.Layout.MeasureBlocks(cell.Markdown(), func(index int) (*Node, error) { return next.Children[index], nil }); err != nil {
				t.Fatal(err)
			}
			verdict, cause := facts.Layout.StoredVerdictFromBlocks(facts.Layout, next, next)
			if cause != "" || !slices.Contains(verdict.Excused, StoredMisread{Block: "box", Kind: "callout title"}) {
				t.Fatalf("the kept original title was replaced by candidate defaults: %+v, %q", verdict, cause)
			}
		})
	}
}

//nolint:paralleltest // It separates missing candidate evidence from admitted empty facts.
func TestSchemaCommittedSpliceMissingOriginalIsNotEmpty(t *testing.T) {
	previous := active.Load()
	defer previous.install()
	schema := schemaContextFixture(t)
	for index := range schema.Types {
		if schema.Types[index].Name == "callout" {
			schema.Types[index].Content = BlockContentParagraphs
		}
	}
	doc, err := Parse("First.\n\nLast.\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	from := NewSchemaRendering(markdown, layout, StoredTaskIDs{})
	defer from.Discard()
	use := BeginSchemaUse()
	defer use.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	installed := make(chan error, 1)
	go func() { installed <- InstallContext(ctx, schema) }()
	testwait.UntilChanged(t, "the candidate with no prepared source counterpart", func() (bool, bool, <-chan struct{}) {
		state, changed := SchemaTransitionStateForTest()
		return state.Announced, state.Announced, changed
	})
	production := BeginSchemaProduction()
	defer production.Close()
	cell := NewSchemaRendering(markdown, layout, StoredTaskIDs{})
	defer cell.Discard()
	missing := errors.New("the committed original holder is unavailable")
	err = production.PrepareCommittedSplicedRendering(t.Context(), cell, from, []BlockRun{{Edit: BlockKept, Blocks: 2}}, func(int) (*Node, error) {
		return nil, missing
	}, nil)
	if !errors.Is(err, missing) || !production.NeedsPreparation(cell) {
		t.Fatalf("missing original source became successful empty evidence: err=%v needs=%t", err, production.NeedsPreparation(cell))
	}
	if err := production.PrepareCommittedSplicedRendering(t.Context(), cell, from, []BlockRun{{Edit: BlockKept, Blocks: 2}}, func(index int) (*Node, error) {
		return doc.Children[index], nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	use.Close()
	if err := testwait.Receive(t, "publication of admitted empty facts", installed); err != nil {
		t.Fatal(err)
	}
	facts := cell.Facts()
	ids, err := facts.Tasks.IDsForContext(facts.Context)
	if err != nil || len(slices.Collect(ids)) != 0 || !facts.Context.EqualEffective(CurrentSchemaContext()) {
		t.Fatalf("the source-backed empty inventory was not admitted: %v", err)
	}
}

func TestSchemaRoomSplicePreservesNonAgentGuards(t *testing.T) {
	t.Parallel()
	doc := document(paragraph("Intro."), frontmatterOf("---\n~~~\n---"), paragraph("Last."))
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	next := replaceBlocks(doc, map[int]*Node{2: paragraph("Changed.")})
	runs := []BlockRun{{Edit: BlockKept, Blocks: 2}, {Edit: BlockChanged, Blocks: 1}}
	read := func(index int) (*Node, error) { return next.Children[index], nil }
	if _, _, _, ok, _, _ := layout.AgentSplice(markdown, offsets, runs, read); ok {
		t.Fatal("the fixture no longer distinguishes the agent's verbatim-text guard")
	}
	want, _, _, ok := layout.Splice(markdown, offsets, runs, read)
	if !ok {
		t.Fatal("the existing non-agent splice declined its verbatim neighbour")
	}
	got, _, _, ok, again := layout.SpliceWithRendered(markdown, offsets, runs, read)
	if !ok || got != want || len(again) != 0 {
		t.Fatalf("the room splice changed non-agent behavior: ok=%t again=%v text=%q want=%q", ok, again, got, want)
	}
	if _, _, _, ok, _ := layout.SpliceWithRendered(markdown, offsets, []BlockRun{{Edit: BlockChanged, Blocks: 4}}, read); ok {
		t.Fatal("the room splice accepted runs that exceed its source")
	}
}
