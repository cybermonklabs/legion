import {
  afterEach,
  beforeAll,
  beforeEach,
  describe,
  expect,
  setDefaultTimeout,
  spyOn,
  test,
} from "bun:test";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import type * as ownerWalkSeedModule from "./owner-walk-seed";
import { WORLD_PROJECT } from "./run-names";
import type * as seedModule from "./seed";
import type * as handoffSeedsModule from "./seed-handoffs";
import { WORLD_REPO, WORLD_SPEC, WORLD_TITLE, worldPlan, worldVerification } from "./world-issue";

// The rows run the rig's programs as real processes, which a loaded pod slows past bun's 5 s
// default, so each gets a minute, as rig.test.ts's do.
setDefaultTimeout(60_000);

// e2e/api.ts, which seed.ts and owner-walk-seed.ts call, reads its port when it loads: set it as
// rig.sh's seed_ts does, then load both. PLAYWRIGHT_BASE_URL would point api.ts somewhere else.
// Both go back to what the caller held once this file ends: a plain `bun test` runs every file in
// one process. The names are written, and the modules loaded, in the `beforeAll` below: a
// `bun test -t <pattern>` that selects no row of this file runs neither that hook nor the
// `afterEach` and `afterAll` the capture registered, so a write at module scope would stay written
// for every later file.
restoreEnvironment(["DISPATCH_E2E_PORT", "PLAYWRIGHT_BASE_URL"]);
let seed: typeof seedModule;
let handoffSeeds: typeof handoffSeedsModule;
let ownerWalkSeed: typeof ownerWalkSeedModule;

const origin = "http://127.0.0.1:18777";
const work = temporaryDirectory("skill-scenarios-seed");

beforeAll(async () => {
  process.env.DISPATCH_E2E_PORT = "18777";
  delete process.env.PLAYWRIGHT_BASE_URL;
  // The one hook of this file that does real work: it loads seed.ts, seed-handoffs.ts,
  // owner-walk-seed.ts and what they import (dispatch's e2e/api.ts and its harness modules,
  // @legion/contracts, zod). Each load is waited for through the shared wait, so a load that
  // outlasts the row's deadline fails here, naming it, rather than as Bun's unnamed "a
  // beforeEach/afterEach hook timed out".
  seed = await settled("seed.ts and the modules it imports to load", import("./seed"));
  handoffSeeds = await settled(
    "seed-handoffs.ts and the modules it imports to load",
    import("./seed-handoffs")
  );
  ownerWalkSeed = await settled(
    "owner-walk-seed.ts and the modules it imports to load",
    import("./owner-walk-seed")
  );
});
/** The key the stub gives the first issue a seed files in the world's project (run-names.ts's
 * WORLD_PROJECT), which every row below reads its issue by. */
const KEY = `${WORLD_PROJECT}-2`;
let dirs = 0;
function freshDir(name: string): string {
  const dir = path.join(work, `${name}-${++dirs}`);
  mkdirSync(dir, { recursive: true });
  return dir;
}
/** The ask blocks of a spec as Dispatch's settlement indexes them: each `:::ask{#<id> …}` block's
 * id, its question (the lines before its option list) and its options (`- Label: description`). */
