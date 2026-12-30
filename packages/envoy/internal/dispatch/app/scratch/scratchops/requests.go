package scratchops

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// CoatQuery is the query of the union write: tags is a comma list.
type CoatQuery struct {
	Tags []string `query:"tags,comma"`
}

// WetCoat is the union write's body for the state wet.
type WetCoat struct {
	State  string `json:"state"`
	Name   string `json:"name"`
	Finish Finish `json:"finish"`
}

// DryCoat is the union write's body for the state dry.
type DryCoat struct {
	State string `json:"state"`
	Hours int    `json:"hours"`
}

// Coat is what the union write answers.
type Coat struct {
	State   string   `json:"state"`
	Name    string   `json:"name"`
	Finish  Finish   `json:"finish"`
	Hours   int      `json:"hours"`
	Tags    []string `json:"tags"`
	Version int      `json:"version"`
	By      string   `json:"by"`
}

// ApplyCoatInput holds a WetCoat or a DryCoat as its body.
type ApplyCoatInput = routing.In[CoatQuery, any]

// CoatOutput is the union write's output.
type CoatOutput struct {
	Status int
	Body   Coat
}

// ApplyCoat is a typed write whose body is one of two types, by its state.
var ApplyCoat = routing.Declare(Operations, routing.Operation[ApplyCoatInput, CoatOutput]{
	Huma: huma.Operation{
		Method: http.MethodPost, Path: "/projects/{key}/scratch-coats", Description: "Apply a coat, wet or dry.",
		RequestBody: &huma.RequestBody{Content: map[string]*huma.MediaType{
			"application/json": {Schema: coatRequestSchema()},
		}},
	},
	Policy:  projectWrite,
	Query:   CoatQuery{},
	Body:    routing.RequestBody{Kind: routing.BodyStateUnion, Arms: map[string]any{"wet": WetCoat{}, "dry": DryCoat{}}},
	Answers: routing.AnswerSet{Status: http.StatusCreated, Response: Coat{}},
})

// ListPaintsQuery is the query of the list read.
type ListPaintsQuery struct {
	Limit  int                         `query:"limit"`
	Offset int                         `query:"offset"`
	Issue  *string                     `query:"issue"`
	Shade  routing.QueryFilter[string] `query:"shade"`
	Name   []string                    `query:"name"`
	Sort   routing.QuerySort           `query:"sort" enum:"name,issue" default:"name"`
}

// ListedPaint is one paint of a list.
type ListedPaint struct {
	Name  string `json:"name"`
	Shade string `json:"shade"`
	Issue string `json:"issue"`
}

// PaintPage is one page of a list.
type PaintPage struct {
	Items  []ListedPaint `json:"items"`
	Total  int           `json:"total"`
	Limit  int           `json:"limit"`
	Offset int           `json:"offset"`
}

// ListPaintsInput is the list read's input.
type ListPaintsInput = routing.In[ListPaintsQuery, struct{}]

// PaintPageOutput is the list read's output.
type PaintPageOutput struct {
	Status int
	Body   PaintPage
}

// ListPaints is a typed list read under a project.
var ListPaints = routing.Declare(Operations, routing.Operation[ListPaintsInput, PaintPageOutput]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/projects/{key}/scratch-paints", Description: "List a project's paints."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, ProjectOf: routing.ProjectPathProject,
		Kind: routing.KindCollection, Key: "{name}", List: routing.ListBounds{Default: 2, Max: 10, Counts: true},
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	},
	Query:   ListPaintsQuery{},
	Answers: routing.AnswerSet{Status: http.StatusOK, Response: PaintPage{}},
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

// AddSwatchInput is the upload's input.
type AddSwatchInput = routing.In[struct{}, NewSwatch]

// SwatchOutput is the upload's output.
type SwatchOutput struct {
	Status int
	Body   Swatch
}

// AddSwatch is a typed upload, whose body is JSON or a multipart form with content or a file.
var AddSwatch = routing.Declare(Operations, routing.Operation[AddSwatchInput, SwatchOutput]{
	Huma: huma.Operation{
		Method: http.MethodPost, Path: "/projects/{key}/scratch-swatches", Description: "Add a swatch, as text or as a file.",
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
	Policy:  projectWrite,
	Body:    routing.RequestBody{Kind: routing.BodyUpload, Type: NewSwatch{}},
	Answers: routing.AnswerSet{Status: http.StatusCreated, Response: Swatch{}},
})

// DryingQuery is the query that the read with its own reader states, for its document and its
// client; the module's reader takes more than it states.
type DryingQuery struct {
	Hours string  `query:"hours" required:"true"`
	Issue *string `query:"issue"`
}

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

// ReadDryingInput is the input of the read with its own reader, which reads a DryingWindow.
type ReadDryingInput = routing.In[DryingQuery, struct{}]

// DryingOutput is that read's output.
type DryingOutput struct {
	Status int
	Body   Drying
}

// ReadDrying is a typed read whose request its module reads, and not the server's decoder.
var ReadDrying = routing.Declare(Operations, routing.Operation[ReadDryingInput, DryingOutput]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/projects/{key}/scratch-drying", Description: "Read how long a project's paint dries."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, ProjectOf: routing.ProjectPathProject,
		Kind: routing.KindReport, Undecoded: true,
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	},
	Query:   DryingQuery{},
	Answers: routing.AnswerSet{Status: http.StatusOK, Response: Drying{}},
})
