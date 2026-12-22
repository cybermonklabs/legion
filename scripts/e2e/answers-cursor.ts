// The driver of answers-cursor.sh: it drives a real envoy-dispatch over HTTP as one session (the
// run's agent token, each write naming the session as `actor`) and one person (the dev sign-in
// cookie), reads the session's answers (GET /api/v1/agents/{session_id}/answers) whole and after a
// cursor, reads the outbox's progress on the run's own database and writes there the one
// retraction no route makes, and reads the server's access log for each answers read's db_ms.
//
//   ANSWERS_CURSOR_E2E_AGENT_TOKEN=<token> ANSWERS_CURSOR_E2E_DATABASE_URL=<dsn> \
//     bun scripts/e2e/answers-cursor.ts <dispatch-url> <server-log>
//
// The contract it holds the server to (api/session_answers.go, sessionanswers/changes.go): a read
// of the present that names no max_chars answers {session_id, since, total, items, cursor}; a read
// with ?after=<cursor> answers {session_id, cursor, changed, removed}, where changed holds each
// item a write since the cursor touched, exactly as a full read renders it then, removed names by
// kind and id each touched item the session reached that the full read no longer renders, and
// cursor is the next read's; a cursor the event log no longer holds answers 409
// ANSWERS_CURSOR_STALE; after beside max_chars answers 400 INVALID_QUERY.
//
// A change shows on an after read only once the outbox has recorded the session's topic on the
// event that reached it (published_destinations), and a cursor taken while a person's event was
// still unpublished names that event again on the next read, by design. So before each read after
// a write the driver waits, 60 s at most, until no person's event of the five types that carry a
// person's words is unpublished (the condition the server reads for that, positionQuery in
// sessionanswers/changes.go), then reads with the same cursor until the change shows, 30 s at most,
// and only then requires the answer to be exactly that change.
//
// Every answers read sends a User-Agent of its own, `answers-cursor-e2e/<n>-<label>`, which the
// server's access-log line carries as user_agent (accesslog.Handler): the line holds the path and
// never the query, so that is how the db-ms step ties each line to its read.
//
// Each read the db-ms step compares is made three times in a row (timedReads), and the step
// compares the least db_ms of each: a connection's first run of a statement it has not run
// before plans it, which costs the render of an after read several times running it, and Dispatch
// runs each read many times on each of its pooled connections. Every read's line is printed, the
// first of each three among them.
//
// The steps, in this order; the first that fails prints `FAIL <step>: <why>` and exits 1, and a
// failure of the setup exits 2 naming what failed:
//   - setup: the person makes the project ANS and its issue ANS-1 and routes it to the session
//     (`session:answers-cursor-e2e`); the session opens two asks on it; the person answers the
//     second, writes the older comment and seeds 400 comments of their own on it, so a full read
//     renders 402 items and costs measurably more database time than an after read;
//   - full-read: once the outbox has published every person's event, the read with no max_chars
//     answers 200 with a cursor, and lists exactly the 402 items, total 402, as each of the two
//     full reads after it does;
//   - answer: the person answers the first ask; the read after the full read's cursor names that
//     answer alone, changed, deep-equal to the item a full read then renders for it, and nothing
//     removed;
//   - edit: the person edits the older comment (PATCH /api/v1/comments/{id}); the read after the
//     answer step's cursor names that comment alone, at its new words, deep-equal to the full
//     read's item, and nothing removed;
//   - retraction: one transaction on the run's database writes the retraction of the second ask's
//     answer as a document's settlement of an earlier release wrote it (retractSecondAnswer says
//     why and what); the read after the edit step's cursor names nothing changed and exactly
//     [{kind: "answer", id: <second ask>}] removed, and a full read no longer lists that answer;
//   - nothing-new: the read after the retraction step's cursor names nothing;
//   - stale-cursor: that cursor's event id with a created_at one microsecond later answers 409
//     ANSWERS_CURSOR_STALE;
//   - after-with-max-chars: after beside max_chars answers 400 INVALID_QUERY;
//   - db-ms: the least db_ms of each step's after reads that answered 200 and named its change
//     (includeAnswersTiming) is under the least of the full-read step's three reads; each pair is
//     printed.
//
// Each step's after read is read twice more with the same cursor once its change shows, and must
// name the same change each time: what changed since a cursor does not change with the reading.
import { includeAnswersTiming } from "./lib/answers-cursor-timing";
import {
  devSignIn,
  dispatchCall,
  issuePath,
  type Json,
  note,
  psql,
} from "./lib/dispatch-results-rig";

