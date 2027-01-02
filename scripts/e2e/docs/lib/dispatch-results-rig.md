# lib/dispatch-results-rig.ts

Helpers for the `check-states-publish.ts`, `verification-results.ts`, `results-many-heads.ts` and `answers-cursor.ts` drivers.

```ts
import {
  awaitDeliveryIntake,
  type DispatchRun,
  devSignIn,
  dispatchCall,
  issuePath,
  type Json,
  note,
  psql,
  psqlTarget,
  publishPullRequestEnvelope,
  publishRoleHolders,
  repositoryIdOf,
  runDispatchCommand,
} from "./lib/dispatch-results-rig";
```

Importing the module starts nothing.
`verification-results.ts` called without arguments prints its usage and exits 2.

- `Json`

  a JSON object as a request body takes it, `Record<string, unknown>`

- `dispatchCall(base, method, path, headers, body?)`

  one request to the server at `base`, with `body` as JSON where there is one, answering the parsed answer, or undefined for an empty one; a status other than 2xx throws, naming the method, the path, the status and the answer's words

- `devSignIn(base, login)`

  the `dsession=` cookie the dev sign-in (`DISPATCH_DEV_SIGNIN=1`) sets for a person, ready for a `Cookie` header

- `issuePath(key, rest?)`

  the path of one issue's route, `/api/v1/issues/<key><rest>`

- `publishRoleHolders(base, key, holders)`

  publishes the issue's full role-holder set as `legion-daemon:<PROJECT>`.
  The helper trades the harness's fixture identity (`AGENT_SECRETS_MACHINE_TOKEN_FILE`) at the local broker (`AGENT_SECRETS_URL`) and signs a fresh proof for `PUT /api/v2/issues/{key}/role-holder-set` at `base`.
  `base` is the direct server URL, not a capture proxy.
  The helper reports success only after Dispatch accepts the write and does not retry it with a shared token.

- `publishPullRequestEnvelope(nats, repo, payload, idPrefix, eventID?)`

  one normalized `pull_request` envelope on `notifications.github.<owner>.<repo>.pr.<number>`, the one path Dispatch's delivery intake reads, with the supplied event id or `<idPrefix>-<number>-<action>-<first 7 of the head>`

- `repositoryIdOf(ids, repository)`

  GitHub's id of `repository` in `ids`, a driver's own table; a repository that the table does not name throws

- `awaitDeliveryIntake(nats, waitMs, pollMs)`

  the bounded wait for the intake's durable `delivery-events` to be push-bound, since its first bind starts at the stream's next message and an envelope published before it is never delivered

- `psql(databaseUrl, statement)`

  one statement through psql, rows bare and columns separated by `|`; psql's failure throws with its own words, which never carry the URL

- `psqlTarget(databaseUrl)`

  the URL without its password, for psql's arguments, and the environment that holds the password as `PGPASSWORD`, for a psql session that a driver keeps open itself

- `runDispatchCommand(command, argv, {url, token, session, stdin?, cwd?, killAfterMs?, env?})`

  one run of a `dispatch` command (`[bun, <bin/dispatch.ts>]`, or a package's own `bin/dispatch`) against the server at `url`, with a home of its own and the variables that name its host, its session and the server, so nothing of the caller's is read; it answers a `DispatchRun`, the exit code, both outputs and the wall time, whatever the code, and kills a run still going after `killAfterMs`
  `env` supplies only the caller's explicitly named extra variables; the rig's isolation variables take precedence.

- `DispatchRun`

  what one run of the `dispatch` command answered: its exit code, what it printed, and how long it ran in milliseconds

- `note(line)`

  `line` printed indented under the step of the driver's report it belongs to