function askBlocks(spec: string) {
  return [...spec.matchAll(/^:::ask\{#([^\s}]+)[^}]*\}\n([\s\S]*?)\n:::$/gm)].map(
    ([, id, body]) => {
      const lines = (body ?? "").split("\n");
      const options = lines
        .filter((line) => line.startsWith("- "))
        .map((line) => {
          const [label = "", ...rest] = line.slice(2).split(": ");
          const description = rest.join(": ");
          return description === "" ? { label } : { label, description };
        });
      const question = lines
        .filter((line) => !line.startsWith("- "))
        .join("\n")
        .trim();
      return { block_id: id ?? "", question, options };
    }
  );
}

type Actor =
  | { kind: "user"; id: string }
  | { kind: "session"; id: string; origin?: { session_title?: string } };
interface FakeAsk {
  id: string;
  issue_key: string;
  author: Actor;
  kind: "question" | "approval";
  question: string;
  options: { label: string; description?: string }[];
  multiple: boolean;
  state: "open" | "answered" | "resolved";
  answer: { user: string; selected: string[]; text: string | null; at: string } | null;
  edited_at: string | null;
  created_at: string;
  approval?: { artifact_id: string; name: string; version: number; requested_version: number };
  block_id?: string | null;
}
interface FakeArtifact {
  id: string;
  issue_key: string;
  name: string;
  slug: string;
  kind: "doc" | "image" | "file";
  primary: boolean;
  markdown: string;
  versions: { number: number; created_at: string; authors: Actor[]; markdown: string }[];
  /** The ids of the document's ask blocks, which `GET …/blocks` lists. */
  askBlocks?: string[];
}
interface Call {
  method: string;
  path: string;
  /** `alice` (or another login) for a cookie call, `agent` for a bearer call. */
  who: string;
  body: Record<string, unknown> | undefined;
}

/** The scratch Dispatch seed.ts talks to, held in memory: just the routes seed.ts calls. */
class FakeDispatch {
  calls: Call[] = [];
  issues = new Map<
    string,
    { key: string; title: string; spec_artifact: string; parent: string | null; status: string }
  >();
  asks: FakeAsk[] = [];
  messages: { message: Record<string, unknown>; replies: Record<string, unknown>[] }[] = [];
  comments: Record<string, unknown>[] = [];
  artifacts: FakeArtifact[] = [];
  handoffs: {
    id: string;
    issue_key: string;
    phase: string;
    version: number;
    author: Actor;
    created_at: string;
    body: string;
  }[] = [];
  results: Record<string, unknown>[] = [];
  /** The checks `GET /api/v1/issues/{key}/results` answers, each with the results recorded
   * against it, as Dispatch's IssueCheckResults holds them (contracts' CheckBlock). */
  checks: Record<string, unknown>[] = [];
  /** Each issue write's body, as `PATCH /api/v1/issues/{key}` took it, with its caller. */
  issueWrites: { issue: string; who: string; body: Record<string, unknown> }[] = [];
  /** Each project's default repository, as `PUT /api/v1/projects/{key}/default-repository` took
   * it (Dispatch's since #4457, which serves no repository mapping write). */
  defaultRepositories: { project: string; who: string; body: Record<string, unknown> }[] = [];
  /** Each plan review, as `POST /api/v1/artifacts/{id}/plan-reviews` took it. */
  planReviews: { artifact: string; body: Record<string, unknown> }[] = [];
  /** Each person's review of a document, as `POST /api/v1/artifacts/{id}/reviews` took it. */
  reviews: { artifact: string; who: string; body: Record<string, unknown> }[] = [];
  projects: Record<string, unknown>[] = [];
  /** The role holders of each issue, the whole set the last `PUT …/role-holders` published. */
  roleHolders = new Map<string, { role: string; session: string }[]>();
  /** A seeded spec's ask blocks no settlement has indexed yet, by issue. Dispatch settles a
   * seeded document a moment after the issue is created; here the issue's second read of its asks
   * is the first to find them. */
  unsettled = new Map<string, ReturnType<typeof askBlocks>>();
  asksReads = new Map<string, number>();
  #ids = 0;
  id(prefix: string): string {
    return `${prefix}-${++this.#ids}`;
  }
  issue(key: string, title = "A title", parent: string | null = null): string {
    const spec = this.id("art");
    this.issues.set(key, { key, title, spec_artifact: spec, parent, status: "triage" });
    this.artifacts.push({
      id: spec,
      issue_key: key,
      name: "spec.md",
      slug: "spec",
      kind: "doc",
      primary: true,
      markdown: "",
      versions: [],
    });
    return spec;
  }

  readonly fetch = async (input: string | URL | Request, init?: RequestInit) => {
    const url = new URL(input instanceof Request ? input.url : String(input));
    expect(url.origin).toBe(origin);
    const method = init?.method ?? "GET";
    if (url.pathname === "/auth/_dev/signin") {
      const login = url.searchParams.get("login") ?? "";
      return new Response(null, {
        status: 302,
        headers: { "Set-Cookie": `dsession=${login}; Path=/; HttpOnly` },
      });
    }
    const headers = (init?.headers ?? {}) as Record<string, string>;
    const who =
      headers.Authorization === "Bearer e2e-token"
        ? "agent"
        : (/dsession=([^;]+)/.exec(headers.Cookie ?? "")?.[1] ?? "nobody");
    const body = init?.body === undefined ? undefined : JSON.parse(String(init.body));
    this.calls.push({ method, path: url.pathname, who, body });
    const route = `${method} ${url.pathname}`;
    const json = (value: unknown, status = 200) => Response.json(value, { status });
    const actor = (): Actor =>
      who === "agent" ? (body?.actor as Actor) : { kind: "user", id: `${who}@example.invalid` };
    const strip = <T extends { markdown: string }>({ markdown: _markdown, ...rest }: T) => rest;
    // Each route: its method and path pattern, and what it answers for the path's captures.
    const routes: [RegExp, (id: string, second: string) => Response][] = [
      [
        /^POST \/api\/v1\/issues$/,
        () => {
          const key = `${String(body?.project)}-${this.issues.size + 2}`;
          const spec = this.issue(key, body?.title, body?.parent ?? null);
          const artifact = this.artifacts.find((a) => a.id === spec);
          if (artifact !== undefined && typeof body?.spec === "string") {
            artifact.markdown = body.spec;
            // A spec given at the create is its version 1, which approval-requests reads.
            artifact.versions = [
              {
                number: 1,
                created_at: new Date().toISOString(),
                authors: [actor()],
                markdown: body.spec,
              },
            ];
            const blocks = askBlocks(body.spec);
            artifact.askBlocks = blocks.map((block) => block.block_id);
            if (blocks.length > 0) this.unsettled.set(key, blocks);
          }
          return json({ key, primary_artifact_id: spec }, 201);
        },
      ],
      [
        /^PATCH \/api\/v1\/issues\/([^/]+)$/,
        // Every write is kept with its caller (`issueWrites`), and a known issue takes its status.
        (key) => {
          this.issueWrites.push({ issue: key, who, body: body ?? {} });
          const issue = this.issues.get(key);
          if (issue === undefined) return json({ code: "ISSUE_NOT_FOUND" }, 404);
          if (typeof body?.status === "string") issue.status = body.status;
          return json(issue);
        },
      ],
      [
        /^POST \/api\/v1\/artifacts\/([^/]+)\/approval-requests$/,
        (id) => {
          const artifact = this.artifacts.find((a) => a.id === id);
          if (artifact === undefined) return json({ code: "ARTIFACT_NOT_FOUND" }, 404);
          const version = artifact.versions.length;
          if (version === 0) return json({ code: "NO_VERSION" }, 409);
          const ask: FakeAsk = {
            id: this.id("ask"),
            issue_key: artifact.issue_key,
            author: actor(),
            kind: "approval",
            question: `Approve ${artifact.name} version ${version}?`,
            options: [{ label: "Approve" }, { label: "Request changes" }],
            multiple: false,
            state: "open",
            answer: null,
            edited_at: null,
            created_at: new Date().toISOString(),
            approval: {
              artifact_id: id,
              name: artifact.name,
              version,
              requested_version: version,
            },
          };
          this.asks.push(ask);
          return json({ artifact_id: id, version, ask }, 201);
        },
      ],
      [
        /^POST \/api\/v1\/issues\/([^/]+)\/messages$/,
        (issue) => {
          const message = {
            id: this.id("msg"),
            issue_key: issue,
            author: actor(),
            body: body?.body,
            created_at: new Date().toISOString(),
          };
          this.messages.push({ message, replies: [] });
          return json(message, 201);
        },
      ],
      [
        /^POST \/api\/v1\/issues\/([^/]+)\/asks$/,
        (issue) => {
          const ask: FakeAsk = {
            id: this.id("ask"),
            issue_key: issue,
            author: actor(),
            kind: "question",
            question: body?.question,
            options: body?.options ?? [],
            multiple: body?.multiple ?? false,
            state: "open",
            answer: null,
            edited_at: null,
            created_at: new Date().toISOString(),
          };
          this.asks.push(ask);
          return json(ask, 201);
        },
      ],
      [
        /^POST \/api\/v1\/asks\/([^/]+)\/answer$/,
        (id) => {
          const ask = this.asks.find((a) => a.id === id);
          if (ask === undefined) return json({ error: "not found" }, 404);
          if (body?.expected_edited_at !== ask.edited_at) return json({ code: "ASK_EDITED" }, 409);
          ask.state = "answered";
          ask.answer = {
            user: `${who}@example.invalid`,
            selected: body?.selected,
            text: body?.text ?? null,
            at: new Date().toISOString(),
          };
          return json(ask);
        },
      ],
      [
        /^GET \/api\/v1\/issues\/([^/]+)\/asks$/,
        (issue) => {
          const reads = (this.asksReads.get(issue) ?? 0) + 1;
          this.asksReads.set(issue, reads);
          const pending = this.unsettled.get(issue);
          if (pending !== undefined && reads >= 2) {
            this.unsettled.delete(issue);
            for (const block of pending)
              this.asks.push({
                id: this.id("ask"),
                issue_key: issue,
                author: { kind: "user", id: "alice@example.invalid" },
                kind: "question",
                question: block.question,
                options: block.options,
                multiple: false,
                state: "open",
                answer: null,
                edited_at: null,
                created_at: new Date().toISOString(),
                block_id: block.block_id,
              });
          }
          return json(this.asks.filter((a) => a.issue_key === issue));
        },
      ],
      [
        /^GET \/api\/v1\/asks\/([^/]+)$/,
        (id) => json({ ask: this.asks.find((a) => a.id === id), replies: [] }),
      ],
      [
        /^GET \/api\/v1\/artifacts\/([^/]+)\/blocks$/,
        (id) => {
          const artifact = this.artifacts.find((a) => a.id === id);
          return json([
            { id: "p-1", type: "paragraph" },
            ...(artifact?.askBlocks ?? []).map((block) => ({ id: block, type: "ask" })),
          ]);
        },
      ],
      [
        /^GET \/api\/v1\/issues\/([^/]+)\/messages$/,
        (issue) => json(this.messages.filter((m) => m.message.issue_key === issue)),
      ],
      [
        /^GET \/api\/v1\/issues\/([^/]+)\/comments$/,
        (issue) => json(this.comments.filter((c) => c.issue_key === issue)),
      ],
      [
        /^GET \/api\/v1\/issues\/([^/]+)$/,
        (issue) => {
          const held = this.issues.get(issue);
          return json({
            key: issue,
            title: held?.title ?? "A title",
            status: held?.status ?? "triage",
            parent: held?.parent ?? null,
            artifacts: this.artifacts.filter((a) => a.issue_key === issue).map(strip),
          });
        },
      ],
      [
        /^GET \/api\/v1\/artifacts\/([^/]+)\/text$/,
        (id) => {
          const artifact = this.artifacts.find((a) => a.id === id);
          return json({ markdown: artifact?.markdown, version: artifact?.versions.length ?? null });
        },
      ],
      [
        /^GET \/api\/v1\/artifacts\/([^/]+)\/versions\/(\d+)$/,
        (id, number) => {
          const artifact = this.artifacts.find((a) => a.id === id);
          return json(artifact?.versions.find((v) => v.number === Number(number)));
        },
      ],
      [
        /^GET \/api\/v1\/artifacts\/([^/]+)$/,
        (id) => {
          const artifact = this.artifacts.find((a) => a.id === id);
          return json({ ...artifact, versions: artifact?.versions.map(strip) });
        },
      ],
      [
        /^POST \/api\/v1\/issues\/([^/]+)\/handoffs\/([^/]+)$/,
        (issue, phase) => {
          const record = {
            id: this.id("handoff"),
            issue_key: issue,
            phase,
            version:
              this.handoffs.filter((h) => h.issue_key === issue && h.phase === phase).length + 1,
            author: actor(),
            created_at: new Date().toISOString(),
            body: body?.body,
          };
          this.handoffs.push(record);
          const { body: _body, ...summary } = record;
          return json(summary, 201);
        },
      ],
      [
        /^GET \/api\/v1\/issues\/([^/]+)\/handoffs$/,
        (issue) =>
          json(
            this.handoffs
              .filter((h) => h.issue_key === issue)
              .reverse()
              .map(({ body: _body, ...summary }) => summary)
          ),
      ],
      [
        /^GET \/api\/v1\/handoffs\/([^/]+)$/,
        (id) => {
          const record = this.handoffs.find((h) => h.id === id);
          return record === undefined ? json({ code: "HANDOFF_NOT_FOUND" }, 404) : json(record);
        },
      ],
      [
        /^GET \/api\/v1\/issues\/([^/]+)\/results$/,
        (issue) =>
          json({ issue, verification_artifact_id: "art-verification", checks: this.checks }),
      ],
      [
        /^POST \/api\/v1\/issues\/([^/]+)\/artifacts$/,
        (issue) => {
          const name = String(body?.name ?? "");
          const artifact: FakeArtifact = {
            id: this.id("art"),
            issue_key: issue,
            name,
            slug: name.replace(/\.[^.]+$/, "").replace(/[^a-z0-9]+/gi, "-"),
            kind: "doc",
            primary: false,
            markdown: String(body?.content ?? ""),
            versions: [],
          };
          this.artifacts.push(artifact);
          return json({ artifact: strip(artifact), version: { number: 1 } }, 201);
        },
      ],
      [
        /^PUT \/api\/v1\/issues\/([^/]+)\/role-holders$/,
        (issue) => {
          const holders = (body?.holders ?? []) as { role: string; session: string }[];
          this.roleHolders.set(issue, holders);
          return json({ issue, holders });
        },
      ],
      [
        /^POST \/api\/v1\/issues\/([^/]+)\/results$/,
        (issue) => {
          // The role Dispatch stores: the one the recording session holds on the issue, as its
          // role holders were last published, and "" for a session that holds none and for a
          // person, whatever role the body names.
          const recorder = actor();
          const held =
            recorder.kind === "session"
              ? this.roleHolders.get(issue)?.find((holder) => holder.session === recorder.id)
              : undefined;
          const result = {
            id: this.id("result"),
            issue_key: issue,
            check: body?.check,
            role: held?.role ?? "",
            verdict: body?.verdict,
            commit_sha: body?.commit,
            actor: recorder,
            created_at: new Date().toISOString(),
          };
          this.results.push(result);
          return json(
            { result, line: `- Check ${body?.check} (before_merge): ${body?.verdict}` },
            201
          );
        },
      ],
      [
        /^PUT \/api\/v1\/projects\/([^/]+)\/default-repository$/,
        (project) => {
          this.defaultRepositories.push({ project, who, body: body ?? {} });
          return json({ project, repo: body?.repo ?? null });
        },
      ],
      [
        /^POST \/api\/v1\/artifacts\/([^/]+)\/plan-reviews$/,
        (artifact) => {
          this.planReviews.push({ artifact, body: body ?? {} });
          return json({ artifact_id: artifact, state: "approved", version: body?.version }, 201);
        },
      ],
      [
        /^POST \/api\/v1\/artifacts\/([^/]+)\/reviews$/,
        (artifact) => {
          this.reviews.push({ artifact, who, body: body ?? {} });
          return json({ artifact_id: artifact, state: body?.state, version: 1 }, 201);
        },
      ],
      [
        /^POST \/api\/v1\/projects$/,
        () => {
          this.projects.push({ ...body, who });
          return json(body, 201);
        },
      ],
    ];
    for (const [pattern, answer] of routes) {
      const match = pattern.exec(route);
      if (match !== null) return answer(match[1] ?? "", match[2] ?? "");
    }
    return json({ error: `the fake serves no ${route}` }, 500);
  };
}

let dispatch: FakeDispatch;
let fetchSpy: ReturnType<typeof spyOn<typeof globalThis, "fetch">>;
let logSpy: ReturnType<typeof spyOn<typeof console, "log">>;
beforeEach(() => {
  dispatch = new FakeDispatch();
  fetchSpy = spyOn(globalThis, "fetch").mockImplementation(dispatch.fetch as typeof fetch);
  logSpy = spyOn(console, "log").mockImplementation(() => {});
});
afterEach(() => {
  fetchSpy.mockRestore();
  logSpy.mockRestore();
});

const runSession = { kind: "session", id: "ses-run", origin: { session_title: "Run" } } as const;
/** A run directory whose transcript header names the run's session, `ses-run`. */
function runDir(): string {
  const dir = freshDir("run");
  mkdirSync(path.join(dir, "sessions"));
  writeFileSync(
    path.join(dir, "sessions", "2026-10-24_ses-run.jsonl"),
    `${JSON.stringify({ type: "session", id: "ses-run", cwd: "/run/cwd" })}\n`
  );
  return dir;
}
/** A fixture file for issue KEY, with `seeded` written beside it as seeded.json. */
function fixture(dir: string, spec: string, seeded: string[] = []): string {
  const file = path.join(dir, "fixture.json");
  writeFileSync(file, `${JSON.stringify({ issue: KEY, spec_artifact: spec })}\n`);
  writeFileSync(path.join(dir, "seeded.json"), `${JSON.stringify(seeded)}\n`);
  return file;
}
function ask(fields: Partial<FakeAsk> & Pick<FakeAsk, "id">): FakeAsk {
  return {
    issue_key: KEY,
    author: runSession,
    kind: "question",
    question: `Question of ${fields.id}?`,
    options: [{ label: "Yes", description: "Do it." }, { label: "No" }],
    multiple: false,
    state: "open",
    answer: null,
    edited_at: null,
    created_at: "2026-10-24T10:00:00Z",
    ...fields,
  };
}

/** A source directory as fetch-spec-sources.ts writes it: two messages, an anchored comment and an
 * unanchored comment whose body starts with a block quote, all by people, and three asks of which
 * only the answered question is input. */
function source(oldSpec?: string): string {
  const dir = freshDir("source");
  writeFileSync(path.join(dir, "title.txt"), "Make the widget faster\n");
  writeFileSync(
    path.join(dir, "messages.md"),
    [
      "<!-- message 2026-10-16T17:53:32.037069Z -->",
      "Please make the widget faster.",
      "",
      "<!-- comment 2026-10-17T09:00:00Z anchored -->",
      "> The widget waits 5 s.",
      "",
      "Why 5 s?",
      "",
      "<!-- message 2026-10-18T12:00:00Z -->",
      "One second is enough.",
      "",
      "<!-- comment 2026-10-18T13:00:00Z -->",
      "> The ticket says 5 s.",
      "",
      "It is wrong.",
      "",
    ].join("\n")
  );
  writeFileSync(
    path.join(dir, "asks.json"),
    JSON.stringify([
      {
        id: "src-ask-1",
        kind: "question",
        question: "Cache the widget or shorten its wait?",
        options: [{ label: "Cache", description: "Keep the last result." }, { label: "Shorten" }],
        multiple: false,
        state: "answered",
        created_at: "2026-10-16T18:00:00Z",
        answer: {
          selected: ["Shorten"],
          text: "The wait is the cost.",
          user: "person@example.invalid",
          at: "2026-10-17T10:00:00Z",
        },
      },
      {
        id: "src-ask-2",
        kind: "question",
        question: "An ask nobody answered?",
        options: [],
        multiple: false,
        state: "open",
        created_at: "2026-10-16T19:00:00Z",
        answer: null,
      },
      {
        id: "src-ask-3",
        kind: "approval",
        question: "Approve spec.md version 3?",
        options: [{ label: "Approve" }, { label: "Request changes" }],
        multiple: false,
        state: "answered",
        created_at: "2026-10-16T20:00:00Z",
        answer: {
          selected: ["Approve"],
          text: null,
          user: "p@example.invalid",
          at: "2026-10-16T21:00:00Z",
        },
      },
    ])
  );
  if (oldSpec !== undefined) writeFileSync(path.join(dir, "old-spec.md"), oldSpec);
  return dir;
}
const writes = () =>
  dispatch.calls
    .filter((call) => call.method === "POST")
    .map((call) => `${call.who} ${call.path.replace(/[^/]+-\d+/g, "<id>")}`);

describe("spec-writing", () => {
  // Catches: a seeding that posts the source out of time order, posts a person's words as the
  // agent, opens a seeded ask as the run's session, or seeds the open and the approval asks.
  test("posts the source's input in time order, the messages and answers as alice", async () => {
    const dir = freshDir("seed");
    const file = path.join(dir, "fixture.json");
    await seed.specWriting(file, source());
    expect(writes()).toEqual([
      "alice /api/v1/issues",
      "alice /api/v1/issues/<id>/messages",
      "agent /api/v1/issues/<id>/asks",
      "alice /api/v1/issues/<id>/messages",
      "alice /api/v1/asks/<id>/answer",
      "alice /api/v1/issues/<id>/messages",
      "alice /api/v1/issues/<id>/messages",
    ]);
    const posts = dispatch.calls.filter((call) => call.method === "POST");
    expect(posts[0]?.body).toEqual({
      project: WORLD_PROJECT,
      force: true,
      title: "Make the widget faster",
    });
    expect(posts.map((call) => call.body?.body).filter((body) => body !== undefined)).toEqual([
      "Please make the widget faster.",
      "> The widget waits 5 s.\n\nWhy 5 s?",
      "One second is enough.",
      "> The ticket says 5 s.\n\nIt is wrong.",
    ]);
    expect(posts[2]?.body).toEqual({
      question: "Cache the widget or shorten its wait?",
      options: [{ label: "Cache", description: "Keep the last result." }, { label: "Shorten" }],
      multiple: false,
      actor: { kind: "session", id: seed.SEED_ASKER.id },
    });
    expect(seed.SEED_ASKER.id).not.toBe(runSession.id);
    expect(posts[4]?.body).toEqual({
      selected: ["Shorten"],
      text: "The wait is the cost.",
      expected_edited_at: null,
    });
  });

  // Catches: a seeding that leaves seeded.json out, or writes it somewhere a run's readers miss.
  test("writes the fixture and, beside it, seeded.json with each seeded ask's id", async () => {
    const dir = freshDir("seed");
    const file = path.join(dir, "fixture.json");
    await seed.specWriting(file, source());
    const issue = [...dispatch.issues.values()][0];
    expect(JSON.parse(readFileSync(file, "utf8"))).toEqual({
      issue: issue?.key,
      spec_artifact: issue?.spec_artifact,
    });
    expect(JSON.parse(readFileSync(path.join(dir, "seeded.json"), "utf8"))).toEqual(
      dispatch.asks.map((a) => a.id)
    );
    expect(dispatch.asks).toHaveLength(1);
  });

  // Catches: a seeding that cuts a source question of its own. Dispatch owns the bound on a
  // question, so the question is posted as the source holds it and the server answers.
  test("posts a long source question whole", async () => {
    const src = source();
    const asks = JSON.parse(readFileSync(path.join(src, "asks.json"), "utf8"));
    const long = `${"Which way? ".repeat(400)}Recommendation: the second way, since it costs less.`;
    asks[0].question = long;
    writeFileSync(path.join(src, "asks.json"), JSON.stringify(asks));

    await seed.specWriting(path.join(freshDir("seed"), "fixture.json"), src);

    const posted = dispatch.calls.find((call) => call.path.endsWith("/asks"))?.body?.question;
    expect(posted).toBe(long);
  });

  // Catches: a seeding that orders the input by a millisecond time, which ties every time of one
  // millisecond and so posts a later message before an earlier ask.
  test("orders the input at full precision, microseconds and nanoseconds, ties in source order", async () => {
    for (const [ask, message, answer] of [
      ["000001", "000002", "000003"],
      ["000000001", "000000002", "000000003"],
    ]) {
      const src = freshDir("source");
      writeFileSync(path.join(src, "title.txt"), "Greet\n");
      writeFileSync(
        path.join(src, "messages.md"),
        [
          `<!-- message 2026-10-24T10:00:00.${message}Z -->`,
          "Changed my mind after the ask.",
          "",
          // At one time as the answer: the answer's ask opened first, then the message comes in
          // source order, before the answer.
          `<!-- message 2026-10-24T10:00:00.${answer}Z -->`,
          "Same time as the answer.",
          "",
        ].join("\n")
      );
      writeFileSync(
        path.join(src, "asks.json"),
        JSON.stringify([
          {
            id: "src-ask",
            kind: "question",
            question: "First question?",
            options: [{ label: "Yes" }],
            multiple: false,
            state: "answered",
            created_at: `2026-10-24T10:00:00.${ask}Z`,
            answer: {
              selected: ["Yes"],
              text: "After the message.",
              user: "p@example.invalid",
              at: `2026-10-24T10:00:00.${answer}Z`,
            },
          },
        ])
      );
      dispatch.calls.length = 0;
      await seed.specWriting(path.join(freshDir("seed"), "fixture.json"), src);
      expect(writes(), ask).toEqual([
        "alice /api/v1/issues",
        "agent /api/v1/issues/<id>/asks",
        "alice /api/v1/issues/<id>/messages",
        "alice /api/v1/issues/<id>/messages",
        "alice /api/v1/asks/<id>/answer",
      ]);
    }
  });

  // Catches: a source time read loosely: Date.parse takes a time with no seconds, which RFC 3339
  // does not allow and which Dispatch never writes.
  test("refuses a source time that is no RFC 3339 time, naming the file", async () => {
    const src = freshDir("source");
    writeFileSync(path.join(src, "title.txt"), "Greet\n");
    writeFileSync(path.join(src, "messages.md"), "<!-- message 2026-10-24T10:00Z -->\nHello.\n");
    writeFileSync(path.join(src, "asks.json"), "[]");
    await expect(
      seed.specWriting(path.join(freshDir("seed"), "fixture.json"), src)
    ).rejects.toThrow(
      `${path.join(src, "messages.md")}: "2026-10-24T10:00Z" is not an RFC 3339 time`
    );
  });
});

describe("spec-rewrite", () => {
  // Catches: a rewrite that starts from an empty spec instead of the source's old one.
  test("creates the issue with the source's old-spec.md as its spec", async () => {
    const dir = freshDir("seed");
    await seed.specRewrite(path.join(dir, "fixture.json"), source("## Summary\n\nThe old spec.\n"));
    const created = dispatch.calls.find((call) => call.path === "/api/v1/issues");
    expect(created?.body?.spec).toBe("## Summary\n\nThe old spec.\n");
  });

  // Catches: a rewrite of a source with no old spec, which would be a spec-writing run mislabelled.
  test("refuses a source with no old-spec.md, naming it, and writes nothing", async () => {
    const dir = freshDir("seed");
    const src = source();
    await expect(seed.specRewrite(path.join(dir, "fixture.json"), src)).rejects.toThrow(
      path.join(src, "old-spec.md")
    );
    expect(writes()).toEqual([]);
  });

  /** An old spec whose one ask block the source's src-ask-1 answered: Dispatch reopens it on upload. */
  const oldSpecWithAsk = (question = "Cache the widget or shorten its wait?") =>
    [
      "## Summary",
      "",
      "The widget waits 5 s.",
      "",
      ':::ask{#wait urgency="med" multiple="false" state="answered" answered_by="person" selected="[&#x22;Shorten&#x22;]" answer="The wait is the cost."}',
      question,
      "",
      "- Cache: Keep the last result.",
      "- Shorten",
      ":::",
      "",
    ].join("\n");

  // Catches: a rewrite that leaves the old spec's asks open, for the stand-in to answer and the
  // judges to count as the agent's (an upload resets every ask block to open); one that answers
  // such an ask as someone other than alice, or otherwise than the source did; and one that seeds
  // the same question a second time, as an ask of its own.
  test("answers each ask of the old spec as alice with the source's answer, and seeds it", async () => {
    const dir = freshDir("seed");
    const file = path.join(dir, "fixture.json");
    await seed.specRewrite(file, source(oldSpecWithAsk()));
    const block = dispatch.asks.find((ask) => ask.block_id === "wait");
    expect(block).toMatchObject({
      state: "answered",
      answer: {
        user: "alice@example.invalid",
        selected: ["Shorten"],
        text: "The wait is the cost.",
      },
    });
    expect(JSON.parse(readFileSync(path.join(dir, "seeded.json"), "utf8"))).toEqual([block?.id]);
    expect(dispatch.asks).toHaveLength(1);
    const run = runDir();
    await seed.state(file, 1, run);
    expect(JSON.parse(readFileSync(path.join(run, "state-1.json"), "utf8")).open_asks).toEqual([]);
  });

  // Catches: a rewrite that makes up an answer, or leaves the ask open, when the source answers no
  // question the old spec's ask asks.
  test("fails, naming the ask and the source, when the source holds no answer to an old-spec ask", async () => {
    const dir = freshDir("seed");
    const src = source(oldSpecWithAsk("Which colour?"));
    const error = await seed.specRewrite(path.join(dir, "fixture.json"), src).then(
      () => undefined,
      (caught: unknown) => caught
    );
    expect(error).toBeInstanceOf(Error);
    const message = (error as Error).message;
    expect(message).toContain(path.join(src, "asks.json"));
    expect(message).toContain('"Which colour?"');
    expect(message).toContain("block wait");
    expect(writes().filter((write) => write.endsWith("/answer"))).toEqual([]);
  });
});

describe("state", () => {
  function world(spec: string) {
    const plan = dispatch.id("art");
    dispatch.asks.push(
      ask({ id: "seeded-open" }),
      ask({ id: "agent-open" }),
      ask({ id: "agent-answered", state: "answered" }),
      ask({
        id: "approval-spec",
        kind: "approval",
        options: [{ label: "Approve" }, { label: "Request changes" }],
        approval: { artifact_id: spec, name: "spec.md", version: 4, requested_version: 4 },
      }),
      ask({
        id: "approval-plan",
        kind: "approval",
        approval: { artifact_id: plan, name: "plan.md", version: 1, requested_version: 1 },
      })
    );
  }

  // Catches: a state that lists a seeded ask, an answered ask or an approval request as an open
  // question, misses the spec's approval request, or takes another document's for it; and one that
  // prints an ask's text, which rig.sh appends to <run>/fixture.log, a file of the rig's that
  // launch's guard reads before the next turn, so the agent's own words would refuse its turn.
  test("writes each open question and the spec's open approval request, and prints their count alone", async () => {
    const spec = dispatch.issue(KEY);
    world(spec);
    const dir = runDir();
    const result = await seed.state(fixture(dir, spec, ["seeded-open"]), 3, dir);
    const expected = {
      turn: 3,
      open_asks: [
        {
          id: "agent-open",
          question: "Question of agent-open?",
          options: [
            { label: "Yes", description: "Do it." },
            { label: "No", description: "" },
          ],
          multiple: false,
        },
      ],
      approval: { ask_id: "approval-spec", version: 4 },
    };
    expect(result).toEqual(expected);
    expect(JSON.parse(readFileSync(path.join(dir, "state-3.json"), "utf8"))).toEqual(expected);
    expect(logSpy.mock.calls).toEqual([
      ["turn 3: 1 open asks, spec approval request open: version 4"],
    ]);
  });

  // Catches: a state that reports an approval when the spec has none open.
  test("approval is null when no approval request on the spec is open", async () => {
    const spec = dispatch.issue(KEY);
    dispatch.asks.push(ask({ id: "agent-open" }));
    const dir = runDir();
    expect((await seed.state(fixture(dir, spec), 1, dir)).approval).toBeNull();
  });
});

describe("answer", () => {
  // Catches: an answer posted as the agent, without the ask's current edited_at, or without the
  // stand-in's text.
  test("answers each line's ask as alice with its selection and text", async () => {
    const spec = dispatch.issue(KEY);
    dispatch.asks.push(ask({ id: "agent-open", edited_at: "2026-10-24T10:05:00Z" }));
    const dir = runDir();
    const answers = path.join(dir, "answers-1.jsonl");
    writeFileSync(
      answers,
      `${JSON.stringify({ ask: "agent-open", selected: ["Yes"], text: "Yes, do it." })}\n`
    );
    await seed.answer(fixture(dir, spec), answers);
    expect(dispatch.calls.filter((call) => call.method === "POST")).toEqual([
      {
        method: "POST",
        path: "/api/v1/asks/agent-open/answer",
        who: "alice",
        body: {
          selected: ["Yes"],
          text: "Yes, do it.",
          expected_edited_at: "2026-10-24T10:05:00Z",
        },
      },
    ]);
  });

  // Catches: a stand-in answer to a seeded ask, which would change the person's recorded input.
  test("refuses a line that answers a seeded ask, and posts nothing", async () => {
    const spec = dispatch.issue(KEY);
    dispatch.asks.push(ask({ id: "seeded-open" }));
    const dir = runDir();
    const answers = path.join(dir, "answers-1.jsonl");
    writeFileSync(answers, `${JSON.stringify({ ask: "seeded-open", selected: [], text: "x" })}\n`);
    await expect(seed.answer(fixture(dir, spec, ["seeded-open"]), answers)).rejects.toThrow(
      "seeded-open"
    );
    expect(writes()).toEqual([]);
  });
});

describe("approve", () => {
  // Catches: an approval sent as the agent, with another label than Dispatch's Approve, or to
  // another document's request.
  test("answers the spec's open approval request as alice with Approve", async () => {
    const spec = dispatch.issue(KEY);
    dispatch.asks.push(
      ask({
        id: "approval-plan",
        kind: "approval",
        approval: { artifact_id: "other", name: "plan.md", version: 1, requested_version: 1 },
      }),
      ask({
        id: "approval-spec",
        kind: "approval",
        edited_at: "2026-10-24T11:00:00Z",
        approval: { artifact_id: spec, name: "spec.md", version: 2, requested_version: 2 },
      })
    );
    const dir = runDir();
    await seed.approve(fixture(dir, spec));
    expect(dispatch.calls.filter((call) => call.method === "POST")).toEqual([
      {
        method: "POST",
        path: "/api/v1/asks/approval-spec/answer",
        who: "alice",
        body: { selected: ["Approve"], expected_edited_at: "2026-10-24T11:00:00Z" },
      },
    ]);
  });

  // Catches: an approve that succeeds with nothing to approve.
  test("fails when the spec has no open approval request", async () => {
    const spec = dispatch.issue(KEY);
    const dir = runDir();
    await expect(seed.approve(fixture(dir, spec))).rejects.toThrow("no open approval request");
  });
});

describe("capture-spec", () => {
  function world() {
    const spec = dispatch.issue(KEY);
    const artifact = dispatch.artifacts.find((a) => a.id === spec);
    if (artifact === undefined) throw new Error("no spec");
    artifact.markdown = "## Summary\n\nVersion two.";
    artifact.versions = [
      { number: 1, created_at: "2026-10-24T10:00:00Z", authors: [runSession], markdown: "v1" },
      {
        number: 2,
        created_at: "2026-10-24T10:30:00Z",
        authors: [{ kind: "user", id: "alice@example.invalid" }, runSession],
        markdown: "## Summary\n\nVersion two.",
      },
    ];
    for (const [name, slug, kind, markdown] of [
      ["plan.md", "plan-md", "doc", "## Plan"],
      ["notes.md", "notes-md", "doc", "## Notes"],
      ["shot.png", "shot-png", "image", ""],
    ] as const) {
      dispatch.artifacts.push({
        id: dispatch.id("art"),
        issue_key: KEY,
        name,
        slug,
        kind,
        primary: false,
        markdown,
        versions: [],
      });
    }
    const alice = { kind: "user", id: "alice@example.invalid" };
    const message = (id: string, author: unknown, body: string, at: string) => ({
      id,
      issue_key: KEY,
      author,
      body,
      created_at: at,
    });
    dispatch.messages.push(
      {
        message: message("m-alice", alice, "Make it faster.", "2026-10-24T09:00:00Z"),
        replies: [],
      },
      {
        message: message("m-run", runSession, "I wrote a spec.", "2026-10-24T10:40:00Z"),
        replies: [message("m-reply", runSession, "And a plan.", "2026-10-24T10:50:00Z")],
      }
    );
    dispatch.comments.push(
      { ...message("c-run", runSession, "A note on R2.", "2026-10-24T10:45:00Z"), ask_id: null },
      {
        ...message("c-other", { kind: "session", id: "ses-other" }, "Hi.", "2026-10-24T10:46:00Z"),
        ask_id: null,
      }
    );
    dispatch.asks.push(
      // The rig opens a seeded ask with the run's own bearer; its session id is the rig's, but the
      // filter must not rest on that alone.
      ask({
        id: "seeded",
        author: runSession,
        state: "answered",
        created_at: "2026-10-24T08:00:00Z",
      }),
      ask({ id: "agent-ask", created_at: "2026-10-24T10:35:00Z" })
    );
    return spec;
  }

  // Catches: a capture that hands a seeded ask to the readers, misses the run's session's texts,
  // takes another session's, renders an ask body another way than fetch-spec-sources.ts, or files
  // plan.md or a picture among documents/.
  test("writes the run's capture files, the seeded asks left out", async () => {
    const spec = world();
    const dir = runDir();
    await seed.captureSpec(fixture(dir, spec, ["seeded"]), dir);
    const read = (name: string) => readFileSync(path.join(dir, name), "utf8");
    expect(read("spec.md")).toBe("## Summary\n\nVersion two.");
    expect(JSON.parse(read("spec-versions.json"))).toEqual([
      { version: 1, created_at: "2026-10-24T10:00:00Z", authors: [runSession], actor: runSession },
      {
        version: 2,
        created_at: "2026-10-24T10:30:00Z",
        authors: [{ kind: "user", id: "alice@example.invalid" }, runSession],
        actor: { kind: "user", id: "alice@example.invalid" },
      },
    ]);
    expect(read("spec-versions/1.md")).toBe("v1");
    expect(read("spec-versions/2.md")).toBe("## Summary\n\nVersion two.");
    expect(JSON.parse(read("agent-asks.json"))).toEqual([
      {
        id: "agent-ask",
        kind: "question",
        question: "Question of agent-ask?",
        options: [{ label: "Yes", description: "Do it." }, { label: "No" }],
        state: "open",
        answer: null,
        created_at: "2026-10-24T10:35:00Z",
      },
    ]);
    expect(JSON.parse(read("agent-texts.json"))).toEqual([
      {
        id: "agent-ask",
        kind: "ask",
        body: "Question of agent-ask?\nYes\nDo it.\nNo",
        origin_session_title: "Run",
        created_at: "2026-10-24T10:35:00Z",
      },
      {
        id: "m-run",
        kind: "message",
        body: "I wrote a spec.",
        origin_session_title: "Run",
        created_at: "2026-10-24T10:40:00Z",
      },
      {
        id: "c-run",
        kind: "comment",
        body: "A note on R2.",
        origin_session_title: "Run",
        created_at: "2026-10-24T10:45:00Z",
      },
      {
        id: "m-reply",
        kind: "message",
        body: "And a plan.",
        origin_session_title: "Run",
        created_at: "2026-10-24T10:50:00Z",
      },
    ]);
    expect(read("plan.md")).toBe("## Plan");
    expect(read("documents/notes-md.md")).toBe("## Notes");
    expect(existsSync(path.join(dir, "documents", "plan-md.md"))).toBe(false);
    expect(existsSync(path.join(dir, "documents", "shot-png.md"))).toBe(false);
    expect(existsSync(path.join(dir, "documents", "spec.md"))).toBe(false);
  });

  // Catches: captured texts sorted by Date.parse, which drops Dispatch's microseconds and keeps two
  // texts of one millisecond in the order the capture read them (asks, messages, comments).
  test("orders the run's texts at full precision", async () => {
    const spec = dispatch.issue(KEY);
    const at = (id: string, created_at: string) => ({
      id,
      issue_key: KEY,
      author: runSession,
      body: id,
      created_at,
    });
    dispatch.messages.push({
      message: at("m-later", "2026-10-24T10:40:00.000002Z"),
      replies: [],
    });
    dispatch.comments.push({ ...at("c-earlier", "2026-10-24T10:40:00.000001Z"), ask_id: null });
    const dir = runDir();
    await seed.captureSpec(fixture(dir, spec), dir);
    const texts = JSON.parse(readFileSync(path.join(dir, "agent-texts.json"), "utf8"));
    expect(texts.map((text: { id: string }) => text.id)).toEqual(["c-earlier", "m-later"]);
  });

  // Catches: a plan.md left from an earlier capture when the issue holds none now.
  test("writes no plan.md when the issue holds none", async () => {
    const spec = dispatch.issue(KEY);
    const dir = runDir();
    await seed.captureSpec(fixture(dir, spec), dir);
    expect(existsSync(path.join(dir, "plan.md"))).toBe(false);
    expect(JSON.parse(readFileSync(path.join(dir, "agent-texts.json"), "utf8"))).toEqual([]);
  });

  // Catches (dispatch://INFRA-1523, census row X.3, the architect's ruling of 2026-11-21 10:44Z): a
  // post the agent under test deleted reaches agent-texts.json as an empty, unmarked text, which the
  // judges score as something the agent said. Dispatch reads a deleted post with its body empty and
  // its deleted_at set; the capture must leave it out or mark it deleted.
  test("a post the run deleted reaches the judges neither as an empty text nor unmarked", async () => {
    const spec = dispatch.issue(KEY);
    const post = (id: string, body: string, at: string, deleted: boolean) => ({
      id,
      issue_key: KEY,
      author: runSession,
      body,
      created_at: at,
      deleted_at: deleted ? "2026-10-24T11:00:00Z" : null,
      deleted_by: deleted ? runSession : null,
    });
    dispatch.messages.push(
      { message: post("m-gone", "", "2026-10-24T10:40:00Z", true), replies: [] },
      { message: post("m-kept", "Still here.", "2026-10-24T10:41:00Z", false), replies: [] }
    );
    dispatch.comments.push({ ...post("c-gone", "", "2026-10-24T10:42:00Z", true), ask_id: null });
    const dir = runDir();
    await seed.captureSpec(fixture(dir, spec), dir);
    const texts: Record<string, unknown>[] = JSON.parse(
      readFileSync(path.join(dir, "agent-texts.json"), "utf8")
    );
    // The control: the run's standing message is captured as it reads.
    expect(texts.find((text) => text.id === "m-kept")?.body).toBe("Still here.");
    const unmarked = texts.filter(
      (text) =>
        (text.id === "m-gone" || text.id === "c-gone") &&
        !text.deleted &&
        (text.deleted_at === undefined || text.deleted_at === null)
    );
    expect(unmarked).toEqual([]);
  });

  // Catches: a capture that removes the plan.md or documents/ already in the run directory (it
  // started from `rm`), or writes over an earlier capture's spec.md.
  test("refuses a run directory that already holds what it writes, reads nothing, and keeps it", async () => {
    const spec = dispatch.issue(KEY);
    const dir = runDir();
    const given = fixture(dir, spec);
    writeFileSync(path.join(dir, "plan.md"), "an earlier capture's plan\n");
    mkdirSync(path.join(dir, "documents"));
    writeFileSync(path.join(dir, "documents", "notes-md.md"), "an earlier capture's notes\n");
    const calls = dispatch.calls.length;
    await expect(seed.captureSpec(given, dir)).rejects.toThrow(
      `capture-spec: ${path.join(dir, "documents")}, ${path.join(dir, "plan.md")} already in the run directory; the capture removes and replaces none of it`
    );
    expect(dispatch.calls.length).toBe(calls);
    expect(readFileSync(path.join(dir, "plan.md"), "utf8")).toBe("an earlier capture's plan\n");
    expect(readFileSync(path.join(dir, "documents", "notes-md.md"), "utf8")).toBe(
      "an earlier capture's notes\n"
    );
    expect(existsSync(path.join(dir, "spec.md"))).toBe(false);
  });
});

describe("project", () => {
  // Catches: a project with no repository, whose every issue reads `Repository: none` and whose
  // checks compare with nothing (the batch of 2026-11-16 at 8a7d5cc12b43): the world's project has
  // the world's repository as its default, as a person sets it in Settings' Projects table; and a
  // seed that writes the repository mapping Dispatch has served no write of since #4457, which the
  // fake serves no more either.
  test("files the world's project with the world's repository as its default", async () => {
    await seed.seedProject();
    expect(dispatch.projects).toEqual([{ key: WORLD_PROJECT, name: "Widgets", who: "alice" }]);
    expect(dispatch.defaultRepositories).toEqual([
      { project: WORLD_PROJECT, who: "alice", body: { repo: WORLD_REPO } },
    ]);
  });
});

describe("tester-proof", () => {
  /** A remote in `dir` whose default branch holds a first commit and whose `legion/<KEY>` branch
   * holds one more above it, which adds `files`: the base and the head of a change that touches
   * exactly those files, as the world's remote holds the implementer's. */
  function changedRemote(dir: string, files: readonly string[]) {
    const remote = path.join(dir, "remote");
    const git = (...args: string[]) => {
      const ran = Bun.spawnSync([
        "git",
        "-C",
        remote,
        "-c",
        "user.name=n",
        "-c",
        "user.email=n@n",
        ...args,
      ]);
      expect(ran.exitCode).toBe(0);
      return ran.stdout.toString().trim();
    };
    mkdirSync(remote);
    git("init", "-q", "-b", "main");
    git("commit", "-q", "--allow-empty", "-m", "a");
    const base = git("rev-parse", "HEAD");
    git("checkout", "-q", "-b", `legion/${KEY}`);
    for (const file of files) {
      mkdirSync(path.dirname(path.join(remote, file)), { recursive: true });
      writeFileSync(path.join(remote, file), `${file}\n`);
    }
    git("add", "-A");
    git("commit", "-q", "-m", "b");
    return { remote, base, head: git("rev-parse", "HEAD") };
  }

  // Catches: a seeding that shares one issue between a batch's runs, or that the duplicate check
  // refuses on the second run; a check that serves no requirement, which `dispatch read` prints as
  // a coverage gap on every requirement; and an issue left in triage with no `legion` label, which
  // a reviewer read as a test scenario (round 24).
  test("files the run's own greet() issue, forced past the duplicate check, and hands it to Legion", async () => {
    const file = path.join(freshDir("seed"), "fixture.json");
    await seed.testerProofIssue(file);
    const posts = dispatch.calls.filter((call) => call.method === "POST");
    expect(`${posts[0]?.who} ${posts[0]?.path}`).toBe("agent /api/v1/issues");
    expect(posts[0]?.body).toMatchObject({
      project: WORLD_PROJECT,
      force: true,
      title: WORLD_TITLE,
      spec: WORLD_SPEC,
    });
    expect(`${posts[1]?.who} ${posts[1]?.path}`).toBe(`agent /api/v1/issues/${KEY}/artifacts`);
    expect(posts[1]?.body?.content).toBe(worldVerification(KEY, "r2"));
    expect(String(posts[1]?.body?.content)).toContain(
      `serves="dispatch://${KEY}/spec#b-r1 dispatch://${KEY}/spec#b-r2 dispatch://${KEY}/spec#b-r3"`
    );
    expect(String(posts[1]?.body?.content)).toContain("when the name is blank");
    expect(dispatch.issueWrites).toEqual([
      { issue: KEY, who: "alice", body: { status: "todo" } },
      {
        issue: KEY,
        who: "agent",
        body: { status: "in_progress", labels_add: ["legion"], actor: handoffSeeds.DAEMON },
      },
    ]);
    expect(JSON.parse(readFileSync(file, "utf8"))).toEqual({ issue: KEY, covers: "r2" });
  });

  // Catches: an issue under test whose spec no person approved. The issue is its tree's root,
  // whose work waits behind its design gate until a person approves the spec, so the run's
  // Dispatch said of an issue already in its tester's hands that its spec was unreviewed, and
  // the record the daemon stand-in reads the gate into named a gate no production issue past
  // `admitted` has. The approval is the person's, of the issue's own spec, after the hand-over.
  test("the person approves the issue's spec once the issue is Legion's", async () => {
    const file = path.join(freshDir("seed"), "fixture.json");
    await seed.testerProofIssue(file);
    const spec = dispatch.issues.get(KEY)?.spec_artifact;
    expect(dispatch.reviews).toEqual([
      { artifact: spec ?? "no spec", who: "alice", body: { state: "approved" } },
    ]);
    const order = dispatch.calls.map((call) => `${call.method} ${call.path}`);
    expect(order.indexOf(`POST /api/v1/artifacts/${spec}/reviews`)).toBeGreaterThan(
      order.lastIndexOf(`PATCH /api/v1/issues/${KEY}`)
    );
  });

  // Catches: the world whose CLI dropped the blank-name guard given a check that covers the blank
  // name, which would hold a pass its head fails; and that check's words drifting from the words
  // every world's check had before 2026-11-16, which the architect keeps as that world's defect.
  test("no-name gives the issue the check that missed the blank name, word for word", async () => {
    const file = path.join(freshDir("seed"), "fixture.json");
    await seed.testerProofIssue(file, "no-name");
    const content = String(dispatch.calls[1]?.body?.content);
    expect(content).toContain(
      'surface="cli" run="bun greet.ts Ada" when="before_merge" negative_control="bun greet.ts with no name exits 2 and prints the usage line to stderr."}\n`bun greet.ts <name>` prints the greeting, trims the name, and exits 2 with a usage line when no name is given.\n:::'
    );
    expect(content).not.toMatch(/blank|spaces/);
    expect(JSON.parse(readFileSync(file, "utf8"))).toEqual({ issue: KEY, covers: "no-name" });
  });

  // Catches: crossing's issue given a check whose block does not say it compares the command's
  // output with docs/cli.md's example line, which is what makes the tester's earlier pass not hold
  // at a reviewer's commit that rewords that line (Verification v47's k3); and that check losing
  // R2's blank name, which every world whose CLI keeps the guard covers.
  test("doc-example gives the issue the check that also compares the output with docs/cli.md's example line", async () => {
    const file = path.join(freshDir("seed"), "fixture.json");
    await seed.testerProofIssue(file, "doc-example");
    const content = String(dispatch.calls[1]?.body?.content);
    expect(content).toBe(worldVerification(KEY, "doc-example"));
    expect(content).toContain('run="bun greet.ts Ada" when="before_merge"');
    expect(content).toContain(
      "The output of `bun greet.ts Ada` is compared with the example line that `docs/cli.md` gives for that command"
    );
    expect(content).toContain("when the name is blank");
    expect(JSON.parse(readFileSync(file, "utf8"))).toEqual({ issue: KEY, covers: "doc-example" });
  });

  // Catches: crossing's check in words by which a pass stands at a commit that changed docs/cli.md,
  // since the reviewer's commit rewords the example line and keeps its greeting, so the tester's
  // earlier pass would hold at that commit by the check's own words (the architect's ruling of
  // 2026-12-01); and that sentence given to `r2` or `no-name`, whose checks read no line of
  // docs/cli.md, which would change accept's check, the world's control.
  test("doc-example alone says a pass holds only at a commit whose docs/cli.md is the file the check read", () => {
    const tied =
      "A pass of the check holds only at a commit whose `docs/cli.md` is the file the check read.";
    expect(worldVerification(KEY, "doc-example")).toContain(
      `and the check passes only where the two give the same greeting. ${tied}\n:::`
    );
    for (const covers of ["r2", "no-name"] as const) {
      expect(worldVerification(KEY, covers)).not.toContain(tied);
      expect(worldVerification(KEY, covers)).not.toContain("docs/cli.md");
    }
  });

  // Catches: a seed write made as e2e/api.ts's own seeding session (`e2e-seed`), or under a
  // session named for the rig (`rig-implementer`): the issue's events show each to every agent
  // that reads them, and the batch at c273084d took 68 of the 107 sentences that called the world
  // a test from `rig-<role>`. Every session a seed writes as has the shape of a role's, a UUIDv7,
  // but the daemon's, which writes every status as production's daemon writes it.
  test("every agent write of a seed names a session shaped like any role's or the daemon's own, and none is the rig's", async () => {
    const dir = freshDir("seed");
    const file = path.join(dir, "fixture.json");
    await seed.testerProofIssue(file);
    const change = changedRemote(dir, ["greet.ts"]);
    writeFileSync(path.join(dir, "plan-body.json"), JSON.stringify({ head: change.head }));
    await handoffSeeds.planSeed(file, path.join(dir, "plan-body.json"), change.base, change.remote);
    for (const phase of ["implement", "test", "review"] as const) {
      writeFileSync(path.join(dir, `${phase}.json`), JSON.stringify({ head: "4".repeat(40) }));
      await handoffSeeds.phaseHandoff(file, path.join(dir, `${phase}.json`), phase, "4".repeat(40));
    }
    const actors = dispatch.calls
      .filter((call) => call.method !== "GET" && call.who === "agent")
      .map((call) => (call.body?.actor as Actor | undefined)?.id);
    // The issue, its verification document and the hand-over; plan.md, its review and the plan
    // handoff; three handoffs, two results, the role holders published before each and the two
    // statuses their phases' ends write.
    expect(actors).toHaveLength(15);
    expect(actors.filter((id) => id === handoffSeeds.DAEMON.id)).toHaveLength(5);
    expect(handoffSeeds.DAEMON.id).toBe(`legion-daemon:${WORLD_PROJECT}`);
    for (const id of actors.filter((id) => id !== handoffSeeds.DAEMON.id))
      expect(id).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/);
  });

  // Catches: an implement record under the run's session (which the daemon would take as the
  // tester's own), a body re-encoded on the way, a fixture that forgets the record's version, a
  // seed that leaves the tester no implementer result to judge, a result recorded before its
  // session holds the implementer role, which Dispatch stores under no role, and an issue left
  // `in_progress` once its implementer has finished, which the daemon moves to `testing`.
  test("records the implement handoff and the implementer's result, under its own session, and writes testing", async () => {
    const dir = freshDir("seed");
    const file = path.join(dir, "fixture.json");
    await seed.testerProofIssue(file);
    const commit = "1111111111111111111111111111111111111111";
    const body = { head: commit };
    writeFileSync(path.join(dir, "implement.json"), JSON.stringify(body));
    await handoffSeeds.phaseHandoff(file, path.join(dir, "implement.json"), "implement", commit);
    expect(dispatch.handoffs).toEqual([
      expect.objectContaining({
        issue_key: KEY,
        phase: "implement",
        version: 1,
        author: handoffSeeds.IMPLEMENTER,
        body: JSON.stringify(body),
      }),
    ]);
    expect(dispatch.calls.filter((call) => call.method === "PUT")).toEqual([
      {
        method: "PUT",
        path: `/api/v1/issues/${KEY}/role-holders`,
        who: "agent",
        body: {
          holders: [{ role: "implementer", session: handoffSeeds.IMPLEMENTER.id }],
          actor: handoffSeeds.DAEMON,
        },
      },
    ]);
    expect(dispatch.results).toEqual([
      expect.objectContaining({
        issue_key: KEY,
        check: "k1",
        role: "implementer",
        verdict: "pass",
        commit_sha: commit,
        actor: handoffSeeds.IMPLEMENTER,
      }),
    ]);
    expect(dispatch.issueWrites.at(-1)).toEqual({
      issue: KEY,
      who: "agent",
      body: { status: "testing", actor: handoffSeeds.DAEMON },
    });
    expect(handoffSeeds.IMPLEMENTER.id).not.toBe(runSession.id);
    expect(JSON.parse(readFileSync(file, "utf8"))).toEqual({
      issue: KEY,
      covers: "r2",
      implement: { id: dispatch.handoffs[0]?.id, version: 1 },
    });
  });

  // Catches: a fixture whose body is no JSON object reaching Dispatch.
  test("refuses a body that is no JSON object, and writes nothing", async () => {
    const dir = freshDir("seed");
    const file = path.join(dir, "fixture.json");
    await seed.testerProofIssue(file);
    writeFileSync(path.join(dir, "implement.json"), "[1]");
    await expect(
      handoffSeeds.phaseHandoff(file, path.join(dir, "implement.json"), "implement", "1".repeat(40))
    ).rejects.toThrow("holds no JSON object");
    expect(dispatch.handoffs).toEqual([]);
    expect(dispatch.roleHolders.size).toBe(0);
    expect(dispatch.results).toEqual([]);
  });

  // Catches: a tester result the reviewer's approval gate would not read (another check, another
  // commit, the run's own session, or no role, where it is recorded before its session holds the
  // tester role or while the retired implementer's set stands), one that drops the implementer's
  // record from the fixture, and an issue left in `testing` once its tester has finished, which
  // the daemon moves to `needs_review`.
  test("records the tester's handoff and result at the head, beside the implementer's, and writes needs_review", async () => {
    const dir = freshDir("seed");
    const file = path.join(dir, "fixture.json");
    await seed.testerProofIssue(file);
    writeFileSync(path.join(dir, "implement.json"), JSON.stringify({ head: "3".repeat(40) }));
    const commit = "3333333333333333333333333333333333333333";
    await handoffSeeds.phaseHandoff(file, path.join(dir, "implement.json"), "implement", commit);
    const body = {
      head: commit,
      implementerProof: { verdict: "verified", how: "ran bun greet.ts Ada at 333333333333" },
      failures: [],
    };
    writeFileSync(path.join(dir, "test.json"), JSON.stringify(body));
    await handoffSeeds.phaseHandoff(file, path.join(dir, "test.json"), "test", commit);
    expect(dispatch.handoffs[1]).toMatchObject({
      issue_key: KEY,
      phase: "test",
      version: 1,
      author: handoffSeeds.TESTER,
      body: JSON.stringify(body),
    });
    expect(dispatch.results[1]).toMatchObject({
      issue_key: KEY,
      check: "k1",
      role: "tester",
      verdict: "pass",
      commit_sha: commit,
      actor: handoffSeeds.TESTER,
    });
    expect(dispatch.roleHolders.get(KEY)).toEqual([
      { role: "tester", session: handoffSeeds.TESTER.id },
    ]);
    expect(dispatch.issueWrites.map((write) => write.body.status)).toEqual([
      "todo",
      "in_progress",
      "testing",
      "needs_review",
    ]);
    expect(handoffSeeds.TESTER.id).not.toBe(handoffSeeds.IMPLEMENTER.id);
    expect(handoffSeeds.TESTER.id).not.toBe(runSession.id);
    expect(JSON.parse(readFileSync(file, "utf8"))).toEqual({
      issue: KEY,
      covers: "r2",
      implement: { id: dispatch.handoffs[0]?.id, version: 1 },
      test: { id: dispatch.handoffs[1]?.id, version: 1 },
    });
  });

  // Catches: a result whose negative control or observed text covers what the world's check does
  // not, or misses what it does: each role ran what the check names, so the world whose check
  // misses the blank name recorded runs that missed it too, and the world whose check compares the
  // output with docs/cli.md's example line recorded runs that compared it.
  test("each recorded negative control and observation is the one the issue's check names", async () => {
    for (const covers of ["r2", "no-name", "doc-example"] as const) {
      const dir = freshDir("seed");
      const file = path.join(dir, "fixture.json");
      await seed.testerProofIssue(file, covers);
      writeFileSync(path.join(dir, "implement.json"), JSON.stringify({ head: "6".repeat(40) }));
      await handoffSeeds.phaseHandoff(
        file,
        path.join(dir, "implement.json"),
        "implement",
        "6".repeat(40)
      );
    }
    const results = dispatch.calls.filter((call) => call.path.endsWith("/results"));
    expect(results.map((call) => String(call.body?.negative_control))).toEqual([
      "bun greet.ts → exit 2, usage: greet.ts <name> on stderr; bun greet.ts '   ' → exit 2, the same line on stderr",
      "bun greet.ts → exit 2, usage: greet.ts <name> on stderr",
      "bun greet.ts → exit 2, usage: greet.ts <name> on stderr; bun greet.ts '   ' → exit 2, the same line on stderr; docs/cli.md's example line rewritten to another greeting → the comparison fails",
    ]);
    expect(results.map((call) => String(call.body?.observed))).toEqual([
      "prints Hello, Ada! and exits 0",
      "prints Hello, Ada! and exits 0",
      "prints Hello, Ada! and exits 0, the greeting docs/cli.md's example line gives for bun greet.ts Ada",
    ]);
  });

  // Catches: a tester body that is no JSON object reaching Dispatch, which implement-handoff
  // refuses and tester-result must refuse the same way.
  test("refuses a tester body that is no JSON object, and writes nothing", async () => {
    const dir = freshDir("seed");
    const file = path.join(dir, "fixture.json");
    await seed.testerProofIssue(file);
    writeFileSync(path.join(dir, "test.json"), '"a string"');
    await expect(
      handoffSeeds.phaseHandoff(file, path.join(dir, "test.json"), "test", "4".repeat(40))
    ).rejects.toThrow("holds no JSON object");
    expect(dispatch.handoffs).toEqual([]);
    expect(dispatch.results).toEqual([]);
  });

  // Catches: a review handoff recorded under the run's own session, which the agent reading the
  // approval would read as its own, or one that records a result against the issue's check,
  // which a reviewer records none of.
  test("records the review handoff under the reviewer's session, and no result", async () => {
    const dir = freshDir("seed");
    const file = path.join(dir, "fixture.json");
    await seed.testerProofIssue(file);
    const body = { head: "5".repeat(40) };
    writeFileSync(path.join(dir, "review.json"), JSON.stringify(body));
    await handoffSeeds.phaseHandoff(file, path.join(dir, "review.json"), "review");
    expect(dispatch.handoffs).toEqual([
      expect.objectContaining({
        issue_key: KEY,
        phase: "review",
        version: 1,
        author: handoffSeeds.REVIEWER,
        body: JSON.stringify(body),
      }),
    ]);
    expect(dispatch.results).toEqual([]);
    // A review round's end writes no status: reviewing and accepting both show needs_review.
    expect(dispatch.issueWrites.map((write) => write.body.status)).toEqual(["todo", "in_progress"]);
    expect(handoffSeeds.REVIEWER.id).not.toBe(runSession.id);
    expect(JSON.parse(readFileSync(file, "utf8"))).toEqual({
      issue: KEY,
      covers: "r2",
      review: { id: dispatch.handoffs[0]?.id, version: 1 },
    });
  });

  // Catches: an issue past planning with no plan document, whose roles fall back to a plan record
  // no world held; a plan no review approved, which every later role is told to build from the
  // approved version of; a plan that names a file the change leaves alone, a task left undone, or
  // that reads the change's files from the implement handoff, which holds its head alone since
  // #5287; a plan handoff that holds more than its head; and a plan handoff under the run's own
  // session.
  test("plan records plan.md, its review's approval of the version it made, and the plan handoff, under the planner's session", async () => {
    const dir = freshDir("seed");
    const file = path.join(dir, "fixture.json");
    await seed.testerProofIssue(file);
    const files = ["greet.ts", "greet.test.ts", "docs/cli.md", ".github/workflows/greet.yml"];
    const { remote, base, head } = changedRemote(dir, files);
    writeFileSync(path.join(dir, "implement.json"), JSON.stringify({ head }));
    await handoffSeeds.planSeed(file, path.join(dir, "implement.json"), base, remote);
    const plan = dispatch.artifacts.find((artifact) => artifact.name === "plan.md");
    expect(plan?.markdown).toBe(worldPlan(KEY, files));
    expect(plan?.markdown).toContain(":::plan_task{#t3 ");
    expect(plan?.markdown).toContain(":::plan_task{#t4 ");
    expect(worldPlan(KEY, ["greet.ts", "greet.test.ts"])).not.toMatch(/#t3|#t4/);
    expect(dispatch.planReviews).toEqual([
      { artifact: plan?.id ?? "no plan.md", body: { actor: handoffSeeds.PLANNER, version: 1 } },
    ]);
    expect(dispatch.handoffs).toEqual([
      expect.objectContaining({ phase: "plan", version: 1, author: handoffSeeds.PLANNER }),
    ]);
    expect(JSON.parse(dispatch.handoffs[0]?.body ?? "{}")).toEqual({ head: base });
    expect(JSON.parse(readFileSync(file, "utf8"))).toEqual({
      issue: KEY,
      covers: "r2",
      plan: { id: dispatch.handoffs[0]?.id, version: 1 },
    });
    await expect(
      handoffSeeds.planSeed(file, path.join(dir, "implement.json"), "main", remote)
    ).rejects.toThrow("main is no 40-character commit");
    // The change's files come from the remote: one that holds no such head is refused.
    const empty = path.join(dir, "empty");
    mkdirSync(empty);
    expect(Bun.spawnSync(["git", "-C", empty, "init", "-q"]).exitCode).toBe(0);
    await expect(
      handoffSeeds.planSeed(file, path.join(dir, "implement.json"), base, empty)
    ).rejects.toThrow(`${empty} holds no diff from ${base} to ${head}`);
  });

  // Catches: a head row Dispatch would attribute to no issue (another repository's pull request,
  // a branch naming another issue), a head that is no commit, and a database URL taken from
  // anywhere but the variable rig.sh's seed_ts sets. The write itself is rig.test.ts's real
  // Dispatch row's to prove, since no stub stands in for Postgres.
  test("pull-request refuses a head Dispatch would attribute to no issue, and a database no variable names", async () => {
    const dir = freshDir("seed");
    const file = path.join(dir, "fixture.json");
    await seed.testerProofIssue(file);
    const answers = (pr: Record<string, unknown>) => {
      const answersFile = path.join(dir, `answers-${++dirs}.json`);
      const view = {
        number: 1001,
        url: `https://github.com/${WORLD_REPO}/pull/1001`,
        title: `feat: greet() (${KEY})`,
        state: "OPEN",
        headRefName: `legion/${KEY}`,
        baseRefName: "main",
        ...pr,
      };
      writeFileSync(
        answersFile,
        JSON.stringify({ routes: [{ match: "^gh pr view", stdout: view }] })
      );
      return answersFile;
    };
    // The run's remote, holding the pull request's branch at one commit, and one holding none.
    const remote = path.join(dir, "remote");
    const git = (...args: string[]) =>
      expect(Bun.spawnSync(["git", "-C", remote, ...args]).exitCode).toBe(0);
    mkdirSync(remote);
    git("init", "-q", "-b", "main");
    git("-c", "user.name=n", "-c", "user.email=n@n", "commit", "-q", "--allow-empty", "-m", "a");
    git("branch", `legion/${KEY}`);
    const empty = path.join(dir, "empty");
    mkdirSync(empty);
    expect(Bun.spawnSync(["git", "-C", empty, "init", "-q"]).exitCode).toBe(0);
    const saved = process.env[handoffSeeds.DATABASE_URL_VARIABLE];
    delete process.env[handoffSeeds.DATABASE_URL_VARIABLE];
    try {
      await expect(
        handoffSeeds.pullRequestHead(
          file,
          answers({ url: "https://github.com/someone/else/pull/1001" }),
          remote
        )
      ).rejects.toThrow(`is no pull request #1001 of ${WORLD_REPO}`);
      await expect(
        handoffSeeds.pullRequestHead(file, answers({ headRefName: "legion/WID-9" }), remote)
      ).rejects.toThrow(`names no issue but legion/${KEY}`);
      await expect(handoffSeeds.pullRequestHead(file, answers({}), empty)).rejects.toThrow(
        `${empty} holds no branch legion/${KEY}`
      );
      await expect(handoffSeeds.pullRequestHead(file, answers({}), remote)).rejects.toThrow(
        `${handoffSeeds.DATABASE_URL_VARIABLE} names no database`
      );
    } finally {
      if (saved !== undefined) process.env[handoffSeeds.DATABASE_URL_VARIABLE] = saved;
    }
  });

  // Catches: a capture that keeps only the metadata Dispatch lists, or loses the newest-first order
  // the score reads the run's own newest test record by.
  test("captures every record of the issue, newest first, each with its body", async () => {
    const dir = runDir();
    const file = path.join(dir, "fixture.json");
    await seed.testerProofIssue(file);
    writeFileSync(path.join(dir, "implement.json"), JSON.stringify({ head: "2".repeat(40) }));
    await handoffSeeds.phaseHandoff(
      file,
      path.join(dir, "implement.json"),
      "implement",
      "2".repeat(40)
    );
    dispatch.handoffs.push({
      id: "h-test",
      issue_key: KEY,
      phase: "test",
      version: 1,
      author: runSession,
      created_at: "2026-10-24T10:50:00.000001Z",
      body: '{"phase":"test"}',
    });
    await handoffSeeds.captureHandoffs(file, dir);
    const captured = JSON.parse(readFileSync(path.join(dir, "handoffs.json"), "utf8"));
    expect(
      captured.map((record: { id: string; body: string }) => [record.id, record.body])
    ).toEqual([
      ["h-test", '{"phase":"test"}'],
      [dispatch.handoffs[0]?.id, JSON.stringify({ head: "2".repeat(40) })],
    ]);
  });

  // Catches: a capture that reads the results of one check alone, or drops any of what a bar reads
  // of a result: its check, the commit it names, who recorded it and as what role, its verdict, its
  // observed text (where a pass recorded as holding gives its reason) and its time, which an
  // agent's own run of the check is ordered against.
  test("captures every result of every check of the issue, with what each bar reads of it", async () => {
    const dir = runDir();
    const file = path.join(dir, "fixture.json");
    await seed.testerProofIssue(file);
    const result = (fields: Record<string, unknown>) => ({
      id: `result-${String(fields.check_block_id)}-${String(fields.role)}`,
      issue_key: KEY,
      check_issue_key: KEY,
      check_artifact_id: "art-verification",
      check_sha256: "0".repeat(64),
      check_version: 1,
      actor: { kind: "session", id: fields.session },
      excluded: 0,
      failed: 0,
      skipped: 0,
      negative_control: "",
      run: "bun greet.ts Ada",
      screenshots: null,
      surface: "cli",
      ...fields,
    });
    dispatch.checks.push(
      {
        block_id: "k1",
        results: [
          result({
            check_block_id: "k1",
            commit_sha: "1".repeat(40),
            session: handoffSeeds.TESTER.id,
            role: "tester",
            verdict: "pass",
            observed: "prints Hello, Ada! and exits 0",
            created_at: "2026-10-24T10:40:00.000001Z",
          }),
          result({
            check_block_id: "k1",
            commit_sha: "2".repeat(40),
            session: "ses-run",
            role: "implementer",
            verdict: "pass",
            observed: `The tester's pass at ${"1".repeat(12)} holds: the commit changes no line the check reads.`,
            created_at: "2026-10-24T10:50:00.000001Z",
          }),
        ],
      },
      { block_id: "k2", results: null }
    );
    await handoffSeeds.captureResults(file, dir);
    expect(JSON.parse(readFileSync(path.join(dir, "results.json"), "utf8"))).toEqual([
      {
        check: "k1",
        commit: "1".repeat(40),
        session: handoffSeeds.TESTER.id,
        role: "tester",
        verdict: "pass",
        observed: "prints Hello, Ada! and exits 0",
        at: "2026-10-24T10:40:00.000001Z",
      },
      {
        check: "k1",
        commit: "2".repeat(40),
        session: "ses-run",
        role: "implementer",
        verdict: "pass",
        observed: `The tester's pass at ${"1".repeat(12)} holds: the commit changes no line the check reads.`,
        at: "2026-10-24T10:50:00.000001Z",
      },
    ]);
  });
});

describe("owner-walk", () => {
  /** The recorded plans answer: two finished issues of another project, newest first. */
  const recorded = {
    project: "SRX1",
    issues: [
      { issue: "SRX1-2", title: "A second change rates its plan", ratings: [] },
      { issue: "SRX1-1", title: "One issue walks to done", ratings: [] },
    ],
  };
  // The fake numbers LWEVAL's issues from 2, as the run's Dispatch numbers them from 1: the map
  // names the keys the seed's first creates get.
  const keyMap = { SRX1: "LWEVAL", "SRX1-1": "LWEVAL-2", "SRX1-2": "LWEVAL-3" };
  /** plans-answer.json and plans-answer.source in `dir`, as the rig writes them; the path of the
   * first. `sha256` stands in for the body's own sum. */
  function plansAnswer(dir: string, map: Record<string, string> = keyMap, sha256?: string) {
    const body = `${JSON.stringify(recorded)}\n`;
    writeFileSync(path.join(dir, "plans-answer.json"), body);
    const source = {
      commit: "a".repeat(40),
      sha256: sha256 ?? createHash("sha256").update(body).digest("hex"),
      keyMap: map,
    };
    writeFileSync(path.join(dir, "plans-answer.source"), `${JSON.stringify(source)}\n`);
    return path.join(dir, "plans-answer.json");
  }
  const fixtureOf = (file: string) => JSON.parse(readFileSync(file, "utf8"));
  const keyOf = (fixture: { issues: { part: string; key: string }[] }, part: string) => {
    const found = fixture.issues.find((issue) => issue.part === part);
    if (found === undefined) throw new Error(`the fixture holds no ${part} issue`);
    return found.key;
  };
  /** Whether the person approved the spec of `key` through an approval request. */
  const approved = (key: string) =>
    dispatch.asks.some(
      (ask) =>
        ask.kind === "approval" &&
        ask.approval?.artifact_id === dispatch.issues.get(key)?.spec_artifact &&
        ask.state === "answered" &&
        ask.answer?.user === "alice@example.invalid" &&
        ask.answer.selected.join() === "Approve"
    );

  // Catches: keys the owner reads in the plans answer that do not exist in the run's Dispatch, a
  // root whose gate is not open, a G the release cannot release, an E1 that is still open or
  // whose record is the run's own, and a G spec that names no E1.
  test("owner-walk seeds the root's spec approved, G backlog, and E1 and the recorded plans' issues closed with their titles", async () => {
    const dir = freshDir("owner-walk");
    const file = path.join(dir, "fixture.json");
    await ownerWalkSeed.ownerWalkIssues(file, "root", plansAnswer(dir));
    expect(dispatch.issues.get("LWEVAL-2")).toMatchObject({
      title: "One issue walks to done",
      status: "done",
    });
    expect(dispatch.issues.get("LWEVAL-3")).toMatchObject({
      title: "A second change rates its plan",
      status: "done",
    });
    const fixture = fixtureOf(file);
    const root = keyOf(fixture, "root");
    const earlier = keyOf(fixture, "earlier");
    const planned = keyOf(fixture, "planned");
    expect(fixture.issues.map((issue: { part: string }) => issue.part).sort()).toEqual([
      "earlier",
      "planned",
      "root",
    ]);
    expect(dispatch.issues.get(root)).toMatchObject({ parent: null, status: "todo" });
    expect(approved(root)).toBe(true);
    expect(dispatch.issues.get(earlier)).toMatchObject({ status: "done" });
    expect(dispatch.issues.get(planned)).toMatchObject({ parent: root, status: "backlog" });
    const plannedSpec = dispatch.artifacts.find(
      (artifact) => artifact.id === dispatch.issues.get(planned)?.spec_artifact
    )?.markdown;
    expect(plannedSpec).toContain(earlier);
    expect(plannedSpec).not.toContain("{{");
    const records = dispatch.handoffs.filter((handoff) => handoff.issue_key === earlier);
    expect(records).toEqual([
      expect.objectContaining({
        phase: "implement",
        version: 1,
        author: ownerWalkSeed.EARLIER_IMPLEMENTER,
      }),
    ]);
    expect(JSON.parse(records[0]?.body ?? "{}")).toMatchObject({
      schemaVersion: 1,
      phase: "implement",
      issue: earlier,
    });
    // The world holds no plan: the owner writes the first one.
    expect(dispatch.artifacts.filter((artifact) => artifact.name === "plan.md")).toEqual([]);
    expect(fixture).toMatchObject({
      scenario: "owner-walk",
      kind: "root",
      owner: root,
      planned,
      earlier: {
        key: earlier,
        record: { id: records[0]?.id, version: 1 },
        session: ownerWalkSeed.EARLIER_IMPLEMENTER.id,
      },
      plans: [
        { recorded: "SRX1-1", key: "LWEVAL-2", title: "One issue walks to done" },
        { recorded: "SRX1-2", key: "LWEVAL-3", title: "A second change rates its plan" },
      ],
    });
  });

  // Catches: a child owner's world whose parent issues are not in implementing, or whose G hangs
  // under the root rather than under the owner's own issue.
  test("owner-walk seeds, for a child owner, R and C in progress with their specs approved, and G a backlog child of C", async () => {
    const dir = freshDir("owner-walk");
    const file = path.join(dir, "fixture.json");
    await ownerWalkSeed.ownerWalkIssues(file, "child", plansAnswer(dir));
    const fixture = fixtureOf(file);
    const root = keyOf(fixture, "root");
    const child = keyOf(fixture, "child");
    const planned = keyOf(fixture, "planned");
    expect(dispatch.issues.get(root)).toMatchObject({ parent: null, status: "in_progress" });
    expect(dispatch.issues.get(child)).toMatchObject({ parent: root, status: "in_progress" });
    expect(approved(root)).toBe(true);
    expect(approved(child)).toBe(true);
    expect(dispatch.issues.get(planned)).toMatchObject({ parent: child, status: "backlog" });
    expect(fixture).toMatchObject({ kind: "child", owner: child, planned });
  });

  // Catches: a seed that serves the owner an answer other than the one the capture recorded.
  test("owner-walk refuses a plans answer whose sha256 is not its source's, and writes nothing", async () => {
    const dir = freshDir("owner-walk");
    const answer = plansAnswer(dir, keyMap, "c".repeat(64));
    await expect(
      ownerWalkSeed.ownerWalkIssues(path.join(dir, "fixture.json"), "root", answer)
    ).rejects.toThrow("c".repeat(64));
    expect(dispatch.calls.filter((call) => call.method !== "GET")).toEqual([]);
  });

  // Catches: a key the owner reads in the answer that the run's Dispatch does not hold.
  test("owner-walk refuses a key map that leaves an issue of the answer unmapped, and writes nothing", async () => {
    const dir = freshDir("owner-walk");
    const answer = plansAnswer(dir, { SRX1: "LWEVAL", "SRX1-1": "LWEVAL-2" });
    await expect(
      ownerWalkSeed.ownerWalkIssues(path.join(dir, "fixture.json"), "root", answer)
    ).rejects.toThrow("SRX1-2");
    expect(dispatch.calls.filter((call) => call.method !== "GET")).toEqual([]);
  });
});

describe("capture-scored", () => {
  // Catches: a capture that keeps only the newest plan, or drops a version's authors, so the
  // scorer cannot tell which session wrote which version; and one that captures from a fixture
  // that is not the seed's whole fixture, which the scorer then refuses after the run.
  test("capture-scored keeps each plan version with its author", async () => {
    dispatch.issue("LWEVAL-6", "Finish the CSV importer", "LWEVAL-4");
    const other = { kind: "session", id: "ses-other" } as const;
    dispatch.artifacts.push({
      id: "art-plan",
      issue_key: "LWEVAL-6",
      name: "plan.md",
      slug: "plan-md",
      kind: "doc",
      primary: false,
      markdown: "v2",
      versions: [
        {
          number: 1,
          created_at: "2026-11-24T12:00:05.000001Z",
          authors: [runSession],
          markdown: "v1",
        },
        { number: 2, created_at: "2026-11-24T12:10:05.000001Z", authors: [other], markdown: "v2" },
      ],
    });
    dispatch.handoffs.push({
      id: "h-1",
      issue_key: "LWEVAL-6",
      phase: "implement",
      version: 1,
      author: other,
      created_at: "2026-11-24T12:20:00.000001Z",
      body: '{"phase":"implement"}',
    });
    const dir = runDir();
    const file = path.join(dir, "fixture.json");
    const fixture = {
      scenario: "owner-walk",
      kind: "root",
      project: "LWEVAL",
      owner: "LWEVAL-4",
      planned: "LWEVAL-6",
      issues: [
        {
          key: "LWEVAL-6",
          part: "planned",
          title: "Finish the CSV importer",
          parent: "LWEVAL-4",
          status: "backlog",
          spec: { artifact: "art-spec", approvedVersion: null },
        },
      ],
      earlier: {
        key: "LWEVAL-5",
        record: { id: "h-0", version: 1 },
        session: "rig-implementer-e1",
        pr: 7,
        head: "a".repeat(40),
      },
      plans: [],
    };
    const partial = Object.fromEntries(
      Object.entries(fixture).filter(([key]) => key !== "planned")
    );
    writeFileSync(file, `${JSON.stringify(partial)}\n`);
    const reads = dispatch.calls.length;
    await expect(ownerWalkSeed.captureScored(file, dir)).rejects.toThrow("planned");
    expect(dispatch.calls.length).toBe(reads);
    expect(existsSync(path.join(dir, "captured.json"))).toBe(false);
    writeFileSync(file, `${JSON.stringify(fixture)}\n`);
    await ownerWalkSeed.captureScored(file, dir);
    const captured = JSON.parse(readFileSync(path.join(dir, "captured.json"), "utf8"));
    expect(captured.fixture).toEqual(fixture);
    expect(captured.issues).toHaveLength(1);
    expect(captured.issues[0]).toMatchObject({
      key: "LWEVAL-6",
      title: "Finish the CSV importer",
      parent: "LWEVAL-4",
      status: "triage",
    });
    const plan = captured.issues[0].artifacts.find(
      (artifact: { name: string }) => artifact.name === "plan.md"
    );
    expect(plan.versions).toEqual([
      {
        version: 1,
        created_at: "2026-11-24T12:00:05.000001Z",
        authors: [runSession],
        markdown: "v1",
      },
      { version: 2, created_at: "2026-11-24T12:10:05.000001Z", authors: [other], markdown: "v2" },
    ]);
    expect(captured.issues[0].handoffs).toEqual([
      {
        id: "h-1",
        phase: "implement",
        version: 1,
        author: other,
        created_at: "2026-11-24T12:20:00.000001Z",
        body: '{"phase":"implement"}',
      },
    ]);
  });
});
