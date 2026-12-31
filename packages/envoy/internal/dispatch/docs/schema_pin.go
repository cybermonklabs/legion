package docs

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// ErrSeedOvertaken answers a seed held to one schema (WithSeedSchema) that an install overtook.
// The seed stored nothing, and its caller ends the transaction.
var ErrSeedOvertaken = errors.New("an install changed the block schema that the seed's text was judged under")

var errSchemaMoved = errors.New("an install changed the served block schema during the operation")

type pinnedSchemaKey struct{}

// WithCapturedSchema lets a surrounding read own the schema check and retry budget of nested
// document reads. Its caller must discard the complete result if the captured schema moves.
func WithCapturedSchema(ctx context.Context, schema pmdoc.Schema) context.Context {
	return withPinnedSchema(ctx, schema)
}

func withPinnedSchema(ctx context.Context, schema pmdoc.Schema) context.Context {
	return context.WithValue(ctx, pinnedSchemaKey{}, schema)
}

func schemaMovedFrom(schema pmdoc.Schema) error {
	if pmdoc.ServedSchema() != schema {
		return errSchemaMoved
	}
	return nil
}

// UnderWriteSchema runs step, a schema-dependent step of the write joined on ctx. The step returns
// everything it decides and changes nothing shared before the check that follows it. Where the
// served schema is no longer the one the run was made under, the whole step runs again under the
// served schema, as often as an install overtakes it, and the last run's result alone is kept.
// Once ctx has ended, an overtaken run answers ctx's error in place of another run. A run under
// the served schema that ends in an ordinary refusal keeps the loss checks and staged removals it
// decided, which a write holds once it decides them, and the approved-version renderings it made
// under that schema; it drops its renamed asks with their carried authors and its staged marks.
// Outside a joined write, or inside another step, it runs step once.
func UnderWriteSchema[T any](ctx context.Context, step func() (T, error)) (T, error) {
	return underDocumentSchema(ctx, "", step)
}

func underDocumentSchema[T any](ctx context.Context, artifactID string, step func() (T, error)) (T, error) {
	ledger := ledgerFrom(ctx)
	if ledger == nil || !ledger.pinned || ledger.stepping {
		return step()
	}
	ledger.stepping = true
	defer func() { ledger.stepping = false }()
	ledger.atWriteStep()
	took := ledger.schemaOf(artifactID)
	for {
		made, err := step()
		if errors.Is(err, ErrSeedOvertaken) {
			return made, err
		}
		ledger.beforeSchemaCheck()
		served := pmdoc.ServedSchema()
		if served == took {
			ledger.tookSchema(artifactID, served)
			ledger.applyStaged(err == nil)
			return made, err
		}
		ledger.staged = ledger.staged.overtaken()
		if err := ctx.Err(); err != nil {
			var zero T
			return zero, err
		}
		took = served
	}
}

func repeatUnderDocumentSchema[T any](ctx context.Context, artifactID string, step func(overtaken bool) (T, error)) (T, error) {
	runs := 0
	return underDocumentSchema(ctx, artifactID, func() (T, error) {
		runs++
		return step(runs > 1)
	})
}

func (l *Ledger) atWriteStep() {
	l.service.commitHooks.writeStep(l)
}

func (l *Ledger) beforeSchemaCheck() {
	l.service.commitHooks.writeSchemaCheck()
}

type stagedWrites struct {
	removals         map[string]map[string]heldRemoval
	captured         map[string]map[string]heldRemoval
	capturing        bool
	renamed          map[string]map[string]struct{}
	carried          map[string]map[string]model.Actor
	losses           map[string]*lossCheck
	marks            map[string]*stagedMarks
	approvedCarries  map[string]stagedApprovedCarry
	overtakenCarries map[string]int
}

func (s stagedWrites) overtaken() stagedWrites {
	var next stagedWrites
	for artifactID, carry := range s.approvedCarries {
		if next.overtakenCarries == nil {
			next.overtakenCarries = make(map[string]int, len(s.approvedCarries))
		}
		next.overtakenCarries[artifactID] = carry.entry.number
	}
	return next
}

func (l *Ledger) schemaOf(artifactID string) pmdoc.Schema {
	if schema, took := l.schemas[artifactID]; took {
		return schema
	}
	return l.schema
}

