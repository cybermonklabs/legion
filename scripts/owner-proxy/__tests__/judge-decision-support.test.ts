import { expect, test } from "bun:test";
import { chmod, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { parseModelReply } from "../../../skills/owner-proxy/scripts/lib/json.ts";
import { decisionContext } from "../../../skills/owner-proxy/scripts/lib/judge-context.ts";
import type { DispatchItem } from "../../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import { decisionReadPath } from "../../../skills/owner-proxy/scripts/lib/judge-reader-tools.ts";

const priorAnswer = {
  kind: "answer" as const,
  link: "dispatch://TEST-7/ask/01333333-1111-4222-8333-444444444444",
  date: "2026-01-01T00:00:00Z",
  quotes: ["Include the migration costs in the comparison."],
  same_question: false,
  context: "A direct answer on comparing two migration proposals.",
};

test("a fenced model reply must carry one unambiguous JSON value", () => {
  const fenced = '```json\n{"verdict":"hold"}\n```';
  expect(parseModelReply(`Here is the verdict.\n${fenced}`)).toEqual({ verdict: "hold" });
  expect(() => parseModelReply(`${fenced}\n${fenced}`)).toThrow();
  expect(() => parseModelReply(`${fenced}\n{"verdict":"act"}`)).toThrow();
});

// Not parallel: the judge launcher reads OWNER_PROXY_OMP from the process environment.
test("decision support passes only the factual question and issue to a fresh skill reader", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-decision-reader-"));
  const launcher = join(directory, "omp");
  const oldLauncher = process.env.OWNER_PROXY_OMP;
  const work: DispatchItem = {
    item: "dispatch://TEST-42/ask/01222222-1111-4222-8333-444444444444",
    id: "01222222-1111-4222-8333-444444444444",
    issue: "TEST-42",
    project: "TEST",
    kind: "approvals",
    revision: null,
    arrived: "2026-01-02T00:00:00Z",
    documents: [],
  };
  try {
    await writeFile(
      launcher,
      `#!${process.execPath}\n${`
      const flags = process.argv.slice(2);
      if (!flags.some((flag) => flag.startsWith("--skills=") && flag.includes("dispatch-decision-support"))) process.exit(4);
      const {default: activate} = await import(flags[flags.indexOf("--extension") + 1]);
      const tools = new Map();
      activate({on() {}, registerTool(tool) { tools.set(tool.name, tool); }});
      for await (const line of console) {
        const request = JSON.parse(line);
        for (const uri of ["skill://dispatch-decision-support", "skill://using-dispatch"]) {
          await tools.get("decision_read_skill").execute("test-read", {uri});
        }
        await Bun.write("reader-input.json", request.message);
        const reply = ["\x60\x60\x60json", JSON.stringify(${JSON.stringify([priorAnswer])}), "\x60\x60\x60", "I used the dated records."].join("\\n");
        console.log(JSON.stringify({type: "message_end", message: {role: "assistant", content: [{type: "text", text: reply}]}}));
        console.log(JSON.stringify({type: "prompt_result", id: request.id, status: "completed"}));
      }
    `}`
    );
    await chmod(launcher, 0o700);
    process.env.OWNER_PROXY_OMP = launcher;
    const facts = {
      subject: "Should we compare both migration proposals?",
      evidence: [
        {
          link: "dispatch://TEST-42",
          text: "This detail must stay in the facts packet.",
        },
      ],
    };
    const context = await decisionContext(work, facts, "owner@example.test", directory, {
      directory,
      model: "test-model",
      timeoutMs: 3_000,
    });
    expect(context.records).toEqual([priorAnswer]);
    const input = await readFile(
      join(directory, "decision-support", context.session, "reader-input.json"),
      "utf8"
    );
    expect(JSON.parse(input)).toEqual({ question: facts.subject, issue: "TEST-42" });
  } finally {
    if (oldLauncher === undefined) delete process.env.OWNER_PROXY_OMP;
    else process.env.OWNER_PROXY_OMP = oldLauncher;
    await rm(directory, { recursive: true, force: true });
  }
});

const readerModel = process.env.OWNER_PROXY_TEST_READER_MODEL;
const readerTimeoutMs = readerModel ? 210_000 : 10_000;
const uuidSlug = "01111111-1111-4222-8333-444444444445";
const cutAt = "2026-01-01T23:59:59.999999Z";
const askAt = "2026-01-02T00:00:00Z";
const visibleComment = "01311111-1111-4222-8333-444444444444";
const laterComment = "01411111-1111-4222-8333-444444444444";
const visibleSnippet = "Use the runner capacity available at the cut.";

