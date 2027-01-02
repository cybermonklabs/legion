# The `/api/v2` routes that Dispatch no longer serves

Each other file here is one ended route.
Its name is the route's escaped method and pattern, such as `GET%20%2Fapi%2Fv2%2Fwords`.
Its one line says what took the route's place, in one of these forms:

- `GET /api/v2/asks?source={id}`: the route to use, with the query that it needs.

- `POST /api/v2/comments/{id}/replies and PATCH /api/v2/comments/{id}`: several routes, joined by ` and `.

- `for programs: METHOD /api/internal/...`: a route that only Dispatch's own programs call.

- `GET /assets/{chunk}.js.map`: the source map of a script, the only address outside `/api/` that a line can name.

- `none`: no route.

A request at an ended route gets `410 API_ROUTE_ENDED`, whose text names what the line names.
A test refuses a file for a route that Dispatch still serves, and a line that names a route it does not serve.

A route that `/api/v2` served on 31 December 2026 (`packages/envoy/internal/dispatch/api/testdata/v2-routes-2026-12-31.txt`) is either served or has its file here, and a test refuses one that is neither.

If the route stated `SessionOwnsKey`, its name also goes into `EndedSessionKeys` (`packages/envoy/internal/dispatch/routes/api_v2_ended.go`).
A route that shares the Idempotency-Keys of an ended one must give a session its own keys exactly where that one did.
