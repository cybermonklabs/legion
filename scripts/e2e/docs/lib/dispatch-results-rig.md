# lib/dispatch-results-rig.ts

The pieces of a driver that drives a real `envoy-dispatch` over HTTP, its own NATS and its own database, which `verification-results.ts`, `results-many-heads.ts`, `answers-cursor.ts` and `check-states-publish.ts` share.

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

Each takes what it acts on as arguments and holds no state of its own, so a driver that imports the module starts nothing until it calls one, and `verification-results.ts` answers a call with no arguments with its usage and exit 2.

- `Json`

  a JSON object as a request body takes it, `Record<string, unknown>`

- `dispatchCall(base, method, path, headers, body?)`

  one request to the server at `base`, with `body` as JSON where there is one, answering the parsed answer, or undefined for an empty one; a status other than 2xx throws, naming the method, the path, the status and the answer's words

- `devSignIn(base, login)`

  the `dsession=` cookie the dev sign-in (`DISPATCH_DEV_SIGNIN=1`) sets for a person, ready for a `Cookie` header

- `issuePath(key, rest?)`

  the path of one issue's route, `/api/v1/issues/<key><rest>`

- `publishRoleHolders(base, agentToken, key, holders)`

  the issue's role holders as its project's Legion daemon publishes them, `PUT /api/internal/issues/{key}/role-holders` over the agent token, naming the session `legion-daemon:<PROJECT>`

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
