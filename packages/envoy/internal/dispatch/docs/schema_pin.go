package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// ErrSchemaChangedDuringWrite answers a request's write that two block schema installs overtook:
// one after the schema its step's inputs were made under, and one during the step's second run
// under the installed schema. Nothing of the write is kept, and the same write sent again runs
// under the schema served then.
var ErrSchemaChangedDuringWrite = fmt.Errorf("%w: the block schema changed twice during this write, which stored nothing; send the same request again", ErrServiceUnavailable)

// ErrSchemaChangedDuringRead answers a read that two block schema installs overtook, one during
// the read and one during its second run: nothing of it is kept, and the same read sent again
// answers under the installed schema.
var ErrSchemaChangedDuringRead = fmt.Errorf("%w: the block schema changed twice during this read; send the read again", ErrServiceUnavailable)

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
// served schema is no longer the one the write took, the whole step runs once more under the
// served schema and its second result replaces the first; an install during that second run
// answers ErrSchemaChangedDuringWrite. A run under the served schema that ends in an ordinary
// refusal keeps the loss checks and staged removals it decided, which a write holds once it decides
// them, and the approved-version renderings it made under that schema; it drops its renamed asks and
// their carried authors. Outside a joined write, or inside another step, it runs step once.
func UnderWriteSchema[T any](ctx context.Context, step func() (T, error)) (T, error) {
	return underDocumentSchema(ctx, "", step)
}

func underDocumentSchema[T any](ctx context.Context, artifactID string, step func() (T, error)) (T, error) {
	ledger := ledgerFrom(ctx)
	if ledger == nil || !ledger.pinned || ledger.stepping || ledger.fixed {
		return step()
	}
	ledger.stepping = true
	defer func() { ledger.stepping = false }()
	ledger.atWriteStep()
	took := ledger.schemaOf(artifactID)
	made, err := step()
	ledger.beforeSchemaCheck()
	served := pmdoc.ServedSchema()
	if served != took {
		ledger.staged = ledger.staged.overtaken()
		made, err = step()
		if errors.Is(err, ErrSeedOvertaken) {
			return made, err
		}
		ledger.beforeSchemaCheck()
		if pmdoc.ServedSchema() != served {
			ledger.staged = stagedWrites{}
			var zero T
			return zero, ErrSchemaChangedDuringWrite
		}
	}
	ledger.tookSchema(artifactID, served)
	ledger.applyStaged(err == nil)
	return made, err
}

func (l *Ledger) atWriteStep() {
	if hook := l.service.commitHooks.beforeWriteStep.Load(); hook != nil {
		(*hook)(l)
	}
}

func (l *Ledger) beforeSchemaCheck() {
	if hook := l.service.commitHooks.beforeWriteSchemaCheck.Load(); hook != nil {
		(*hook)()
	}
}

type stagedWrites struct {
	removals         map[string]map[string]heldRemoval
	captured         map[string]map[string]heldRemoval
	capturing        bool
	renamed          map[string]map[string]struct{}
	carried          map[string]map[string]model.Actor
	losses           map[string]*lossCheck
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
	made, _, err := pmdoc.UnderOneSchema(func(schema pmdoc.Schema) (T, error) {
		return operate(withPinnedSchema(ctx, schema), schema)
	})
	if !errors.Is(err, pmdoc.ErrSchemaChangedTwice) {
		return made, err
	}
	if ledger := ledgerFrom(ctx); ledger != nil && ledger.pinned {
		return made, ErrSchemaChangedDuringWrite
	}
	return made, ErrSchemaChangedDuringRead
}
