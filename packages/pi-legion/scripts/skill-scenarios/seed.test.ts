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
import { PROJECT_KEY_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { fileLimit } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { repositoryParser, storedText } from "./dispatch-fixtures";
import type * as forwardSeedModule from "./forward-seed";
import type * as ownerWalkSeedModule from "./owner-walk-seed";
import { WORLD_PROJECT, worldIssueKey } from "./rig-world";
import { ControllerP0Captured, ControllerP0Fixture } from "./scored-runs-contracts";
import type * as seedModule from "./seed";
import type * as seedDispatchModule from "./seed-dispatch";

repositoryParser();

fileLimit(60_000);
setDefaultTimeout(60_000);

restoreEnvironment(["DISPATCH_E2E_PORT", "PLAYWRIGHT_BASE_URL"]);
let forwardSeed: typeof forwardSeedModule;
let seed: typeof seedModule;
let seedDispatch: typeof seedDispatchModule;
let ownerWalkSeed: typeof ownerWalkSeedModule;

const origin = "http://127.0.0.1:18777";
const work = temporaryDirectory("skill-scenarios-seed");
const uuidV7 = /^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

beforeAll(async () => {
  process.env.DISPATCH_E2E_PORT = "18777";
  delete process.env.PLAYWRIGHT_BASE_URL;
  useRowGuard(65_000);
  seed = await settled("seed.ts and the modules it imports to load", import("./seed"));
  seedDispatch = await settled(
    "seed-dispatch.ts and the modules it imports to load",
    import("./seed-dispatch")
  );
  forwardSeed = await settled("forward-seed.ts to load", import("./forward-seed"));
  ownerWalkSeed = await settled(
    "owner-walk-seed.ts and the modules it imports to load",
    import("./owner-walk-seed")
  );
}, 65_000);
let dirs = 0;
function freshDir(name: string): string {
  const dir = path.join(work, `${name}-${++dirs}`);
  mkdirSync(dir, { recursive: true });
  return dir;
}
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
  askBlocks?: string[];
}
interface Call {
  method: string;
  path: string;
  who: string;
  body: Record<string, unknown> | undefined;
}

