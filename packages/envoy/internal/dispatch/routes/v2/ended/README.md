# The `/api/v2` routes that have ended

Each other file here is one ended route: one that production no longer serves.
Its code can still stand, with `Ended` on its declaration, until no test uses it.
Its name is the route's escaped method and pattern, such as `GET%20%2Fapi%2Fv2%2Fwords`.
Its one line says what took the route's place, in one of these forms:

- `GET /api/v2/asks?issue={key}`: the route to use, with the query that it needs.

- `POST /api/v2/answers and PATCH /api/v2/asks/{id}`: several routes, joined by ` and `.

- `for programs: GET /api/internal/going-actions`: a route that only Dispatch's own programs call.

- `GET /assets/{chunk}.js.map`: the source map of a script, the only address outside `/api/` that a line can name.

- `none`: no route.

A request at an ended route gets `410 API_ROUTE_ENDED`, whose text names what the line names.
In the build for tests, a request that a test wrote itself (`internal/dispatch/testcall`) still gets the answer of the route's handler.
A test refuses a file for a route that has not ended, an ended route without its file, and a line that names a route that Dispatch does not serve or that has ended.

A route that `/api/v2` served on 31 December 2026 (`packages/envoy/internal/dispatch/api/testdata/v2-routes-2026-12-31.txt`) is either served or has its file here, and a test refuses one that is neither.

If the route stated `SessionOwnsKey`, its name also goes into `EndedSessionKeys` (`packages/envoy/internal/dispatch/routes/api_v2_ended.go`).
A route that shares the Idempotency-Keys of an ended one must give a session its own keys exactly where that one did.
