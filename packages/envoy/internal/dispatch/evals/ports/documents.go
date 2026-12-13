package ports

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Ledger interface {
	Now(context.Context) (time.Time, error)
	Queue(func(*store.WriteBatch) error) error
	AfterWrites(func(*store.WriteBatch) error) error
	Commit(context.Context) error
	Discard()
}

type Blocks interface {
	Len() int
	Has(string) bool
	Range(string) (from, to int, found bool)
}

type Edits interface {
	Insert(after, markdown string)
	Delete(block string)
	Apply(context.Context, string, dispatchwire.ActorRecord) (applied int, changed bool, err error)
}

type DocumentWrite interface {
	Create(ctx context.Context, project *string, slug, name, markdown string, actor dispatchwire.ActorRecord) error
	LockProjectArtifacts(context.Context, pgx.Tx, string) error
	Edit(ctx context.Context, id, name string, edits Edits, actor dispatchwire.ActorRecord) error
	Committed()
}

type Documents interface {
	Join(context.Context, pgx.Tx) (context.Context, Ledger)
	LockProjectArtifacts(context.Context, pgx.Tx, string) error
	Blocks(context.Context, string) (Blocks, error)
	TextWithBlocks(context.Context, string) (string, Blocks, error)
	NewEdits() Edits
	NewWrite(Ledger) DocumentWrite
}

type DocumentStage uint8

const (
	DocumentCreate DocumentStage = iota
	DocumentEdit
	DocumentVersion
)

type DocumentError struct {
	Stage DocumentStage
	Err   error
}

func (e *DocumentError) Error() string { return e.Err.Error() }
func (e *DocumentError) Unwrap() error { return e.Err }