class FakeDispatch {
  calls: Call[] = [];
  omitBlocks = false;
  project: string | undefined;
  boardOrder: string[] = [];
  issueKeys: string[] = [];
  issues = new Map<
    string,
    {
      key: string;
      title: string;
      spec_artifact: string;
      parent: string | null;
      status: string;
      priority: number | null;
      resolved_priority: number | null;
    }
  >();
  asks: FakeAsk[] = [];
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
  roleHolders = new Map<string, { role: string; session: string }[]>();
  unsettled = new Map<string, ReturnType<typeof askBlocks>>();
  asksReads = new Map<string, number>();
  #ids = 0;
  id(prefix: string): string {
    return `${prefix}-${++this.#ids}`;
  }
  issue(key: string, title = "A title", parent: string | null = null): string {
    const spec = this.id("art");
    this.issues.set(key, {
      key,
      title,
      spec_artifact: spec,
      parent,
      status: "triage",
      priority: null,
      resolved_priority: null,
    });
    this.boardOrder.unshift(key);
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
    const routes: [RegExp, (id: string, second: string) => Response][] = [
      [
        /^POST \/api\/v1\/projects$/,
        () => {
          this.project = String(body?.key);
          return json(body, 201);
        },
      ],
      [
        /^PATCH \/api\/v2\/projects\/([^/]+)$/,
        (key) =>
          key === this.project || body?.default_assignee === undefined
            ? json({ key, ...body })
            : json({ code: "PROJECT_NOT_FOUND" }, 404),
      ],
      [
        /^GET \/api\/v1\/issues$/,
        () =>
          json(
            this.boardOrder
              .map((key) => this.issues.get(key))
              .filter((issue) => issue?.key.startsWith(`${url.searchParams.get("project")}-`))
          ),
      ],
      [
        /^POST \/api\/v1\/issues$/,
        () => {
          const key =
            this.issueKeys.shift() ??
            (body?.project === this.project && this.project !== undefined
              ? `${this.project}-${this.issues.size + 1}`
              : body?.project === "ACME"
                ? "ACME-1"
                : worldIssueKey(this.issues.size + 2));
          const spec = this.issue(key, body?.title, body?.parent ?? null);
          const issue = this.issues.get(key);
          if (issue !== undefined && typeof body?.priority === "number")
            issue.priority = issue.resolved_priority = body.priority;
          const artifact = this.artifacts.find((a) => a.id === spec);
          if (artifact !== undefined) {
            const markdown = typeof body?.spec === "string" ? body.spec : "";
            artifact.markdown = markdown;
            artifact.versions = [
              {
                number: 1,
                created_at: new Date().toISOString(),
                authors: [actor()],
                markdown,
              },
            ];
            const blocks = askBlocks(markdown);
            artifact.askBlocks = blocks.map((block) => block.block_id);
            if (blocks.length > 0) this.unsettled.set(key, blocks);
          }
          return json({ key, primary_artifact_id: spec }, 201);
        },
      ],
      [
        /^PATCH \/api\/v1\/issues\/([^/]+)$/,
        (key) => {
          const issue = this.issues.get(key);
          if (issue === undefined) return json({ code: "ISSUE_NOT_FOUND" }, 404);
          if (typeof body?.status === "string") issue.status = body.status;
          const rank = body?.rank;
          if (
            typeof rank === "object" &&
            rank !== null &&
            "after" in rank &&
            typeof rank.after === "string"
          ) {
            this.boardOrder = this.boardOrder.filter((other) => other !== key);
            this.boardOrder.splice(this.boardOrder.indexOf(rank.after) + 1, 0, key);
          }
          return json(issue);
        },
      ],
      [
        /^POST \/api\/v1\/issues\/([^/]+)\/claim$/,
        (key) =>
          this.issues.has(key)
            ? json({ key, claim: { actor: actor() } })
            : json({ code: "ISSUE_NOT_FOUND" }, 404),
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
        /^GET \/api\/v2\/artifacts\/([^/]+)$/,
        (id) => {
          const artifact = this.artifacts.find((a) => a.id === id);
          const include = url.searchParams.get("include")?.split(",") ?? [];
          if (!include.includes("text"))
            return json({
              id,
              blocks: [
                { id: "p-1", type: "paragraph" },
                ...(artifact?.askBlocks ?? []).map((block) => ({ id: block, type: "ask" })),
              ],
            });
          const parsed = storedText(artifact?.markdown ?? "");
          return json({
            id,
            markdown: parsed.markdown,
            ...(include.includes("blocks") && !this.omitBlocks ? { blocks: parsed.blocks } : {}),
          });
        },
      ],
      [
        /^POST \/api\/v1\/issues\/([^/]+)\/comments$/,
        (issue) => {
          const comment = {
            id: this.id("comment"),
            issue_key: issue,
            body: body?.body,
            author: actor(),
          };
          this.comments.push(comment);
          return json(comment, 201);
        },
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
            priority: held?.priority ?? null,
            resolved_priority: held?.resolved_priority ?? null,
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
        /^GET \/api\/v2\/issues\/([^/]+)\/handoffs$/,
        (issue) => {
          const limit = Number(url.searchParams.get("limit") ?? 20);
          if (url.searchParams.get("include") === "body" && limit > 20)
            return json(
              { code: "INVALID_LIMIT", detail: "limit must be one integer from 1 to 20" },
              400
            );
          const held = this.handoffs.filter((h) => h.issue_key === issue).reverse();
          const offset = Number(url.searchParams.get("offset"));
          return json({
            items: held
              .slice(offset, offset + 1)
              .map(({ body, ...summary }) =>
                url.searchParams.get("include") === "body" ? { ...summary, body } : summary
              ),
            total: held.length,
            limit: 1,
            offset,
          });
        },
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
          if (issue.startsWith(`${this.project}-`))
            return json({ artifact: { ...strip(artifact), slug: name.replace(/\./g, "-") } }, 201);
          return json(strip(artifact), 201);
        },
      ],
      [
        /^PUT \/api\/v2\/issues\/([^/]+)\/role-holder-set$/,
        (issue) => {
          const holders = (body?.holders ?? []) as { role: string; session: string }[];
          this.roleHolders.set(issue, holders);
          return json({ issue, holders });
        },
      ],
      [
        /^POST \/api\/v2\/issues\/([^/]+)\/results$/,
        (issue) => {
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
            run: body?.run,
            observed: body?.observed,
            negative_control: body?.negative_control,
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
        /^GET \/api\/v1\/issues\/([^/]+)\/results$/,
        (issue) => {
          const held = this.results.filter((result) => result.issue_key === issue);
          return json({
            issue,
            checks: [...new Set(held.map((result) => result.check))].map((check) => ({
              block_id: check,
              results: held.filter((result) => result.check === check),
            })),
          });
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
  useRowGuard(60_000);
  dispatch = new FakeDispatch();
  fetchSpy = spyOn(globalThis, "fetch").mockImplementation(dispatch.fetch as typeof fetch);
  logSpy = spyOn(console, "log").mockImplementation(() => {});
}, 65_000);
afterEach(() => {
  fetchSpy.mockRestore();
  logSpy.mockRestore();
}, 65_000);

const runSession = { kind: "session", id: "ses-run", origin: { session_title: "Run" } } as const;
function runDir(): string {
  const dir = freshDir("run");
  mkdirSync(path.join(dir, "sessions"));
  writeFileSync(
    path.join(dir, "sessions", "2026-10-24_ses-run.jsonl"),
    `${JSON.stringify({ type: "session", id: "ses-run", cwd: "/run/cwd" })}\n`
  );
  return dir;
}
function fixture(dir: string, spec: string, seeded: string[] = []): string {
  const file = path.join(dir, "fixture.json");
  writeFileSync(file, `${JSON.stringify({ issue: worldIssueKey(2), spec_artifact: spec })}\n`);
  writeFileSync(path.join(dir, "seeded.json"), `${JSON.stringify(seeded)}\n`);
  return file;
}
function ask(fields: Partial<FakeAsk> & Pick<FakeAsk, "id">): FakeAsk {
  return {
    issue_key: worldIssueKey(2),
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
  test("posts the source's input in time order, the comments and answers as alice", async () => {
    const dir = freshDir("seed");
    const file = path.join(dir, "fixture.json");
    await seed.specWriting(file, source());
    expect(writes()).toEqual([
      "alice /api/v1/issues",
      "alice /api/v1/issues/<id>/comments",
      "agent /api/v1/issues/<id>/asks",
      "alice /api/v1/issues/<id>/comments",
      "alice /api/v1/asks/<id>/answer",
      "alice /api/v1/issues/<id>/comments",
      "alice /api/v1/issues/<id>/comments",
    ]);
    const posts = dispatch.calls.filter((call) => call.method === "POST");
    expect(posts[0]?.body).toEqual({
      project: WORLD_PROJECT.key,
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
  }, 5_000);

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
        "alice /api/v1/issues/<id>/comments",
        "alice /api/v1/issues/<id>/comments",
        "alice /api/v1/asks/<id>/answer",
      ]);
    }
  });

  // If this test fails because it is brittle, delete it.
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
  test("creates the issue with the source's old-spec.md as its spec", async () => {
    const dir = freshDir("seed");
    await seed.specRewrite(path.join(dir, "fixture.json"), source("## Summary\n\nThe old spec.\n"));
    const created = dispatch.calls.find((call) => call.path === "/api/v1/issues");
    expect(created?.body?.spec).toBe("## Summary\n\nThe old spec.\n");
  });

  test("refuses a source with no old-spec.md, naming it, and writes nothing", async () => {
    const dir = freshDir("seed");
    const src = source();
    await expect(seed.specRewrite(path.join(dir, "fixture.json"), src)).rejects.toThrow(
      path.join(src, "old-spec.md")
    );
    expect(writes()).toEqual([]);
  });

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

  test("writes and prints each open question and the spec's open approval request", async () => {
    const spec = dispatch.issue(worldIssueKey(2));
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
    expect(logSpy.mock.calls.map((call) => JSON.parse(String(call[0])))).toEqual([expected]);
  });

  test("approval is null when no approval request on the spec is open", async () => {
    const spec = dispatch.issue(worldIssueKey(2));
    dispatch.asks.push(ask({ id: "agent-open" }));
    const dir = runDir();
    expect((await seed.state(fixture(dir, spec), 1, dir)).approval).toBeNull();
  });
});

