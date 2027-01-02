# The `/api/v2` routes that Dispatch no longer serves

Each other file here is one ended route.
Its name is the route's escaped method and pattern, such as `GET%20%2Fapi%2Fv2%2Fwords`.
Its one line says what took the route's place, in one of these forms:

- `GET /api/v2/asks?issue={key}`: the route to use, with the query that it needs.

- `POST /api/v2/answers and PATCH /api/v2/asks/{id}`: several routes, joined by ` and `.

- `for programs: GET /api/internal/going-actions`: a route that only Dispatch's own programs call.

- `GET /assets/{chunk}.js.map`: the source map of a script, the only address outside `/api/` that a line can name.

- `none`: no route.

The `/api/v2` form of an ended `/api/v1` route has a file here too when `/api/v2` served the call at another address, such as `POST /api/v2/issues/{key}/nodes/{id}/settle`, which `/api/v2` itself never served: the `410` of the `/api/v1` address names what the line names.

A request at an ended route gets `410 API_ROUTE_ENDED`, whose text names what the line names.
A test refuses a file for a route that Dispatch still serves, and a line that names a route it does not serve.

A route that `/api/v2` served on 31 December 2026 (`packages/envoy/internal/dispatch/api/testdata/v2-routes-2026-12-31.txt`) is either served or has its file here, and a test refuses one that is neither.
