/** The HTTP driver of `c-count-filters`; README.md gives the isolated runner and direct inputs.
 *  It executes the actual web rules over each caller's Inbox rows, and records private-project
 *  visibility without changing the parity verdict to hide an exposure. */
import { readFileSync } from "node:fs";

import { INBOX_THREAD_KINDS } from "@legion/contracts";
import { SQL } from "bun";

import {
  type Body,
  type Op,
  type PathParams,
  type PathsOf,
  type Query,
  type Result,
  routeUrl,
} from "../../../dispatch/web/src/api/paths";
import type { Actor, InboxRow } from "../../../dispatch/web/src/api/types";
import { sessionIssueKeys } from "../../../dispatch/web/src/features/agents/agent-search";
import { tallyBySession } from "../../../dispatch/web/src/features/agents/ask-tally";
import { waitingOnYou } from "../../../dispatch/web/src/features/inbox/BlockedOnYou";
import { askProject } from "../../../dispatch/web/src/features/inbox/list-row";

const usage =
  "usage: DISPATCH_URL=<server> DISPATCH_TOKEN=<agent bearer> DATABASE_URL=<the database it serves> " +
  "DEV_SIGNIN_P=<login> DEV_SIGNIN_Q=<login> bun packages/envoy/scripts/count-filters/count-filters.ts";

/** Refuses the run before it writes anything, with exit 2. */
function refuse(why: string): never {
  console.error(why);
  console.error(usage);
  process.exit(2);
}

function required(name: string): string {
  const value = process.env[name]?.trim();
  if (!value) refuse(`required environment variable ${name} is unset`);
  return value;
}

/** The agent bearer, never printed, and removed from the environment after it is read. */
function readBearer(): string {
  const file = process.env.DISPATCH_TOKEN_FILE?.trim();
  let token = process.env.DISPATCH_TOKEN?.trim();
  if (!token && file) {
    try {
      token = readFileSync(file, "utf8").trim();
    } catch {
      refuse(`DISPATCH_TOKEN_FILE names ${file}, which cannot be read`);
    }
  }
  delete process.env.DISPATCH_TOKEN;
  delete process.env.DISPATCH_TOKEN_FILE;
  if (!token)
    refuse("required environment variable DISPATCH_TOKEN or DISPATCH_TOKEN_FILE is unset");
  return token;
}

const server = URL.parse(required("DISPATCH_URL"))?.origin ?? refuse("DISPATCH_URL is no URL");
const token = readBearer();
const databaseUrl = required("DATABASE_URL");
const signIns = { P: required("DEV_SIGNIN_P"), Q: required("DEV_SIGNIN_Q") };

/** One of the two people, and the login each answers to. */
interface Person {
  readonly letter: "P" | "Q";
  /** The session cookie the server's dev sign-in minted for this person. */
  readonly cookie: string;
  /** The canonical login `/auth/whoami` answers: the person an ask waits on. */
  readonly login: string;
}

type Caller = Person | { readonly actor: Actor };

function call<M extends "get" | "post" | "patch", P extends PathsOf<M>>(
  method: M,
  pattern: P,
  args: {
    params: PathParams<Op<P, M>>;
    body?: Body<P, M> & object;
    query?: Query<P, M>;
  },
  caller: Caller
): Promise<Result<P, M>> {
  return exchange(
    method.toUpperCase(),
    routeUrl(pattern, args.params, args.query),
    args.body,
    caller
  );
}

async function exchange<T>(
  method: string,
  route: string,
  body: object | undefined,
  caller: Caller
): Promise<T> {
  const agent = "actor" in caller;
  const response = await fetch(new URL(route, server), {
    method,
    headers: {
      "Content-Type": "application/json",
      ...(agent ? { Authorization: `Bearer ${token}` } : { Cookie: caller.cookie, Origin: server }),
    },
    ...(body === undefined
      ? {}
      : { body: JSON.stringify(agent ? { ...body, actor: caller.actor } : body) }),
  });
  const text = await response.text();
  if (!response.ok) throw new Error(`${method} ${route}: ${response.status} ${text}`);
  return (response.status === 204 ? undefined : JSON.parse(text)) as T;
}

/** Each person's login, as the pattern `byLetter` replaces with their letter. */
const letters: [RegExp, string][] = [];

