**Outcome:** Huma serves `DELETE /api/v2/tokens/{id}`. Its answers are the same as before.

**Why:** every route of `/api/v2` moves to one declaration that Huma serves (INFRA-10470, for INFRA-2946). The `POST` and the `PATCH` of this kind came with the pull request before this one.

**Change:**

- **The route's row goes, and `tokens.Revoke` in `packages/envoy/dispatchops/tokens` takes its place**, with the same caller rule, scopes, sight class, owner rules, description and refusals.
- **The module's line names the address as one that was served before.** So today's decoder goes on reading its requests, and no refusal changes.
- **The check before the `Idempotency-Key` and the check before a kept answer stay.** Both ask whether the caller may revoke this token.
- **The rule of who may revoke a token reads the caller from the context**, no longer from the request. Its statements are the same.

**Proven by:** see `## Verification`.

**Not proven:** the refusals that no request of the run can get, such as an outage of the token broker. Huma does not read this route's requests yet: today's decoder does, until a later change.

## Verification

- **Side by side:** `packages/envoy/cmd/dispatch-side-by-side` sent 88 requests to `DELETE /api/v2/tokens/{id}` of the server before and after this change, 20 that succeed and 68 that are refused. The answers, the stored rows and the events are the same. The run compared `7ce9b9243c07` with `357bd97a33f1`, which are this change and its parent on an older `main`.
- **The whole run** holds 677 differences at other routes, in the event delivery, the architecture sync, the CI map and the text hash of documents. This change touches none of that code. 71 of the run's drives failed as they were recorded, none of them at a route of the tokens.
- RUNS