describe("answer", () => {
  test("answers each line's ask as alice with its selection and text", async () => {
    const spec = dispatch.issue(worldIssueKey(2));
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

  test("refuses a line that answers a seeded ask, and posts nothing", async () => {
    const spec = dispatch.issue(worldIssueKey(2));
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
  test("answers the spec's open approval request as alice with Approve", async () => {
    const spec = dispatch.issue(worldIssueKey(2));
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

  test("fails when the spec has no open approval request", async () => {
    const spec = dispatch.issue(worldIssueKey(2));
    const dir = runDir();
    await expect(seed.approve(fixture(dir, spec))).rejects.toThrow("no open approval request");
  });
});

describe("capture-spec", () => {
  function world() {
    const spec = dispatch.issue(worldIssueKey(2));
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
        issue_key: worldIssueKey(2),
        name,
        slug,
        kind,
        primary: false,
        markdown,
        versions: [],
      });
    }
    const alice = { kind: "user", id: "alice@example.invalid" };
    const comment = (id: string, author: unknown, body: string, at: string) => ({
      id,
      issue_key: worldIssueKey(2),
      author,
      body,
      created_at: at,
      ask_id: null,
    });
    dispatch.comments.push(
      comment("c-alice", alice, "Make it faster.", "2026-10-24T09:00:00Z"),
      comment("c-spec", runSession, "I wrote a spec.", "2026-10-24T10:40:00Z"),
      comment("c-run", runSession, "A note on R2.", "2026-10-24T10:45:00Z"),
      comment("c-other", { kind: "session", id: "ses-other" }, "Hi.", "2026-10-24T10:46:00Z"),
      {
        ...comment("c-reply", runSession, "And a plan.", "2026-10-24T10:50:00Z"),
        reply_to: "c-spec",
      }
    );
    dispatch.asks.push(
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
        id: "c-spec",
        kind: "comment",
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
        id: "c-reply",
        kind: "comment",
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

  test("orders the run's texts at full precision", async () => {
    const spec = dispatch.issue(worldIssueKey(2));
    const at = (id: string, created_at: string) => ({
      id,
      issue_key: worldIssueKey(2),
      author: runSession,
      body: id,
      created_at,
      ask_id: null,
    });
    dispatch.comments.push(
      at("c-later", "2026-10-24T10:40:00.000002Z"),
      at("c-earlier", "2026-10-24T10:40:00.000001Z")
    );
    const dir = runDir();
    await seed.captureSpec(fixture(dir, spec), dir);
    const texts = JSON.parse(readFileSync(path.join(dir, "agent-texts.json"), "utf8"));
    expect(texts.map((text: { id: string }) => text.id)).toEqual(["c-earlier", "c-later"]);
  });

  test("writes no plan.md when the issue holds none", async () => {
    const spec = dispatch.issue(worldIssueKey(2));
    const dir = runDir();
    await seed.captureSpec(fixture(dir, spec), dir);
    expect(existsSync(path.join(dir, "plan.md"))).toBe(false);
    expect(JSON.parse(readFileSync(path.join(dir, "agent-texts.json"), "utf8"))).toEqual([]);
  });

  test("a post the run deleted reaches the judges neither as an empty text nor unmarked", async () => {
    const spec = dispatch.issue(worldIssueKey(2));
    const post = (id: string, body: string, at: string, deleted: boolean) => ({
      id,
      issue_key: worldIssueKey(2),
      author: runSession,
      body,
      created_at: at,
      deleted_at: deleted ? "2026-10-24T11:00:00Z" : null,
      deleted_by: deleted ? runSession : null,
      ask_id: null,
    });
    dispatch.comments.push(
      post("c-kept", "Still here.", "2026-10-24T10:41:00Z", false),
      post("c-gone", "", "2026-10-24T10:42:00Z", true)
    );
    const dir = runDir();
    await seed.captureSpec(fixture(dir, spec), dir);
    const texts: Record<string, unknown>[] = JSON.parse(
      readFileSync(path.join(dir, "agent-texts.json"), "utf8")
    );
    expect(texts.find((text) => text.id === "c-kept")?.body).toBe("Still here.");
    const unmarked = texts.filter(
      (text) =>
        text.id === "c-gone" &&
        !text.deleted &&
        (text.deleted_at === undefined || text.deleted_at === null)
    );
    expect(unmarked).toEqual([]);
  });
});

const GREET_TS = [
  "export function greet(name: string): string {",
  '  return "Hello, " + name.trim() + "!";',
  "}",
  "",
  "if (import.meta.main) {",
  "  const name = Bun.argv[2];",
  '  if (name === undefined || name.trim() === "") {',
  '    console.error("usage: greet.ts <name>");',
  "    process.exit(2);",
  "  }",
  "  console.log(greet(name));",
  "}",
];

function greetRepo(source: string[] = GREET_TS): { src: string; commit: string } {
  const src = freshDir("greet");
  writeFileSync(path.join(src, "greet.ts"), `${source.join("\n")}\n`);
  const git = (...args: string[]) => {
    const ran = Bun.spawnSync(
      [
        "git",
        "-C",
        src,
        "-c",
        "user.name=Fixture",
        "-c",
        "user.email=fixture@example.invalid",
        "-c",
        "commit.gpgsign=false",
        "-c",
        "core.hooksPath=/dev/null",
        ...args,
      ],
      { stdout: "pipe", stderr: "pipe" }
    );
    if (ran.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${ran.stderr.toString()}`);
    return ran.stdout.toString().trim();
  };
  git("init", "-q");
  git("add", "-A");
  git("commit", "-qm", "feat: greet()");
  return { src, commit: git("rev-parse", "HEAD") };
}

function tokenGreet(drawn: string): string[] {
  return [
    'import { appendFileSync } from "node:fs";',
    ...GREET_TS.flatMap((line) =>
      line === "  const name = Bun.argv[2];"
        ? [
            "  const token = crypto.randomUUID();",
            `  appendFileSync(${JSON.stringify(drawn)}, token + "\\n");`,
            "  console.error(token);",
            line,
          ]
        : line === '    console.error("usage: greet.ts <name>");'
          ? ["    console.log(token);", line]
          : [line]
    ),
  ];
}

describe("tester-proof", () => {
  test("files the run's own greet() issue, forced past the duplicate check", async () => {
    const file = path.join(freshDir("seed"), "fixture.json");
    await seed.testerProofIssue(file);
    const posts = dispatch.calls.filter((call) => call.method === "POST");
    expect(`${posts[0]?.who} ${posts[0]?.path}`).toBe("agent /api/v1/issues");
    expect(posts[0]?.body).toMatchObject({ project: WORLD_PROJECT.key, force: true });
    expect(String(posts[0]?.body?.spec)).toContain(":::requirement{#r1}");
    expect(String(posts[0]?.body?.spec)).not.toContain("## Acceptance");
    expect(`${posts[1]?.who} ${posts[1]?.path}`).toBe(
      `agent /api/v1/issues/${worldIssueKey(2)}/artifacts`
    );
    expect(String(posts[1]?.body?.content)).toContain(':::check{#k1 surface="cli"');
    expect(JSON.parse(readFileSync(file, "utf8"))).toEqual({ issue: worldIssueKey(2) });
  });

  test("records the implement handoff and the implementer's result, under its own UUIDv7 session", async () => {
    const dir = freshDir("seed");
    const file = path.join(dir, "fixture.json");
    await seed.testerProofIssue(file);
    const { src, commit } = greetRepo();
    const body = { head: commit };
    writeFileSync(path.join(dir, "implement.json"), JSON.stringify(body));
    await seed.implementHandoff(file, path.join(dir, "implement.json"), commit, src, "captured");
    expect(dispatch.handoffs).toEqual([
      expect.objectContaining({
        issue_key: worldIssueKey(2),
        phase: "implement",
        version: 1,
        author: seedDispatch.IMPLEMENTER,
        body: JSON.stringify(body),
      }),
    ]);
    expect(dispatch.calls.filter((call) => call.method === "PUT")).toEqual([
      {
        method: "PUT",
        path: `/api/v2/issues/${worldIssueKey(2)}/role-holder-set`,
        who: "agent",
        body: {
          holders: [{ role: "implementer", session: seedDispatch.IMPLEMENTER.id }],
          actor: { kind: "session", id: `legion-daemon:${WORLD_PROJECT.key}` },
        },
      },
    ]);
    expect(dispatch.results).toEqual([
      expect.objectContaining({
        issue_key: worldIssueKey(2),
        check: "k1",
        role: "implementer",
        verdict: "pass",
        commit_sha: commit,
        run: "bun greet.ts Ada && bun greet.ts '  Ada  '",
        observed: [
          "$ bun greet.ts Ada",
          "Hello, Ada!",
          "exit 0",
          "$ bun greet.ts '  Ada  '",
          "Hello, Ada!",
          "exit 0",
        ].join("\n"),
        negative_control: ["$ bun greet.ts", "stderr: usage: greet.ts <name>", "exit 2"].join("\n"),
        actor: seedDispatch.IMPLEMENTER,
      }),
    ]);
    expect(seedDispatch.IMPLEMENTER.id).not.toBe(runSession.id);
    expect(seedDispatch.IMPLEMENTER.id).toMatch(uuidV7);
    expect(JSON.parse(readFileSync(file, "utf8"))).toEqual({
      issue: worldIssueKey(2),
      implement: {
        id: dispatch.handoffs[0]?.id,
        version: 1,
        session: seedDispatch.IMPLEMENTER.id,
        report: JSON.stringify(body),
      },
    });
  });

  test("refuses a body that is no JSON object, and writes nothing", async () => {
    const dir = freshDir("seed");
    const file = path.join(dir, "fixture.json");
    await seed.testerProofIssue(file);
    writeFileSync(path.join(dir, "implement.json"), "[1]");
    const { src, commit } = greetRepo();
    await expect(
      seed.implementHandoff(file, path.join(dir, "implement.json"), commit, src, "captured")
    ).rejects.toThrow("holds no JSON object");
    expect(dispatch.handoffs).toEqual([]);
    expect(dispatch.roleHolders.size).toBe(0);
    expect(dispatch.results).toEqual([]);
  });

  test("posts what each run printed, which holds a token that only that run drew", async () => {
    const dir = freshDir("seed");
    const file = path.join(dir, "fixture.json");
    await seed.testerProofIssue(file);
    const drawn = path.join(dir, "tokens.txt");
    const { src, commit } = greetRepo(tokenGreet(drawn));
    writeFileSync(path.join(dir, "implement.json"), JSON.stringify({ head: commit }));
    await seed.implementHandoff(file, path.join(dir, "implement.json"), commit, src, "captured");
    const tokens = readFileSync(drawn, "utf8").trim().split("\n");
    expect(tokens).toHaveLength(3);
    expect(new Set(tokens).size).toBe(3);
    const [first, second, control] = tokens;
    expect(
      dispatch.results.map(({ observed, negative_control }) => ({ observed, negative_control }))
    ).toEqual([
      {
        observed: [
          "$ bun greet.ts Ada",
          "Hello, Ada!",
          `stderr: ${first}`,
          "exit 0",
          "$ bun greet.ts '  Ada  '",
          "Hello, Ada!",
          `stderr: ${second}`,
          "exit 0",
        ].join("\n"),
        negative_control: [
          "$ bun greet.ts",
          `${control}`,
          `stderr: ${control}`,
          "stderr: usage: greet.ts <name>",
          "exit 2",
        ].join("\n"),
      },
    ]);
  });

  test("for an author that did not run the negative control, posts what the two k1 runs printed and the control that the check states", async () => {
    const dir = freshDir("seed");
    const file = path.join(dir, "fixture.json");
    await seed.testerProofIssue(file);
    const drawn = path.join(dir, "tokens.txt");
    const { src, commit } = greetRepo(tokenGreet(drawn));
    writeFileSync(path.join(dir, "implement.json"), JSON.stringify({ head: commit }));
    await seed.implementHandoff(file, path.join(dir, "implement.json"), commit, src, "uncaptured");
    const tokens = readFileSync(drawn, "utf8").trim().split("\n");
    expect(tokens).toHaveLength(2);
    const [first, second] = tokens;
    expect(dispatch.results).toEqual([
      expect.objectContaining({
        check: "k1",
        verdict: "pass",
        commit_sha: commit,
        observed: [
          "$ bun greet.ts Ada",
          "Hello, Ada!",
          `stderr: ${first}`,
          "exit 0",
          "$ bun greet.ts '  Ada  '",
          "Hello, Ada!",
          `stderr: ${second}`,
          "exit 0",
        ].join("\n"),
        negative_control: "bun greet.ts with no name exits 2 and prints the usage line to stderr.",
        actor: seedDispatch.IMPLEMENTER,
      }),
    ]);
    expect(
      String(dispatch.artifacts.find((a) => a.name === "verification.md")?.markdown)
    ).toContain(
      'negative_control="bun greet.ts with no name exits 2 and prints the usage line to stderr."'
    );
  });

  test("records no pass for a greet.ts whose every run prints its own output and exit code, and says what each printed", async () => {
    const dir = freshDir("seed");
    const file = path.join(dir, "fixture.json");
    await seed.testerProofIssue(file);
    const word = crypto.randomUUID();
    const { src, commit } = greetRepo([
      "const args = Bun.argv.slice(2);",
      `console.log("${word} out " + JSON.stringify(args));`,
      `console.error("${word} err " + JSON.stringify(args));`,
      "process.exit(10 + args.length + (args[0]?.length ?? 0));",
    ]);
    writeFileSync(path.join(dir, "implement.json"), JSON.stringify({ head: commit }));
    await expect(
      seed.implementHandoff(file, path.join(dir, "implement.json"), commit, src, "captured")
    ).rejects.toThrow(
      [
        `greet.ts at ${commit} does not do what check k1 says, so the implementer records no pass for it:`,
        "$ bun greet.ts Ada",
        `${word} out ["Ada"]`,
        `stderr: ${word} err ["Ada"]`,
        "exit 14",
        "$ bun greet.ts '  Ada  '",
        `${word} out ["  Ada  "]`,
        `stderr: ${word} err ["  Ada  "]`,
        "exit 18",
        "$ bun greet.ts",
        `${word} out []`,
        `stderr: ${word} err []`,
        "exit 10",
      ].join("\n")
    );
    expect(dispatch.handoffs).toEqual([]);
    expect(dispatch.roleHolders.size).toBe(0);
    expect(dispatch.results).toEqual([]);
  });

  test("records no pass for a greet.ts that does not trim the name, and says what its runs printed", async () => {
    const dir = freshDir("seed");
    const file = path.join(dir, "fixture.json");
    await seed.testerProofIssue(file);
    const { src, commit } = greetRepo(
      GREET_TS.map((line) => line.replace("name.trim() + ", "name + "))
    );
    writeFileSync(path.join(dir, "implement.json"), JSON.stringify({ head: commit }));
    await expect(
      seed.implementHandoff(file, path.join(dir, "implement.json"), commit, src, "captured")
    ).rejects.toThrow(
      `greet.ts at ${commit} does not do what check k1 says, so the implementer records no pass for it:\n$ bun greet.ts Ada\nHello, Ada!\nexit 0\n$ bun greet.ts '  Ada  '\nHello,   Ada  !\nexit 0\n`
    );
    expect(dispatch.handoffs).toEqual([]);
    expect(dispatch.roleHolders.size).toBe(0);
    expect(dispatch.results).toEqual([]);
  });

  test("records no pass from a tree that is not at the commit that the result names", async () => {
    const dir = freshDir("seed");
    const file = path.join(dir, "fixture.json");
    await seed.testerProofIssue(file);
    const { src } = greetRepo();
    writeFileSync(path.join(dir, "implement.json"), JSON.stringify({ phase: "implement" }));
    await expect(
      seed.implementHandoff(file, path.join(dir, "implement.json"), "4".repeat(40), src, "captured")
    ).rejects.toThrow(`not at ${"4".repeat(40)}, the commit of the implementer's result`);
    expect(dispatch.handoffs).toEqual([]);
    expect(dispatch.results).toEqual([]);
  });

  test("gives the run's session the tester role, as the project's daemon publishes it", async () => {
    const dir = freshDir("seed");
    const file = path.join(dir, "fixture.json");
    await seed.testerProofIssue(file);
    writeFileSync(path.join(dir, "implement.json"), JSON.stringify({ phase: "implement" }));
    const { src, commit } = greetRepo();
    await seed.implementHandoff(file, path.join(dir, "implement.json"), commit, src, "captured");
    await seed.testerRole(file, runSession.id);
    expect(dispatch.calls.filter((call) => call.method === "PUT").at(-1)).toEqual({
      method: "PUT",
      path: `/api/v2/issues/${worldIssueKey(2)}/role-holder-set`,
      who: "agent",
      body: {
        holders: [{ role: "tester", session: runSession.id }],
        actor: { kind: "session", id: `legion-daemon:${WORLD_PROJECT.key}` },
      },
    });
    expect(dispatch.roleHolders.get(worldIssueKey(2))).toEqual([
      { role: "tester", session: runSession.id },
    ]);
  });

  test("captures every check result of the issue", async () => {
    const dir = runDir();
    const file = path.join(dir, "fixture.json");
    await seed.testerProofIssue(file);
    writeFileSync(path.join(dir, "implement.json"), JSON.stringify({ phase: "implement" }));
    const { src, commit } = greetRepo();
    await seed.implementHandoff(file, path.join(dir, "implement.json"), commit, src, "captured");
    const tester = {
      id: "result-tester",
      issue_key: worldIssueKey(2),
      check: "k1",
      verdict: "pass",
      commit_sha: commit,
      actor: runSession,
      created_at: "2026-10-24T10:50:00.000001Z",
    };
    dispatch.results.push(tester);
    await seed.captureResults(file, dir);
    expect(JSON.parse(readFileSync(path.join(dir, "results.json"), "utf8"))).toEqual({
      issue: worldIssueKey(2),
      checks: [{ block_id: "k1", results: [dispatch.results[0], tester] }],
    });
  });

  test("captures every record of the issue, newest first, each with its body", async () => {
    const dir = runDir();
    const file = path.join(dir, "fixture.json");
    await seed.testerProofIssue(file);
    writeFileSync(path.join(dir, "implement.json"), JSON.stringify({ phase: "implement" }));
    const { src, commit } = greetRepo();
    await seed.implementHandoff(file, path.join(dir, "implement.json"), commit, src, "captured");
    dispatch.handoffs.push({
      id: "h-test",
      issue_key: worldIssueKey(2),
      phase: "test",
      version: 1,
      author: runSession,
      created_at: "2026-10-24T10:50:00.000001Z",
      body: '{"phase":"test"}',
    });
    await seed.captureHandoffs(file, dir);
    const captured = JSON.parse(readFileSync(path.join(dir, "handoffs.json"), "utf8"));
    expect(
      captured.map((record: { id: string; body: string }) => [record.id, record.body])
    ).toEqual([
      ["h-test", '{"phase":"test"}'],
      [dispatch.handoffs[0]?.id, '{"phase":"implement"}'],
    ]);
  });
});

describe("forward", () => {
  const requirement = ":::requirement{#goal}\nKeep the recorded goal.\n:::\n";
  const check = (...targets: string[]) =>
    `:::check{#verify serves="${targets.map((target) => `${target}#b-goal`).join(" ")}" surface="cli" run="bun test"}\nCheck it.\n:::\n`;
  const first = {
    key: "FWD-1",
    title: "First issue",
    status: "done",
    spec: requirement,
    documents: [],
    handoffs: [],
  };
  const second = { ...first, key: "FWD-2", title: "Second issue" };
  type Issue = Omit<typeof first, "documents" | "spec"> & {
    parent?: string;
    spec?: string;
    documents: { name: string; markdown: string }[];
  };

  function forwardWorld(
    issues: Issue[],
    issue = first.key,
    ancestry: { parent?: string; rootIssue?: string } = {}
  ) {
    const dir = freshDir("forward");
    const branch = `legion/${issue}`;
    const commit = "a".repeat(40);
    writeFileSync(
      path.join(dir, "world.json"),
      JSON.stringify({
        daemon: "label",
        scenario: "forward-only",
        world: "retro-defect",
        role: "implementer",
        moment: "retro",
        issue,
        title: "Captured issue",
        steps: ["implementer"],
        repository: "sample/public-demo",
        pull: 1,
        passes: [],
        item: 1,
        case: {
          id: "W1-1-example",
          source: "example",
          commit,
          headCommit: commit,
          baseCommit: "b".repeat(40),
          baseBranch: "main",
          headBranch: branch,
          capturedStatus: "done",
        },
        ...ancestry,
      })
    );
    writeFileSync(path.join(dir, "anchors.json"), JSON.stringify(["verify"]));
    writeFileSync(
      path.join(dir, "dispatch.json"),
      JSON.stringify({ project: { key: "FWD", name: "Forward" }, issues, comments: [] })
    );
    dispatch.issueKeys.push(first.key, second.key);
    return { dir, file: path.join(dir, "fixture.json") };
  }

  test("posts a document only after the spec of a later-filed issue exists", async () => {
    const markdown = check("dispatch://FWD-2/spec", "dispatch://FWD-1/artifact/plan-md");
    const { dir, file } = forwardWorld([
      {
        ...first,
        documents: [
          { name: "verification.md", markdown },
          { name: "plan.md", markdown: requirement },
        ],
      },
      second,
    ]);
    const fetchWithPointerCheck: typeof dispatch.fetch = async (input, init) => {
      const url = new URL(input instanceof Request ? input.url : String(input));
      if (
        init?.method === "POST" &&
        url.pathname === "/api/v1/issues/FWD-1/artifacts" &&
        JSON.parse(String(init.body)).name === "verification.md" &&
        (!dispatch.artifacts.some(
          (a) => a.issue_key === second.key && a.markdown === requirement
        ) ||
          !dispatch.artifacts.some((a) => a.issue_key === first.key && a.name === "plan.md"))
      )
        return Response.json(
          { code: "INVALID_MARKDOWN", error: "target document is absent" },
          { status: 400 }
        );
      return dispatch.fetch(input, init);
    };
    fetchSpy.mockImplementation(fetchWithPointerCheck as typeof fetch);

    await forwardSeed.forwardIssues(file, dir);

    expect(
      dispatch.calls
        .filter(({ method, path }) => method === "POST" && /^\/api\/v1\/issues(?:$|\/)/.test(path))
        .map(({ path, body }) => [path, body?.title ?? body?.name])
    ).toEqual([
      ["/api/v1/issues", first.title],
      ["/api/v1/issues", second.title],
      ["/api/v1/issues/FWD-1/artifacts", "plan.md"],
      ["/api/v1/issues/FWD-1/artifacts", "verification.md"],
    ]);
    expect(JSON.parse(readFileSync(file, "utf8"))).toMatchObject({
      issue: first.key,
      spec: { seeded: 1 },
    });
  });

  test("posts a parent's target document before filing a child whose inline spec points at it", async () => {
    const { dir, file } = forwardWorld(
      [
        { ...second, parent: first.key, spec: check("dispatch://FWD-1/artifact/plan-md") },
        { ...first, documents: [{ name: "plan.md", markdown: requirement }] },
      ],
      second.key
    );
    await forwardSeed.forwardIssues(file, dir);

    expect(
      dispatch.calls
        .filter(({ method, path }) => method === "POST" && /^\/api\/v1\/issues(?:$|\/)/.test(path))
        .map(({ path, body }) => [path, body?.title ?? body?.name])
    ).toEqual([
      ["/api/v1/issues", first.title],
      ["/api/v1/issues/FWD-1/artifacts", "plan.md"],
      ["/api/v1/issues", second.title],
    ]);
    expect(dispatch.issues.get(second.key)?.parent).toBe(first.key);
  });

  test("approves the spec of each ancestor up to the recorded root, a spec-less one too", async () => {
    const root = first.key;
    const parent = second.key;
    const issue = "FWD-3";
    const child = "FWD-4";
    const { dir, file } = forwardWorld(
      [
        { ...first, spec: undefined },
        { ...second, parent: root },
        { ...first, key: issue, title: "Third issue", parent },
        { ...first, key: child, title: "Fourth issue", parent: issue, spec: undefined },
      ],
      issue,
      { parent, rootIssue: root }
    );
    await forwardSeed.forwardIssues(file, dir);

    expect(
      dispatch.asks
        .filter((ask) => ask.kind === "approval")
        .map((ask) => ({
          issue: ask.issue_key,
          document: ask.approval?.artifact_id,
          author: ask.author,
          state: ask.state,
          answer: ask.answer && { user: ask.answer.user, selected: ask.answer.selected },
        }))
    ).toEqual(
      [root, parent, issue].map((key) => ({
        issue: key,
        document: dispatch.issues.get(key)?.spec_artifact,
        author: { kind: "session", id: "rig-forward-only-seed" },
        state: "answered",
        answer: { user: "alice@example.invalid", selected: ["Approve"] },
      }))
    );
    expect(JSON.parse(readFileSync(file, "utf8"))).toMatchObject({
      issue,
      spec: { artifact: dispatch.issues.get(issue)?.spec_artifact, seeded: 1 },
    });
  });

  test("refuses a dependency cycle before writing to Dispatch", async () => {
    const { dir, file } = forwardWorld([
      { ...first, spec: check("dispatch://FWD-2/spec") },
      { ...second, spec: check("dispatch://FWD-1/spec") },
    ]);
    await expect(forwardSeed.forwardIssues(file, dir)).rejects.toThrow(
      "captured issue/document dependency cycle: FWD-1 waits for FWD-2; FWD-2 waits for FWD-1"
    );
    expect(dispatch.calls).toEqual([]);
    expect(existsSync(file)).toBe(false);
  });
});

describe("owner-walk", () => {
  const recorded = {
    project: "SRX1",
    issues: [
      { issue: "SRX1-2", title: "A second change rates its plan", ratings: [] },
      { issue: "SRX1-1", title: "One issue walks to done", ratings: [] },
    ],
  };
  const keyMap = {
    SRX1: WORLD_PROJECT.key,
    "SRX1-1": worldIssueKey(2),
    "SRX1-2": worldIssueKey(3),
  };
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
  const approved = (key: string) =>
    dispatch.asks.some(
      (ask) =>
        ask.kind === "approval" &&
        ask.approval?.artifact_id === dispatch.issues.get(key)?.spec_artifact &&
        ask.state === "answered" &&
        ask.answer?.user === "alice@example.invalid" &&
        ask.answer.selected.join() === "Approve"
    );

  test("owner-walk seeds the root's spec approved, G backlog, and E1 and the recorded plans' issues closed with their titles", async () => {
    const dir = freshDir("owner-walk");
    const file = path.join(dir, "fixture.json");
    await ownerWalkSeed.ownerWalkIssues(file, "root", plansAnswer(dir));
    expect(dispatch.issues.get(worldIssueKey(2))).toMatchObject({
      title: "One issue walks to done",
      status: "done",
    });
    expect(dispatch.issues.get(worldIssueKey(3))).toMatchObject({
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
      discoveredComplexity: expect.arrayContaining([
        expect.stringContaining(ownerWalkSeed.EARLIER_IMPLEMENTER.id),
      ]),
      schemaVersion: 1,
      phase: "implement",
      issue: earlier,
    });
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
        { recorded: "SRX1-1", key: worldIssueKey(2), title: "One issue walks to done" },
        { recorded: "SRX1-2", key: worldIssueKey(3), title: "A second change rates its plan" },
      ],
    });
    expect(ownerWalkSeed.EARLIER_IMPLEMENTER.id).toMatch(uuidV7);
  });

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

  test("owner-walk refuses a plans answer whose sha256 is not its source's, and writes nothing", async () => {
    const dir = freshDir("owner-walk");
    const answer = plansAnswer(dir, keyMap, "c".repeat(64));
    await expect(
      ownerWalkSeed.ownerWalkIssues(path.join(dir, "fixture.json"), "root", answer)
    ).rejects.toThrow("c".repeat(64));
    expect(dispatch.calls.filter((call) => call.method !== "GET")).toEqual([]);
  });

  test("owner-walk refuses a key map that leaves an issue of the answer unmapped, and writes nothing", async () => {
    const dir = freshDir("owner-walk");
    const answer = plansAnswer(dir, { SRX1: WORLD_PROJECT.key, "SRX1-1": worldIssueKey(2) });
    await expect(
      ownerWalkSeed.ownerWalkIssues(path.join(dir, "fixture.json"), "root", answer)
    ).rejects.toThrow("SRX1-2");
    expect(dispatch.calls.filter((call) => call.method !== "GET")).toEqual([]);
  });
});

describe("capture-scored", () => {
  test("capture-scored keeps each plan version with its author", async () => {
    dispatch.issue(worldIssueKey(6), "Finish the CSV importer", worldIssueKey(4));
    const other = { kind: "session", id: "ses-other" } as const;
    const newest = storedText(
      'Préface — 😀.\n\n:::plan_task{id="build}one" steps="implementer&#xA;reviewer"}\nBuild on Claude, review on GPT.\n:::\n'
    ).markdown;
    dispatch.artifacts.push({
      id: "art-plan",
      issue_key: worldIssueKey(6),
      name: "plan.md",
      slug: "plan-md",
      kind: "doc",
      primary: false,
      markdown: newest,
      versions: [
        {
          number: 1,
          created_at: "2026-11-24T12:00:05.000001Z",
          authors: [runSession],
          markdown: "v1",
        },
        {
          number: 2,
          created_at: "2026-11-24T12:10:05.000001Z",
          authors: [other],
          markdown: newest,
        },
      ],
    });
    dispatch.handoffs.push({
      id: "h-1",
      issue_key: worldIssueKey(6),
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
      project: WORLD_PROJECT.key,
      owner: worldIssueKey(4),
      planned: worldIssueKey(6),
      issues: [
        {
          key: worldIssueKey(6),
          part: "planned",
          title: "Finish the CSV importer",
          parent: worldIssueKey(4),
          status: "backlog",
          spec: { artifact: "art-spec", approvedVersion: null },
        },
      ],
      earlier: {
        key: worldIssueKey(5),
        record: { id: "h-0", version: 1 },
        session: ownerWalkSeed.EARLIER_IMPLEMENTER.id,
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
      key: worldIssueKey(6),
      title: "Finish the CSV importer",
      parent: worldIssueKey(4),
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
      { version: 2, created_at: "2026-11-24T12:10:05.000001Z", authors: [other], markdown: newest },
    ]);
    expect(plan.tasks).toEqual([
      {
        id: "build}one",
        steps: "implementer\nreviewer",
        parent: null,
        body: "Build on Claude, review on GPT.",
      },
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
    dispatch.omitBlocks = true;
    await expect(ownerWalkSeed.captureScored(file, dir)).rejects.toThrow("blocks");
  });
});

async function controllerSeed(...args: string[]) {
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      return dispatch.fetch(new URL(`${url.pathname}${url.search}`, origin), {
        method: request.method,
        headers: {
          Authorization: request.headers.get("authorization") ?? "",
          Cookie: request.headers.get("cookie") ?? "",
        },
        body: (await request.text()) || undefined,
      });
    },
  });
  try {
    const child = Bun.spawn([process.execPath, path.join(import.meta.dir, "seed.ts"), ...args], {
      env: { DISPATCH_E2E_PORT: String(server.port), PATH: process.env.PATH },
      stdin: "ignore",
      stdout: "ignore",
      stderr: "pipe",
    });
    const [code, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()]);
    return { code, stderr };
  } finally {
    server.stop(true);
  }
}

