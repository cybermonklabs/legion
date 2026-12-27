package pmdoc

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"unsafe"
	"weak"
)

var schemaInstall = make(chan struct{}, 1)

var schemaAnnounced atomic.Pointer[SchemaTransition]

var schemaLifecycleWork struct {
	transitions       atomic.Uint64
	canceled          atomic.Uint64
	equalReinstalls   atomic.Uint64
	preparedByInstall atomic.Uint64
	preparedByRequest atomic.Uint64
	scanBytes         atomic.Uint64
	parseBytes        atomic.Uint64
}

var schemaLifecycle = struct {
	sync.Mutex
	changed      chan struct{}
	current      *SchemaTransition
	participants map[*SchemaRegistration]SchemaParticipant
	uses         map[*SchemaUse]struct{}
	texts        map[weak.Pointer[SchemaRendering]]struct{}
}{changed: make(chan struct{}), participants: make(map[*SchemaRegistration]SchemaParticipant), uses: make(map[*SchemaUse]struct{}), texts: make(map[weak.Pointer[SchemaRendering]]struct{})}

// SchemaParticipant prepares the live rendering owners of one service. Preparation
// runs outside the publication mutex and may acquire the service's short locks.
type SchemaParticipant interface {
	PrepareSchema(context.Context, *SchemaTransition) error
}

// SchemaRegistration owns one live service's participation in direct and store installs.
type SchemaRegistration struct{ once sync.Once }

// RegisterSchemaParticipant registers a service until its registration is closed.
func RegisterSchemaParticipant(participant SchemaParticipant) *SchemaRegistration {
	registration := &SchemaRegistration{}
	schemaLifecycle.Lock()
	schemaLifecycle.participants[registration] = participant
	schemaLifecycle.Unlock()
	return registration
}

// Close releases a service after its reusable publications have ended.
func (r *SchemaRegistration) Close() {
	if r == nil {
		return
	}
	r.once.Do(func() {
		schemaLifecycle.Lock()
		delete(schemaLifecycle.participants, r)
		if transition := schemaLifecycle.current; transition != nil {
			delete(transition.participants, r)
		}
		schemaLifecycle.Unlock()
	})
}

// SchemaUse identifies one live owner whose historical source may become unavailable.
// A transition snapshots these uses once; later uses never enlarge that cohort.
type SchemaUse struct{ once sync.Once }

// BeginSchemaUse registers before a reusable rendering is captured or produced.
func BeginSchemaUse() *SchemaUse {
	use := &SchemaUse{}
	schemaLifecycle.Lock()
	schemaLifecycle.uses[use] = struct{}{}
	schemaLifecycle.Unlock()
	return use
}

// Close ends a use after its last reusable publication or discard.
func (use *SchemaUse) Close() {
	if use == nil {
		return
	}
	use.once.Do(func() {
		schemaLifecycle.Lock()
		delete(schemaLifecycle.uses, use)
		if transition := schemaLifecycle.current; transition != nil {
			if _, held := transition.cohort[use]; held {
				delete(transition.cohort, use)
				schemaChangedLocked()
			}
		}
		schemaLifecycle.Unlock()
	})
}

// SchemaProduction captures the active context and announced candidate before
// production. Its source remains owned by the caller through PrepareRendering.
type SchemaProduction struct {
	context    SchemaContext
	transition *SchemaTransition
	use        *SchemaUse
}

// BeginSchemaProduction captures both contexts and a finite pre-announcement use.
func BeginSchemaProduction() *SchemaProduction {
	schemaLifecycle.Lock()
	defer schemaLifecycle.Unlock()
	use := &SchemaUse{}
	schemaLifecycle.uses[use] = struct{}{}
	return &SchemaProduction{context: CurrentSchemaContext(), transition: schemaLifecycle.current, use: use}
}

// Context returns the effective parser context captured before production.
func (production *SchemaProduction) Context() SchemaContext {
	if production == nil {
		return CurrentSchemaContext()
	}
	return production.context
}

// Close releases the producer after its actual reusable source handoff or abandonment.
func (production *SchemaProduction) Close() {
	if production != nil {
		production.use.Close()
	}
}