test.each([
  { issue: "TEST-42", scope: "TEST-42", title: "Queue placement" },
  { issue: null, scope: "TEST/artifact/deploy-notes", title: "Deployment windows" },
  { issue: null, scope: `TEST/artifact/${uuidSlug}`, title: "Deployment windows" },
])(
  "the sealed $scope question gets a topical reader and fallback search at the earlier cutoff",
  async (fixture) => {
    const directory = await mkdtemp(join(tmpdir(), "owner-proxy-question-reader-"));
    const marker = "Starguard recommends the concealed shortcut.";
    const askId = "01222222-1111-4222-8333-444444444444";
    const artifactId = "01111111-1111-4222-8333-444444444444";
    const version = {
      number: 1,
      named: true,
      summary: null,
      authors: [{ kind: "user", id: "owner@example.test", proven: true }],
      created_at: "2026-01-01T23:00:00.000123Z",
      size: 0,
    };
    const document = {
      id: artifactId,
      issue_key: null,
      project: "TEST",
      slug: fixture.scope.split("/").at(-1),
      name: fixture.title,
      versions: [version],
    };
    const paths = {
      ...(fixture.issue
        ? {
            [`/api/v1/issues/${fixture.issue}`]: {
              key: fixture.issue,
              project: "TEST",
              title: fixture.title,
              status: "active",
            },
            [`/api/v1/issues/${fixture.issue}/comments`]: [],
          }
        : {
            [`/api/v1/artifacts/${artifactId}`]: document,
            [`/api/v1/artifacts/${uuidSlug}`]: {
              ...document,
              id: uuidSlug,
              name: "Unrelated rollout",
            },
            [`/api/v1/artifacts/${artifactId}/versions/1`]: { ...version, markdown: "" },
            [`/api/v1/artifacts/${artifactId}/comments`]: [],
          }),
      [`/api/v1/asks/${askId}`]: {
        ask: {
          id: askId,
          issue_key: fixture.issue,
          artifact_id: fixture.issue ? null : artifactId,
          kind: "question",
          state: "open",
          created_at: askAt,
          question: marker,
          options: [{ label: "One", description: marker }],
        },
        replies: [],
        edits: [],
        answers: [],
        followers: [],
        claimant: null,
        route: null,
        route_holder: null,
      },
      [`/api/v1/comments/${visibleComment}`]: {
        comment: {
          id: visibleComment,
          issue_key: "TEST-42",
          ask_id: null,
          created_at: "2026-01-01T23:59:59.999998Z",
          body: visibleSnippet,
          author: { kind: "user", id: "owner@example.test", proven: true },
        },
        replies: [],
      },
      [`/api/v1/comments/${laterComment}`]: {
        comment: {
          id: laterComment,
          issue_key: "TEST-42",
          ask_id: null,
          created_at: askAt,
          body: marker,
          author: { kind: "user", id: "owner@example.test", proven: true },
        },
        replies: [],
      },
    };
    try {
      await writeFile(
        join(directory, "dispatch"),
        `#!${process.execPath}
import { appendFileSync } from "node:fs";
const args = Bun.argv.slice(2);
if (args.length === 1 && args[0] === "whoami") {
  console.log("owner@example.test");
  process.exit(0);
}
if (args.length !== 3 || args[0] !== "api" || args[1] !== "--path" || !args[2].startsWith("/api/v1/"))
  throw new Error("Unexpected Dispatch command");
const url = new URL(args[2], "http://localhost");
const params = url.searchParams;
const asOf = params.get("as_of");
const cut = ${JSON.stringify(cutAt)};
const routes = ${JSON.stringify(paths)};
const path = url.pathname;
const reply = (value) => console.log(JSON.stringify(value));
if (path === "/api/v1/search/results") {
  const q = params.get("q")?.trim();
  const kinds = params.getAll("kind");
  const limit = Number(params.get("limit") ?? 20);
  const offset = Number(params.get("offset") ?? 0);
  if (asOf !== cut || !q || ([...q].length < 2 && !/^[0-9]$/.test(q)) || q.length > 1000 ||
      !Number.isInteger(limit) || limit < 1 || limit > 50 ||
      !Number.isSafeInteger(offset) || offset < 0 ||
      kinds.some((kind) => !["ask", "comment", "document", "issue", "message"].includes(kind)) ||
      [...params.keys()].some((key) => ![
        "q", "project", "number_project", "status", "author", "updated_since",
        "keywords_only", "limit", "offset", "kind", "as_of",
      ].includes(key)))
    throw new Error("INVALID_QUERY: unexpected search " + url.search);
  appendFileSync(${JSON.stringify(join(directory, "queries.jsonl"))}, JSON.stringify(q) + "\\n");
  const results = ${JSON.stringify(fixture.issue !== null)} && (kinds.length === 0 || kinds.includes("comment"))
    ? [
        [${JSON.stringify(visibleComment)}, ${JSON.stringify(visibleSnippet)}],
        [${JSON.stringify(laterComment)}, ${JSON.stringify(marker)}],
      ].map(([id, snippet]) => ({
        id, snippet, kind: "comment", rank: 1, href: "/issues/TEST-42#comment-" + id,
        owner: { kind: "issue", key: "TEST-42", title: "Queue placement", status: "active" },
        issue: { key: "TEST-42", title: "Queue placement", status: "active" },
        author: { kind: "user", id: "owner@example.test", proven: true },
      }))
    : [];
  reply({ results, total: results.length, reachable: results.length, limit, offset, took_ms: 0,
    query: { operators: [], broadened: false }, filters: {} });
} else if (path === "/api/v1/me/answers" || path === "/api/v1/me/reviews") {
  const limit = Number(params.get("limit") ?? 50);
  const offset = Number(params.get("offset") ?? 0);
  if (params.get("until") !== cut || !Number.isInteger(limit) || limit < 1 || limit > 200 ||
      !Number.isInteger(offset) || offset < 0 || [...params.keys()].some((key) =>
        !["until", "since", "limit", "offset", "project", "root", "through_token"].includes(key)))
    throw new Error("INVALID_QUERY: unexpected history read " + url.search);
  reply({ rows: [], total: 0, limit, offset });
} else if (path === "/api/v1/comments/" + ${JSON.stringify(laterComment)} && asOf === cut) {
  console.log("NOT_FOUND: comment not found at the cutoff");
  console.error("dispatch: status: 404");
  process.exit(1);
} else if (Object.hasOwn(routes, path) &&
    [...params.keys()].every((key) => key === "as_of") && params.size <= 1 &&
    (path.startsWith("/api/v1/asks/")
      ? asOf === null || asOf === ${JSON.stringify(askAt)} || asOf === "2026-01-02T00:00:00.000000Z"
      : asOf === null || asOf === cut)) {
  const value = routes[path];
  if (asOf === null) {
    if (value.title) value.title = ${JSON.stringify(marker)};
    if (value.name) value.name = ${JSON.stringify(marker)};
  }
  reply(value);
} else {
  throw new Error("Unexpected fixture route: " + path + url.search);
}
`,
        { mode: 0o700 }
      );
      const launcher = (readerModel ? Bun.which("omp") : join(directory, "omp")) ?? "";
      if (!launcher) throw new Error("The real decision reader needs omp on PATH");
      if (!readerModel)
        await writeFile(
          launcher,
          `#!${process.execPath}
const flags = Bun.argv.slice(2);
const { default: activate } = await import(flags[flags.indexOf("--extension") + 1]);
const tools = new Map();
activate({ on() {}, registerTool(tool) { tools.set(tool.name, tool); } });
for await (const line of console) {
  const request = JSON.parse(line);
  for (const name of ["dispatch-decision-support", "using-dispatch"]) {
    await tools.get("decision_read_skill").execute("read-skill", { uri: "skill://" + name });
  }
  const input = JSON.parse(request.message);
  await Bun.write("reader-input.json", request.message);
  const read = tools.get("decision_dispatch_read");
  const search = await read.execute("search", {
    path: "/api/v1/search/results?" + new URLSearchParams({ q: input.question })
  });
  if (input.issue) {
    const {results} = JSON.parse(search.content[0].text);
    if (results[0]?.snippet !== ${JSON.stringify(visibleSnippet)} || results[1]?.withheld !== true)
      throw new Error("Search did not keep the visible comment and withhold the unreadable comment");
    for (const route of ["/api/v1/me/answers", "/api/v1/me/reviews"]) {
      const reply = await read.execute("history", { path: route + "?limit=50&offset=0" });
      const history = JSON.parse(reply.content[0].text);
      if (!Array.isArray(history.rows) || history.total !== 0)
        throw new Error("Invalid history page");
    }
  }
  console.log(JSON.stringify({type:"message_end",message:{role:"assistant",content:[{type:"text",text:"[]"}]}}));
  console.log(JSON.stringify({type:"prompt_result",id:request.id,status:"completed"}));
}
`,
          { mode: 0o700 }
        );
      const lib = join(import.meta.dir, "../../../skills/owner-proxy/scripts/lib");
      const command = `
      import { decisionContext } from ${JSON.stringify(join(lib, "judge-context.ts"))};
      import { describeDispatchItem, dispatchArgument, dispatchFacts } from ${JSON.stringify(join(lib, "judge-packet.ts"))};
      const item = await describeDispatchItem(${JSON.stringify(`dispatch://${fixture.scope}/ask/${askId}`)});
      const facts = await dispatchFacts(item, "owner@example.test");
      if (JSON.stringify(facts).includes(${JSON.stringify(marker)}))
        throw new Error("The sealed question appeared in the prepared facts");
      const directory = ${JSON.stringify(directory)};
      const result = await decisionContext(item, facts, "owner@example.test", directory, {
        directory, model: ${JSON.stringify(readerModel ?? "fixture/model")}, timeoutMs: ${readerTimeoutMs}
      });
      console.log(JSON.stringify({ ...result, facts, argument: await dispatchArgument(item) }));
    `;
      const child = Bun.spawnSync([process.execPath, "--eval", command], {
        env: {
          ...process.env,
          PATH: `${directory}:${process.env.PATH}`,
          OWNER_PROXY_OMP: launcher,
          DISPATCH_URL: "http://127.0.0.1:1",
          ENVOY_URL: "http://127.0.0.1:1",
        },
        stderr: "pipe",
        stdout: "pipe",
        timeout: readerTimeoutMs + 5_000,
      });
      expect(child.exitCode, child.stderr.toString()).toBe(0);
      const result = JSON.parse(child.stdout.toString());
      expect(result.argument).toContain(marker);
      expect(result.facts.subject).toBe("Answer the Dispatch question.");
      if (!fixture.issue) expect(result.facts.cannotRead).toContain("Cannot read");
      expect(result.limits).toEqual([]);
      const session = join(directory, "decision-support", result.session);
      const jsonLines = (text: string) =>
        text
          .trim()
          .split("\n")
          .map((line) => JSON.parse(line));
      const input = readerModel
        ? jsonLines(await readFile(join(session, "omp.jsonl"), "utf8")).find(
            (entry) => entry.type === "message_end" && entry.message?.role === "user"
          )?.message.content[0].text
        : await readFile(join(session, "reader-input.json"), "utf8");
      const queries = jsonLines(await readFile(join(directory, "queries.jsonl"), "utf8"));
      expect(typeof input).toBe("string");
      for (const value of [input, ...queries])
        expect(value).not.toMatch(/Starguard|concealed shortcut/);
      expect(input).toContain(fixture.title);
      if (readerModel) {
        expect(queries).toContain(fixture.title);
      } else {
        expect(queries).toEqual([fixture.title, fixture.title]);
      }
      expect(JSON.parse(input)).toMatchObject(
        fixture.issue ? { issue: fixture.issue } : { project: "TEST" }
      );
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  },
  readerTimeoutMs + 10_000
);

test("decision history uses until and historical source reads use as_of", () => {
  const cut = "2026-01-01T23:59:59.999Z";
  const history = decisionReadPath("/api/v1/me/answers?limit=50&offset=50&as_of=now", cut);
  expect(history).toBe("/api/v1/me/answers?limit=50&offset=50&until=2026-01-01T23%3A59%3A59.999Z");
  const search = decisionReadPath("/api/v1/search/results?q=migration&as_of=now", cut);
  expect(search).toBe("/api/v1/search/results?q=migration&as_of=2026-01-01T23%3A59%3A59.999Z");
  expect(() => decisionReadPath("/api/v1/search?q=migration", cut)).toThrow(
    "Use a Dispatch issue, ask, artifact, comment, search or decision history read"
  );
});