/** `text` with each person's login replaced by their letter. */
function byLetter(text: string): string {
  return letters.reduce((out, [login, letter]) => out.replace(login, letter), text);
}

function pass(step: string, what: string): void {
  console.log(byLetter(`PASS: ${step} ${what}`));
}

/** Prints the first failure, on one line whatever the answer it quotes holds, and exits 1. */
function fail(step: string, what: string, observed: string): never {
  console.error(byLetter(`FAIL: ${step} ${what}: ${observed.trim().replace(/\s*\n\s*/g, " ")}`));
  process.exit(1);
}

/** The string `value` holds under `name`, where it is an object that holds one: a field of a JSON
 *  answer this driver reads without a document type for it. */
function stringField(value: unknown, name: string): string | undefined {
  if (typeof value !== "object" || value === null || !(name in value)) return undefined;
  const field: unknown = Reflect.get(value, name);
  return typeof field === "string" ? field : undefined;
}

/** One write or read of the seed, which fails the run at `FAIL: seed <what>` when it throws. */
async function seed<T>(what: string, step: () => Promise<T>): Promise<T> {
  try {
    return await step();
  } catch (error) {
    fail("seed", what, error instanceof Error ? error.message : String(error));
  }
}

async function signIn(letter: Person["letter"]): Promise<Person> {
  const { cookie, login } = await seed(`${letter}'s sign-in`, async () => {
    const signedIn = await fetch(
      new URL(`/auth/_dev/signin?login=${encodeURIComponent(signIns[letter])}`, server),
      { redirect: "manual" }
    );
    const cookie = signedIn.headers
      .getSetCookie()
      .find((header) => header.startsWith("dsession="))
      ?.split(";")[0];
    if (signedIn.status !== 302 || cookie === undefined) {
      throw new Error(`dev sign-in answered ${signedIn.status} ${await signedIn.text()}`);
    }
    const whoami = await fetch(new URL("/auth/whoami", server), {
      headers: { Cookie: cookie },
    });
    const identity: unknown = await whoami.json();
    const answered = stringField(identity, "login");
    if (whoami.status !== 200 || !answered) {
      throw new Error(`/auth/whoami answered ${whoami.status} ${JSON.stringify(identity)}`);
    }
    return { cookie, login: answered };
  });
  const escaped = login.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  letters.push([new RegExp(`\\b${escaped}\\b`, "g"), letter]);
  return { letter, login, cookie };
}

const P = await signIn("P");
const Q = await signIn("Q");
if (P.login === Q.login) fail("seed", "P and Q", `both sign in as ${P.login}`);
pass("seed", "P and Q signed in through the dev sign-in, each with a login of their own");
const people = [P, Q] as const;

// (a) Every write of the seed, while X is still public: the bearer acts for no person, so it sees
// only the public projects and the private ones that list it.
const run = Date.now().toString(36).toUpperCase().slice(-6);
const projects = { X: `CFX${run}`, Y: `CFY${run}` } as const;
type ProjectLetter = keyof typeof projects;
/** The two projects, in the order the seed creates them. */
const projectLetters: readonly ProjectLetter[] = ["Y", "X"];
const sessionOf = (role: string) => `count-filters-${run.toLowerCase()}-${role}`;
const sessions = {
  agentTurn: sessionOf("agent-turn"),
  answered: sessionOf("answered"),
  closed: sessionOf("closed"),
  forP: sessionOf("for-p"),
  forQ: sessionOf("for-q"),
  private: sessionOf("private"),
  replier: sessionOf("replier"),
};
const bearer = { actor: { id: "count-filters-seed", kind: "session" } satisfies Actor };
const asSession = (id: string) => ({ actor: { id, kind: "session" } satisfies Actor });

for (const letter of projectLetters) {
  const key = projects[letter];
  // The create names P, whom the projects table's trigger projects_owner_from_default makes the
  // owner, and never Q: an owner sees a private project whatever its list says.
  await seed(`create ${letter} (${key})`, () =>
    call(
      "post",
      "/api/v1/projects",
      { params: {}, body: { default_assignee: P.login, key, name: `Count filters ${letter}` } },
      bearer
    )
  );
}
pass(
  "seed",
  `created Y (${projects.Y}) and X (${projects.X}), both public, P the default assignee of each`
);

