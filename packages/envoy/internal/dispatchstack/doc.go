// Package dispatchstack is the library of cmd/dispatch-stack, the launcher that starts the stacks
// Dispatch's browser harness runs against (packages/dispatch/e2e): per stack a Postgres, a bus and
// a file-store bucket where the run asks for them, the products' Go fakes, the sign-in issuer,
// Dispatch itself and the real broker, each waited for on its own readiness answer
// (awaitReady), with the stacks and their variables written as the launcher's output
// (manifest.go). One launcher process serves a run of any number of stacks, so the run's one
// initdb serves them all (postgres.go).
//
// It is a test fixture, not a product: nothing deployed runs it. Its Postgres trusts every local
// connection and keeps its data under the run's own directory, its fakes verify no caller, and its
// servers listen on loopback alone.
//
// It links no testcontainers package: a command pays that library's package init, which reads
// every process on the machine, at each of its starts (.github/scripts/testcontainers_links.py
// holds cmd/dispatch-stack to it). So it imports neither internal/testpg nor a test harness built
// on it (storetest, ciphertest): the image it runs is named by the leaf internal/testpg/testpgimage,
// and it starts that image with the docker CLI.
//
// The environment it reads is in one place, settings.go, held with the TypeScript switch modules
// of packages/dispatch/e2e to one corpus, testdata/switches.json.
package dispatchstack
