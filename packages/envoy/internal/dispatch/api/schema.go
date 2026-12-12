package api

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// blockSchemaRead is what GET /api/v1/schema/blocks answers: the block schema this process
// installed, member for member as pmdoc.SchemaJSON renders it - its version, the Proof schema's
// nodes and marks, and its typed blocks - and beside those members the types of the store that
// declare no block type and the lens catalogue, both read from the store on the request. A reader
// of the block schema reads the members it always read, and the version is the installed block
// schema's: no store type and no lens kind moves it, and none closes an editor's socket.
type blockSchemaRead struct {
	// Version is the installed block schema's version, which clients present when they admit a
	// document.
	Version int `json:"version"`
	// Nodes, Marks and Types are the installed block schema's own members, as it renders them.
	Nodes installedSchemaElements `json:"nodes,omitempty"`
	Marks installedSchemaElements `json:"marks,omitempty"`
	Types installedSchemaElements `json:"types"`
	// StoreTypes is every type of the store that declares no block type, by name, each with the
	// attributes its attribute nodes hold.
	StoreTypes []storeTypeRead `json:"store_types,omitzero"`
	// LensKinds is the lens catalogue, by id: each kind with its words and the constraint that
	// holds its primary source.
	//
	// This build answers both on every request, as lists that are never null, which `omitzero`
	// drops from no answer of it: only a nil list is zero. A server of the release before answers
	// this route without either during a roll, so the document marks both optional and a reader
	// takes an answer that carries neither as holding no store type and no lens kind.
	LensKinds []lensKindRead `json:"lens_kinds,omitzero"`
}

// installedSchemaElements is one member of the installed block schema - its nodes, its marks or
// its typed blocks - held as the bytes pmdoc.SchemaJSON rendered, so nothing between the install
// and the answer reshapes it.
type installedSchemaElements json.RawMessage

// MarshalJSON writes the member's bytes where they stand.
func (e installedSchemaElements) MarshalJSON() ([]byte, error) {
	return json.RawMessage(e).MarshalJSON()
}

// UnmarshalJSON keeps the bytes as they came.
func (e *installedSchemaElements) UnmarshalJSON(data []byte) error {
	return (*json.RawMessage)(e).UnmarshalJSON(data)
}

// JSONSchemaBytes is the schema the OpenAPI emitter writes for each member: a list of the block
// schema's elements, each the object packages/contracts/schemas/block-schema.schema.json declares.
func (installedSchemaElements) JSONSchemaBytes() ([]byte, error) {
	return json.Marshal(map[string]any{
		"type":  "array",
		"items": map[string]any{"type": "object", "additionalProperties": true},
		"description": "elements of the installed block schema, each as packages/contracts/schemas/block-schema.schema.json " +
			"declares it: a node or a mark of the Proof schema, or a typed block",
	})
}

// InlineJSONSchema marks the schema to be written where each member stands rather than declared
// under a name of its own: the names a client imports for these elements are @legion/contracts'
// block-schema types.
func (installedSchemaElements) InlineJSONSchema() {}

// storeTypeRead is one type of the store that declares no block type (schemanodes.StoreTypesIn).
type storeTypeRead struct {
	Name       string               `json:"name"`
	Attributes []storeAttributeRead `json:"attributes"`
}

// storeAttributeRead is one attribute a store type holds: the name a value of it is stored under
// and the kind of value it holds.
type storeAttributeRead struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// lensKindRead is one kind of the lens catalogue (refs.LensCatalogue): its id, its address, the
// words a person reads for it, and the constraint each of its constrained_by tuples reaches, which
// for a kind of the catalogue is the one that holds its primary source as standard and that
// source's reference. Its words, and each source's standard and reference, carry their display
// tree beside them for a caller that sent `Dispatch-Trees: 1`; every tree field is omitempty, so
// an answer without the header keeps its bytes.
type lensKindRead struct {
	ID        string                   `json:"id"`
	Ref       string                   `json:"ref"`
	Words     string                   `json:"words"`
	WordsTree displaymodel.DisplayTree `json:"words_tree,omitempty"`
	Sources   []lensKindSourceRead     `json:"sources"`
}

// lensKindSourceRead is one constraint a lens kind is held to.
type lensKindSourceRead struct {
	ID            string                   `json:"id"`
	Ref           string                   `json:"ref"`
	Standard      string                   `json:"standard"`
	StandardTree  displaymodel.DisplayTree `json:"standard_tree,omitempty"`
	Reference     string                   `json:"reference"`
	ReferenceTree displaymodel.DisplayTree `json:"reference_tree,omitempty"`
}

