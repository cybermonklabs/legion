package scratchops

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type PaletteQuery struct {
	Download bool `query:"download"`
}

type (
	ReadPaletteInput = routing.In[PaletteQuery, struct{}]
	WatchCoatsInput  = routing.In[struct{}, struct{}]
)

// ReadPalette is a raw answer: bytes that are JSON already, or a file to download.
var ReadPalette = routing.Declare(Operations, routing.Operation[ReadPaletteInput, routing.Raw]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/scratch/palettes/{name}", Description: "Read a palette as its bytes."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment, Kind: routing.KindBytes,
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	},
	Query: PaletteQuery{},
	Answers: routing.AnswerSet{
		Status: http.StatusOK, Opaque: "a palette is written as its stored bytes",
		OpaqueContentTypes: []string{"application/json", "text/plain"},
	},
})

// WatchCoats is an event stream, which resumes after the event that Last-Event-ID names.
var WatchCoats = routing.Declare(Operations, routing.Operation[WatchCoatsInput, routing.Stream]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/scratch/paints/{name}/coats", Description: "Watch a paint's coats dry."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment, Kind: routing.KindStream,
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	},
	Answers: routing.AnswerSet{
		Status: http.StatusOK, Opaque: "the coats are a text/event-stream of frames, not one JSON body",
		OpaqueContentTypes: []string{"text/event-stream"},
	},
})

// Mix is the pigments of a paint.
type Mix struct {
	Name     string   `json:"name"`
	Pigments []string `json:"pigments"`
}

type ReadMixInput struct {
	Name string `path:"name"`
}

// ReadMix is JSON, or the events of the same mix as it is made.
var ReadMix = routing.DeclarePlain(Operations, routing.Operation[ReadMixInput, routing.JSONOrEvents[Mix]]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/scratch/paints/{name}/mix", Description: "Read how a paint is mixed."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment, Kind: routing.KindItem, Key: "{name}",
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	},
	Answers: routing.AnswerSet{Opaque: "a request accepting text/event-stream gets the mix as it is made, as event:/data: frames and not one JSON body"},
})
