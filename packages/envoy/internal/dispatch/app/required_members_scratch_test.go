//go:build testhooks

package app_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/requiredmembers"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type scratchMemberHTTP struct {
	t         *testing.T
	seed      string
	document  []byte
	servers   atomic.Int64
	requests  atomic.Int64
	processes chan struct{}
}

var scratchMemberBodies = map[string]string{
	"/api/v2/projects/{key}/scratch-paints":    `{"name":"red","finish":{"gloss":true}}`,
	"/api/v2/projects/{key}/scratch-varnishes": `{"name":"red","finish":{"gloss":true}}`,
	"/api/v2/projects/{key}/scratch-coats":     `{"state":"wet","name":"red","finish":{"gloss":true}}`,
	"/api/v2/projects/{key}/scratch-swatches":  `{"name":"red","content":"red pigment"}`,
}

func (fixture *scratchMemberHTTP) Document(context.Context) ([]byte, error) {
	return fixture.document, nil
}

func (fixture *scratchMemberHTTP) Prepare(_ context.Context, operation requiredmembers.Operation) (requiredmembers.Sample, error) {
	sample := requiredmembers.Sample{
		Target: strings.NewReplacer("{key}", "ACME", "{name}", "red").Replace(operation.Path),
		Header: http.Header{},
	}
	if strings.Contains(sample.Target, "{") {
		return sample, fmt.Errorf("the scratch seed holds no record for a path value of %s", operation.Path)
	}
	if strings.HasSuffix(operation.Path, "/scratch-drying") {
		sample.Target += "?hours=1.5"
	}
	if operation.Body == nil {
		return sample, nil
	}
	body := scratchMemberBodies[operation.Path]
	if body == "" {
		return sample, fmt.Errorf("the scratch seed holds no admitted body for %s %s", operation.Method, operation.Path)
	}
	sample.Type, sample.Body = "application/json", []byte(body)
	return sample, nil
}

func (fixture *scratchMemberHTTP) Callers(operation requiredmembers.Operation) iter.Seq[requiredmembers.Sample] {
	return func(yield func(requiredmembers.Sample) bool) {
		if sample, err := fixture.Prepare(context.Background(), operation); err == nil {
			yield(sample)
		}
	}
}

func (fixture *scratchMemberHTTP) NeverSucceeds(requiredmembers.Operation) string { return "" }

func (fixture *scratchMemberHTTP) Unjudged(operation requiredmembers.Operation, members []string) {
	fixture.t.Errorf("no answer judges the required members %v of %s", members, operation.Name())
}

func (fixture *scratchMemberHTTP) serve(t *testing.T, database *store.Store) *httptest.Server {
	t.Helper()
	composed := apptest.New(t, apptest.WithDatabase(database), apptest.WithModule(scratchModule()), apptest.WithSet(scratchops.Operations))
	server := httptest.NewServer(composed.Mux)
	t.Cleanup(server.Close)
	return server
}

func (fixture *scratchMemberHTTP) Serve(_ context.Context, use func(requiredmembers.Send) error) error {
	fixture.processes <- struct{}{}
	defer func() { <-fixture.processes }()
	var problem error
	passed := fixture.t.Run(fmt.Sprintf("server-%04d", fixture.servers.Add(1)), func(t *testing.T) {
		database, err := store.Open(t.Context(), storetest.CopyOf(t, fixture.seed), store.WithDecorator(asof.Decorate))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(database.Pool.Close)
		booted := requiredmembers.Answer{BootStarted: time.Now()}
		server := fixture.serve(t, database)
		booted.BootFinished = time.Now()
		problem = use(func(sent requiredmembers.Request) (requiredmembers.Answer, error) {
			return fixture.send(t, server, booted, sent), nil
		})
	})
	if !passed {
		return errors.New("a request to a restored server failed")
	}
	return problem
}

func (fixture *scratchMemberHTTP) send(t *testing.T, server *httptest.Server, answer requiredmembers.Answer, sent requiredmembers.Request) requiredmembers.Answer {
	t.Helper()
	fixture.requests.Add(1)
	request, err := http.NewRequestWithContext(testwait.ReadingContext(t), sent.Operation.Method, server.URL+sent.Sample.Target, bytes.NewReader(sent.Sample.Body))
	if err != nil {
		t.Fatal(err)
	}
	for name, values := range sent.Sample.Header {
		request.Header[name] = values
	}
	request.Header.Set(identity.UserHeader, "alice")
	request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	preserveMemberHeaderDeletion(request, sent)
	if sent.Sample.Type != "" {
		request.Header.Set("Content-Type", sent.Sample.Type)
	}
	answer.Started = time.Now()
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	answer.Body, err = io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	answer.Finished = time.Now()
	answer.Status, answer.Header = response.StatusCode, response.Header.Clone()
	answer.Reached = callerfixture.ProcessReached(answer.Status, answer.Body)
	if answer.Status >= http.StatusInternalServerError {
		answer.Fault = fmt.Sprintf("%d %s", answer.Status, answer.Body)
	}
	return answer
}

func exerciseScratchRequiredMembers(t *testing.T) {
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee, visibility, owner) values ('ACME', 'Acme', 'bob', 'public', null)`); err != nil {
		t.Fatal(err)
	}
	clients := storetest.RequireClients(t, database)
	fixture := &scratchMemberHTTP{t: t, processes: make(chan struct{}, processesAtOnce), seed: clients.Restore(t, clients.Dump(t, database))}
	server := fixture.serve(t, database)
	response, err := server.Client().Get(server.URL + "/api/v2/openapi")
	if err != nil {
		t.Fatal(err)
	}
	fixture.document, err = io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the scratch server's document answered %d %s", response.StatusCode, fixture.document)
	}
	operations, err := requiredmembers.Read(fixture.document)
	if err != nil {
		t.Fatal(err)
	}
	var scratch []requiredmembers.Operation
	for _, operation := range operations {
		if strings.Contains(operation.Path, "/scratch") {
			scratch = append(scratch, operation)
		}
	}
	if len(scratch) == 0 {
		t.Fatal("the composed scratch server states no operation with a body or a required parameter")
	}
	mismatches, err := requiredmembers.ExerciseOperations(t.Context(), scratch, fixture, compareMemberAnswers)
	if err != nil {
		t.Error(err)
	}
	for _, mismatch := range mismatches {
		t.Error(mismatch.String())
	}
	t.Logf("scratch required-members: %d operation/media pairs, %d restored servers, %d HTTP requests", len(scratch), fixture.servers.Load(), fixture.requests.Load())
}