// getBlockSchema answers the installed block schema and, read from the store on this request, the
// store's types that declare no block type and the lens catalogue. Both are read in one read-only
// transaction at repeatable read, so a migration or `envoy-dispatch lens-kind-add` that commits
// between the reads is read whole or not at all, and the store's types in one round trip
// (schemanodes.StoreTypesIn). The catalogue is read through the predicate with no credential, as
// the route takes none: a lens kind and its source are project-visible and in no project, so every
// caller reads them. Both are read on cataloguePool, so the route answers every caller what a
// signed-in viewer reads and no row of a project. Nothing here is cached, so a type or a kind a
// migration or `envoy-dispatch lens-kind-add` writes is answered by the next request of every
// process.
func (s *server) getBlockSchema(w http.ResponseWriter, r *http.Request) {
	var answer blockSchemaRead
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &answer); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the installed block schema: %w", err))
		return
	}
	ctx := r.Context()
	tx, err := s.cataloguePool().BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("begin the read of the store's types and the lens catalogue: %w", err))
		return
	}
	// The transaction reads only, so its end is a rollback whatever happened.
	defer tx.Rollback(ctx)
	types, err := schemanodes.StoreTypesIn(ctx, tx)
	if err != nil {
		s.writeHandlerError(w, r, err)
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
		s.writeHandlerError(w, r, err)
		return
	}
	// Each kind's words and each source's texts are registered with the request's reader against
	// the fields of the answer itself, whose lists nothing appends to afterwards.
	reader := s.readDisplayTrees(ctx, wantsDisplayTrees(r))
	answer.LensKinds = readLensKinds(catalogue, reader)
	// The reader reads the table and stores what it did not hold on connections of its own, which
	// the pool refuses a caller still holding the transaction's, so the read ends here, ahead of
	// the deferred rollback.
	_ = tx.Rollback(ctx)
	reader.resolve()
	WriteJSON(w, http.StatusOK, answer)
}

// readLensKinds builds both catalogue answers from the same recorded kinds and source fields.
func readLensKinds(catalogue []refs.CatalogueKind, reader *displayTreeReader) []lensKindRead {
	answer := make([]lensKindRead, len(catalogue))
	for index, kind := range catalogue {
		read := &answer[index]
		*read = lensKindRead{
			ID: kind.ID, Ref: refs.StoreRef(graphstore.KindLensKind, kind.ID), Words: kind.Words,
			Sources: make([]lensKindSourceRead, len(kind.Sources)),
		}
		reader.text(&read.WordsTree, read.Words)
		for at, source := range kind.Sources {
			held := &read.Sources[at]
			*held = lensKindSourceRead{
				ID: source.ID, Ref: refs.StoreRef(graphstore.KindConstraint, source.ID),
				Standard: source.Standard, Reference: source.Reference,
			}
			reader.text(&held.StandardTree, held.Standard)
			reader.text(&held.ReferenceTree, held.Reference)
		}
	}
	return answer
}

// cataloguePool is the pool the deployment's own nodes of no project are read on: the store's
// types and the lens catalogue, which GET /api/v1/schema/blocks and GET /api/v2/lens-kinds answer
// every caller, one with no credential among them. Row security shows those nodes to every viewer
// that is set (dispatch_node_visible, migration 20261207104632), and an anonymous caller of those
// public routes is served the viewer that sees nothing (model.Viewer{}), for which the request
// store answers none of them. So they are read on the system store while the server has one; the
// catalogue reads nodes of no project alone (refs.LensCatalogue), and the store's types are nodes
// of no project, so no row of a project reaches either answer. A server with no system store
// reads them on its store.
func (s *server) cataloguePool() *store.Pool {
	if s.deps.System != nil && s.deps.System.Pool != nil {
		return s.deps.System.Pool
	}
	return s.deps.Store.Pool
}

// getBlockSchemaBytes answers GET /api/v2/block-schema: the block schema this process installed,
// the bytes pmdoc.SchemaJSON pre-rendered, written as they stand, as that route declares them.
// The store's types and the lens catalogue are GET /api/v1/schema/blocks's (getBlockSchema).
func (s *server) getBlockSchemaBytes(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(pmdoc.SchemaJSON())
}
