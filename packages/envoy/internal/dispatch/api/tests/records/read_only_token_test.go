//go:build testhooks

package records_test

const theReadOnlyRefusal = "this request's credential is a read-only token, which may call only the GET routes Dispatch classes as reads (all but GET /api/v1/agents/{session_id}/stream/history, GET /api/v2/agents/{session_id}/stream/history) and the caller-introspection routes (POST /api/v2/me/capability-checks, GET /api/v2/me/invocations/{id}, GET /api/v2/openapi): nothing ran"
