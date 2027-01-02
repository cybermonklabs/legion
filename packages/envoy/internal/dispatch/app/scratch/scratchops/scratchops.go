//go:build testhooks

// Package scratchops declares the operations of the scratch module: one of each form in which a
// module's routes are served, for the tests that hold the form. No deployment's module list holds
// it, so no server answers them and no published document lists them.
package scratchops

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the scratch module's set.
var Operations = routing.NewSet("scratch", routing.Policy{Resource: "scratch-paints"})

// Paint is what a paint's operations answer. Version is the version of the API the request was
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

type NewPaint struct {
	Name   string `json:"name" required:"true"`
	Finish Finish `json:"finish"`
}

type ReadPaintInput struct {
	routing.Chain
	Name  string `path:"name"`
	Shade string `query:"shade"`
}

type CreatePaintInput struct {
	routing.Chain
	Project string `path:"key"`
	Body    NewPaint
}

// NewTint is a body that its type alone describes: Huma holds a request to it.
type NewTint struct {
	Name   string `json:"name" required:"true" minLength:"1" maxLength:"20"`
	Finish Finish `json:"finish"`
}

type CreateTintInput struct {
	routing.Chain
	Project string `path:"key"`
	Body    NewTint
}

type PaintOutput struct{ Body Paint }

// ReadPaint is a typed read.
var ReadPaint = routing.Declare(Operations, routing.Operation[ReadPaintInput, PaintOutput]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/scratch/paints/{name}", Description: "Read a paint by its name."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment, Kind: routing.KindItem, Key: "{name}",
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	},
})

// CreatePaint is a typed write to the project its path names.
var CreatePaint = routing.Declare(Operations, routing.Operation[CreatePaintInput, PaintOutput]{
	Huma: huma.Operation{
		Method: http.MethodPost, Path: "/projects/{key}/scratch-paints", Description: "Add a paint to a project.",
		DefaultStatus: http.StatusCreated,
	},
	Policy: projectWrite,
})

// CreateTint is a typed write at /api/v2 alone.
var CreateTint = routing.Declare(Operations, routing.Operation[CreateTintInput, PaintOutput]{
	Huma: huma.Operation{
		Method: http.MethodPost, Path: "/projects/{key}/scratch-tints", Description: "Add a tint to a project.",
		DefaultStatus: http.StatusCreated,
	},
	Policy: newProjectWrite,
})

// newProjectWrite is projectWrite at /api/v2 alone.
var newProjectWrite = func() routing.Policy {
	policy := projectWrite
	policy.Versions = routing.OnlyV2
	return policy
}()

// decodedProjectWrite is projectWrite at /api/v1 alone, whose requests the server's decoder reads.
var decodedProjectWrite = func() routing.Policy {
	policy := projectWrite
	policy.Versions = routing.OnlyV1
	return policy
}()

var projectWrite = routing.Policy{
	Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, Kind: routing.KindCollection,
	Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
}
