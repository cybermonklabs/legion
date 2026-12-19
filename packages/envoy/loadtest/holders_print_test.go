package main

import (
	"fmt"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redact/redacttest"
)

// The box print test of this command's holders: each holds the probe in every box field, and its
// twins have the same shape with the probe as a string there (redacttest.PrintTest).

type seedErrorTwin struct {
	step, logged string
	status       int
	code         string
}

func (e *seedErrorTwin) Error() string {
	return fmt.Sprintf("%s %s: status %d code %q", e.step, e.logged, e.status, e.code)
}

type seedErrorExported struct {
	Step, Logged string
	Status       int
	Code         string
}

type reqRecTwin struct {
	route  string
	status int
	code   string
}

type reqRecExported struct {
	Route  string
	Status int
	Code   string
}

type populationTwin struct {
	name string
	rs   []reqRecTwin
}

type populationExported struct {
	Name string
	Rs   []reqRecExported
}

type collectorTwin struct {
	mu    sync.Mutex
	items []reqRecTwin
}

type collectorExported struct {
	Mu    sync.Mutex
	Items []reqRecExported
}

func TestEachHolderPrintsNoSecretByAnyPrinterAtAnyPlacement(t *testing.T) {
	code := redact.NewRemoteText(redacttest.Code)
	rec := reqRec{route: "issues.list", status: 409, code: code}
	recs := newCollector[reqRec](1)
	recs.items = append(recs.items, rec)
	load := &requestLoad{recs: recs}
	pop := &population{name: "seed", rs: []reqRec{rec}, reqs: load}
	type errorCodeTwin = struct {
		Code string `json:"code"`
	}
	type varzTwin = struct {
		ServerName string `json:"server_name"`
	}
	type embedderTwin = struct {
		Identity string `json:"identity"`
		Place    string `json:"place"`
		Model    string `json:"model"`
	}
	type openDocsVersionTwin = struct {
		Number    int    `json:"number"`
		CreatedAt string `json:"created_at"`
		Size      int64  `json:"size"`
	}
	type openDocsResponseTwin = struct {
		ID       string                `json:"id"`
		Versions []openDocsVersionTwin `json:"versions"`
	}
	written := writeRec{Marker: 1, Kind: "comment", Issue: "INFRA-1", Status: 409, Code: code}
	writes := newCollector[writeRec](1)
	writes.items = append(writes.items, written)
	version := openDocsArtifactVersion{Number: 1, CreatedAt: code, Size: 10}
	versionT := openDocsVersionTwin{Number: 1, CreatedAt: redacttest.Code, Size: 10}
	for _, h := range []redacttest.Holder{
		{
			Name:     "loadtest.seedError",
			Kind:     "error",
			Boxed:    newSeedError("quote", "session-1", 409, code),
			Same:     &seedErrorTwin{"quote", "session-1", 409, redacttest.Code},
			Exported: &seedErrorExported{"quote", "session-1", 409, redacttest.Code},
		},
		{
			Name: "loadtest.errorCode.refusal",
			Kind: "fields",
			Boxed: struct {
				Code redact.RemoteText `json:"code"`
			}{code},
			Same:     errorCodeTwin{redacttest.Code},
			Exported: errorCodeTwin{redacttest.Code},
		},
		{
			Name: "loadtest.checkNATSServerName.varz",
			Kind: "fields",
			Boxed: struct {
				ServerName redact.RemoteText `json:"server_name"`
			}{code},
			Same:     varzTwin{redacttest.Code},
			Exported: varzTwin{redacttest.Code},
		},
		{
			Name: "loadtest.dispatchCoverage.readCoverage.embedder",
			Kind: "fields",
			Boxed: struct {
				Identity redact.RemoteText `json:"identity"`
				Place    redact.RemoteText `json:"place"`
				Model    redact.RemoteText `json:"model"`
			}{code, code, code},
			Same:     embedderTwin{redacttest.Code, redacttest.Code, redacttest.Code},
			Exported: embedderTwin{redacttest.Code, redacttest.Code, redacttest.Code},
		},
		{
			Name:     "loadtest.reqRec",
			Kind:     "struct",
			Boxed:    rec,
			Same:     reqRecTwin{"issues.list", 409, redacttest.Code},
			Exported: reqRecExported{"issues.list", 409, redacttest.Code},
		},
		{
			Name:     "loadtest.population",
			Kind:     "struct",
			Boxed:    *pop,
			Same:     populationTwin{"seed", []reqRecTwin{{"issues.list", 409, redacttest.Code}}},
			Exported: populationExported{"seed", []reqRecExported{{"issues.list", 409, redacttest.Code}}},
		},
		// A step and a requestLoad hold their records only behind pointers below their top level,
		// which no printer follows, so their rows use the pointer kind's own twins.
		{Name: "loadtest.step", Kind: "pointer", Boxed: &step{pops: []*population{pop}}},
		{Name: "loadtest.requestLoad", Kind: "pointer", Boxed: load},
		// The collector a requestLoad holds its records in. It holds a lock, so its row prints it
		// through a pointer, never as a value.
		{
			Name:     "loadtest.collector.reqRec",
			Kind:     "pointer",
			Boxed:    recs,
			Same:     &collectorTwin{items: []reqRecTwin{{"issues.list", 409, redacttest.Code}}},
			Exported: &collectorExported{Items: []reqRecExported{{"issues.list", 409, redacttest.Code}}},
		},
		{Name: "loadtest.openDocsArtifactVersion", Kind: "fields", Boxed: version, Same: versionT, Exported: versionT},
		{
			Name:     "loadtest.openDocsArtifactResponse",
			Kind:     "fields",
			Boxed:    openDocsArtifactResponse{ID: "artifact-1", Versions: []openDocsArtifactVersion{version}},
			Same:     openDocsResponseTwin{ID: "artifact-1", Versions: []openDocsVersionTwin{versionT}},
			Exported: openDocsResponseTwin{ID: "artifact-1", Versions: []openDocsVersionTwin{versionT}},
		},
		// These hold the probe beside fields a twin would only copy, behind a pointer or behind a
		// lock, so their rows use their kind's own twins.
		{Name: "loadtest.writeRec", Kind: "fields", Boxed: written},
		{Name: "loadtest.callResult", Kind: "struct", Boxed: callResult{status: 409, code: code}},
		{Name: "loadtest.deliveryJoin", Kind: "struct", Boxed: deliveryJoin{writes: []writeRec{written}}},
		{Name: "loadtest.primaryWrite", Kind: "struct", Boxed: primaryWrite{w: &written, commit: 1}},
		{Name: "loadtest.collector.writeRec", Kind: "pointer", Boxed: writes},
	} {
		t.Run(h.Name, func(t *testing.T) { redacttest.PrintTest(t, h) })
	}
}