async function fileIssue(project: string, title: string, assignee?: Person): Promise<string> {
  const issue = await seed(`file "${title}" in ${project}`, () =>
    call(
      "post",
      "/api/v1/issues",
      {
        params: {},
        body: { project, title, ...(assignee === undefined ? {} : { assignee: assignee.login }) },
      },
      bearer
    )
  );
  return issue.key;
}

async function openAsk(issue: string, session: string, question: string): Promise<string> {
  const ask = await seed(`open an ask on ${issue} as ${session}`, () =>
    call(
      "post",
      "/api/v1/issues/{key}/asks",
      { params: { key: issue }, body: { options: [{ label: "Yes" }, { label: "No" }], question } },
      asSession(session)
    )
  );
  return ask.id;
}

const issues = {
  closed: await fileIssue(projects.Y, "The release that shipped", P),
  dismissedThreads: await fileIssue(projects.Y, "The old release notes"),
  privateOfP: await fileIssue(projects.X, "The vault's first key", P),
  privateOfQ: await fileIssue(projects.X, "The vault's second key", Q),
  publicOfP: await fileIssue(projects.Y, "The first release", P),
  publicOfQ: await fileIssue(projects.Y, "The second release", Q),
  unreadThreads: await fileIssue(projects.Y, "The release notes"),
};

const asks = {
  agentTurn: await openAsk(issues.publicOfP, sessions.agentTurn, "Shall I go on?"),
  answered: await openAsk(issues.publicOfP, sessions.answered, "Ship it?"),
  closed: await openAsk(issues.closed, sessions.closed, "Is it out?"),
  privateOfP: await openAsk(issues.privateOfP, sessions.private, "Which key goes first?"),
  // Q's ask of X waits on Q through its issue's assignee, never through the project's default.
  privateOfQ: await openAsk(issues.privateOfQ, sessions.private, "Which vault goes first?"),
  publicOfP: await openAsk(issues.publicOfP, sessions.forP, "Which way first?"),
  publicOfQ: await openAsk(issues.publicOfQ, sessions.forQ, "Who signs it off?"),
};
await seed("P answers an ask", () =>
  call(
    "post",
    "/api/v1/asks/{id}/answer",
    { params: { id: asks.answered }, body: { expected_edited_at: null, selected: ["Yes"] } },
    P
  )
);
await seed("a session hands an ask's turn to itself", () =>
  call(
    "post",
    "/api/v1/issues/{key}/comments",
    {
      params: { key: issues.publicOfP },
      body: { ask_id: asks.agentTurn, body: "Still working on it.", turn: "agent" },
    },
    asSession(sessions.agentTurn)
  )
);
// The close withdraws every ask its issue still holds open, as `PATCH /api/v1/issues/{key}` does
// on this server (api.RepairIssueAsks withdraws any a close by an older release left open), so
// the ask that was open when its issue closed is the closed issue's ask the check leaves out.
await seed(`close ${issues.closed}`, () =>
  call(
    "patch",
    "/api/v1/issues/{key}",
    { params: { key: issues.closed }, body: { status: "done" } },
    P
  )
);

