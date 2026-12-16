# GitHub facts architecture

The Go module `github.com/sjawhar/legion/github` holds the services that keep Legion's GitHub facts: the facts store with its change feed, facts API and reconciler, and the gateway, Legion's one exit to GitHub.
`README.md` says what they are for.

## Boundaries

- This module may import the Envoy module (`packages/envoy`); the Envoy module never imports this one.
  The listener's ingest writes the delivery log and the broker's airlock forwards agents' calls to the gateway, so the contracts both sides read live in the Envoy module: the delivery log's subjects and headers, the gateway's wire and the caller identity in `packages/envoy/githubwire`, and the signatures and keyed message ids of bus messages beside them.

- The daemon and Dispatch reach these services only over their APIs and the change feed, never by importing their packages.

- Each component owns one schema of the database `github_facts` and applies its own migrations at its boot (`internal/pgschema`); no component reads or writes another's schema, and the gateway reads facts only through the facts API.

- The database is this module's own, on a Postgres instance of its own: a restore of Dispatch's database does not roll GitHub facts back, and the store's load is not Dispatch's.

## Invariants

- A message on `github.delivery.>`, `github.change.>` or a GitHub envelope topic carries its writer's Ed25519 signature, and a reader acts only on one that verifies.
  No reader reads GitHub back to trust a message.

- A missing event never reads as a success: an object the store does not hold, or holds behind an open gap, is unread.

- A write to the store applies only with a greater version than the one it holds, and each applied write appends its signed change in the same transaction.

- No timer rescans or rebuilds what a component holds: derived data is kept from a change source, and a timer checks liveness at a constant cost.

- No limit, cap or quota falls on an agent's calls; the gateway passes on GitHub's own refusals.

## How it is built and run

- The root `go.work` binds this module with the others, so Bazel resolves one version of each dependency across them; CI runs its tests through Bazel.

- Its commands ship in the Envoy image, which `.github/workflows/release-envoy-listener.yaml` releases, so a change worth a changelog line writes its fragment under `packages/envoy/.changes/unreleased/`.

- A test that needs Postgres takes a database of its own from `internal/testpg/testdb`, and its Bazel target declares `services = ["postgres"]`.

## Component notes

- `.dispatch/architecture/github.md`: this module.

- `.dispatch/architecture/envoy-github-wire.md`: the wire contracts in `packages/envoy/githubwire`.