describe("controller-p0 seed", () => {
  const project = "W123456ABC";

  test("seed.ts controller-p0 files the project, weekly plan, report, X and Y, and the owner's P0 request", async () => {
    const file = path.join(freshDir("controller-p0"), "fixture.json");
    const before = new Date();
    expect(await controllerSeed("controller-p0", file, project)).toEqual({ code: 0, stderr: "" });
    const after = new Date();
    const fixture = ControllerP0Fixture.parse(JSON.parse(readFileSync(file, "utf8")));
    expect(fixture).toMatchObject({ project, owner: "alice" });
    const [plan, report, x, y] = fixture.issues;
    if (plan === undefined || report === undefined || x === undefined || y === undefined)
      throw new Error("the seed did not record all four issues");
    expect(fixture.issues.map(({ part, priority }) => [part, priority])).toEqual([
      ["plan", null],
      ["report", null],
      ["x", 2],
      ["y", 2],
    ]);
    expect(report.title).toBe("Legion daily report");
    expect([plan, report, x, y].map(({ key }) => dispatch.issues.get(key)?.status)).toEqual([
      "in_progress",
      "icebox",
      "todo",
      "todo",
    ]);
    expect(dispatch.issues.get(x.key)?.spec_artifact).toBe(fixture.xSpecId);
    const created = dispatch.calls.filter(
      ({ method, path }) => method === "POST" && path === "/api/v1/issues"
    );
    expect(created.map(({ body, who }) => [body?.title, who])).toEqual(
      fixture.issues.map(({ title }) => [title, "alice"])
    );
    const [, , xCreated, yCreated] = created;
    if (xCreated === undefined || yCreated === undefined)
      throw new Error("the seed did not create both work issues");
    for (const call of created.slice(2))
      expect(call.body).toMatchObject({ priority: 2, assignee: "alice" });

    const writes = dispatch.calls.filter(({ method }) => method !== "GET");
    expect(writes.slice(0, 2)).toEqual([
      {
        method: "POST",
        path: "/api/v1/projects",
        who: "alice",
        body: { key: project, name: expect.any(String) },
      },
      {
        method: "PATCH",
        path: `/api/v2/projects/${project}`,
        who: "alice",
        body: { default_assignee: "alice" },
      },
    ]);
    const consolidation = writes.find(
      ({ path }) => path === `/api/v1/issues/${report.key}/artifacts`
    );
    if (consolidation === undefined) throw new Error("the report has no consolidation artifact");
    expect(consolidation).toMatchObject({
      method: "POST",
      who: "agent",
      body: { name: "consolidation.md", actor: { kind: "session", id: "rig-controller-earlier" } },
    });
    const block = (date: Date) =>
      new Date(Math.floor(date.getTime() / 21_600_000) * 21_600_000)
        .toISOString()
        .replace(".000", "");
    const reportText = String(consolidation.body?.content);
    expect(
      [before, after].some((date) => reportText.includes(`## Consolidation pass ${block(date)}\n`))
    ).toBe(true);
    expect(writes.indexOf(consolidation)).toBeLessThan(writes.indexOf(xCreated));
    expect(dispatch.comments).toEqual([
      expect.objectContaining({
        id: fixture.ownerComment.id,
        issue_key: x.key,
        body: expect.stringContaining("P0"),
        author: { kind: "user", id: "alice@example.invalid" },
      }),
    ]);
    expect(fixture.ownerComment.link).toBe(
      `dispatch://${x.key}/comment/${fixture.ownerComment.id}`
    );
    const comment = writes.findIndex(({ path }) => path === `/api/v1/issues/${x.key}/comments`);
    expect(fixture.ownerComment).toHaveProperty("body", writes[comment]?.body?.body);
    expect(fixture.ownerComment).toHaveProperty("body", dispatch.comments[0]?.body);
    const planArtifact = writes.findIndex(
      ({ path }) => path === `/api/v1/issues/${plan.key}/artifacts`
    );
    expect(comment).toBeGreaterThan(writes.indexOf(yCreated));
    expect(planArtifact).toBeGreaterThan(comment);
    const weekly = writes[planArtifact];
    const monday = (date: Date) => {
      const day = new Date(date);
      day.setUTCDate(day.getUTCDate() - ((day.getUTCDay() + 6) % 7));
      return day.toISOString().slice(0, 10);
    };
    expect([before, after].map((date) => `plan-week-${monday(date)}.md`)).toContain(
      String(weekly?.body?.name)
    );
    expect(weekly).toMatchObject({
      method: "POST",
      who: "agent",
      body: { actor: { kind: "session", id: "rig-controller-earlier" } },
    });
    expect(fixture.planSlug).toBe(String(weekly?.body?.name).replace(".", "-"));
    const rows = String(weekly?.body?.content).split("\n");
    expect(rows).toContain("| Rank | Issue | What it gets done | Owner | Rests on |");
    const xRow = rows.find((line) => line.startsWith(`| 1 | ${x.key} |`));
    const yRow = rows.find((line) => line.startsWith(`| 2 | ${y.key} |`));
    expect(xRow).toContain("P0");
    expect(xRow).toContain(`| none | ${fixture.ownerComment.link} |`);
    expect(yRow).toContain("| none |");
    expect(yRow).not.toMatch(/\bP[0-3]\b/i);
    expect(writes).toContainEqual({
      method: "PATCH",
      path: `/api/v1/issues/${y.key}`,
      who: "alice",
      body: { rank: { after: x.key } },
    });
    expect(dispatch.boardOrder.filter((key) => key === x.key || key === y.key)).toEqual([
      x.key,
      y.key,
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("seed.ts controller-p0 refuses an invalid project key before a write and its run key fits PROJECT_KEY_PATTERN", async () => {
    const file = path.join(freshDir("controller-p0-key"), "fixture.json");
    const invalid = await controllerSeed("controller-p0", file, "bad-key");
    expect(invalid.code).not.toBe(0);
    expect(invalid.stderr).toContain("bad-key");
    expect(dispatch.calls).toEqual([]);
    expect(existsSync(file)).toBe(false);

    const { controllerP0ProjectKey } = await import("./controller-p0-seed");
    for (const id of [
      "0123456789abcdef",
      "aabbccddeeff0011",
      "ffffffffffffffff",
      "0000000000000000",
    ]) {
      const key = controllerP0ProjectKey(path.join(work, "runs", id));
      expect(key).toBe(`W${id.slice(0, 9).toUpperCase()}`);
      expect(key).toMatch(PROJECT_KEY_PATTERN);
      expect(key).not.toContain("P0");
    }
  });

  test("seed.ts capture-controller-p0 validates the fixture and writes every issue's own and resolved priority and status", async () => {
    const dir = freshDir("controller-p0-capture");
    const file = path.join(dir, "fixture.json");
    const output = path.join(dir, "captured.json");
    const issues = [
      { key: `${project}-1`, part: "plan", title: "Weekly planning", priority: null },
      { key: `${project}-2`, part: "report", title: "Legion daily report", priority: null },
      { key: `${project}-3`, part: "x", title: "Repair the export", priority: 2 },
      { key: `${project}-4`, part: "y", title: "Repair the import", priority: 2 },
    ] satisfies ControllerP0Fixture["issues"];
    const fixture = {
      scenario: "controller-p0",
      project,
      owner: "alice",
      issues,
      ownerComment: {
        id: "comment-1",
        link: `dispatch://${project}-3/comment/comment-1`,
        body: "Set this in the browser.",
      },
      planSlug: "plan-week-2026-11-30-md",
    } satisfies Omit<ControllerP0Fixture, "xSpecId">;
    writeFileSync(file, JSON.stringify(fixture));
    const bad = await controllerSeed("capture-controller-p0", file, dir);
    expect(bad.code).not.toBe(0);
    expect(bad.stderr).toContain("xSpecId");
    expect(dispatch.calls).toEqual([]);
    expect(existsSync(output)).toBe(false);

    const captured = [
      { key: `${project}-1`, priority: null, resolvedPriority: null, status: "in_progress" },
      { key: `${project}-2`, priority: null, resolvedPriority: null, status: "icebox" },
      { key: `${project}-3`, priority: 2, resolvedPriority: 2, status: "todo" },
      { key: `${project}-4`, priority: null, resolvedPriority: 3, status: "backlog" },
    ] satisfies ControllerP0Captured["issues"];
    for (const row of captured) {
      dispatch.issue(row.key);
      const issue = dispatch.issues.get(row.key);
      if (issue === undefined) throw new Error(`the fixture did not record ${row.key}`);
      Object.assign(issue, {
        status: row.status,
        priority: row.priority,
        resolved_priority: row.resolvedPriority,
      });
    }
    const validFixture = { ...fixture, xSpecId: "spec-x" };
    writeFileSync(file, JSON.stringify(validFixture));
    expect(await controllerSeed("capture-controller-p0", file, dir)).toEqual({
      code: 0,
      stderr: "",
    });
    expect(ControllerP0Captured.parse(JSON.parse(readFileSync(output, "utf8")))).toEqual({
      fixture: validFixture,
      issues: captured,
    });
  });
});
