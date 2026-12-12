//go:build intake_harness && unix

// Package harness starts the real intake receiver, processor, optional Dispatch,
// three-server JetStream cluster and local development broker stack for native
// integration tests. It creates no production resources.
//
// Run tests with -tags=intake_harness and a Postgres server named by
// DISPATCH_TEST_DATABASE_URL or LEGION_TEST_PG_DSN. The login must create
// databases, and template1 must support Dispatch's extensions, including vector.
// The stack needs Go, bash, curl, jq and psql. Run the test under the caller's
// compile lock; its sequential child builds and provision command share that
// lock's lifetime. Child Go commands use -p=1 and GOMAXPROCS=2.
//
// A package using Start runs its TestMain through Main, which isolates cmdtest's
// build directory and removes only this process's temporary files. Binaries are
// built once per test process through cmdtest. Stack.Dir holds private seed files,
// NATS configuration and stores, captured-response routes and per-start logs.
// ConfigureFixtures can append or replace routes.json and its response files
// before any broker process starts. Its directory also holds PROVENANCE.json;
// the repository field selects the seeded Dispatch repository and installation
// owner. Defaults derive repository, head and pull identities from captured
// response bodies, request sidecars and pagination headers, never copied IDs.
// All builds and provisioning use the checkout's shared go.work.
// ExtraUsers never replaces one of the four built-in NATS identities. Provisioning
// returns the administrator connection for observations; tests must not use it
// to impersonate a service or repair topology that a service could not create.
//
// Program methods operate on the current instance. Start can restart a stopped
// instance; Rollout starts and observes a replacement on fresh ports before
// terminating the old instance. Receiver and processor readiness requires both
// /healthz and /readyz to report healthy. NATS uses its JetStream health endpoint;
// Dispatch uses /healthz because it has no intake-style metrics readiness route.
// Cleanup resumes paused processes, stops exact owned PIDs and their children,
// waits for them, closes NATS clients and only then drops the private databases.
//
// Verdict assertions must contain observations, never credentials or payloads
// containing credentials. Record executable digests with Stack.RecordBinaries.
// The smoke test writes verdict-smoke.json under RUN, or under Stack.Dir when RUN
// is unset. This package supplies launchers, not workload or fault check stages.
package harness