/** What each seeded ask must read as for the check to prove anything with it. */
const wanted: readonly {
  id: string;
  what: string;
  state: string;
  resolution?: string;
  turn?: string;
  person?: Person;
}[] = [
  { id: asks.publicOfP, person: P, state: "open", turn: "human", what: "Y's ask waiting on P" },
  { id: asks.publicOfQ, person: Q, state: "open", turn: "human", what: "Y's ask waiting on Q" },
  { id: asks.answered, state: "answered", what: "the answered ask" },
  { id: asks.closed, resolution: "withdrawn", state: "resolved", what: "the closed issue's ask" },
  { id: asks.agentTurn, state: "open", turn: "agent", what: "the ask whose turn is a session's" },
  { id: asks.privateOfP, person: P, state: "open", turn: "human", what: "X's ask waiting on P" },
  { id: asks.privateOfQ, person: Q, state: "open", turn: "human", what: "X's ask waiting on Q" },
];
for (const want of wanted) {
  const { ask } = await seed(`read ${want.what}`, () =>
    call("get", "/api/v1/asks/{id}", { params: { id: want.id } }, bearer)
  );
  if (
    ask.state !== want.state ||
    (want.resolution !== undefined && ask.resolution?.kind !== want.resolution) ||
    (want.turn !== undefined && ask.waiting_on !== want.turn) ||
    (want.person !== undefined && ask.waiting_on_person !== want.person.login)
  ) {
    fail(
      "seed",
      want.what,
      `${want.id} reads state ${ask.state}, resolution ${ask.resolution?.kind}, waiting_on ` +
        `${ask.waiting_on}, waiting_on_person ${ask.waiting_on_person}; want state ${want.state}` +
        (want.resolution === undefined ? "" : `, resolution ${want.resolution}`) +
        (want.turn === undefined ? "" : `, waiting_on ${want.turn}`) +
        (want.person === undefined ? "" : `, waiting_on_person ${want.person.login}`)
    );
  }
}
const closedIssue = await seed(`read ${issues.closed}`, () =>
  call("get", "/api/v1/issues/{key}", { params: { key: issues.closed } }, bearer)
);
if (!closedIssue.closed_at) {
  fail(
    "seed",
    "the closed issue",
    `${issues.closed} reads status ${closedIssue.status}, not closed`
  );
}
pass(
  "seed",
  `Y holds an open ask waiting on P and one waiting on Q, each by a session; an answered ask ` +
    `(${asks.answered}); the ask (${asks.closed}) that was open when its issue ${issues.closed} ` +
    `closed, which the close withdrew; and an open ask whose turn is a session's; X holds an open ` +
    `ask waiting on P and one waiting on Q through its issue's assignee, each by a session`
);

/** A thread `person` writes on `issue` that a session has replied in since: one unread thread of
 *  theirs. */
async function unreadThread(person: Person, issue: string, body: string): Promise<string> {
  const root = await seed(`${person.letter} writes on ${issue}`, () =>
    call(
      "post",
      "/api/v1/issues/{key}/comments",
      { params: { key: issue }, body: { body } },
      person
    )
  );
  await seed(`a session replies to ${person.letter} on ${issue}`, () =>
    call(
      "post",
      "/api/v1/issues/{key}/comments",
      { params: { key: issue }, body: { body: "Yes.", reply_to: root.id } },
      asSession(sessions.replier)
    )
  );
  return root.id;
}

const threadKinds = INBOX_THREAD_KINDS.join(",");

/** `person`'s two threads, each written by them and since replied to by a session: one left
 *  unread, and one they dismiss. */
async function seedThreads(person: Person): Promise<{ dismissed: string; unread: string }> {
  const unread = await unreadThread(person, issues.unreadThreads, "Are the notes current?");
  const dismissed = await unreadThread(person, issues.dismissedThreads, "Are these still needed?");
  const before = await seed(`read ${person.letter}'s unread threads`, () =>
    call("get", "/api/v1/me/replies", { params: {}, query: { kind: threadKinds } }, person)
  );
  const held = (before.rows ?? []).map((row) => row.thread_id);
  if (!held.includes(unread) || !held.includes(dismissed)) {
    fail(
      "seed",
      `${person.letter}'s threads`,
      `UNKNOWN: ${person.letter}'s unread threads ${JSON.stringify(held)} do not hold both ` +
        `${unread} and ${dismissed}, so neither count proves anything`
    );
  }
  const { dismissed: changed } = await seed(`${person.letter} dismisses a thread`, () =>
    call(
      "post",
      "/api/v1/me/inbox/dismiss",
      {
        params: {},
        body: { dismiss_through: new Date().toISOString(), issue: issues.dismissedThreads },
      },
      person
    )
  );
  if (changed !== 1) {
    fail("seed", `${person.letter}'s dismissal`, `it changed ${changed} threads, want 1`);
  }
  return { dismissed, unread };
}

const threads = { P: await seedThreads(P), Q: await seedThreads(Q) };
pass(
  "seed",
  `P and Q each hold an unread thread on ${issues.unreadThreads} and dismissed one on ` +
    `${issues.dismissedThreads}`
);

