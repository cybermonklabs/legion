import { expect, test } from "bun:test";
import { chmod, mkdir, mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { parseModelReply } from "../../../skills/owner-proxy/scripts/lib/json.ts";
import type { DecisionContext } from "../../../skills/owner-proxy/scripts/lib/judge-context.ts";
import type { DispatchItem } from "../../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import { decisionReadPath } from "../../../skills/owner-proxy/scripts/lib/judge-reader-tools.ts";
import {
  privateJudgeEnvironment,
  runInPrivateJudgeWorker,
} from "./fixtures/private-judge-environment.ts";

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

test("decision support passes only the factual question and issue to a fresh skill reader", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-decision-reader-"));
  const launcher = join(directory, "omp");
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
        await Bun.write("reader-cutoff.txt", process.env.OWNER_PROXY_READER_CUT ?? "");
        const reply = ["\x60\x60\x60json", JSON.stringify(${JSON.stringify([priorAnswer])}), "\x60\x60\x60", "I used the dated records."].join("\\n");
        console.log(JSON.stringify({type: "message_end", message: {role: "assistant", content: [{type: "text", text: reply}]}}));
        console.log(JSON.stringify({type: "prompt_result", id: request.id, status: "completed"}));
      }
    `}`
    );
    await chmod(launcher, 0o700);
    const facts = {
      subject: "Should we compare both migration proposals?",
      evidence: [
        {
          link: "dispatch://TEST-42",
          text: "This detail must stay in the facts packet.",
        },
      ],
    };
    const asOf = "2026-01-03T04:00:00.000Z";
    const module = new URL(
      "../../../skills/owner-proxy/scripts/lib/judge-context.ts",
      import.meta.url
    );
    const context = await runInPrivateJudgeWorker<DecisionContext>(
      `import { decisionContext } from ${JSON.stringify(module.href)};
const { work, facts, directory, asOf } = workerData;
parentPort.postMessage(await decisionContext(work, facts, "owner@example.test", directory, {
  directory, model: "test-model", timeoutMs: 3_000, asOf,
}));`,
      privateJudgeEnvironment(directory, { OWNER_PROXY_OMP: launcher }),
      { work, facts, directory, asOf }
    );
    expect(context.records).toEqual([priorAnswer]);
    const input = await readFile(
      join(directory, "decision-support", context.session, "reader-input.json"),
      "utf8"
    );
    expect(JSON.parse(input)).toEqual({ question: facts.subject, issue: "TEST-42" });
    expect(context.as_of).toBe(asOf);
    expect(
      await readFile(
        join(directory, "decision-support", context.session, "reader-cutoff.txt"),
        "utf8"
      )
    ).toBe(asOf);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test("decision support withholds a generated answer without a sampled disagreement", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-reader-qualification-"));
  const cut = "2026-01-02T00:00:00.000001Z";
  const at = "2026-01-01T00:00:00.000001Z";
  const owner = "owner@example.test";
  const direct = "01333333-1111-4222-8333-444444444444";
  const agreeing = "02333333-1111-4222-8333-444444444444";
  const disagreeing = "03333333-1111-4222-8333-444444444444";
  const answer = (text: string) => ({ user: owner, at, selected: [], text });
  const answers = {
    [direct]: answer("Compare migration costs."),
    [agreeing]: answer("This agrees with the proxy."),
    [disagreeing]: answer("Keep the replica for four days."),
  };
  const evidence = (id: keyof typeof answers) => ({
    kind: "answer" as const,
    link: `dispatch://TEST-7/ask/${id}`,
    date: at,
    quotes: [answers[id].text],
    same_question: false,
    context: "An answer about migration.",
  });
  try {
    const launcher = join(directory, "omp");
    const search = `/api/v1/search/results?q=migration&kind=ask&as_of=${encodeURIComponent(cut)}`;
    await writeFile(
      launcher,
      `#!${process.execPath}
import { createInterface } from "node:readline";
const actualSpawn = Bun.spawn;
Bun.spawn = (options, ...rest) => {
  if (options?.cmd?.[0] !== "dispatch") return Reflect.apply(actualSpawn, Bun, [options, ...rest]);
  if (JSON.stringify(options.cmd) !== ${JSON.stringify(JSON.stringify(["dispatch", "api", "--path", search]))})
    throw new Error("Unexpected Dispatch invocation: " + options.cmd.join(" "));
  const answers = ${JSON.stringify(answers)};
  const results = Object.entries(answers).map(([id, answer]) => ({ kind: "ask", id, snippet: answer.text, ask: { id, answer } }));
  return { stdout: new Response(JSON.stringify({ results })).body, stderr: new Response("").body, exited: Promise.resolve(0), kill() {} };
};
const flags = Bun.argv.slice(2);
const { default: activate } = await import(flags[flags.indexOf("--extension") + 1]);
const tools = new Map();
activate({ on() {}, registerTool(tool) { tools.set(tool.name, tool); } });
for await (const line of createInterface({ input: process.stdin })) {
  const message = JSON.parse(line);
  for (const name of ["dispatch-decision-support", "using-dispatch"])
    await tools.get("decision_read_skill").execute("test-read", { uri: "skill://" + name });
  const result = await tools.get("decision_dispatch_read").execute("test-read", { path: "/api/v1/search/results?q=migration&kind=ask" });
  await Bun.write("qualification-tool-result.json", result.content[0].text);
  console.log(JSON.stringify({ type: "message_end", message: { role: "assistant", content: [{type: "text", text: ${JSON.stringify(JSON.stringify([evidence(direct), evidence(agreeing), evidence(disagreeing)]))}}] } }));
  console.log(JSON.stringify({ type: "prompt_result", id: message.id, status: "completed" }));
}
`,
      { mode: 0o700 }
    );
    const module = new URL(
      "../../../skills/owner-proxy/scripts/lib/judge-context.ts",
      import.meta.url
    );
    const context = await runInPrivateJudgeWorker<DecisionContext>(
      `import { decisionContext } from ${JSON.stringify(module.href)};
const { directory, owner, cut, qualification } = workerData;
const work = { item: "dispatch://TEST-42/ask/04333333-1111-4222-8333-444444444444", id: "04333333-1111-4222-8333-444444444444", issue: "TEST-42", project: "TEST", kind: "approvals", revision: null, arrived: cut, documents: [] };
parentPort.postMessage(await decisionContext(work, {subject: "Compare migration plans", evidence: []}, owner, directory, {directory, asOf: cut, model: "test-model", timeoutMs: 4000, qualification}));`,
      privateJudgeEnvironment(directory, { OWNER_PROXY_OMP: launcher }),
      {
        directory,
        owner,
        cut,
        qualification: {
          generated: [agreeing, disagreeing],
          disagreements: { [disagreeing]: answers[disagreeing] },
        },
      }
    );
    const visible = JSON.parse(
      await readFile(
        join(directory, "decision-support", context.session, "qualification-tool-result.json"),
        "utf8"
      )
    );
    expect(visible.results).toEqual([
      expect.objectContaining({ id: direct, snippet: answers[direct].text }),
      { withheld: true },
      expect.objectContaining({ id: disagreeing, snippet: answers[disagreeing].text }),
    ]);
    expect(context.records).toEqual([evidence(direct), evidence(disagreeing)]);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

const readerModel = process.env.OWNER_PROXY_TEST_READER_MODEL;
const readerTimeoutMs = readerModel ? 210_000 : 10_000;
const uuidSlug = "01111111-1111-4222-8333-444444444445";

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
    const document = {
      id: artifactId,
      issue_key: null,
      project: "TEST",
      slug: fixture.scope.split("/").at(-1),
      name: fixture.title,
      versions: [{ number: 1 }],
    };
    const paths = {
      ...(fixture.issue
        ? { [`/api/v1/issues/${fixture.issue}`]: { key: fixture.issue, title: fixture.title } }
        : {
            [`/api/v1/artifacts/${artifactId}`]: document,
            [`/api/v1/artifacts/${uuidSlug}`]: {
              ...document,
              id: uuidSlug,
              name: "Unrelated rollout",
            },
            [`/api/v1/artifacts/${artifactId}/versions/1`]: { number: 1 },
          }),
      [`/api/v1/asks/${askId}`]: {
        ask: {
          id: askId,
          issue_key: fixture.issue,
          artifact_id: artifactId,
          kind: "question",
          created_at: "2026-01-02T00:00:00Z",
          question: marker,
          options: [{ label: "One", description: marker }],
        },
      },
    };
    try {
      const dispatch = join(directory, "dispatch");
      await writeFile(
        dispatch,
        `#!${process.execPath}
import { appendFileSync } from "node:fs";
function answer(args) {
  if (args[0] === "whoami" || args[args.indexOf("--path") + 1] === "/api/v1/whoami")
    return { kind: "agent", owner: "owner@example.test" };
  const url = new URL(args[args.indexOf("--path") + 1], "http://localhost");
  const asOf = url.searchParams.get("as_of");
  const routes = ${JSON.stringify(paths)};
  if (url.pathname === "/api/v1/search") {
    appendFileSync(${JSON.stringify(join(directory, "queries.jsonl"))}, JSON.stringify(url.searchParams.get("q")) + "\\n");
    return { results: [] };
  }
  if (url.pathname.endsWith("/comments")) return [];
  if (url.pathname === "/api/v1/me/answers") return { answers: [] };
  if (url.pathname === "/api/v1/me/reviews") return { reviews: [] };
  if (Object.hasOwn(routes, url.pathname) &&
      (!url.pathname.startsWith("/api/v1/asks/") || !asOf ||
        asOf === "2026-01-02T00:00:00Z" || asOf === "2026-01-02T00:00:00.000000Z")) {
    const value = routes[url.pathname];
    if (asOf !== "2026-01-01T23:59:59.999999Z") {
      if (value.title) value.title = ${JSON.stringify(marker)};
      if (value.name) value.name = ${JSON.stringify(marker)};
    }
    return value;
  }
  throw new Error("Unexpected fixture route: " + url.pathname);
}

export function installDispatchFixture() {
  const spawn = Bun.spawn.bind(Bun);
  Bun.spawn = (options, ...rest) => {
    const cmd = Array.isArray(options) ? options : options.cmd;
    if (cmd?.[0] !== "dispatch") return spawn(options, ...rest);
    return {
      stdout: new Blob([JSON.stringify(answer(cmd.slice(1))) + "\\n"]).stream(),
      stderr: new Blob().stream(),
      exited: Promise.resolve(0),
      kill() {},
    };
  };
}

if (import.meta.main) console.log(JSON.stringify(answer(Bun.argv.slice(2))));
`,
        { mode: 0o700 }
      );
      const launcher = (readerModel ? Bun.which("omp") : join(directory, "omp")) ?? "";
      if (!launcher) throw new Error("The real decision reader needs omp on PATH");
      if (!readerModel)
        await writeFile(
          launcher,
          `#!${process.execPath}
import { installDispatchFixture } from ${JSON.stringify(dispatch)};
installDispatchFixture();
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
  await tools.get("decision_dispatch_read").execute("search", {
    path: "/api/v1/search?" + new URLSearchParams({ q: input.question })
  });
  console.log(JSON.stringify({type:"message_end",message:{role:"assistant",content:[{type:"text",text:"[]"}]}}));
  console.log(JSON.stringify({type:"prompt_result",id:request.id,status:"completed"}));
}
`,
          { mode: 0o700 }
        );
      const lib = join(import.meta.dir, "../../../skills/owner-proxy/scripts/lib");
      const command = `
      import { installDispatchFixture } from ${JSON.stringify(dispatch)};
      import { decisionContext } from ${JSON.stringify(join(lib, "judge-context.ts"))};
      import { describeDispatchItem, dispatchArgument, dispatchFacts } from ${JSON.stringify(join(lib, "judge-packet.ts"))};
      installDispatchFixture();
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
      const child = Bun.spawn([process.execPath, "--eval", command], {
        env: {
          ...process.env,
          PATH: `${directory}:${process.env.PATH}`,
          OWNER_PROXY_OMP: launcher,
        },
        stderr: "pipe",
        stdout: "pipe",
        timeout: readerTimeoutMs + 5_000,
      });
      const [exitCode, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      expect(exitCode, stderr).toBe(0);
      const result = JSON.parse(stdout);
      expect(result.argument).toContain(marker);
      expect(result.facts.subject).toBe("Answer the Dispatch question.");
      if (!fixture.issue) expect(result.facts.cannotRead).toContain("Cannot read");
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
        expect(result.records).toEqual([]);
        expect(queries).toEqual([fixture.title]);
      }
      expect(JSON.parse(input)).toMatchObject(
        fixture.issue ? { issue: fixture.issue } : { project: "TEST" }
      );
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  }
);

test("decision history uses until and historical source reads use as_of", () => {
  const cut = "2026-01-01T23:59:59.999Z";
  const history = decisionReadPath("/api/v1/me/answers?limit=50&offset=50&as_of=now", cut);
  expect(history).toBe("/api/v1/me/answers?limit=50&offset=50&until=2026-01-01T23%3A59%3A59.999Z");
  const search = decisionReadPath("/api/v1/search?q=migration&as_of=now", cut);
  expect(search).toBe("/api/v1/search?q=migration&as_of=2026-01-01T23%3A59%3A59.999Z");
});

const decisionReadCases = [
  { name: "failed question lookup retries", at: "issue", response: 503, unreadable: false },
  { name: "blank question lookup is final", at: "issue", response: "blank", unreadable: true },
  {
    name: "blank document question lookup is final",
    at: "document",
    response: "blank",
    unreadable: true,
  },
  {
    name: "mismatched question lookup is final",
    at: "issue",
    response: "mismatch",
    unreadable: true,
  },
  {
    name: "missing issue key on the question lookup is final",
    at: "issue",
    response: "missing-key",
    unreadable: true,
  },
  { name: "failed reader search retries", at: "search", response: 503, unreadable: false },
  {
    name: "missing reader comment is final",
    at: "comment",
    response: 404,
    requiredComment: true,
    unreadable: true,
  },
  {
    name: "a missing exploratory comment leaves the verdict eligible",
    at: "comment",
    response: 404,
    expected: priorAnswer.link,
  },
  {
    name: "wrong direct reader ask is final",
    at: "reader-ask",
    response: "mismatch",
    unreadable: true,
  },
  {
    name: "missing issue comments list is final",
    at: "comments",
    response: "missing-list",
    unreadable: true,
  },
  {
    name: "an empty reader result does not look up a mismatched prior ask",
    at: "prior-ask",
    response: "mismatch",
  },
  {
    name: "an empty reader result does not look up a blank prior answer",
    at: "prior-ask",
    response: "blank-answer",
  },
  {
    name: "the reader reports a missing linked issue and refuses an unrelated wrong issue",
    at: "free",
    response: "linked-issues",
    expected: priorAnswer.link,
  },
  {
    name: "an empty issue comment thread page stays readable",
    at: "comments",
    response: "empty-thread-page",
    expected: priorAnswer.link,
  },
  {
    name: "an empty reader result does not look up a matching project-document prior answer",
    at: "prior-ask",
    response: "project-answer",
  },
  {
    name: "persistent reader comment failure is final",
    at: "comment",
    response: 503,
    unreadable: true,
    persistent: true,
  },
  {
    name: "malformed caller identity response retries",
    at: "identity",
    response: "broken-json",
    unreadable: false,
  },
  { name: "denied caller identity retries", at: "identity", response: 401, unreadable: false },
  {
    name: "the reader setup failure is recorded even when its model answers",
    at: "identity",
    response: "broken-job",
    unreadable: false,
  },
  {
    name: "missing caller identity is final",
    at: "identity",
    response: "missing-owner",
    unreadable: true,
  },
  {
    name: "a refused decision reader retries",
    at: "model",
    response: "refusal",
    unreadable: false,
  },
  {
    name: "a malformed decision reader retries",
    at: "model",
    response: "malformed",
    unreadable: false,
  },
] as const;

async function checkTrackedDecisionRead(fixture: (typeof decisionReadCases)[number]) {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-tracked-decision-"));
  try {
    const lib = new URL("../../../skills/owner-proxy/scripts/lib/", import.meta.url);
    const session = "01333333-1111-4222-8333-444444444447";
    const state = join(directory, "state", "legion", "owner-proxy");
    const root = join(state, "judges", session);
    const history = join(state, "judge-reads");
    const configPath = join(directory, "config.json");
    const ledger = join(directory, "ledger.md");
    const launcher = join(directory, "omp");
    const callLog = join(directory, "dispatch-calls");
    const started = new Date().toISOString();
    const first = new Date(Date.parse(started) - 31 * 60_000).toISOString();
    const arrived = "2026-01-02T00:00:00Z";
    const cut = encodeURIComponent("2026-01-01T23:59:59.999999Z");
    const id = "01222222-1111-4222-8333-444444444444";
    const artifact = "deploy-notes";
    const artifactId = "01111111-1111-4222-8333-444444444444";
    const askPath = `/api/v1/asks/${id}?as_of=${encodeURIComponent(arrived)}`;
    const ownAskResource = `/api/v1/asks/${id}`;
    const ownAskPath = `${ownAskResource}?as_of=${cut}`;
    const artifactPath = `/api/v1/artifacts/${artifactId}?as_of=${cut}`;
    const commentId = "01222222-1111-4222-8333-999999999999";
    const issuePath = `/api/v1/issues/TEST-42?as_of=${cut}`;
    const searchPath = `/api/v1/search?q=prior&as_of=${cut}`;
    const commentPath = `/api/v1/comments/${commentId}?as_of=${cut}`;
    const priorId = "01333333-1111-4222-8333-444444444444";
    const priorAskPath = `/api/v1/asks/${priorId}?as_of=${cut}`;
    const commentsResource = "/api/v1/issues/TEST-42/comments";
    const commentThreadPage = fixture.response === "empty-thread-page";
    const commentsQuery = commentThreadPage ? "?order=activity" : "";
    const commentsPath = `${commentsResource}${commentsQuery}${commentThreadPage ? "&" : "?"}as_of=${cut}`;
    const fallbackSearchPath = `/api/v1/search?q=Queue+selection&project=TEST&kind=ask&limit=20&as_of=${cut}`;
    const documentAnswer = fixture.response === "project-answer";
    const missingIssue = "/api/v1/issues/TEST-41";
    const wrongIssue = "/api/v1/issues/TEST-43";
    const missingIssuePath = `${missingIssue}?as_of=${cut}`;
    const wrongIssuePath = `${wrongIssue}?as_of=${cut}`;
    const identityPath = "/api/v1/whoami";
    const failedPath = {
      issue: issuePath,
      document: artifactPath,
      search: searchPath,
      comment: commentPath,
      "reader-ask": ownAskPath,
      "prior-ask": priorAskPath,
      comments: commentsPath,
      free: "",
      identity: identityPath,
      model: "",
    }[fixture.at];
    const trackedRead = `decision support ${failedPath.replace(/[?&]as_of=[^&]+$/, "")}`;
    const owner = { email: "owner@example.test", github: "fixture-owner" };
    const work = {
      item:
        fixture.at === "document"
          ? `dispatch://TEST/artifact/${artifact}/ask/${id}`
          : `dispatch://TEST-42/ask/${id}`,
      project: "TEST",
      kind: "questions",
      mode: "shadow",
      entry_id: null,
      free_at: null,
      arrived,
      revision: null,
    };
    const identity = { kind: "agent", owner: "caller@example.test", session, service: null };
    const routes = {
      [issuePath]: {
        key:
          fixture.response === "missing-key"
            ? undefined
            : fixture.at === "issue" && fixture.response === "mismatch"
              ? "TEST-43"
              : "TEST-42",
        title: fixture.response === "blank" ? "  " : "Queue selection",
      },
      [askPath]: { ask: { id, issue_key: null, artifact_id: artifactId } },
      [ownAskPath]: { ask: { id: priorId, issue_key: "TEST-42" } },
      [artifactPath]: {
        id: artifactId,
        issue_key: null,
        project: "TEST",
        slug: artifact,
        name: " ",
      },
      [searchPath]: { results: [{ kind: "comment", id: commentId, snippet: "Precedent" }] },
      [commentPath]: { comment: { id: commentId, ask_id: null } },
      [priorAskPath]: {
        ask: {
          id: fixture.response === "mismatch" ? id : priorId,
          issue_key: documentAnswer ? null : "TEST-7",
          artifact_id: documentAnswer ? artifactId : null,
          question: "Which migration would you compare?",
          answer: {
            user: owner.email,
            at: priorAnswer.date,
            selected: [],
            text: fixture.response === "blank-answer" ? " " : priorAnswer.quotes[0],
          },
        },
      },
      [commentsPath]: commentThreadPage ? { threads: [], before: null, remaining: 0 } : {},
      [wrongIssuePath]: { key: "TEST-44", title: "Unrelated issue" },
      [fallbackSearchPath]: {
        results: [
          {
            id: priorId,
            ask: { answer: { user: owner.email } },
            ...(documentAnswer
              ? { owner: { kind: "document", project: "TEST", artifact_id: artifactId } }
              : {}),
          },
        ],
      },
      [identityPath]: fixture.response === "missing-owner" ? { kind: "agent" } : identity,
    };
    const quote = (value: string) => `'${value.replaceAll("'", "'\\''")}'`;
    const fault =
      typeof fixture.response === "number"
        ? `${quote(failedPath)}) printf 'dispatch: status: %s\\n' ${fixture.response} >&2; exit 1 ;;`
        : fixture.response === "broken-json"
          ? `${quote(identityPath)}) printf '{\\n' ;;`
          : "";
    const responses = Object.entries(routes)
      .map(([path, value]) => `${quote(path)}) printf '%s\\n' ${quote(JSON.stringify(value))} ;;`)
      .join("\n");
    await mkdir(root, { recursive: true, mode: 0o700 });
    await Promise.all([
      Bun.write(
        configPath,
        JSON.stringify({
          owner,
          model: "fixture/model",
          report_to: "file:./notices.jsonl",
          kinds: {
            approvals: "off",
            questions: "shadow",
            code_owner_reviews: "off",
            deployments: "off",
          },
          ledger,
        })
      ),
      Bun.write(
        join(root, "job.json"),
        JSON.stringify({
          work,
          session,
          configPath,
          ledger,
          started,
          checkout: directory,
          standalone: true,
        })
      ),
      Bun.write(
        join(root, "decision-request.json"),
        JSON.stringify({
          item: {
            ...work,
            id,
            ...(fixture.at === "document" ? { artifact } : { issue: "TEST-42" }),
            documents: [],
          },
          owner: owner.email,
          as_of: "2026-01-01T23:59:59.999999Z",
          checkout: directory,
          model: "fixture/model",
          deadline: Date.parse(started) + 10_000,
        })
      ),
      Bun.write(
        join(root, "facts.json"),
        JSON.stringify({
          subject: "Sealed question",
          evidence:
            "requiredComment" in fixture
              ? [
                  {
                    link: `dispatch://TEST-42/comment/${commentId}`,
                    text: "Earlier queue guidance.",
                  },
                ]
              : [],
        })
      ),
      Bun.write(join(root, "instructions.json"), "{}"),
      writeFile(
        join(directory, "dispatch"),
        `#!/bin/sh
path="$3"
if [ "$1" = whoami ]; then path=/api/v1/whoami; fi
printf '%s\\n' "$path" >> ${quote(callLog)}
case "$path" in
  ${fault}
  ${quote(missingIssuePath)}) printf 'dispatch: status: 404\\n' >&2; exit 1 ;;
  ${responses}
  *) printf 'Unexpected Dispatch route %s\\n' "$path" >&2; exit 2 ;;
esac
`,
        { mode: 0o700 }
      ),
      writeFile(
        launcher,
        `#!${process.execPath}
const { default: activate } = await import(Bun.argv[Bun.argv.indexOf("--extension") + 1]);
const tools = new Map();
activate({ on() {}, registerTool(tool) { tools.set(tool.name, tool); } });
for await (const line of console) {
  const request = JSON.parse(line);
  for (const name of ["dispatch-decision-support", "using-dispatch"])
    await tools.get("decision_read_skill").execute("skill", { uri: "skill://" + name });
  const response = ${JSON.stringify(fixture.response)};
  if (response === "broken-job")
    await Bun.write(${JSON.stringify(join(root, "job.json"))}, "{");
  if (${fixture.at === "identity"}) {
    for (const attempt of ["first", "repeat"])
      await tools.get("decision_identity").execute(attempt, {}).catch(() => {});
  }
  if (${fixture.at === "model"}) {
    const { content } = await tools.get("decision_identity").execute("identity", {});
    const result = JSON.parse(content[0].text);
    if (result.owner !== ${JSON.stringify(owner.email)} ||
        JSON.parse(result.caller).owner !== ${JSON.stringify(identity.owner)} ||
        result.as_of !== "2026-01-01T23:59:59.999999Z") {
      throw new Error("The reader received the wrong caller identity");
    }
  }
  if (response === "refusal") {
    console.log(JSON.stringify({type:"response",id:request.id,success:false,error:"Synthetic refusal"}));
    continue;
  }
  if (${fixture.at === "search" || fixture.at === "comment"}) {
    for (const attempt of response === 404 ? ["first"] : ["first", "repeat"]) {
      await tools.get("decision_dispatch_read")
        .execute(attempt, { path: "/api/v1/search?q=prior&as_of=override" })
        .catch(() => {});
    }
  }
  const directRead = ${JSON.stringify(
    fixture.at === "reader-ask"
      ? ownAskResource
      : fixture.at === "comments"
        ? commentsResource + commentsQuery
        : undefined
  )};
  if (directRead)
    await tools.get("decision_dispatch_read").execute("required", { path: directRead }).catch(() => {});
  if (${fixture.at === "free"}) {
    const tool = tools.get("decision_dispatch_read");
    const result = await tool.execute("missing-linked", { path: ${JSON.stringify(missingIssue)} });
    const refused = await tool.execute("wrong-linked", { path: ${JSON.stringify(wrongIssue)} })
      .then(() => false, error => error.message.includes(${JSON.stringify(wrongIssue)}));
    await Bun.write(${JSON.stringify(join(directory, "free-read-result.json"))},
      JSON.stringify({ missing: JSON.parse(result.content[0].text), refused }));
  }
  const text = response === "malformed" ? "{" : ${JSON.stringify(
    JSON.stringify(fixture.at === "prior-ask" ? [] : [priorAnswer])
  )};
  console.log(JSON.stringify({type:"message_end",message:{role:"assistant",content:[{type:"text",text}]} }));
  console.log(JSON.stringify({type:"prompt_result",id:request.id,status:"completed"}));
}
`,
        { mode: 0o700 }
      ),
    ]);
    const script = `
import { loadConfig } from ${JSON.stringify(new URL("config.ts", lib).href)};
import { withJudgeRead } from ${JSON.stringify(new URL("judge-read-failures.ts", lib).href)};
import activateJudgeTools from ${JSON.stringify(new URL("judge-tools.ts", lib).href)};
if (${JSON.stringify("persistent" in fixture)}) {
  const error = new Error("Fixture transport error");
  await withJudgeRead(
    loadConfig(${JSON.stringify(configPath)}), ${JSON.stringify(work)},
    ${JSON.stringify(trackedRead)}, async () => { throw error; },
    () => new Date(${JSON.stringify(first)})
  ).catch(caught => { if (caught !== error) throw caught; });
}
const tools = new Map();
activateJudgeTools({ on() {}, registerTool(tool) { tools.set(tool.name, tool.execute); } });
await tools.get("owner_proxy_facts")();
await tools.get("owner_proxy_instructions")();
const read = () => tools.get("dispatch_decision_support")().then(
  value => ({ value }),
  error => ({ error: error instanceof Error ? error.message : String(error), name: error?.name })
);
parentPort.postMessage(await read());
`;
    const firstRead = await runInPrivateJudgeWorker<{
      value?: { details: DecisionContext };
      error?: string;
      name?: string;
    }>(
      script,
      privateJudgeEnvironment(directory, {
        OWNER_PROXY_JUDGE_DIRECTORY: root,
        OWNER_PROXY_OMP: launcher,
      })
    );
    const calls = (await readFile(callLog, "utf8")).trimEnd().split("\n");
    const expectedCalls = {
      issue: [issuePath],
      document: [askPath, artifactPath],
      search: [issuePath, searchPath],
      comment: [issuePath, searchPath, commentPath],
      "reader-ask": [issuePath, ownAskPath],
      "prior-ask": [issuePath],
      comments: [issuePath, commentsPath],
      free: [issuePath, missingIssuePath, wrongIssuePath],
      identity: fixture.response === "broken-job" ? [issuePath] : [issuePath, identityPath],
      model: [issuePath, identityPath],
    }[fixture.at];
    expect(calls).toEqual(expectedCalls);
    const receipt = Bun.file(join(root, "decision-read-failure.json"));
    if (fixture.at === "prior-ask") {
      expect(firstRead.error).toBeUndefined();
      expect(firstRead.value?.details.records).toEqual([]);
      expect(await receipt.exists()).toBe(false);
      return;
    }
    if ("expected" in fixture) {
      expect(firstRead.error).toBeUndefined();
      const reply = JSON.stringify(firstRead.value);
      expect(reply).toContain(fixture.expected);
      expect(reply).toContain(priorAnswer.quotes[0]);
      expect(await receipt.exists()).toBe(false);
      if (fixture.at === "free") {
        expect(await Bun.file(join(directory, "free-read-result.json")).json()).toEqual({
          missing: { status: 404, reason: "not found" },
          refused: true,
        });
      }
      return;
    }
    expect(firstRead.error).toEqual(expect.any(String));
    expect(await receipt.json()).toEqual({
      reason: firstRead.error,
      unreadable: fixture.unreadable,
    });
    if (fixture.response === "broken-job")
      expect(firstRead.error).toContain("saved judgement for decision support");
    else if (fixture.at === "model")
      expect(firstRead.error).toContain("Could not complete the decision support reader");
    else expect(firstRead.error).toContain(failedPath.split("?")[0]);
    if (
      fixture.response === 503 ||
      fixture.response === 401 ||
      fixture.response === "broken-json"
    ) {
      const files = (await readdir(history)).filter((name) => name.endsWith(".json"));
      expect(files).toHaveLength(1);
      const failure = await Bun.file(join(history, files[0])).json();
      expect(failure.read).toBe(trackedRead);
      if ("persistent" in fixture) {
        expect(firstRead.error).toContain(
          `since ${first}, most recently at ${failure.last_failure_at}`
        );
      } else {
        expect(failure.first_failure_at).toBe(failure.last_failure_at);
      }
    }
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}

test.each([...decisionReadCases])("tracked decision support: $name", checkTrackedDecisionRead);