const [dispatchUrl, serverLog] = process.argv.slice(2);
const agentToken = process.env.ANSWERS_CURSOR_E2E_AGENT_TOKEN ?? "";
const databaseUrl = process.env.ANSWERS_CURSOR_E2E_DATABASE_URL ?? "";
if (dispatchUrl === undefined || serverLog === undefined || !agentToken || !databaseUrl) {
  process.stderr.write(
    "usage: ANSWERS_CURSOR_E2E_AGENT_TOKEN=<token> ANSWERS_CURSOR_E2E_DATABASE_URL=<dsn> bun answers-cursor.ts <dispatch-url> <server-log>\n"
  );
  process.exit(2);
}
const origin = new URL(dispatchUrl).origin;

const person = "alice";
const session = "answers-cursor-e2e";
const project = "ANS";
const issue = "ANS-1";
/** The person's own comments the setup seeds on ANS-1, beside the older comment and the second
 *  ask's answer, so the full read renders this many and two more. */
const seededComments = 400;
/** How many of those writes are in flight at once. */
const seedWriters = 8;
/** How long a wait for the outbox to publish every person's event may take: the outbox publishes
 *  an event within its tick of the event's commit, and the setup commits over four hundred. */
const outboxWaitMs = 60_000;
/** How long the driver reads after one cursor for a change to show. */
const changeWaitMs = 30_000;
/** How long the db-ms step waits for the access-log line of each read: the server writes the line
 *  when the handler returns, before the last of the answer reaches the client. */
const logWaitMs = 5_000;
const pollMs = 250;
/** How many times in a row each read the db-ms step compares is made: one first run of each of the
 *  read's statements on its connection, and runs of statements the connection has planned. */
const timedReads = 3;
/** The prefix of every answers read's User-Agent, and so of its access-log line's user_agent. */
const agentPrefix = "answers-cursor-e2e/";
/** The route the access-log line of an answers read names. */
const answersRoute = "/api/v1/agents/{session_id}/answers";
/** The settlement's system actor, kind/id: docs.SettlementActor. */
const settlementActor = { id: "document-settlement", kind: "system" };
/** OwnerLockNamespace of store/ownerlock.go ("OWNR"), the first key of every owner lock. */
const ownerLockNamespace = 0x4f574e52;
/** The five event types that carry a person's words: model.PersonWordsEventTypesSQL. */
const personWordsTypes =
  "('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')";

const firstAnswerText = "Postgres 18, beside the event log.";
const secondAnswerText = "SQLite for the local cache.";
const olderCommentText = "The queue needs an index before the cursor lands.";
const editedCommentText = "The queue needs two indexes before the cursor lands.";

/** One item of a session's answers, as both reads render it (model.SessionAnswer). */
interface SessionAnswer {
  readonly id: string;
  readonly kind: string;
  readonly text: string;
  readonly [field: string]: unknown;
}

/** A full read's answer (model.SessionAnswersResponse). */
interface FullRead {
  readonly cursor?: unknown;
  readonly items: SessionAnswer[];
  readonly session_id: string;
  readonly total: number;
}

/** An after read's answer (model.SessionAnswersChanges). */
interface Changes {
  readonly changed: SessionAnswer[];
  readonly cursor: string;
  readonly removed: { readonly id: string; readonly kind: string }[];
  readonly session_id: string;
}

/** One answers read the run made: what it read, the User-Agent it sent, its answer, and the group
 *  of reads made the same way that the db-ms step takes the least db_ms of. */
interface Read {
  readonly after: boolean;
  readonly agent: string;
  readonly body: unknown;
  readonly group: string;
  readonly label: string;
  readonly status: number;
  readonly text: string;
}

/** Every answers read the run made, in order, for the db-ms step. */
const reads: Read[] = [];

function setupFailed(step: string, error: unknown): never {
  process.stderr.write(`setup ${step} failed: ${error instanceof Error ? error.message : error}\n`);
  process.exit(2);
}

const personCookie = await devSignIn(dispatchUrl, person).catch((error: unknown) =>
  setupFailed("sign-in", error)
);

