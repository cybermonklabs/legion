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
const seededComments = 400;
const seedWriters = 8;
const outboxWaitMs = 60_000;
const changeWaitMs = 30_000;
const logWaitMs = 5_000;
const pollMs = 250;
const timedReads = 3;
const agentPrefix = "answers-cursor-e2e/";
const answersRoute = "/api/v1/agents/{session_id}/answers";
const settlementActor = { id: "document-settlement", kind: "system" };
const ownerLockNamespace = 0x4f574e52;
const personWordsTypes =
  "('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')";

const firstAnswerText = "Postgres 18, beside the event log.";
const secondAnswerText = "SQLite for the local cache.";
const olderCommentText = "The queue needs an index before the cursor lands.";
const editedCommentText = "The queue needs two indexes before the cursor lands.";

interface SessionAnswer {
  readonly id: string;
  readonly kind: string;
  readonly text: string;
  readonly [field: string]: unknown;
}

interface FullRead {
  readonly cursor?: unknown;
  readonly items: SessionAnswer[];
  readonly session_id: string;
  readonly total: number;
}

interface Changes {
  readonly changed: SessionAnswer[];
  readonly cursor: string;
  readonly removed: { readonly id: string; readonly kind: string }[];
  readonly session_id: string;
}

interface Read {
  readonly after: boolean;
  readonly agent: string;
  readonly body: unknown;
  readonly group: string;
  readonly label: string;
  readonly status: number;
  readonly text: string;
}

const reads: Read[] = [];

function setupFailed(step: string, error: unknown): never {
  process.stderr.write(`setup ${step} failed: ${error instanceof Error ? error.message : error}\n`);
  process.exit(2);
}

const personCookie = await devSignIn(dispatchUrl, person).catch((error: unknown) =>
  setupFailed("sign-in", error)
);

function asPerson(method: string, path: string, body: Json): Promise<unknown> {
  return dispatchCall(
    dispatchUrl as string,
    method,
    path,
    { Cookie: personCookie, Origin: origin },
    body
  );
}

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

async function fullRead(label: string): Promise<FullRead> {
  const read = await readAnswers(label);
  if (read.status !== 200) throw new Error(`the full read answered ${read.status}: ${read.text}`);
  return read.body as FullRead;
}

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

async function awaitOutboxAndCatchUp(what: string): Promise<void> {
  const started = Date.now();
  for (;;) {
    const left = Number(
      await psql(
        databaseUrl,
        `select count(*) from events e
         where e.actor ->> 'kind' = 'user' and e.type in ${personWordsTypes}
           and (e.payload ->> 'pending') is distinct from 'true'
           and (e.published_at is null or not exists (
             select from event_recipients_catch_up k
              where (k.published_at, k.event_id) >= (e.published_at, e.id)
           ))`
      )
    );
    if (left === 0) {
      note(
        `the outbox published and catch-up passed every person's event after ${what} (${Date.now() - started} ms)`
      );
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
        `${left} person's event(s) still unpublished or above catch-up ${outboxWaitMs / 1_000} s after ${what}, the first unpublished: ${rows.replaceAll("\n", "; ")}`
      );
    }
    await Bun.sleep(pollMs);
  }
}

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

async function retractSecondAnswer(ask: string): Promise<string> {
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

const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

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

let cursor = "";

await step("full-read", async () => {
  await awaitOutboxAndCatchUp("the setup");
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
  await awaitOutboxAndCatchUp("the answer");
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
  await awaitOutboxAndCatchUp("the edit");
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
  await awaitOutboxAndCatchUp("the retraction");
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
  await awaitOutboxAndCatchUp("the retraction's read");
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
  const match = /^(r1:\d+)\.(\d+)(?:\.\d+)?$/.exec(cursor);
  if (match === null) {
    throw new Error(`the cursor ${cursor} has no versioned event and time the run can forge from`);
  }
  const [, event, createdAt] = match as unknown as [string, string, string];
  const forged = `${event}.${BigInt(createdAt) + 1n}`;
  const read = await readAnswers("after-stale-cursor", `?after=${encodeURIComponent(forged)}`);
  const code = (read.body as Json | undefined)?.code;
  note(
    `the read after ${forged}, event ${event} one microsecond later (${read.agent}), answers ${read.status} ${read.text}`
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
