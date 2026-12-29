package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type blockSchemaRead struct {
	Version    int                     `json:"version"`
	Nodes      installedSchemaElements `json:"nodes,omitempty"`
	Marks      installedSchemaElements `json:"marks,omitempty"`
	Types      installedSchemaElements `json:"types"`
	StoreTypes []storeTypeRead         `json:"store_types,omitzero"`
	LensKinds  []lensKindRead          `json:"lens_kinds,omitzero"`
}

type installedSchemaElements json.RawMessage

func (e installedSchemaElements) MarshalJSON() ([]byte, error) {
	return json.RawMessage(e).MarshalJSON()
}

func (e *installedSchemaElements) UnmarshalJSON(data []byte) error {
	return (*json.RawMessage)(e).UnmarshalJSON(data)
}

func (installedSchemaElements) JSONSchemaBytes() ([]byte, error) {
	return json.Marshal(map[string]any{
		"type":  "array",
		"items": map[string]any{"type": "object", "additionalProperties": true},
		"description": "elements of the installed block schema, each as packages/contracts/schemas/block-schema.schema.json " +
			"declares it: a node or a mark of the Proof schema, or a typed block",
	})
}

func (installedSchemaElements) InlineJSONSchema() {}

type storeTypeRead struct {
	Name       string               `json:"name"`
	Attributes []storeAttributeRead `json:"attributes"`
}

type storeAttributeRead struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type lensKindRead struct {
	ID        string                   `json:"id"`
	Ref       string                   `json:"ref"`
	Words     string                   `json:"words"`
	WordsTree displaymodel.DisplayTree `json:"words_tree,omitempty"`
	Sources   []lensKindSourceRead     `json:"sources"`
}

type lensKindSourceRead struct {
	ID            string                   `json:"id"`
	Ref           string                   `json:"ref"`
	Standard      string                   `json:"standard"`
	StandardTree  displaymodel.DisplayTree `json:"standard_tree,omitempty"`
	Reference     string                   `json:"reference"`
	ReferenceTree displaymodel.DisplayTree `json:"reference_tree,omitempty"`
}

func (s *server) getBlockSchema(w http.ResponseWriter, r *http.Request) {
	var answer blockSchemaRead
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &answer); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the installed block schema: %w", err))
		return
	}
	ctx := r.Context()
	tx, err := s.Deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("begin the read of the store's types and the lens catalogue: %w", err))
		return
	}
	defer tx.Rollback(ctx)
	types, err := schemanodes.StoreTypesIn(ctx, tx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer.StoreTypes = make([]storeTypeRead, len(types))
	for index, typ := range types {
		read := storeTypeRead{Name: typ.Name, Attributes: make([]storeAttributeRead, len(typ.Attributes))}
		for at, attribute := range typ.Attributes {
			read.Attributes[at] = storeAttributeRead{Name: attribute.Name, Kind: string(attribute.Kind)}
		}
		answer.StoreTypes[index] = read
	}
	catalogue, err := refs.LensCatalogue(ctx, tx, model.Actor{})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(ctx, core.WantsDisplayTrees(r))
	answer.LensKinds = readLensKinds(catalogue, reader)
	_ = tx.Rollback(ctx)
	reader.Resolve()
	routing.WriteJSON(w, http.StatusOK, answer)
}

func readLensKinds(catalogue []refs.CatalogueKind, reader *core.DisplayTreeReader) []lensKindRead {
	answer := make([]lensKindRead, len(catalogue))
	for index, kind := range catalogue {
		read := &answer[index]
		*read = lensKindRead{
			ID: kind.ID, Ref: refs.StoreRef(graphstore.KindLensKind, kind.ID), Words: kind.Words,
			Sources: make([]lensKindSourceRead, len(kind.Sources)),
		}
		reader.Text(&read.WordsTree, read.Words)
		for at, source := range kind.Sources {
			held := &read.Sources[at]
			*held = lensKindSourceRead{
				ID: source.ID, Ref: refs.StoreRef(graphstore.KindConstraint, source.ID),
				Standard: source.Standard, Reference: source.Reference,
			}
			reader.Text(&held.StandardTree, held.Standard)
			reader.Text(&held.ReferenceTree, held.Reference)
		}
	}
	return answer
}

func (s *server) getBlockSchemaBytes(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(pmdoc.SchemaJSON())
}