/** The person's write: the session cookie, and the dashboard origin every cookie write needs. */
function asPerson(method: string, path: string, body: Json): Promise<unknown> {
  return dispatchCall(
    dispatchUrl as string,
    method,
    path,
    { Cookie: personCookie, Origin: origin },
    body
  );
}

/** One read of the session's answers with the agent token, as an agent host reads them, `query`
 *  being "" or a leading "?…", in `group` (its label unless named). Its User-Agent is
 *  `answers-cursor-e2e/<n>-<label>`, unique to it. */
async function readAnswers(label: string, query = "", group = label): Promise<Read> {
  const agent = `${agentPrefix}${String(reads.length + 1).padStart(2, "0")}-${label}`;
  const path = `/api/v1/agents/${encodeURIComponent(session)}/answers${query}`;
  const response = await fetch(new URL(path, dispatchUrl), {
    headers: { Authorization: `Bearer ${agentToken}`, "User-Agent": agent },
  });
  const text = await response.text();
  let body: unknown;
  try {
    body = JSON.parse(text);
  } catch {
    body = undefined;
  }
  const read = {
    after: query.includes("after="),
    agent,
    body,
    group,
    label,
    status: response.status,
    text,
  };
  reads.push(read);
  return read;
}

function membersOf(body: unknown): string {
  return typeof body === "object" && body !== null
    ? Object.keys(body).sort().join(", ")
    : "(no object)";
}

/** The full read's answer, requiring 200. */
async function fullRead(label: string): Promise<FullRead> {
  const read = await readAnswers(label);
  if (read.status !== 200) throw new Error(`the full read answered ${read.status}: ${read.text}`);
  return read.body as FullRead;
}

/** The item of kind `kind` and id `id` a full read renders now, which must be exactly one. */
async function listedItem(kind: string, id: string, label: string): Promise<SessionAnswer> {
  const listed = (await fullRead(label)).items.filter(
    (item) => item.kind === kind && item.id === id
  );
  if (listed.length !== 1) {
    throw new Error(
      `a full read lists ${listed.length} item(s) of kind ${kind} and id ${id}, want 1`
    );
  }
  return listed[0] as SessionAnswer;
}

/** Waits, bounded, until the outbox has published every person's event, and prints how long. */
async function awaitOutbox(what: string): Promise<void> {
  const started = Date.now();
  for (;;) {
    // A person's event of the types that carry a person's words that the outbox has yet to
    // publish is what a cursor names again on the next read (positionQuery's unsettled).
    const left = Number(
      await psql(
        databaseUrl,
        `select count(*) from events where published_at is null
          and (payload ->> 'pending') is distinct from 'true'
          and actor ->> 'kind' = 'user' and type in ${personWordsTypes}`
      )
    );
    if (left === 0) {
      note(`the outbox published every person's event after ${what} (${Date.now() - started} ms)`);
      return;
    }
    if (Date.now() - started >= outboxWaitMs) {
      const rows = await psql(
        databaseUrl,
        `select id || ' ' || type || ' next_attempt_at=' || coalesce(next_attempt_at::text, '-')
           || ' publish_error=' || coalesce(publish_error, '-')
         from events where published_at is null and actor ->> 'kind' = 'user'
           and type in ${personWordsTypes} order by id limit 5`
      );
      throw new Error(
        `${left} person's event(s) still unpublished ${outboxWaitMs / 1_000} s after ${what}, the first: ${rows.replaceAll("\n", "; ")}`
      );
    }
    await Bun.sleep(pollMs);
  }
}

/** Reads after `cursor` with the same cursor until the answer names a change, bounded, then reads
 *  it again until `timedReads` reads have named it, each naming the same change, and answers that
 *  change. Each read must answer 200 with the four members of an after read; all are in the group
 *  `label`. */
