**Title:** feat(dispatch): GET /api/v2/people (INFRA-10470)

**Outcome:** a client reads who has signed in to a Dispatch at `GET /api/v2/people`, page by page to the end. It holds the same people as `GET /api/v2/users` for each kind of caller. The old address still answers.

**Why:** INFRA-10470 gives the people of a Dispatch their final address on Huma. Ghost Wispr (INFRA-10596) is the first caller outside this repository.

**Change:**

- Each item holds `email` and `name`. `name` is `null` until a sign-in gives one.
- An administrator who is signed in at their browser also reads each person's `member_kind`. For every other caller the items do not hold it, and `left_out` names it.
- `total` counts all people. `next` is the address of the next page, and `null` on the last one.
- The declaration is in `packages/envoy/dispatchops/people`, the handler in `internal/dispatch/api/access/people_operations.go`, and the query in `internal/dispatch/access/people.go`.
- Changing a person (`PATCH /api/v2/people/{email}`) comes in a pull request of its own.

## What moves for a caller of `GET /api/v2/users`

| `GET /api/v2/users` | `GET /api/v2/people` |
|---|---|
| `login` holds the email | `email` holds it |
| `name` | `name`, the same value |
| the next page is a larger `offset` | send the address in `next` as it stands; it holds a `page_token` |
| `limit` and `offset` in the answer | not in the answer |
| `limit` 1 to 200, 50 without one | `limit` 0 to 200, 50 without one; 0 answers `total` alone |

`offset` is refused with `400 QUERY_KEY_UNKNOWN`. A person who joins or leaves between two pages moves nobody else, so each person who stays is in exactly one page.

## Who may do what

| Caller | `GET /api/v2/users` today | `GET /api/v2/people` |
|---|---|---|
| a signed-in caller | every person's email and name | the same people, emails and names |
| a limited member | `403 RESTRICTED_MEMBER` | `403 RESTRICTED_MEMBER` |
| an administrator at their browser | emails and names; the kinds are at `GET /api/v2/members` | emails, names and kinds |

**Proven by:** PENDING

**Not proven:** no caller uses the new address yet.

## Contract change census

The contract is the published document of `/api/v2`. One operation and two schemas are new. Existing addresses keep their request and answer forms.

- **Producer:** the Huma declaration in `dispatchops/people`, mounted by `app/people.go`. `cmd/dispatch openapi` writes the published schemas.
- **Readers of `GET /api/v2/users` in this repository:** the page alone, at `packages/dispatch/web/src/api/client.ts:1803`, which reads every page for the assignee picker. It moves in a later pull request.
- **Readers of `GET /api/v2/members`:** the page's member settings, at `client.ts:1705`. They move with `PATCH /api/v2/people/{email}`.
- **The command:** the search of `packages/envoy-client/src` and `packages/contracts/src` found no call to `/users`, `/people` or `/members`.
- **Outside this repository:** Ghost Wispr (INFRA-10596) plans to read `GET /api/v2/people` and does not call it yet.
- **Order of the rollout:** the server first, then the callers. The old addresses stay until each caller has moved.
