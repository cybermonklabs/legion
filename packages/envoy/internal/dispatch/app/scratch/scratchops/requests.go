package scratchops

import (
	"net/http"
	"reflect"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type WetCoat struct {
	State  string `json:"state"`
	Name   string `json:"name"`
	Finish Finish `json:"finish"`
}

type DryCoat struct {
	State string `json:"state"`
	Hours int    `json:"hours"`
}

type Coat struct {
	State   string   `json:"state"`
	Name    string   `json:"name"`
	Finish  Finish   `json:"finish"`
	Hours   int      `json:"hours"`
	Tags    []string `json:"tags"`
	Version int      `json:"version"`
	By      string   `json:"by"`
}

// ApplyCoatInput holds a WetCoat or a DryCoat as its body. Tags is a comma list.
type ApplyCoatInput struct {
	routing.Chain
	Project string   `path:"key"`
	Tags    []string `query:"tags"`
	Body    any
}

type CoatOutput struct{ Body Coat }

// ApplyCoat is a typed write whose body is one of two types, by its state.
var ApplyCoat = routing.Declare(Operations, routing.Operation[ApplyCoatInput, CoatOutput]{
	Huma: huma.Operation{
		Method: http.MethodPost, Path: "/projects/{key}/scratch-coats", Description: "Apply a coat, wet or dry.",
		DefaultStatus: http.StatusCreated,
		RequestBody: &huma.RequestBody{Content: map[string]*huma.MediaType{
			"application/json": {Schema: coatRequestSchema()},
		}},
	},
	Policy: projectWrite,
	Body:   routing.BodyForm{Kind: routing.BodyStateUnion, Arms: map[string]reflect.Type{"wet": reflect.TypeFor[WetCoat](), "dry": reflect.TypeFor[DryCoat]()}},
})

// Filters are what a list of paints is narrowed by. Shade none names the paints that have none.
type Filters struct {
	Issue routing.Optional[string] `query:"issue" allowEmptyValue:"true"`
	Shade string                   `query:"shade"`
	Names []string                 `query:"name,explode"`
}

// ListPaintsInput is an input that either reader reads.
type ListPaintsInput struct {
	Project string `path:"key"`
	Limit   int    `query:"limit" minimum:"0" maximum:"10" default:"2"`
	Offset  int    `query:"offset" minimum:"0"`
	Filters
	Sort string `query:"sort" enum:"name,-name,issue,-issue" default:"name"`
}

type ListedPaint struct {
	Name  string `json:"name"`
	Shade string `json:"shade"`
	Issue string `json:"issue"`
}

type PaintPage struct {
	Items  []ListedPaint `json:"items"`
	Total  int           `json:"total"`
	Limit  int           `json:"limit"`
	Offset int           `json:"offset"`
}

type PaintPageOutput struct{ Body PaintPage }

// ListPaints is a typed list read under a project.
var ListPaints = routing.Declare(Operations, routing.Operation[ListPaintsInput, PaintPageOutput]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/projects/{key}/scratch-paints", Description: "List a project's paints."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, ProjectOf: routing.ProjectPathProject,
		Kind: routing.KindCollection, Key: "{name}", List: routing.ListBounds{Default: 2, Max: 10, Counts: true},
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	},
})

// NewSwatch is the upload's body as JSON, and the fields beside the file of a multipart one.
type NewSwatch struct {
	Name    string  `json:"name"`
	Content *string `json:"content" required:"true"`
}

// Swatch is what the upload answers: the bytes it was given.
type Swatch struct {
	Name        string `json:"name"`
	FileName    string `json:"file_name"`
	ContentType string `json:"content_type"`
	Content     []byte `json:"content" nullable:"false"`
	By          string `json:"by"`
}

type AddSwatchInput struct {
	routing.Chain
	Project string `path:"key"`
	Body    NewSwatch
	File    routing.UploadFile
}

type SwatchOutput struct{ Body Swatch }

