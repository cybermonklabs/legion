import { afterEach, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import type { Actor, CommentWithTrees } from "@legion/contracts";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { Server } from "bun";

const probe = join(import.meta.dir, "dispatch-thread-pages.ts");
const scratch = temporaryDirectories("dispatch-thread-pages");
const servers: Server<undefined>[] = [];

afterEach(() => {
  for (const server of servers.splice(0)) server.stop(true);
});

const ISSUE = "ACME-7";
const NO_ISSUE = "ACME-404";
const TOKEN = "probe-token";
const PAGE_SIZE = 2;

const ada: Actor = { id: "ada", kind: "user" };
const agent: Actor = { id: "s-alpha", kind: "session" };
const replier: Actor = { id: "s-beta", kind: "session" };

function uuid(n: number): string {
  return `c0000000-0000-4000-8000-${String(n).padStart(12, "0")}`;
}

function at(second: number): string {
  return `2026-11-20T10:00:${String(second).padStart(2, "0")}.000000Z`;
}

function comment(
  fields: Pick<CommentWithTrees, "author" | "created_at" | "id"> & Partial<CommentWithTrees>
): CommentWithTrees {
  return {
    anchor: null,
    answers: null,
    artifact_id: null,
    ask_id: null,
    body: `comment ${fields.id}`,
    broadcast_id: null,
    deleted_at: null,
    deleted_by: null,
    deliveries: [],
    direct_session_id: null,
    edited_at: null,
    issue_key: ISSUE,
    mentions: [],
    reply_block: null,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
    ...fields,
  };
}

const personWrote = uuid(1);
const agentsAlone = uuid(2);
const namedByTarget = uuid(3);
const checkedIn = uuid(4);
const nameDeleted = uuid(5);
const personLink = uuid(6);

const comments = [
  comment({ author: ada, created_at: at(1), id: personWrote }),
  comment({ author: agent, created_at: at(2), id: agentsAlone }),
  comment({ author: agent, created_at: at(3), id: namedByTarget }),
  comment({ author: agent, created_at: at(4), id: checkedIn }),
  comment({ author: agent, created_at: at(5), id: nameDeleted }),
  comment({ author: agent, created_at: at(6), id: personLink }),
  comment({
    author: replier,
    body: "[@Bob](dispatch://person/bob), the replay is done.",
    created_at: at(7),
    id: uuid(16),
    reply_to: personLink,
  }),
  comment({
    author: replier,
    body: "",
    created_at: at(8),
    deleted_at: at(9),
    deleted_by: replier,
    id: uuid(15),
    reply_to: nameDeleted,
  }),
];

const activity: Record<string, string> = {
  [personWrote]: at(1),
  [agentsAlone]: at(2),
  [namedByTarget]: at(3),
  [checkedIn]: at(4),
  [personLink]: at(7),
  [nameDeleted]: at(8),
};

interface Placement {
  readonly in: string[];
  readonly none: string[];
}

const personIn = [nameDeleted, personLink, checkedIn, namedByTarget, personWrote];

function page(ids: string[], before: string | null) {
  const start = before === null ? 0 : ids.indexOf(before.split(",")[1] ?? "") + 1;
  const threads = ids.slice(start, start + PAGE_SIZE);
  const remaining = ids.length - start - threads.length;
  const last = threads.at(-1);
  return {
    before: remaining > 0 && last !== undefined ? `${activity[last]},${last}` : null,
    remaining,
    threads: threads.map((id) => ({
      comment: comments.find((each) => each.id === id),
      last_activity_at: activity[id],
      replies: comments.filter((each) => each.reply_to === id),
    })),
  };
}

function standIn(placement: Placement): URL {
  const server = Bun.serve({
    fetch(request) {
      if (request.headers.get("authorization") !== `Bearer ${TOKEN}`) {
        return Response.json({ code: "NO_IDENTITY", error: "no identity" }, { status: 401 });
      }
      const url = new URL(request.url);
      const [, issue, list] = /^\/api\/v1\/issues\/([^/]+)\/(\w+)$/.exec(url.pathname) ?? [];
      if (issue !== ISSUE || !["comments", "asks"].includes(list ?? "")) {
        return Response.json({ code: "NOT_FOUND", error: "not found" }, { status: 404 });
      }
      if (url.searchParams.get("order") === null) {
        return Response.json(list === "comments" ? comments : []);
      }
      if (list !== "comments") return Response.json({ before: null, remaining: 0, threads: [] });
      const ids = url.searchParams.get("person") === "in" ? placement.in : placement.none;
      return Response.json(page(ids, url.searchParams.get("before")));
    },
    hostname: loopbackHost(),
    port: 0,
  });
  servers.push(server);
  return server.url;
}

async function run(placement: Placement): Promise<{ code: number; lines: unknown[] }> {
  const token = join(scratch(), "token");
  writeFileSync(token, `${TOKEN}\n`);
  const child = Bun.spawn(
    [
      process.execPath,
      probe,
      ...["--url", standIn(placement).href, "--bearer-file", token, "--issue", ISSUE],
      ...["--walk", ISSUE, "--weigh", NO_ISSUE, "--time-comments", ISSUE],
      ...["--time-asks", ISSUE],
    ],
    { stderr: "inherit", stdout: "pipe" }
  );
  const [code, stdout] = await Promise.all([child.exited, new Response(child.stdout).text()]);
  return {
    code,
    lines: stdout
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => JSON.parse(line)),
  };
}

test("the walk takes a thread that the lists tie to no person on the page of person=in, and counts it", async () => {
  const { code, lines } = await run({ in: personIn, none: [agentsAlone] });
  expect(lines.slice(0, 2)).toEqual([
    {
      either_way: 1,
      issue: ISSUE,
      page: "comments?order=activity&person=in",
      pages: 3,
      step: "walk",
      threads: 5,
      tries: 1,
      unseen_person: 3,
    },
    {
      either_way: 1,
      issue: ISSUE,
      page: "comments?order=activity&person=none",
      pages: 1,
      step: "walk",
      threads: 1,
      tries: 1,
    },
  ]);
  expect(lines.at(-1)).toEqual({
    ok: false,
    read: `GET /api/v1/issues/${NO_ISSUE}/comments`,
    step: "weigh",
    why: "answered 404 NOT_FOUND: not found, not 200",
  });
  expect(code).toBe(1);
});

for (const { name, placement, why } of [
  {
    name: "a thread that the lists tie to a person on the page of person=none",
    placement: {
      in: personIn.filter((id) => id !== personWrote),
      none: [agentsAlone, personWrote],
    },
    why: `it leaves out ${personWrote}`,
  },
  {
    name: "a thread on both pages",
    placement: { in: personIn, none: [namedByTarget, agentsAlone] },
    why: `thread ${namedByTarget} is on both of the pages`,
  },
  {
    name: "a thread on neither page",
    placement: { in: personIn.filter((id) => id !== namedByTarget), none: [agentsAlone] },
    why: `thread ${namedByTarget} is on neither of the pages`,
  },
]) {
  test(`the walk fails on ${name}`, async () => {
    const { code, lines } = await run(placement);
    expect(lines.at(-1)).toMatchObject({
      ok: false,
      step: "walk",
      why: expect.stringContaining(why),
    });
    expect(code).toBe(1);
  });
}