async function changesAfter(cursor: string, label: string, what: string): Promise<Changes> {
  const query = `?after=${encodeURIComponent(cursor)}`;
  const read = async (name: string): Promise<Changes> => {
    const answered = await readAnswers(name, query, label);
    if (answered.status !== 200) {
      throw new Error(`the read after ${cursor} answered ${answered.status}: ${answered.text}`);
    }
    const members = membersOf(answered.body);
    if (members !== "changed, cursor, removed, session_id") {
      throw new Error(
        `the read after ${cursor} answers the members ${members}, want changed, cursor, removed, session_id`
      );
    }
    return answered.body as Changes;
  };
  const started = Date.now();
  for (let attempt = 1; ; attempt++) {
    const changes = await read(`${label}-${attempt}`);
    if (changes.changed.length + changes.removed.length > 0) {
      note(
        `read ${attempt} after ${cursor} names ${changes.changed.length} changed and ${changes.removed.length} removed, next cursor ${changes.cursor}`
      );
      for (let again = 2; again <= timedReads; again++) {
        const repeated = await read(`${label}-again-${again}`);
        if (
          !Bun.deepEquals(repeated.changed, changes.changed, true) ||
          !Bun.deepEquals(repeated.removed, changes.removed, true)
        ) {
          throw new Error(
            `read ${again} of the same cursor ${cursor} names changed ${JSON.stringify(repeated.changed)} and removed ${JSON.stringify(repeated.removed)}, want the first read's change`
          );
        }
      }
      note(`${timedReads - 1} more reads after ${cursor} name the same change`);
      return changes;
    }
    if (Date.now() - started >= changeWaitMs) {
      throw new Error(
        `${attempt} reads after ${cursor} in ${changeWaitMs / 1_000} s named nothing, want ${what}`
      );
    }
    await Bun.sleep(pollMs);
  }
}

/** Fails unless `changes` names exactly `listed` changed, as a full read renders it, and nothing
 *  removed, for the session, with a next cursor. */
function requireOnlyChanged(changes: Changes, listed: SessionAnswer): void {
  const names = `${listed.kind} ${listed.id}`;
  if (changes.session_id !== session) {
    throw new Error(
      `the after read answers session_id ${JSON.stringify(changes.session_id)}, want ${session}`
    );
  }
  if (typeof changes.cursor !== "string" || changes.cursor === "") {
    throw new Error(
      `the after read answers cursor ${JSON.stringify(changes.cursor)}, want the next read's`
    );
  }
  if (changes.removed.length !== 0) {
    throw new Error(
      `the after read names ${JSON.stringify(changes.removed)} removed, want nothing`
    );
  }
  if (changes.changed.length !== 1 || !Bun.deepEquals(changes.changed[0], listed, true)) {
    throw new Error(
      `the after read names changed ${JSON.stringify(changes.changed)}, want exactly ${names} as a full read renders it, ${JSON.stringify(listed)}`
    );
  }
  note(`changed is exactly ${names}, deep-equal to the full read's item; removed is empty`);
}

/** Writes the retraction of the second ask's answer as a document's settlement of an earlier
 *  release wrote it, in one transaction under ANS-1's owner lock (store.QueueLockOwner, and its row
 *  `for no key update` with the transaction's id taken before the event's insert, as
 *  events.lockEventOwner takes both). No route of this build takes an answer back: a resolve,
 *  retraction or decline of an answered ask answers 409 ASK_ANSWERED (api/ask_transitions.go), a
 *  settlement retracts only an open ask (docs/ask_blocks.go), and asks_answer_state_check holds a
 *  row answered exactly when it carries an answer. So the ask's row is set resolved with no answer
 *  and the resolution `retracted` in the settlement's name, its graph node cleared so the row is
 *  read as an earlier release's row is (asks.NodeAnswerJSONOf), and the resolution's ask.resolved
 *  event is appended on ANS-1 at the issue's next seq, the ask's ask.answered payload with no
 *  answer, the state resolved and that resolution, moving the issue's last_seq as the event broker
 *  does (events.Broker.QueueAppendWithLogins). A system event wakes no route (notify false). The
 *  version the reason names is the one after the spec's newest. Answers the event's id and seq. */