// (b) No route writes a project's visibility or its access list, so X turns private and lists P in
// one transaction on the server's database: the statement access.SetVisibility makes, and the row
// access.AddPrincipal writes, which it would refuse for a login with no `@`. The column checks only
// that the principal is lowercase, and the read rule compares it with the viewer's login.
const {
  owner,
  visibility,
  listed,
  p_added_by: addedBy,
  p_actor_type: actorType,
  q_in_a_group: qInAGroup,
} = await seed("make X private, list P and read X's access back", async () => {
  const sql = new SQL(databaseUrl);
  try {
    await sql.begin(async (transaction) => {
      await transaction`update projects set visibility = 'private' where key = ${projects.X}`;
      await transaction`
        insert into project_access (project_key, principal_kind, principal, added_by)
        values (${projects.X}, 'person', ${P.login}, ${{ id: P.login, kind: "user" }})
      `;
    });
    const rows = await sql<
      {
        owner: string;
        visibility: string;
        listed: string;
        p_added_by: unknown;
        p_actor_type: string | null;
        q_in_a_group: boolean;
      }[]
    >`
      select p.owner, p.visibility,
        coalesce((select string_agg(a.principal_kind || ':' || a.principal, ' '
          order by a.principal_kind, a.principal)
          from project_access a where a.project_key = p.key), '') as listed,
        (select a.added_by from project_access a
          where a.project_key = p.key and a.principal_kind = 'person'
            and a.principal = ${P.login}) as p_added_by,
        (select jsonb_typeof(a.added_by) from project_access a
          where a.project_key = p.key and a.principal_kind = 'person'
            and a.principal = ${P.login}) as p_actor_type,
        exists (select 1 from project_access a
          join access_group_members m on m.group_name = a.principal
          where a.project_key = p.key and a.principal_kind = 'group'
            and m.person = ${Q.login}) as q_in_a_group
      from projects p where p.key = ${projects.X}
    `;
    if (rows[0] === undefined) throw new Error("X has no project row");
    return rows[0];
  } finally {
    await sql.close();
  }
});
const principals = listed === "" ? [] : listed.split(" ");
const observedAccess =
  `owner ${owner || "(none)"}, visibility ${visibility || "(none)"}, listed ` +
  `${principals.join(" ") || "(nobody)"}, Q in a listed group: ${qInAGroup ? "yes" : "no"}, ` +
  `P's added_by (${actorType}): ${JSON.stringify(addedBy)}`;
if (
  visibility !== "private" ||
  owner !== P.login ||
  !principals.includes(`person:${P.login}`) ||
  owner === Q.login ||
  principals.includes(`person:${Q.login}`) ||
  qInAGroup ||
  actorType !== "object" ||
  stringField(addedBy, "id") !== P.login ||
  stringField(addedBy, "kind") !== "user"
) {
  fail("seed", "X", observedAccess);
}
pass("seed", `X is private, P owns it and is listed, and Q is neither: ${observedAccess}`);

// (c) Every read of the check, as each person, and Q's read of X's issues, which step 3 compares
// Q's read of X's count with.
interface Read {
  readonly request: string;
  readonly status: number;
  /** The body, less the newline the server ends a JSON answer with, so a line that quotes it
   *  stays one line. */
  readonly text: string;
}

/** `path` read as `person`. A read that gets no answer at all fails the run at
 *  `FAIL: read <request>`. */
async function read(person: Person, path: string): Promise<Read> {
  const request = `GET ${path} as ${person.letter}`;
  try {
    const response = await fetch(new URL(path, server), {
      headers: { Cookie: person.cookie },
    });
    return { request, status: response.status, text: (await response.text()).trimEnd() };
  } catch (error) {
    fail("read", request, error instanceof Error ? error.message : String(error));
  }
}

async function readsOf(person: Person) {
  const perProject = async (path: (key: string) => string) => ({
    X: await read(person, path(projects.X)),
    Y: await read(person, path(projects.Y)),
  });
  return {
    bySession: await read(person, routeUrl("/api/v1/me/asks/by-session", {})),
    inbox: await read(person, routeUrl("/api/v1/inbox", {})),
    projectCount: await perProject((key) =>
      routeUrl("/api/v1/projects/{key}/asks/waiting-count", { key })
    ),
    projectInbox: await perProject((key) => routeUrl("/api/v1/inbox", {}, { project: key })),
    replies: await read(person, routeUrl("/api/v1/me/replies", {}, { kind: threadKinds })),
    unreadCount: await read(
      person,
      routeUrl("/api/v1/me/replies", {}, { kind: threadKinds, limit: 1 })
    ),
    waitingCount: await read(person, routeUrl("/api/v1/me/asks/waiting-count", {})),
  };
}

