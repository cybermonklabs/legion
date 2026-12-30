// Package scratchops declares the operations of the scratch module: one of each form in which a
// module's routes are served, for the tests that hold the form. No deployment's module list holds
// it, so no server answers them and no published document lists them.
package scratchops

import (
	"net/http"
	"reflect"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the scratch module's set.
var Operations = routing.NewSet("scratch", routing.Policy{Resource: "scratch-paints"})

// PaintQuery is the query of the read.
type PaintQuery struct {
	Shade string `query:"shade"`
}

// Paint is what every scratch operation answers. Version is the version of the API the request was
// sent to, and By who sent it, so that an answer shows both.
type Paint struct {
	Name    string `json:"name"`
	Shade   string `json:"shade"`
	Finish  Finish `json:"finish"`
	Version int    `json:"version"`
	By      string `json:"by"`
}

// Finish is a nested object that a body and an answer both hold.
type Finish struct {
	Gloss bool `json:"gloss"`
}

// NewPaint is the body of each write.
type NewPaint struct {
	Name   string `json:"name" required:"true"`
	Finish Finish `json:"finish"`
}

type (
	ReadPaintInput   = routing.In[PaintQuery, struct{}]
	CreatePaintInput = routing.In[struct{}, NewPaint]
	StripPaintsInput = routing.In[struct{}, struct{}]
)

// PaintOutput is the output of the typed operations.
type PaintOutput struct {
	Status int
	Body   Paint
}

// ReadPaint is a typed read.
var ReadPaint = routing.Declare(Operations, routing.Operation[ReadPaintInput, PaintOutput]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/scratch/paints/{name}", Description: "Read a paint by its name."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment, Kind: routing.KindItem, Key: "{name}",
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	},
	Query:   PaintQuery{},
	Answers: routing.AnswerSet{Status: http.StatusOK, Response: Paint{}},
})

// CreatePaint is a typed write to the project its path names.
var CreatePaint = routing.Declare(Operations, routing.Operation[CreatePaintInput, PaintOutput]{
	Huma: huma.Operation{
		Method: http.MethodPost, Path: "/projects/{key}/scratch-paints", Description: "Add a paint to a project.",
		RequestBody: &huma.RequestBody{Content: map[string]*huma.MediaType{
			"application/json": {Schema: requestSchemaWithFinish(NewPaint{})},
		}},
	},
	Policy:  projectWrite,
	Body:    routing.RequestBody{Kind: routing.BodyJSON, Type: NewPaint{}},
	Answers: routing.AnswerSet{Status: http.StatusCreated, Response: Paint{}},
})

// CreateVarnish is the same write as a generated operation, whose handler takes the request and
// the writer.
var CreateVarnish = routing.Declare(Operations, routing.Generated(routing.Operation[CreatePaintInput, PaintOutput]{
	Huma: huma.Operation{
		Method: http.MethodPost, Path: "/projects/{key}/scratch-varnishes", Description: "Add a varnish to a project.",
		RequestBody: &huma.RequestBody{Content: map[string]*huma.MediaType{
			"application/json": {Schema: requestSchemaWithFinish(NewPaint{})},
		}},
	},
	Policy:  projectWrite,
	Body:    routing.RequestBody{Kind: routing.BodyJSON, Type: NewPaint{}},
	Answers: routing.AnswerSet{Status: http.StatusCreated, Response: Paint{}},
}))

// StripPaints is a test hook, which a server serves only with its test-hooks flag.
var StripPaints = routing.Declare(Operations, routing.Operation[StripPaintsInput, PaintOutput]{
	Huma: huma.Operation{Method: http.MethodPost, Path: "/scratch/_test/strip", Description: "Test hook: strip every paint."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment, Scope: routing.ScopeNoWrite, TestHook: true,
	},
	Answers: routing.AnswerSet{Status: http.StatusOK, Response: Paint{}},
})

var projectWrite = routing.Policy{
	Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, Kind: routing.KindCollection,
	Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
}

func requestSchemaWithFinish(body any) *huma.Schema {
	registry := routing.NewRegistry(nil)
	types := []reflect.Type{reflect.TypeOf(body), reflect.TypeFor[Finish]()}
	schema := registry.Schema(types[0], false, "")
	routing.FinishSchemas(registry, 2, routing.SchemaSets{Requests: types, RequestOnly: types})
	// Finish is shared with answers, whose gloss is always written, but an input may omit it.
	schema.Properties["finish"] = registry.Schema(types[1], false, "")
	return schema
}

func coatRequestSchema() *huma.Schema {
	return &huma.Schema{Extensions: map[string]any{"oneOf": routing.KeyedMembers([]routing.UnionArm{
		{Ref: map[string]any{"$ref": routing.SchemaPrefix + "DryCoat"}, Picks: []string{"dry"}},
		{Ref: map[string]any{"allOf": []any{requestSchemaWithFinish(WetCoat{})}}, Picks: []string{"wet"}},
	}, "state")}}
}
