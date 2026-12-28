package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// ErrSchemaChangedDuringWrite refuses a write that a block schema install overtook before it
// appended, stored or committed anything: nothing of it is kept, and the same write sent again
// runs whole under the installed schema.
var ErrSchemaChangedDuringWrite = fmt.Errorf("%w: the block schema changed during this write, which stored nothing; send the same request again", ErrServiceUnavailable)

// ErrSchemaChangedDuringRead answers a read that two block schema installs overtook, one during
// the read and one during its second run: nothing of it is kept, and the same read sent again
// answers under the installed schema.
var ErrSchemaChangedDuringRead = fmt.Errorf("%w: the block schema changed twice during this read; send the read again", ErrServiceUnavailable)

var errSchemaMoved = errors.New("an install changed the served block schema during the operation")

type pinnedSchemaKey struct{}

func withPinnedSchema(ctx context.Context, schema pmdoc.Schema) context.Context {
	return context.WithValue(ctx, pinnedSchemaKey{}, schema)
}

func pinnedSchema(ctx context.Context) (pmdoc.Schema, bool) {
	if schema, pinned := ctx.Value(pinnedSchemaKey{}).(pmdoc.Schema); pinned {
		return schema, true
	}
	return joinedSchema(ctx)
}

func joinedSchema(ctx context.Context) (pmdoc.Schema, bool) {
	if ledger := ledgerFrom(ctx); ledger != nil && ledger.pinned {
		return ledger.schema, true
	}
	return pmdoc.Schema{}, false
}

func schemaMovedFrom(schema pmdoc.Schema) error {
	if pmdoc.ServedSchema() != schema {
		return errSchemaMoved
	}
	return nil
}

// refuseMovedSchema refuses a request's write once an install replaced the schema its transaction
// joined under (Service.Join), before the write appends, stores or commits; the ledger's commit
// refuses it too where an install lands after this check (Ledger.refuseMovedSchema).
func refuseMovedSchema(ctx context.Context) error {
	schema, joined := joinedSchema(ctx)
	if !joined {
		return nil
	}
	ledger := ledgerFrom(ctx)
	ledger.dependent = true
	if hook := ledger.service.commitHooks.beforeWriteSchemaCheck.Load(); hook != nil {
		(*hook)()
	}
	if pmdoc.ServedSchema() != schema {
		return ErrSchemaChangedDuringWrite
	}
	return nil
}

// underOneSchema runs operate under the schema served when it starts, which operate checks is
// still the served one before it publishes or keeps what it made (schemaMovedFrom). Where an
// install landed before that check, it runs operate once more under the schema served then, and a
// second install during that run answers ErrSchemaChangedDuringRead. A read inside another read
// runs under the outer read's schema and leaves the run again to it; a read inside a request's
// write runs under the schema the write joined under and refuses the write where it moved.
func underOneSchema[T any](ctx context.Context, operate func(context.Context, pmdoc.Schema) (T, error)) (T, error) {
	var zero T
	if schema, pinned := ctx.Value(pinnedSchemaKey{}).(pmdoc.Schema); pinned {
		return operate(ctx, schema)
	}
	if schema, joined := joinedSchema(ctx); joined {
		result, err := operate(ctx, schema)
		if errors.Is(err, errSchemaMoved) {
			return zero, ErrSchemaChangedDuringWrite
		}
		return result, err
	}
	schema := pmdoc.ServedSchema()
	result, err := operate(withPinnedSchema(ctx, schema), schema)
	if !errors.Is(err, errSchemaMoved) {
		return result, err
	}
	schema = pmdoc.ServedSchema()
	result, err = operate(withPinnedSchema(ctx, schema), schema)
	if errors.Is(err, errSchemaMoved) {
		return zero, ErrSchemaChangedDuringRead
	}
	return result, err
}
