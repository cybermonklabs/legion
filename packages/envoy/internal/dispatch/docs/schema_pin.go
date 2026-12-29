package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// ErrSchemaChangedDuringWrite answers a request's write that two block schema installs overtook:
// one during a schema-dependent step, and one while the step rendered whole again under the
// installed schema. Nothing of the write is kept, and the same write sent again runs under the
// schema served then.
var ErrSchemaChangedDuringWrite = fmt.Errorf("%w: the block schema changed twice during this write, which stored nothing; send the same request again", ErrServiceUnavailable)

// ErrSchemaChangedDuringRead answers a read that two block schema installs overtook, one during
// the read and one during its second run: nothing of it is kept, and the same read sent again
// answers under the installed schema.
var ErrSchemaChangedDuringRead = fmt.Errorf("%w: the block schema changed twice during this read; send the read again", ErrServiceUnavailable)

var errSchemaMoved = errors.New("an install changed the served block schema during the operation")

type pinnedSchemaKey struct{}

func withPinnedSchema(ctx context.Context, schema pmdoc.Schema) context.Context {
	return context.WithValue(ctx, pinnedSchemaKey{}, schema)
}

func schemaMovedFrom(schema pmdoc.Schema) error {
	if pmdoc.ServedSchema() != schema {
		return errSchemaMoved
	}
	return nil
}

func underWriteSchema[T any](ctx context.Context, made T, madeErr error, rerender func() (T, error)) (T, error) {
	ledger := ledgerFrom(ctx)
	if ledger == nil || !ledger.pinned {
		return made, madeErr
	}
	ledger.beforeSchemaCheck()
	if pmdoc.ServedSchema() == ledger.schema {
		return made, madeErr
	}
	served := pmdoc.ServedSchema()
	again, err := rerender()
	if err != nil {
		return again, err
	}
	ledger.beforeSchemaCheck()
	if pmdoc.ServedSchema() != served {
		var zero T
		return zero, ErrSchemaChangedDuringWrite
	}
	ledger.schema = served
	return again, nil
}

// UnderWriteSchema runs step, a schema-dependent step of the write joined on ctx, and runs it
// once more where an install replaced the write's schema during it, as Join says; a second
// install during that run answers ErrSchemaChangedDuringWrite. Outside a joined write it runs
// step once.
func UnderWriteSchema(ctx context.Context, step func() error) error {
	err := step()
	_, err = underWriteSchema(ctx, struct{}{}, err, func() (struct{}, error) { return struct{}{}, step() })
	return err
}

func (l *Ledger) beforeSchemaCheck() {
	if hook := l.service.commitHooks.beforeWriteSchemaCheck.Load(); hook != nil {
		(*hook)()
	}
}

func underOneSchema[T any](ctx context.Context, operate func(context.Context, pmdoc.Schema) (T, error)) (T, error) {
	if schema, pinned := ctx.Value(pinnedSchemaKey{}).(pmdoc.Schema); pinned {
		return operate(ctx, schema)
	}
	made, _, err := pmdoc.UnderOneSchema(func(schema pmdoc.Schema) (T, error) {
		return operate(withPinnedSchema(ctx, schema), schema)
	})
	if errors.Is(err, pmdoc.ErrSchemaChangedTwice) {
		return made, ErrSchemaChangedDuringRead
	}
	return made, err
}
