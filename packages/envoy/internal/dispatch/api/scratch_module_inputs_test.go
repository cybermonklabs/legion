package api

import (
	"flag"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// withScratchModule adds the scratch module, and its inputs to the walks, to each server and list
// that the tests compose. A walk that misses an operation of its class then fails, so a run with
// it shows that a route which moves into a module stays under each walk.
var withScratchModule = flag.Bool("with-scratch-module", false, "compose the scratch module beside the module list")

func WithScratchModule() bool {
	if !flag.Parsed() {
		flag.Parse()
	}
	return *withScratchModule
}

func scratchPaint() map[string]any {
	return map[string]any{"name": "red", "finish": map[string]any{"gloss": true}}
}

var scratchCreates = []string{"/projects/{key}/scratch-paints", "/projects/{key}/scratch-varnishes"}

func addScratchModuleInputs() {
	for _, version := range []string{"/api/v1", "/api/v2"} {
		readRowDrives["GET "+version+"/scratch/paints/{name}"] = rowDrive{
			target: version + "/scratch/paints/red?shade=dark", fromMemory: "the scratch module answers the names the request sent",
		}
	}
	for _, path := range scratchCreates {
		postCalls["POST /api/v1"+path] = noObject
		v2CreateCalls["POST /api/v2"+path] = v2CreateCall{postCall: noObject}
	}
	addTourSteps("scratch", scratchTourSteps)
}

func addScratchCallerWrites(add func(string, callerWrite), hook func(string, func(*testing.T, *routeTour, string) callerSend)) {
	for _, path := range scratchCreates {
		for _, version := range []string{"/api/v1", "/api/v2"} {
			add("POST "+version+path, func(t *testing.T, tour *routeTour) callerSend {
				return callerSend{target: strings.Replace(version+path, "{key}", tour.project(t), 1), body: scratchPaint()}
			})
		}
	}
	hook("POST /api/v1/scratch/_test/strip", func(_ *testing.T, _ *routeTour, pattern string) callerSend {
		return callerSend{target: pattern}
	})
}

func scratchTourSteps() []tourStep {
	steps := []tourStep{{
		Method: http.MethodGet, Pattern: "/scratch/paints/{name}", Status: http.StatusOK,
		Setup: func(*testing.T, *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"name": "red"}, As: tourPerson("alice")}
		},
	}}
	for _, path := range scratchCreates {
		steps = append(steps, tourStep{
			Method: http.MethodPost, Pattern: path, Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"key": tour.project(t)}, Body: scratchPaint(), As: tourPerson("alice")}
			},
			Missing: []tourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}},
		})
	}
	return steps
}