const reads = { P: await readsOf(P), Q: await readsOf(Q) };
const qIssuesOfX = await read(Q, routeUrl("/api/v2/projects/{key}/issues", { key: projects.X }));

// (d) Whether Q's Inbox lists an ask of X, which Q may not see, printed before any assertion.
{
  const inbox = reads.Q.inbox;
  const request = `GET ${server}/api/v1/inbox, signed in as Q through the dev sign-in`;
  const access = `X (${projects.X}) is private, P owns it and is on its access list, and Q is neither`;
  let rows: InboxRow[] | undefined;
  try {
    rows = inbox.status === 200 ? (JSON.parse(inbox.text) as InboxRow[]) : undefined;
  } catch {
    rows = undefined;
  }
  const ofX = rows?.filter((row) => askProject(row) === projects.X);
  console.log(
    byLetter(
      ofX === undefined
        ? `RECORD: Q's /api/v1/inbox lists an ask of X: unknown, since it answered no rows. ` +
            `${access}. Request: ${request}. Answer: ${inbox.status} ${inbox.text}`
        : `RECORD: Q's /api/v1/inbox lists an ask of X: ${ofX.length > 0 ? "yes" : "no"}. ` +
            `${access}. Request: ${request}. Answer: ${inbox.status}, ${rows?.length} rows, ` +
            `${ofX.length} of them of X: ${JSON.stringify(ofX)}`
    )
  );
}

// (e) The check's three steps, by the rules of `web/src` over each caller's Inbox rows.

/** `answer`'s body, which fails `step` unless the read answered 200 with JSON. */
function bodyOf<T>(answer: Read, step: string, what: string): T {
  if (answer.status !== 200)
    fail(step, what, `${answer.request} answered ${answer.status} ${answer.text}`);
  try {
    return JSON.parse(answer.text) as T;
  } catch {
    return fail(step, what, `${answer.request} answered 200 with no JSON: ${answer.text}`);
  }
}

type InboxAnswer = Result<"/api/v1/inbox", "get">;
type CountAnswer = Result<"/api/v1/me/asks/waiting-count", "get">;
type SessionsAnswer = Result<"/api/v1/me/asks/by-session", "get">;
type RepliesAnswer = Result<"/api/v1/me/replies", "get">;

/** One session's entry of the per-session read, its issue keys sorted, as the server sorts them. */
interface SessionEntry {
  readonly issue_keys: readonly string[];
  readonly session_id: string;
  readonly waiting_on_agent: number;
  readonly waiting_on_you: number;
}

/** The per-session read's three tallies for each session that wrote an ask the Inbox lists, by
 *  the browser-side statement of the rule that read is held to (`tallyBySession` and
 *  `sessionIssueKeys`), ordered by session id, as the server orders them. */
function rulesBySession(rows: readonly InboxRow[], viewer: string): SessionEntry[] {
  const yours = tallyBySession(waitingOnYou(rows, viewer));
  const agents = tallyBySession(rows, (ask) => ask.waiting_on === "agent");
  const keys = sessionIssueKeys(rows);
  return [...tallyBySession(rows).keys()].sort().map((session) => ({
    issue_keys: [...(keys.get(session) ?? [])].sort(),
    session_id: session,
    waiting_on_agent: agents.get(session) ?? 0,
    waiting_on_you: yours.get(session) ?? 0,
  }));
}

/** The per-session read's answer in the form `rulesBySession` gives, so the two compare as JSON. */
function answeredBySession(answer: SessionsAnswer): SessionEntry[] {
  return [...(answer.sessions ?? [])]
    .sort((left, right) => (left.session_id < right.session_id ? -1 : 1))
    .map((entry) => ({
      issue_keys: [...(entry.issue_keys ?? [])].sort(),
      session_id: entry.session_id,
      waiting_on_agent: entry.waiting_on_agent,
      waiting_on_you: entry.waiting_on_you,
    }));
}