// AddSwatch is a typed upload, whose body is JSON or a multipart form with content or a file.
var AddSwatch = routing.Declare(Operations, routing.Operation[AddSwatchInput, SwatchOutput]{
	Huma: huma.Operation{
		Method: http.MethodPost, Path: "/projects/{key}/scratch-swatches", Description: "Add a swatch, as text or as a file.",
		DefaultStatus: http.StatusCreated,
		RequestBody: &huma.RequestBody{Content: map[string]*huma.MediaType{
			"multipart/form-data": {Schema: &huma.Schema{
				Type: huma.TypeObject,
				Properties: map[string]*huma.Schema{
					"name":    {Type: huma.TypeString},
					"content": {Type: huma.TypeString},
					"file":    {Type: huma.TypeString, Format: "binary"},
				},
				AnyOf: []*huma.Schema{{Required: []string{"content"}}, {Required: []string{"file"}}},
			}},
		}},
	},
	Policy: projectWrite,
})

// NewDecal is the body of AddDecal. Its type alone describes it, for a form's fields as for JSON.
type NewDecal struct {
	Name    string     `json:"name" required:"true" minLength:"1" maxLength:"20"`
	Content *string    `json:"content"`
	Finish  Finish     `json:"finish"`
	MadeAt  *time.Time `json:"made_at"`
	Batch   *uuid.UUID `json:"batch"`
	Digest  []byte     `json:"digest,omitempty"`
}

type Decal struct {
	Swatch
	Gloss   bool       `json:"gloss"`
	MadeAt  *time.Time `json:"made_at"`
	Batch   *uuid.UUID `json:"batch"`
	Digest  []byte     `json:"digest" nullable:"false"`
	Members []string   `json:"members" nullable:"false"`
}

type AddDecalInput struct {
	routing.Chain
	Project string `path:"key"`
	Body    NewDecal
	File    routing.UploadFile
}

type DecalOutput struct{ Body Decal }

// AddDecal is a typed upload at an address that nothing served before, so Huma reads its fields.
var AddDecal = routing.Declare(Operations, routing.Operation[AddDecalInput, DecalOutput]{
	Huma: huma.Operation{
		Method: http.MethodPost, Path: "/projects/{key}/scratch-decals", Description: "Add a decal, as text or as a file.",
		DefaultStatus: http.StatusCreated,
	},
	Policy: newProjectWrite,
})

// DryingWindow is what the module's own reader reads of the read's query.
type DryingWindow struct {
	Hours float64
	Issue *string
}

// Drying is what the read with its own reader answers; Issue is null where the query gave none.
type Drying struct {
	Hours float64 `json:"hours"`
	Issue *string `json:"issue" nullable:"true"`
}

// ReadDryingInput states the query of the read with its own reader, for its document and its client:
// the module's reader reads a DryingWindow, and takes more than this states.
type ReadDryingInput struct {
	routing.Chain
	Project string  `path:"key"`
	Hours   string  `query:"hours" required:"true"`
	Issue   *string `query:"issue"`
}

type DryingOutput struct{ Body Drying }

// ReadDrying is a typed read whose request its module reads, and not the server's decoder.
var ReadDrying = routing.Declare(Operations, routing.Operation[ReadDryingInput, DryingOutput]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/projects/{key}/scratch-drying", Description: "Read how long a project's paint dries."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, ProjectOf: routing.ProjectPathProject,
		Kind: routing.KindReport, Undecoded: true,
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	},
})

func requestSchemaWithFinish(body any) *huma.Schema {
	registry := routing.NewRegistry(nil)
	types := []reflect.Type{reflect.TypeOf(body), reflect.TypeFor[Finish]()}
	schema := registry.Schema(types[0], false, "")
	routing.FinishSchemas(registry, 2, routing.SchemaSets{Requests: types})
	schema.Properties["finish"] = registry.Schema(types[1], false, "")
	return schema
}

func coatRequestSchema() *huma.Schema {
	return &huma.Schema{Extensions: map[string]any{"oneOf": routing.KeyedMembers([]routing.UnionArm{
		{Ref: map[string]any{"$ref": routing.SchemaPrefix + "DryCoat"}, Picks: []string{"dry"}},
		{Ref: map[string]any{"allOf": []any{requestSchemaWithFinish(WetCoat{})}}, Picks: []string{"wet"}},
	}, "state")}}
}