async function retractSecondAnswer(ask: string): Promise<string> {
  // psql prints the result of each statement of the string, the lock's and the row lock's before
  // the event's, so the event is its last line.
  const printed = await psql(
    databaseUrl,
    `select pg_advisory_xact_lock(${ownerLockNamespace}, hashtext('issue:${issue}'));
     select project_key, pg_current_xact_id() from issues where key = '${issue}' for no key update;
     with retracted as (
       update asks set node_kind = null, node_address = null, state = 'resolved', answer = null,
         resolution = jsonb_build_object(
           'kind', 'retracted',
           'reason', 'removed from the document in version ' || (
             select coalesce(max(v.number), 0) + 1 from artifact_versions v
             join artifacts a on a.id = v.artifact_id where a.issue_key = '${issue}' and a.is_primary),
           'actor', '${JSON.stringify(settlementActor)}'::jsonb,
           'at', now())
       where id = '${ask}' and state = 'answered'
       returning resolution
     ), answered as (
       select e.payload from events e
       where e.type = 'ask.answered' and e.payload ->> 'id' = '${ask}' order by e.id desc limit 1
     ), appended as (
       insert into events (issue_key, seq, type, actor, payload, notify)
       select '${issue}', (select last_seq from issues where key = '${issue}') + 1, 'ask.resolved',
         '${JSON.stringify(settlementActor)}'::jsonb,
         (a.payload - 'answer' - 'previous_answer' - 'named_targets')
           || jsonb_build_object('state', 'resolved', 'resolution', r.resolution),
         false
       from retracted r cross join answered a
       returning id, seq, created_at
     ), moved as (
       update issues set last_seq = appended.seq, last_event_at = appended.created_at,
         last_event_at_seq = appended.seq, updated_at = greatest(issues.updated_at, appended.created_at)
       from appended where issues.key = '${issue}'
     )
     select 'event ' || id || ', seq ' || seq from appended;`
  );
  const appended = printed.split("\n").at(-1) ?? "";
  if (!/^event \d+, seq \d+$/.test(appended)) {
    throw new Error(
      `the retraction wrote no event: ask ${ask} is not answered, or has no ask.answered event (psql printed ${JSON.stringify(printed)})`
    );
  }
  return appended;
}

/** One access-log line's fields, as slog's text handler writes them: key=value, a value quoted
 *  where it holds a space, a quote or an `=`. */
function logFields(line: string): Map<string, string> {
  const fields = new Map<string, string>();
  for (const match of line.matchAll(/([A-Za-z_][\w.]*)=("(?:[^"\\]|\\.)*"|\S*)/g)) {
    const [, key, raw] = match as unknown as [string, string, string];
    let value = raw;
    if (raw.startsWith('"')) {
      try {
        value = JSON.parse(raw) as string;
      } catch {
        value = raw.slice(1, -1);
      }
    }
    fields.set(key, value);
  }
  return fields;
}

/** The access-log line of each answers read, by its User-Agent, waiting, bounded, until the log
 *  holds a line for every read in `agents`. */
async function accessLines(agents: readonly string[]): Promise<Map<string, Map<string, string>>> {
  const started = Date.now();
  for (;;) {
    const lines = new Map<string, Map<string, string>>();
    for (const line of (await Bun.file(serverLog as string).text()).split("\n")) {
      if (!line.includes('msg="dispatch: request"') || !line.includes(agentPrefix)) continue;
      const fields = logFields(line);
      const agent = fields.get("user_agent") ?? "";
      if (fields.get("route")?.endsWith(answersRoute) && agent.startsWith(agentPrefix)) {
        lines.set(agent, fields);
      }
    }
    const missing = agents.filter((agent) => !lines.has(agent));
    if (missing.length === 0) return lines;
    if (Date.now() - started >= logWaitMs) {
      throw new Error(
        `the server's log ${serverLog} holds no access-log line of ${answersRoute} for ${missing.join(", ")}`
      );
    }
    await Bun.sleep(pollMs);
  }
}

async function step(name: string, body: () => Promise<void>): Promise<void> {
  console.log(`== ${name}`);
  const started = Date.now();
  try {
    await body();
  } catch (error) {
    console.log(`FAIL ${name}: ${error instanceof Error ? error.message : String(error)}`);
    process.exit(1);
  }
  console.log(`ok ${name} (${Math.round((Date.now() - started) / 1_000)}s)`);
}

// --- setup ---------------------------------------------------------------------------------------

const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

/** The id a write answered, which the driver later writes into SQL, so it must be a UUID. */
function createdID(created: unknown, what: string): string {
  const id = String((created as Json | undefined)?.id ?? "");
  if (!uuid.test(id))
    setupFailed(what, `the write answered the id ${JSON.stringify(id)}, which is no UUID`);
  return id;
}