// NeedsPreparation avoids opening a source transaction when no context changed.
func (production *SchemaProduction) NeedsPreparation(cell *SchemaRendering) bool {
	if production == nil || cell == nil {
		return false
	}
	schemaLifecycle.Lock()
	defer schemaLifecycle.Unlock()
	before := cell.facts.Load()
	if !before.Context.EqualEffective(CurrentSchemaContext()) {
		return true
	}
	if transition := schemaLifecycle.current; transition != nil {
		held, ok := transition.prepared[weak.Make(cell)]
		return !ok || held.before != before
	}
	return false
}

// PrepareRendering establishes current and pending facts before source handoff.
// A producer overtaken by publication finishes against the new active context;
// post-announcement producers never extend the finite old cohort.
func (production *SchemaProduction) PrepareRendering(ctx context.Context, cell *SchemaRendering, readOriginal func(int) (*Node, error)) error {
	if production == nil || cell == nil {
		return nil
	}
	if transition := production.transition; transition != nil {
		if err := transition.prepareRendering(ctx, cell, readOriginal, true); err != nil {
			return err
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		schemaLifecycle.Lock()
		current, transition := CurrentSchemaContext(), schemaLifecycle.current
		before := cell.facts.Load()
		if !before.Context.EqualEffective(current) {
			schemaLifecycle.Unlock()
			after, err := deriveSchemaRendering(ctx, current, cell, before, readOriginal, true)
			if err != nil {
				return err
			}
			schemaLifecycle.Lock()
			if current.EqualEffective(CurrentSchemaContext()) && cell.facts.Load() == before {
				cell.facts.Store(after)
			}
			schemaLifecycle.Unlock()
			continue
		}
		if transition == nil {
			schemaLifecycle.Unlock()
			return nil
		}
		if prepared, held := transition.prepared[weak.Make(cell)]; held && prepared.before == before {
			schemaLifecycle.Unlock()
			return nil
		}
		schemaLifecycle.Unlock()
		if err := transition.prepareRendering(ctx, cell, readOriginal, true); err != nil {
			return err
		}
	}
}

// SchemaRenderingFacts is one immutable context-bound result for an exact rendering.
type SchemaRenderingFacts struct {
	Context SchemaContext
	Layout  *Layout
	Tasks   StoredTaskIDs
}

// SchemaRendering owns the current facts of one immutable Markdown rendering.
// Readers capture Facts once and keep its context through iterator consumption.
type SchemaRendering struct {
	markdown string
	source   SchemaContext
	facts    atomic.Pointer[SchemaRenderingFacts]
}

// NewSchemaRendering retains existing facts without copying the rendering's text.
// It is for owners whose candidate counterpart is prepared elsewhere.
func NewSchemaRendering(markdown string, layout *Layout, tasks StoredTaskIDs) *SchemaRendering {
	cell := &SchemaRendering{markdown: markdown}
	context := CurrentSchemaContext()
	if layout != nil && layout.tasks != nil {
		context = SchemaContext{manifest: layout.tasks.manifest}
		tasks = StoredTaskIDs{inventory: layout.tasks}
	} else if tasks.inventory != nil {
		context = SchemaContext{manifest: tasks.inventory.manifest}
	}
	cell.facts.Store(&SchemaRenderingFacts{Context: context, Layout: layout, Tasks: tasks})
	cell.source = context
	if layout == nil && tasks.inventory != nil {
		key := weak.Make(cell)
		schemaLifecycle.Lock()
		schemaLifecycle.texts[key] = struct{}{}
		schemaLifecycle.Unlock()
		runtime.AddCleanup(cell, func(key weak.Pointer[SchemaRendering]) {
			schemaLifecycle.Lock()
			delete(schemaLifecycle.texts, key)
			schemaLifecycle.Unlock()
		}, key)
	}
	return cell
}

// WithLayout carries current and announced facts through a schema-independent
// metadata transformation of this exact rendering.
func (cell *SchemaRendering) WithLayout(change func(*Layout) *Layout) *SchemaRendering {
	return cell.withLayout(func(_ SchemaContext, layout *Layout) *Layout { return change(layout) }, true)
}

// WithLayoutForContext changes only the facts measured under schema. A pending
// counterpart must be prepared from its own source before the producer hands it off.
func (cell *SchemaRendering) WithLayoutForContext(schema SchemaContext, change func(*Layout) *Layout) *SchemaRendering {
	return cell.withLayout(func(context SchemaContext, layout *Layout) *Layout {
		if !context.EqualEffective(schema) {
			return layout
		}
		return change(layout)
	}, false)
}

func (cell *SchemaRendering) withLayout(change func(SchemaContext, *Layout) *Layout, keepPending bool) *SchemaRendering {
	if cell == nil {
		return nil
	}
	for {
		schemaLifecycle.Lock()
		before := cell.facts.Load()
		transition := schemaLifecycle.current
		var pending *SchemaRenderingFacts
		if transition != nil {
			if held, ok := transition.prepared[weak.Make(cell)]; ok && held.before == before {
				pending = held.after
			}
		}
		schemaLifecycle.Unlock()
		facts := *before
		facts.Layout = change(facts.Context, facts.Layout)
		if facts.Layout != nil {
			facts.Tasks = facts.Layout.StoredTaskIDs()
		}
		var after *SchemaRenderingFacts
		if pending != nil && keepPending {
			copy := *pending
			copy.Layout = change(copy.Context, copy.Layout)
			if copy.Layout != nil {
				copy.Tasks = copy.Layout.StoredTaskIDs()
			}
			after = &copy
		}
		next := &SchemaRendering{markdown: cell.markdown, source: cell.source}
		next.facts.Store(&facts)
		schemaLifecycle.Lock()
		var latest *SchemaRenderingFacts
		if transition != nil {
			if held, ok := transition.prepared[weak.Make(cell)]; ok && held.before == before {
				latest = held.after
			}
		}
		if cell.facts.Load() != before || schemaLifecycle.current != transition || latest != pending {
			schemaLifecycle.Unlock()
			continue
		}
		if after != nil {
			transition.prepared[weak.Make(next)] = preparedSchemaRendering{before: &facts, after: after}
		}
		schemaLifecycle.Unlock()
		return next
	}
}

// Discard releases an unpublished candidate counterpart.
func (cell *SchemaRendering) Discard() {
	if cell == nil {
		return
	}
	schemaLifecycle.Lock()
	delete(schemaLifecycle.texts, weak.Make(cell))
	if transition := schemaLifecycle.current; transition != nil {
		delete(transition.prepared, weak.Make(cell))
	}
	schemaLifecycle.Unlock()
}

// Facts captures the current immutable result and its parser context together.
func (cell *SchemaRendering) Facts() SchemaRenderingFacts {
	if cell == nil {
		return SchemaRenderingFacts{}
	}
	return *cell.facts.Load()
}

// SourceContext identifies the original source interpretation, never a later candidate.
func (cell *SchemaRendering) SourceContext() SchemaContext {
	return cell.source
}

// Markdown returns the exact bytes this cell's facts describe.
func (cell *SchemaRendering) Markdown() string {
	if cell == nil {
		return ""
	}
	return cell.markdown
}

// AddedBytesForTest counts the owner cell and its pending candidate facts.
func (cell *SchemaRendering) AddedBytesForTest() int {
	if cell == nil {
		return 0
	}
	bytes := int(unsafe.Sizeof(*cell)) + int(unsafe.Sizeof(SchemaRenderingFacts{}))
	if facts := cell.facts.Load(); facts.Layout == nil {
		bytes += facts.Tasks.AddedBytesForTest()
	}
	schemaLifecycle.Lock()
	defer schemaLifecycle.Unlock()
	if transition := schemaLifecycle.current; transition != nil {
		if prepared, held := transition.prepared[weak.Make(cell)]; held {
			bytes += int(unsafe.Sizeof(*prepared.after)) + int(unsafe.Sizeof(preparedSchemaRendering{}))
			if layout := prepared.after.Layout; layout != nil && layout != prepared.before.Layout {
				_, parts := layout.AddedBytesForTest()
				bytes += int(unsafe.Sizeof(*layout))
				for _, part := range parts {
					bytes += part
				}
			} else if layout == nil {
				bytes += prepared.after.Tasks.AddedBytesForTest()
			}
		}
	}
	return bytes
}

type preparedSchemaRendering struct {
	before *SchemaRenderingFacts
	after  *SchemaRenderingFacts
}

// SchemaTransition is the single announced candidate. Its preparations retain no tree.
type SchemaTransition struct {
	candidate    SchemaContext
	cohort       map[*SchemaUse]struct{}
	prepared     map[weak.Pointer[SchemaRendering]]preparedSchemaRendering
	participants map[*SchemaRegistration]SchemaParticipant
	texts        []weak.Pointer[SchemaRendering]
	finished     bool
	published    bool
}

// Candidate returns the immutable unpublished parser context.
func (transition *SchemaTransition) Candidate() SchemaContext { return transition.candidate }

// AnnouncedSchemaTransition returns the candidate currently being prepared, if any.
func AnnouncedSchemaTransition() *SchemaTransition {
	schemaLifecycle.Lock()
	defer schemaLifecycle.Unlock()
	return schemaLifecycle.current
}

// NotifySchemaOwnersChanged wakes candidate preparation after exact owner revisions change.
func NotifySchemaOwnersChanged() {
	if schemaAnnounced.Load() == nil {
		return
	}
	schemaLifecycle.Lock()
	schemaChangedLocked()
	schemaLifecycle.Unlock()
}

func schemaChangedLocked() {
	close(schemaLifecycle.changed)
	schemaLifecycle.changed = make(chan struct{})
}

// PrepareRendering derives candidate evidence while the owner fences its exact source.
// Layout-bearing owners must supply their original written blocks.
func (transition *SchemaTransition) PrepareRendering(ctx context.Context, cell *SchemaRendering, readOriginal func(int) (*Node, error)) error {
	return transition.prepareRendering(ctx, cell, readOriginal, false)
}

func deriveSchemaRendering(ctx context.Context, candidate SchemaContext, cell *SchemaRendering, before *SchemaRenderingFacts, readOriginal func(int) (*Node, error), byRequest bool) (*SchemaRenderingFacts, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if finished := observeSchemaPreparationForTest(byRequest); finished != nil {
		defer finished()
	}
	scanBefore, parseBefore := ScanWork(), ParseWork()
	defer func() {
		schemaLifecycleWork.scanBytes.Add(ScanWork() - scanBefore)
		schemaLifecycleWork.parseBytes.Add(ParseWork() - parseBefore)
	}()
	layout, err := candidate.RefreshLayoutForSchema(before.Layout, cell.markdown, readOriginal)
	if err != nil {
		return nil, err
	}
	var tasks StoredTaskIDs
	if layout != nil {
		tasks = StoredTaskIDs{inventory: layout.tasks}
	} else {
		tasks = candidate.StoredTaskIDsFromText(cell.markdown)
	}
	if byRequest {
		schemaLifecycleWork.preparedByRequest.Add(1)
	} else {
		schemaLifecycleWork.preparedByInstall.Add(1)
	}
	return &SchemaRenderingFacts{Context: candidate, Layout: layout, Tasks: tasks}, nil
}

func (transition *SchemaTransition) prepareRendering(ctx context.Context, cell *SchemaRendering, readOriginal func(int) (*Node, error), byRequest bool) error {
	if cell == nil {
		return nil
	}
	key := weak.Make(cell)
	schemaLifecycle.Lock()
	if transition.finished || schemaLifecycle.current != transition {
		schemaLifecycle.Unlock()
		return nil
	}
	before := cell.facts.Load()
	if prepared, held := transition.prepared[key]; held && prepared.before == before {
		schemaLifecycle.Unlock()
		return nil
	}
	schemaLifecycle.Unlock()
	after, err := deriveSchemaRendering(ctx, transition.candidate, cell, before, readOriginal, byRequest)
	if err != nil {
		return err
	}
	schemaLifecycle.Lock()
	defer schemaLifecycle.Unlock()
	if cell.facts.Load() != before {
		return nil
	}
	if transition.finished {
		if transition.published && transition.candidate.EqualEffective(CurrentSchemaContext()) {
			cell.facts.Store(after)
		}
		return nil
	}
	if schemaLifecycle.current != transition {
		return nil
	}
	transition.prepared[key] = preparedSchemaRendering{before: before, after: after}
	if !byRequest {
		schemaChangedLocked()
	}
	return nil
}

// InstallContext installs a schema through one cancellable candidate transition.
// Preparation callbacks run outside the lifecycle mutex; publication stores only immutable facts.
func InstallContext(ctx context.Context, value BlockSchema) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case schemaInstall <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-schemaInstall }()
	if err := ctx.Err(); err != nil {
		return err
	}
	candidate, err := CompileSchemaContext(value)
	if err != nil {
		return err
	}
	schemaLifecycle.Lock()
	if err := ctx.Err(); err != nil {
		schemaLifecycle.Unlock()
		return err
	}
	if candidate.EqualEffective(CurrentSchemaContext()) {
		candidate.publish()
		schemaLifecycleWork.equalReinstalls.Add(1)
		schemaLifecycle.Unlock()
		return nil
	}
	transition := &SchemaTransition{
		candidate:    candidate,
		cohort:       make(map[*SchemaUse]struct{}, len(schemaLifecycle.uses)),
		prepared:     make(map[weak.Pointer[SchemaRendering]]preparedSchemaRendering),
		participants: make(map[*SchemaRegistration]SchemaParticipant),
		texts:        make([]weak.Pointer[SchemaRendering], 0, len(schemaLifecycle.texts)),
	}
	for use := range schemaLifecycle.uses {
		transition.cohort[use] = struct{}{}
	}
	for registration, participant := range schemaLifecycle.participants {
		transition.participants[registration] = participant
	}
	for key := range schemaLifecycle.texts {
		transition.texts = append(transition.texts, key)
	}
	schemaLifecycle.current = transition
	schemaAnnounced.Store(transition)
	schemaChangedLocked()
	schemaLifecycle.Unlock()
	published := false
	defer func() {
		schemaLifecycle.Lock()
		transition.finished = true
		transition.prepared = nil
		transition.participants = nil
		transition.cohort = nil
		if schemaLifecycle.current == transition {
			schemaLifecycle.current = nil
			schemaAnnounced.Store(nil)
		}
		if !published && ctx.Err() != nil {
			schemaLifecycleWork.canceled.Add(1)
		}
		schemaChangedLocked()
		schemaLifecycle.Unlock()
	}()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		schemaLifecycle.Lock()
		wake := schemaLifecycle.changed
		cohort := len(transition.cohort)
		texts := make([]*SchemaRendering, 0, len(transition.texts))
		for _, key := range transition.texts {
			if cell := key.Value(); cell != nil {
				texts = append(texts, cell)
			}
		}
		participants := make([]SchemaParticipant, 0, len(transition.participants))
		for _, participant := range transition.participants {
			participants = append(participants, participant)
		}
		schemaLifecycle.Unlock()
		for _, cell := range texts {
			if err := transition.PrepareRendering(ctx, cell, nil); err != nil {
				return err
			}
		}
		for _, participant := range participants {
			if err := participant.PrepareSchema(ctx, transition); err != nil {
				return fmt.Errorf("prepare document schema: %w", err)
			}
		}
		schemaLifecycle.Lock()
		ready := cohort == 0 && len(transition.cohort) == 0
		if ready {
			if err := ctx.Err(); err != nil {
				schemaLifecycle.Unlock()
				return err
			}
			for key, prepared := range transition.prepared {
				if cell := key.Value(); cell != nil && cell.facts.Load() == prepared.before {
					cell.facts.Store(prepared.after)
				}
			}
			candidate.publish()
			published = true
			schemaLifecycleWork.transitions.Add(1)
			transition.published = true
			transition.finished = true
			transition.prepared = nil
			transition.participants = nil
			transition.cohort = nil
			schemaLifecycle.current = nil
			schemaAnnounced.Store(nil)
			schemaChangedLocked()
			schemaLifecycle.Unlock()
			return nil
		}
		if wake != schemaLifecycle.changed {
			schemaLifecycle.Unlock()
			continue
		}
		wake = schemaLifecycle.changed
		schemaLifecycle.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wake:
		}
	}
}