func (l *Ledger) tookSchema(artifactID string, schema pmdoc.Schema) {
	if artifactID == "" {
		l.schema = schema
		return
	}
	if l.schemas == nil {
		l.schemas = make(map[string]pmdoc.Schema, 1)
	}
	l.schemas[artifactID] = schema
}

func (l *Ledger) stageRemoval(artifactID, ask string, removal heldRemoval) {
	if l.staged.capturing {
		holdRemoval(&l.staged.captured, artifactID, ask, removal)
		return
	}
	if l.stepping {
		holdRemoval(&l.staged.removals, artifactID, ask, removal)
		return
	}
	holdRemoval(&l.removals, artifactID, ask, removal)
}

func holdRemoval(removals *map[string]map[string]heldRemoval, artifactID, ask string, removal heldRemoval) {
	if *removals == nil {
		*removals = map[string]map[string]heldRemoval{}
	}
	if (*removals)[artifactID] == nil {
		(*removals)[artifactID] = map[string]heldRemoval{}
	}
	(*removals)[artifactID][ask] = removal
}

func (l *Ledger) holdsRemoval(artifactID, ask string) bool {
	_, held := l.removals[artifactID][ask]
	_, staged := l.staged.removals[artifactID][ask]
	_, captured := l.staged.captured[artifactID][ask]
	return held || staged || captured
}

func (l *Ledger) captureRemovals(decide func() error) (map[string]map[string]heldRemoval, error) {
	previous, capturing := l.staged.captured, l.staged.capturing
	l.staged.captured, l.staged.capturing = nil, true
	defer func() { l.staged.captured, l.staged.capturing = previous, capturing }()
	err := decide()
	return l.staged.captured, err
}

func (l *Ledger) stageRemovals(removals map[string]map[string]heldRemoval) {
	for artifactID, held := range removals {
		for ask, removal := range held {
			if !l.holdsRemoval(artifactID, ask) {
				l.stageRemoval(artifactID, ask, removal)
			}
		}
	}
}

func (l *Ledger) stageRenamedAsks(write *liveWrite, renamed map[string]struct{}, carried map[string]model.Actor) {
	if !l.stepping {
		mergeInto(&write.renamedAskBlockIDs, renamed)
		mergeInto(&write.carriedAskAuthors, carried)
		return
	}
	if l.staged.renamed == nil {
		l.staged.renamed = map[string]map[string]struct{}{}
		l.staged.carried = map[string]map[string]model.Actor{}
	}
	held := l.staged.renamed[write.artifactID]
	mergeInto(&held, renamed)
	l.staged.renamed[write.artifactID] = held
	authors := l.staged.carried[write.artifactID]
	mergeInto(&authors, carried)
	l.staged.carried[write.artifactID] = authors
}

func (l *Ledger) stageLoss(write *liveWrite, check *lossCheck) {
	if !l.stepping {
		write.loss = check
		return
	}
	if l.staged.losses == nil {
		l.staged.losses = map[string]*lossCheck{}
	}
	l.staged.losses[write.artifactID] = check
}

func (l *Ledger) applyStaged(succeeded bool) {
	staged := l.staged
	l.staged = stagedWrites{}
	for artifactID, held := range staged.removals {
		for ask, removal := range held {
			if _, kept := l.removals[artifactID][ask]; !kept {
				holdRemoval(&l.removals, artifactID, ask, removal)
			}
		}
	}
	if succeeded {
		for artifactID, renamed := range staged.renamed {
			if write := l.live[artifactID]; write != nil {
				mergeInto(&write.renamedAskBlockIDs, renamed)
				mergeInto(&write.carriedAskAuthors, staged.carried[artifactID])
			}
		}
		for artifactID, marks := range staged.marks {
			if write := l.live[artifactID]; write != nil {
				marks.record(write)
			}
		}
	}
	for artifactID, check := range staged.losses {
		if write := l.live[artifactID]; write != nil {
			write.loss = check
		}
	}
	for _, carry := range staged.approvedCarries {
		carry.room.keep(carry.entry)
	}
}

func underOneSchema[T any](ctx context.Context, operate func(context.Context, pmdoc.Schema) (T, error)) (T, error) {
	if schema, pinned := ctx.Value(pinnedSchemaKey{}).(pmdoc.Schema); pinned {
		return operate(ctx, schema)
	}
	made, _, err := pmdoc.UnderOneSchema(ctx, func(schema pmdoc.Schema) (T, error) {
		return operate(withPinnedSchema(ctx, schema), schema)
	})
	return made, err
}