console.log("== setup");
await asPerson("POST", "/api/v1/projects", { key: project, name: "Answers cursor" }).catch(
  (error: unknown) => setupFailed(`project ${project}`, error)
);
{
  const created = (await asPerson("POST", "/api/v1/issues", {
    force: true,
    project,
    spec: "What a session's answers read after a cursor answers.\n",
    title: "A session's answers read after a cursor",
  }).catch((error: unknown) => setupFailed(`issue ${issue}`, error))) as Json;
  if (created.key !== issue) setupFailed(`issue ${issue}`, `the issue was made as ${created.key}`);
}
await asPerson("PATCH", issuePath(issue), { route: `session:${session}` }).catch((error: unknown) =>
  setupFailed(`the route of ${issue}`, error)
);
const options = [{ label: "Postgres" }, { label: "SQLite" }];
// The session opens both asks with the agent token, each write naming the session as `actor`. An
// answer names the revision of the ask it answers, its `edited_at` as the create answered it (null
// for an ask never edited), as expected_edited_at.
const asks: string[] = [];
const revisions = new Map<string, unknown>();
for (const [what, question] of [
  ["the first ask", "Which database backs the queue?"],
  ["the second ask", "Which database backs the local cache?"],
] as const) {
  const created = await dispatchCall(
    dispatchUrl,
    "POST",
    issuePath(issue, "/asks"),
    { Authorization: `Bearer ${agentToken}` },
    { actor: { id: session, kind: "session" }, options, question }
  ).catch((error: unknown) => setupFailed(what, error));
  const id = createdID(created, what);
  asks.push(id);
  revisions.set(id, (created as Json).edited_at ?? null);
}
const [firstAsk, secondAsk] = asks as [string, string];
await asPerson("POST", `/api/v1/asks/${secondAsk}/answer`, {
  expected_edited_at: revisions.get(secondAsk),
  selected: ["SQLite"],
  text: secondAnswerText,
}).catch((error: unknown) => setupFailed("the answer to the second ask", error));
const olderComment = createdID(
  await asPerson("POST", issuePath(issue, "/comments"), { body: olderCommentText }).catch(
    (error: unknown) => setupFailed("the older comment", error)
  ),
  "the older comment"
);
const seeded: string[] = [];
{
  let next = 0;
  await Promise.all(
    Array.from({ length: seedWriters }, async () => {
      while (next < seededComments) {
        const n = ++next;
        const created = await asPerson("POST", issuePath(issue, "/comments"), {
          body: `Seeded comment ${n} of ${seededComments}: the full read renders it, an after read does not.`,
        }).catch((error: unknown) => setupFailed(`seeded comment ${n}`, error));
        seeded.push(createdID(created, `seeded comment ${n}`));
      }
    })
  );
}
note(
  `person ${person}; session ${session}; ${issue} routed to session:${session}; asks ${firstAsk} (open) and ${secondAsk} (answered); older comment ${olderComment}; ${seeded.length} seeded comments`
);
console.log("ok setup");

// --- steps ---------------------------------------------------------------------------------------

/** The cursor the next after read names: the full read's, then each step's next. */
let cursor = "";

await step("full-read", async () => {
  await awaitOutbox("the setup");
  const read = await readAnswers("full-read");
  if (read.status !== 200) throw new Error(`the full read answered ${read.status}: ${read.text}`);
  const full = read.body as FullRead;
  note(
    `the full read (${read.agent}) answers the members ${membersOf(full)}: ${full.items?.length} items, total ${full.total}, cursor ${JSON.stringify(full.cursor)}`
  );
  if (typeof full.cursor !== "string" || full.cursor === "") {
    throw new Error(
      `the full read of the present with no max_chars answers no cursor (members ${membersOf(full)}), want one`
    );
  }
  const want = new Set([
    `answer ${secondAsk}`,
    `comment ${olderComment}`,
    ...seeded.map((id) => `comment ${id}`),
  ]);
  const got = new Set(full.items.map((item) => `${item.kind} ${item.id}`));
  const missing = [...want].filter((name) => !got.has(name));
  const extra = [...got].filter((name) => !want.has(name));
  if (
    full.total !== want.size ||
    full.items.length !== want.size ||
    missing.length > 0 ||
    extra.length > 0
  ) {
    throw new Error(
      `the full read lists ${full.items.length} items, total ${full.total}, want exactly ${want.size}: missing ${missing.slice(0, 5).join(", ") || "none"}, extra ${extra.slice(0, 5).join(", ") || "none"}`
    );
  }
  note(
    `it lists exactly the answer to ${secondAsk}, the older comment and the ${seeded.length} seeded comments`
  );
  for (let again = 2; again <= timedReads; again++) {
    const repeated = await readAnswers(`full-read-again-${again}`, "", "full-read");
    const items = (repeated.body as FullRead | undefined)?.items ?? [];
    const same =
      items.length === want.size && items.every((item) => want.has(`${item.kind} ${item.id}`));
    if (repeated.status !== 200 || !same) {
      throw new Error(
        `full read ${again} answered ${repeated.status} with ${items.length} items, want 200 with the same ${want.size}`
      );
    }
  }
  note(`${timedReads - 1} more full reads list the same ${want.size} items`);
  cursor = full.cursor;
});