// Step 1: each count that answers equals the rules over that caller's Inbox rows.
for (const person of people) {
  const mine = reads[person.letter];
  const rows = bodyOf<InboxAnswer>(mine.inbox, "1", `${person.letter}'s Inbox`);
  const what = `${person.letter}'s waiting count`;
  const count = bodyOf<CountAnswer>(mine.waitingCount, "1", what);
  const want = waitingOnYou(rows, person.login).length;
  if (count.count !== want) {
    fail(
      "1",
      what,
      `answered ${mine.waitingCount.text}, but waitingOnYou over ${person.letter}'s ${rows.length} Inbox rows gives ${want}`
    );
  }
  pass(
    "1",
    `${what} answers ${want}, waitingOnYou over ${person.letter}'s ${rows.length} Inbox rows`
  );

  for (const letter of projectLetters) {
    const what = `${person.letter}'s count of ${letter}`;
    const answer = mine.projectCount[letter];
    if (person === Q && letter === "X" && answer.status !== 200) continue;
    const count = bodyOf<CountAnswer>(answer, "1", what);
    const projectRows = bodyOf<InboxAnswer>(
      mine.projectInbox[letter],
      "1",
      `${person.letter}'s Inbox of ${letter}`
    );
    const want = waitingOnYou(projectRows, person.login).length;
    if (count.count !== want) {
      fail(
        "1",
        what,
        `answered ${answer.text}, but waitingOnYou over ${person.letter}'s ${projectRows.length} Inbox rows of ${letter} gives ${want}`
      );
    }
    pass(
      "1",
      `${what} answers ${want}, waitingOnYou over ${person.letter}'s ${projectRows.length} Inbox rows of ${letter}`
    );
  }

  const bySession = JSON.stringify(
    answeredBySession(
      bodyOf<SessionsAnswer>(mine.bySession, "1", `${person.letter}'s per-session read`)
    )
  );
  const rules = rulesBySession(rows, person.login);
  if (bySession !== JSON.stringify(rules)) {
    fail(
      "1",
      `${person.letter}'s per-session read`,
      `answered ${bySession}, but tallyBySession and sessionIssueKeys over ${person.letter}'s ${rows.length} Inbox rows give ${JSON.stringify(rules)}`
    );
  }
  pass(
    "1",
    `${person.letter}'s per-session read answers tallyBySession and sessionIssueKeys over ${person.letter}'s ${rows.length} Inbox rows, ${rules.length} sessions`
  );

  const unread = bodyOf<RepliesAnswer>(mine.unreadCount, "1", `${person.letter}'s unread count`);
  const replies = bodyOf<RepliesAnswer>(mine.replies, "1", `${person.letter}'s unread threads`);
  const listed = (replies.rows ?? []).length;
  if (unread.total !== replies.total || listed !== replies.total) {
    fail(
      "1",
      `${person.letter}'s unread count`,
      `the limit=1 read counts ${unread.total}, the whole read counts ${replies.total} and lists ${listed}`
    );
  }
  pass(
    "1",
    `${person.letter}'s unread count answers ${unread.total}, the total of ${person.letter}'s whole read of /api/v1/me/replies`
  );
}

// Step 2: the answered ask, the closed issue's ask and the dismissed threads count nowhere.
const leftOut = new Map([
  [asks.answered, "the answered ask"],
  [asks.closed, "the closed issue's ask"],
]);
const dismissedThreads = new Map([
  [threads.P.dismissed, "P's dismissed thread"],
  [threads.Q.dismissed, "Q's dismissed thread"],
]);
/** What waitingOnYou counts over each person's Inbox rows of each project the seed wrote: the one
 *  ask that waits on them there, where they see it. */
