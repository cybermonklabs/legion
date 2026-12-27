package api

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	cacheViewerValue = "(select value from cache_viewer)"
	cacheReaderValue = "(select value from cache_reader)"
)

func scopeCacheReadWith(viewerParam, authorParam string) string {
	return `with ` + store.ScopeCacheReadCTE + `, cache_viewer as materialized(select ` + cacheViewerSQL(viewerParam) + ` as value),
		cache_reader as materialized(select ` + refs.ScopeReaderSQL(authorParam, cacheViewerValue) + ` as value) `
}

func cacheAuthor(ctx context.Context) model.Actor {
	if lazy, carried := ctx.Value(requestViewerKey{}).(*lazyViewer); carried {
		return lazy.caller
	}
	return model.ServerReader
}

func questionSourceEvidenceSQL(kindParam, idParam string) string {
	return `concat_ws('|',` + refs.ScopeAccessEvidence(kindParam, idParam, cacheViewerValue) + `,` +
		refs.ScopePendingEvidence(kindParam, idParam+`::uuid`, cacheReaderValue) + `)`
}

func normalizedCacheViewer(ctx context.Context, raw []byte) (context.Context, string, error) {
	validation, err := cacheViewerContext(ctx, raw)
	if err != nil {
		return ctx, "", err
	}
	viewer, _ := viewerFrom(validation)
	return validation, string(access.VisibilityArgument(viewer)), nil
}

type scopeCacheSnapshotKey struct{}

func (s *server) scopeCacheQueryer(ctx context.Context) queryer {
	if tx, ok := ctx.Value(scopeCacheSnapshotKey{}).(pgx.Tx); ok {
		return tx
	}
	return s.deps.Store.Pool
}

func (s *server) beginScopeCacheSnapshot(ctx context.Context) (context.Context, pgx.Tx, error) {
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return ctx, nil, err
	}
	if _, carried := ctx.Value(requestViewerKey{}).(*lazyViewer); carried {
		ctx, _, err = snapshotViewerOf(ctx, tx)
		if err != nil {
			_ = tx.Rollback(ctx)
			return ctx, nil, err
		}
	}
	return context.WithValue(ctx, scopeCacheSnapshotKey{}, tx), tx, nil
}
func (s *server) beginCommentListSnapshot(ctx context.Context, owner owner) (context.Context, pgx.Tx, commentListBasis, error) {
	ctx, tx, err := s.beginScopeCacheSnapshot(ctx)
	if err != nil {
		return ctx, nil, commentListBasis{}, err
	}
	basis, err := s.readCommentListBasis(ctx, owner)
	if err != nil {
		_ = tx.Rollback(ctx)
		return ctx, nil, commentListBasis{}, err
	}
	ctx, err = cacheViewerContext(ctx, basis.viewer)
	if err != nil {
		_ = tx.Rollback(ctx)
		return ctx, nil, commentListBasis{}, err
	}
	return ctx, tx, basis, nil
}
func (s *server) commentThreadPageMiss(
	baseCtx, validationCtx context.Context, who model.Actor, owner owner, key, artifact string, page threadPage, trees bool, initial commentListBasis,
) (commentThreadPage, commentListBasis, context.Context, error) {
	ctx, tx, current, err := s.beginCommentListSnapshot(baseCtx, owner)
	if err != nil {
		return commentThreadPage{}, commentListBasis{}, validationCtx, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	read, err := s.readCommentThreadPage(ctx, who, key, artifact, page, trees)
	if err != nil {
		return commentThreadPage{}, commentListBasis{}, ctx, err
	}
	return read, current, ctx, nil
}


func cacheViewerArgument(ctx context.Context) ([]byte, error) {
	if lazy, carried := ctx.Value(requestViewerKey{}).(*lazyViewer); carried {
		if lazy.held || (lazy.read.Load() && lazy.err == nil && ctx.Value(scopeCacheSnapshotKey{}) != nil) {
			return json.Marshal(struct {
				Viewer json.RawMessage `json:"viewer"`
			}{access.VisibilityArgument(lazy.viewer)})
		}
		credential, err := access.CredentialArgument(lazy.caller)
		if err != nil {
			return nil, err
		}
		return json.Marshal(struct {
			Credential json.RawMessage `json:"credential"`
		}{credential})
	}
	return json.Marshal(struct {
		Viewer json.RawMessage `json:"viewer"`
	}{access.VisibilityArgument(*model.ServerViewer)})
}

func cacheViewerSQL(parameter string) string {
	return `(case when ` + parameter + `::jsonb ? 'credential' then ` + access.ResolveArgumentSQL(`(`+parameter+`::jsonb->'credential')`) + ` else ` + parameter + `::jsonb->'viewer' end)`
}

func cacheViewerContext(ctx context.Context, raw []byte) (context.Context, error) {
	if len(raw) == 0 {
		return ctx, nil
	}
	var value struct {
		Person, Session    *string
		Open, All, Private bool
		Sees, Lists        []string
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return ctx, err
	}
	viewer := model.Viewer{Open: value.Open, All: value.All, AnyPrivate: value.Private, Restricted: !value.Open, Sees: value.Sees, Lists: value.Lists}
	if value.Person != nil {
		viewer.Person = *value.Person
	}
	if value.Session != nil {
		viewer.Session = *value.Session
	}
	lazy, carried := ctx.Value(requestViewerKey{}).(*lazyViewer)
	if !carried {
		return withHeldViewer(ctx, viewer), nil
	}
	held := &lazyViewer{caller: lazy.caller, viewer: viewer, held: true}
	if listed := lazy.listed.Load(); listed != nil {
		holdListed(held, viewer, *listed)
	}
	return withReadViewer(ctx, held), nil
}