await step("answer", async () => {
  await asPerson("POST", `/api/v1/asks/${firstAsk}/answer`, {
    expected_edited_at: revisions.get(firstAsk),
    selected: ["Postgres"],
    text: firstAnswerText,
  });
  note(`the person answered ${firstAsk}: Postgres, ${JSON.stringify(firstAnswerText)}`);
  await awaitOutbox("the answer");
  const changes = await changesAfter(cursor, "after-answer", `the answer to ${firstAsk}`);
  const listed = await listedItem("answer", firstAsk, "full-read-answer");
  requireOnlyChanged(changes, listed);
  if (listed.text !== firstAnswerText) {
    throw new Error(
      `the answer to ${firstAsk} reads ${JSON.stringify(listed.text)}, want ${JSON.stringify(firstAnswerText)}`
    );
  }
  cursor = changes.cursor;
});

await step("edit", async () => {
  await asPerson("PATCH", `/api/v1/comments/${olderComment}`, { body: editedCommentText });
  note(`the person edited ${olderComment} to ${JSON.stringify(editedCommentText)}`);
  await awaitOutbox("the edit");
  const changes = await changesAfter(cursor, "after-edit", `the edit of ${olderComment}`);
  const listed = await listedItem("comment", olderComment, "full-read-edit");
  requireOnlyChanged(changes, listed);
  if (listed.text !== editedCommentText) {
    throw new Error(
      `comment ${olderComment} reads ${JSON.stringify(listed.text)}, want its new words ${JSON.stringify(editedCommentText)}`
    );
  }
  note(`it reads its new words, ${JSON.stringify(listed.text)}`);
  cursor = changes.cursor;
});

await step("retraction", async () => {
  const appended = await retractSecondAnswer(secondAsk);
  note(
    `one transaction retracted the answer to ${secondAsk}: its row resolved with no answer, and ask.resolved as ${appended}`
  );
  await awaitOutbox("the retraction");
  const changes = await changesAfter(
    cursor,
    "after-retraction",
    `the retraction of the answer to ${secondAsk}`
  );
  const want = [{ id: secondAsk, kind: "answer" }];
  if (changes.changed.length !== 0) {
    throw new Error(
      `the after read names changed ${JSON.stringify(changes.changed)}, want nothing`
    );
  }
  if (!Bun.deepEquals(changes.removed, want, true)) {
    throw new Error(
      `the after read names removed ${JSON.stringify(changes.removed)}, want exactly ${JSON.stringify(want)}`
    );
  }
  note(`removed is exactly ${JSON.stringify(want)}; changed is empty`);
  const still = (await fullRead("full-read-retraction")).items.filter(
    (item) => item.kind === "answer" && item.id === secondAsk
  );
  if (still.length !== 0)
    throw new Error(`a full read still lists the answer to ${secondAsk}: ${JSON.stringify(still)}`);
  note(`a full read no longer lists the answer to ${secondAsk}`);
  cursor = changes.cursor;
});