const seeded: Record<Person["letter"], Partial<Record<ProjectLetter, number>>> = {
  P: { X: 1, Y: 1 },
  Q: { Y: 1 },
};
for (const person of people) {
  const mine = reads[person.letter];
  const inboxes: [string, Read][] = [
    ["/api/v1/inbox", mine.inbox],
    ...projectLetters
      .filter((letter) => mine.projectInbox[letter].status === 200)
      .map((letter): [string, Read] => [
        `/api/v1/inbox?project=${letter}`,
        mine.projectInbox[letter],
      ]),
  ];
  for (const [name, answer] of inboxes) {
    const rows = bodyOf<InboxAnswer>(answer, "2", `${person.letter}'s ${name}`);
    const listed = rows.find((row) => leftOut.has(row.id));
    if (listed !== undefined) {
      fail("2", `${person.letter}'s ${name}`, `it lists ${leftOut.get(listed.id)} ${listed.id}`);
    }
  }
  pass(
    "2",
    `${person.letter}'s Inbox reads list neither the answered ask nor the closed issue's ask`
  );

  for (const letter of projectLetters) {
    const want = seeded[person.letter][letter];
    if (want === undefined) continue;
    const rows = bodyOf<InboxAnswer>(
      mine.projectInbox[letter],
      "2",
      `${person.letter}'s Inbox of ${letter}`
    );
    const got = waitingOnYou(rows, person.login).length;
    if (got !== want) {
      fail(
        "2",
        `waitingOnYou over ${person.letter}'s Inbox rows of ${letter}`,
        `gives ${got}, want the ${want} the seed gives`
      );
    }
  }
  pass(
    "2",
    `waitingOnYou over ${person.letter}'s Inbox rows of each project is the seed's own count, the asks that wait on ${person.letter} and nothing else`
  );

  const entries =
    bodyOf<SessionsAnswer>(mine.bySession, "2", `${person.letter}'s per-session read`).sessions ??
    [];
  const named = entries.find(
    (entry) =>
      entry.session_id === sessions.answered ||
      entry.session_id === sessions.closed ||
      (entry.issue_keys ?? []).includes(issues.closed)
  );
  if (named !== undefined) {
    fail(
      "2",
      `${person.letter}'s per-session read`,
      `it holds ${JSON.stringify(named)}, which only the answered ask or the closed issue's ask can give`
    );
  }
  pass(
    "2",
    `${person.letter}'s per-session read holds no entry of the answered ask's session or the closed issue's, and names the closed issue nowhere`
  );

  const rows =
    bodyOf<RepliesAnswer>(mine.replies, "2", `${person.letter}'s unread threads`).rows ?? [];
  const held = rows.map((row) => row.thread_id);
  const dismissed = held.find((thread) => dismissedThreads.has(thread));
  if (dismissed !== undefined) {
    fail(
      "2",
      `${person.letter}'s unread threads`,
      `they hold ${dismissedThreads.get(dismissed)} ${dismissed}`
    );
  }
  if (!held.includes(threads[person.letter].unread)) {
    fail(
      "2",
      `${person.letter}'s unread threads`,
      `UNKNOWN: they do not hold ${person.letter}'s unread thread ${threads[person.letter].unread}: ${JSON.stringify(held)}`
    );
  }
  pass(
    "2",
    `${person.letter}'s unread threads hold ${person.letter}'s unread thread and neither dismissed one`
  );
}

// Step 3: Q's read of X's count answers as Dispatch answers Q's read of X's issues.
{
  const count = reads.Q.projectCount.X;
  /** The refusal's code, `{code, error}` at both versions (writeVersionedError). */
  const codeOf = (answer: Read) => {
    try {
      return stringField(JSON.parse(answer.text), "code");
    } catch {
      return undefined;
    }
  };
  const [countCode, issuesCode] = [codeOf(count), codeOf(qIssuesOfX)];
  if (count.status !== qIssuesOfX.status) {
    fail(
      "3",
      "Q's count of X",
      `answered ${count.status} ${count.text}, but Q's read of X's issues answered ${qIssuesOfX.status} ${qIssuesOfX.text}`
    );
  }
  if (count.status !== 200 && countCode !== issuesCode) {
    fail(
      "3",
      "Q's count of X",
      `refused ${count.text}, but Q's read of X's issues refused ${qIssuesOfX.text}`
    );
  }
  pass(
    "3",
    count.status === 200
      ? "Q's count of X answers 200, as Q's read of X's issues does, and step 1 held it to waitingOnYou over Q's Inbox rows of X"
      : `Q's count of X answers ${count.status} ${countCode}, as Q's read of X's issues does`
  );
}
process.exit(0);
