// Package testpgimage names the Postgres image Dispatch's tests and harness run, and nothing else.
// It is a leaf: it imports no package, so a binary that starts the image itself, Dispatch's
// browser-harness launcher (internal/dispatchstack) among them, names it without linking
// internal/testpg, which links testcontainers-go. internal/testpg re-exports it as testpg.Image.
package testpgimage

// Image is the pgvector server image CI uses for Dispatch's Postgres service: pgvector 0.8.7 on
// PostgreSQL 18 (tag 0.8.7-pg18), as ghcr.io/cybermonklabs/legion/ci holds it, the copy of
// pgvector/pgvector (.github/ci-images.yaml). The envoy-infra-go job pulls it before the natslive
// tests run, so a test does not fetch it in the middle of a lane.
const Image = "ghcr.io/cybermonklabs/legion/ci@sha256:2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11"