await step("nothing-new", async () => {
  await awaitOutbox("the retraction's read");
  let next = "";
  for (let read = 1; read <= timedReads; read++) {
    const answered = await readAnswers(
      `after-nothing-new-${read}`,
      `?after=${encodeURIComponent(cursor)}`,
      "after-nothing-new"
    );
    if (answered.status !== 200)
      throw new Error(`the read after ${cursor} answered ${answered.status}: ${answered.text}`);
    const changes = answered.body as Changes;
    if (read === 1) note(`the read after ${cursor} (${answered.agent}) answers ${answered.text}`);
    if (changes.changed.length !== 0 || changes.removed.length !== 0) {
      throw new Error(
        `read ${read} with nothing new names changed ${JSON.stringify(changes.changed)} and removed ${JSON.stringify(changes.removed)}, want nothing`
      );
    }
    next = changes.cursor;
  }
  note(`${timedReads - 1} more reads after ${cursor} name nothing`);
  cursor = next;
});

await step("stale-cursor", async () => {
  const [id, createdAt] = cursor.split(".");
  if (
    id === undefined ||
    createdAt === undefined ||
    !/^\d+$/.test(id) ||
    !/^\d+$/.test(createdAt)
  ) {
    throw new Error(`the cursor ${cursor} is no <event id>.<created_at> the run can forge from`);
  }
  const forged = `${id}.${BigInt(createdAt) + 1n}`;
  const read = await readAnswers("after-stale-cursor", `?after=${encodeURIComponent(forged)}`);
  const code = (read.body as Json | undefined)?.code;
  note(
    `the read after ${forged}, event ${id} one microsecond later (${read.agent}), answers ${read.status} ${read.text}`
  );
  if (read.status !== 409 || code !== "ANSWERS_CURSOR_STALE") {
    throw new Error(
      `the read after the forged cursor ${forged} answered ${read.status} ${read.text}, want 409 ANSWERS_CURSOR_STALE`
    );
  }
});

await step("after-with-max-chars", async () => {
  const read = await readAnswers(
    "after-with-max-chars",
    `?after=${encodeURIComponent(cursor)}&max_chars=1000`
  );
  const code = (read.body as Json | undefined)?.code;
  note(
    `the read after ${cursor} with max_chars=1000 (${read.agent}) answers ${read.status} ${read.text}`
  );
  if (read.status !== 400 || code !== "INVALID_QUERY") {
    throw new Error(
      `after beside max_chars answered ${read.status} ${read.text}, want 400 INVALID_QUERY`
    );
  }
});

await step("db-ms", async () => {
  const lines = await accessLines(reads.map((read) => read.agent));
  const timing = (agent: string): string => {
    const fields = lines.get(agent) as Map<string, string>;
    return `status ${fields.get("status")}, db_ms ${fields.get("db_ms")}, db_calls ${fields.get("db_calls")}, elapsed_ms ${fields.get("elapsed_ms")}`;
  };
  for (const read of reads) note(`${read.agent}: ${timing(read.agent)}`);
  /** The least db_ms of the reads of `group` that count toward its timing (includeAnswersTiming),
   *  and how many there were. */
  const least = (group: string): { count: number; ms: number } => {
    const values = reads
      .filter((read) => includeAnswersTiming(read, group))
      .map((read) => Number(lines.get(read.agent)?.get("db_ms")));
    if (values.length === 0 || values.some((ms) => !Number.isFinite(ms))) {
      throw new Error(
        `the reads of ${group} answered no 200 that rendered its change whose line carries db_ms`
      );
    }
    return { count: values.length, ms: Math.min(...values) };
  };
  const full = least("full-read");
  note(`the full read: the least db_ms of its ${full.count} reads is ${full.ms}`);
  const groups = [
    ...new Set(reads.filter((read) => read.after && read.status === 200).map((read) => read.group)),
  ];
  if (groups.length === 0)
    throw new Error("the run made no after read that answered 200, so it compared nothing");
  const over: string[] = [];
  for (const group of groups) {
    const after = least(group);
    const under = after.ms < full.ms;
    note(
      `${group}: the least db_ms of its ${after.count} reads is ${after.ms}, ${under ? "under" : "not under"} the full read's ${full.ms}`
    );
    if (!under) over.push(`${group} ${after.ms}`);
  }
  if (over.length > 0) {
    throw new Error(
      `${over.length} of ${groups.length} after steps did not read in less database time than the full read's ${full.ms} ms: ${over.join(", ")}`
    );
  }
  note(
    `each of the ${groups.length} after steps read in less database time than the full read's ${full.ms} ms`
  );
});

process.exit(0);
