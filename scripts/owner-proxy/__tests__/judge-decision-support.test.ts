import { expect, test } from "bun:test";
import { chmod, mkdir, mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { parseModelReply } from "../../../skills/owner-proxy/scripts/lib/json.ts";
import type { DecisionContext } from "../../../skills/owner-proxy/scripts/lib/judge-context.ts";
import type {
  DispatchItem,
  JudgeFacts,
} from "../../../skills/owner-proxy/scripts/lib/judge-packet.ts";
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

interface DispatchFixtureReply {
  code: number;
  stdout: string;
  stderr: string;
}

type DispatchFixtureRoute = ({ path: string } | { prefix: string } | { suffix: string }) & {
  reply: DispatchFixtureReply;
};

function dispatchJson(value: unknown): DispatchFixtureReply {
  return { code: 0, stdout: `${JSON.stringify(value)}\n`, stderr: "" };
}

function dispatchHttpError(status: number): DispatchFixtureReply {
  return { code: 1, stdout: "", stderr: `dispatch: status: ${status}\n` };
}

function dispatchFixture(routes: DispatchFixtureRoute[], log: string, logPrefix?: string): string {
  return `
import { appendFileSync as appendDispatchLog } from "node:fs";
const dispatchRoutes = ${JSON.stringify(routes)};
const dispatchLog = ${JSON.stringify(log)};
const dispatchLogPrefix = ${JSON.stringify(logPrefix)};
function dispatchReply(args) {
  const [command, flag, resource] = args;
  let path;
  if (command === "whoami" && args.length === 1) path = "/api/v1/whoami";
  if (command === "api" && args.length === 3 && flag === "--path" && resource?.startsWith("/"))
    path = resource;
  if (!path)
    return { code: 2, stdout: "", stderr: "Unexpected Dispatch command " + JSON.stringify(args) + "\\n" };
  if (dispatchLogPrefix === undefined || path.startsWith(dispatchLogPrefix))
    appendDispatchLog(dispatchLog, path + "\\n");
  const pathname = path.split("?", 1)[0];
  const route = dispatchRoutes.find((route) =>
    route.path === path ||
    (route.prefix !== undefined && path.startsWith(route.prefix)) ||
    (route.suffix !== undefined && pathname.endsWith(route.suffix))
  );
  return route?.reply ?? { code: 2, stdout: "", stderr: "Unexpected Dispatch route " + path + "\\n" };
}
`;
}

function interceptDispatch(fixture: string): string {
  return `${fixture}
const spawn = Bun.spawn;
Bun.spawn = (...args) => {
  const [options] = args;
  const cmd = Array.isArray(options) ? options : options.cmd;
  if (cmd?.[0] !== "dispatch") return Reflect.apply(spawn, Bun, args);
  const { code, stdout, stderr } = dispatchReply(cmd.slice(1));
  return {
    exited: Promise.resolve(code),
    stdout: new Blob([stdout]).stream(),
    stderr: new Blob([stderr]).stream(),
    kill() {},
  };
};
`;
}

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

const readerModel = process.env.OWNER_PROXY_TEST_READER_MODEL;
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
    const arrived = "2026-01-02T00:00:00Z";
    const cutoff = "2026-01-01T23:59:59.999999Z";
    const searchLog = join(directory, "search-paths.txt");
    const searchPrefix = "/api/v1/search?";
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
          created_at: arrived,
          question: marker,
          options: [{ label: "One", description: marker }],
        },
      },
    };
    const routes: DispatchFixtureRoute[] = [
      {
        path: "/api/v1/whoami",
        reply: dispatchJson({ kind: "agent", owner: "owner@example.test" }),
      },
      { prefix: searchPrefix, reply: dispatchJson({ results: [] }) },
      { suffix: "/comments", reply: dispatchJson([]) },
      { prefix: "/api/v1/me/answers?", reply: dispatchJson({ rows: [] }) },
      { prefix: "/api/v1/me/reviews?", reply: dispatchJson({ rows: [] }) },
    ];
    for (const [path, value] of Object.entries(paths)) {
      const at = (date: string) => `${path}?as_of=${encodeURIComponent(date)}`;
      const reply = dispatchJson(value);
      if (path.startsWith("/api/v1/asks/")) {
        for (const arrivalPath of [path, at(arrived), at("2026-01-02T00:00:00.000000Z")]) {
          routes.push({ path: arrivalPath, reply });
        }
        continue;
      }
      const latest = dispatchJson({
        ...value,
        ...("title" in value ? { title: marker } : {}),
        ...("name" in value ? { name: marker } : {}),
      });
      routes.push(
        { path: at(cutoff), reply },
        { path, reply: latest },
        { prefix: `${path}?`, reply: latest }
      );
    }
    const intercept = interceptDispatch(dispatchFixture(routes, searchLog, searchPrefix));
    try {
      const launcher = (readerModel ? Bun.which("omp") : join(directory, "omp")) ?? "";
      if (!launcher) throw new Error("The real decision reader needs omp on PATH");
      if (readerModel) {
        const quote = (value: string) => `'${value.replaceAll("'", "'\\''")}'`;
        const cases = routes
          .map((route) => {
            const pattern =
              "path" in route
                ? quote(route.path)
                : "prefix" in route
                  ? `${quote(route.prefix)}*`
                  : `*${quote(route.suffix)}|*${quote(`${route.suffix}?`)}*`;
            const { code, stdout, stderr } = route.reply;
            return `${pattern}) printf '%s' ${quote(stdout)}; printf '%s' ${quote(stderr)} >&2; exit ${code} ;;`;
          })
          .join("\n");
        await writeFile(
          join(directory, "dispatch"),
          `#!/bin/sh
if [ "$#" -eq 1 ] && [ "$1" = whoami ]; then set -- api --path /api/v1/whoami; fi
[ "$#" -eq 3 ] && [ "$1" = api ] && [ "$2" = --path ] || exit 2
case "$3" in
  ${quote(searchPrefix)}*) printf '%s\\n' "$3" >> ${quote(searchLog)} ;;
esac
case "$3" in
  ${cases}
  *) printf 'Unexpected fixture route: %s\\n' "$3" >&2; exit 2 ;;
esac
`,
          { mode: 0o700 }
        );
      } else {
        await writeFile(
          launcher,
          `#!${process.execPath}
${intercept}
const flags = Bun.argv.slice(2);
if (flags[flags.indexOf("--tools") + 1] !== "read")
  throw new Error("The decision reader needs read-only tools");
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
      }
      const lib = new URL("../../../skills/owner-proxy/scripts/lib/", import.meta.url);
      const result = await runInPrivateJudgeWorker<
        DecisionContext & { facts: JudgeFacts; argument: string }
      >(
        `${intercept}
import { decisionContext } from ${JSON.stringify(new URL("judge-context.ts", lib).href)};
import { describeDispatchItem, dispatchArgument, dispatchFacts } from ${JSON.stringify(
          new URL("judge-packet.ts", lib).href
        )};
const { directory, reference, marker, model } = workerData;
const item = await describeDispatchItem(reference);
const facts = await dispatchFacts(item, "owner@example.test");
if (JSON.stringify(facts).includes(marker))
  throw new Error("The sealed question appeared in the prepared facts");
const context = await decisionContext(item, facts, "owner@example.test", directory, {
  directory, model, timeoutMs: 4_000,
});
parentPort.postMessage({ ...context, facts, argument: await dispatchArgument(item) });`,
        privateJudgeEnvironment(directory, { OWNER_PROXY_OMP: launcher }),
        {
          directory,
          reference: `dispatch://${fixture.scope}/ask/${askId}`,
          marker,
          model: readerModel ?? "fixture/model",
        }
      );
      expect(result.as_of).toBe(cutoff);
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
      const searches = (await readFile(searchLog, "utf8"))
        .trimEnd()
        .split("\n")
        .map((path) => new URL(path, "http://localhost"));
      for (const search of searches) expect(search.searchParams.get("as_of")).toBe(cutoff);
      const queries = searches.map((search) => search.searchParams.get("q"));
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
        fixture.issue ? { issue: fixture.issue } : { project: "TEST", artifact: artifactId }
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
    const dispatchRoutes: DispatchFixtureRoute[] = Object.entries(routes).map(([path, value]) => {
      if (path === failedPath && typeof fixture.response === "number") {
        return { path, reply: dispatchHttpError(fixture.response) };
      }
      if (path === identityPath && fixture.response === "broken-json") {
        return { path, reply: { code: 0, stdout: "{\n", stderr: "" } };
      }
      return { path, reply: dispatchJson(value) };
    });
    dispatchRoutes.push({ path: missingIssuePath, reply: dispatchHttpError(404) });
    const intercept = interceptDispatch(dispatchFixture(dispatchRoutes, callLog));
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
        launcher,
        `#!${process.execPath}
${intercept}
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
${intercept}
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
