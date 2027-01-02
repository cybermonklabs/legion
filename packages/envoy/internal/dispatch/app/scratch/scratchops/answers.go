//go:build testhooks

package scratchops

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type ReadPaletteInput struct {
	Name     string `path:"name"`
	Download bool   `query:"download"`
}

type WatchCoatsInput struct {
	Name        string `path:"name"`
	LastEventID string `header:"Last-Event-ID"`
}

// ReadPalette is a raw answer: bytes that are JSON already, or a file to download.
var ReadPalette = routing.Declare(Operations, routing.Operation[ReadPaletteInput, routing.Raw]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/scratch/palettes/{name}", Description: "Read a palette as its bytes."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment, Kind: routing.KindBytes,
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	},
	Answers: routing.AnswerForm{
		Opaque:             "a palette is written as its stored bytes",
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
	Answers: routing.AnswerForm{
		Opaque:             "the coats are a text/event-stream of frames, not one JSON body",
		OpaqueContentTypes: []string{"text/event-stream"},
	},
})
