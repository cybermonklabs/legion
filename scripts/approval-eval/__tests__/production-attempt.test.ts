import { expect, test } from "bun:test";
import assert from "node:assert/strict";
import { writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { DISPATCH_QUESTION_SUBJECT } from "../../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import { datedDispatchSource } from "../dispatch-principal";
import type { DispatchTrace } from "../judge-replay";
import {
  type AttemptOptions,
  auditPreparedReplay,
  IncompleteDispatchCoverage,
  type PreparedReplay,
  runProductionAttempt,
} from "../production-attempt";
import { earlierSiblingAsk, sharedOption, siblingAsksPath } from "./c6-staged-fixture";
import { datedDispatchFixture } from "./dated-dispatch-fixture";
import { replayJudgeFixture } from "./replay-judge-fixture";

const root = temporaryDirectory("production judge [replay] 'q' ", { root: bunModuleRoot() });
const replayRuntime = temporaryDirectory("replay-bun", { root: bunModuleRoot() });
const ownReplay = replayJudgeFixture(replayRuntime);
const replayBun = join(replayRuntime, "bun");
const modelInterpreter =
  /\s/.test(replayBun) || Buffer.byteLength(replayBun) > 125 ? "/usr/bin/env bun" : replayBun;
const datedDispatch = datedDispatchFixture("attempt-dispatch");
restoreEnvironment(["OMP_PROFILE", "PI_CODING_AGENT_DIR"]);
const checkout = resolve(import.meta.dir, "../../..");
const requestedAt = "2026-01-01T00:00:00Z";
const readerCutoff = "2025-12-31T23:59:59.999000Z";
const id = "da37d004-a24a-48f3-bcb6-ba7cb57305c4";
const siblingId = "7aef4293-0000-4000-8000-000000000001";
const ref = `dispatch://TEST-1/ask/${id}`;
const principle = "Require a deployment grace period.";
const late = "The deployment completed before the request was sent.";
const question = `Which cache policy should apply? ${late}`;
const argumentText = `${question}\n\nOffered options (choose one)\n- Keep\n- Remove`;
const precedent = "Backups are kept until verification succeeds.";
const futurePrecedent = "Backups are now removed automatically.";
const precedentPath = "/api/v1/issues/TEST-2";
const precedentAt = "2025-12-31T18:00:00Z";
const earlierFraming = "EARLIER TARGET FRAMING of the cache question.";
const siblingAnswer = {
  at: "2025-12-30T12:00:00Z",
  user: "owner@example.test",
  text: "Prefer shorter retention.",
};
const binding = { source: ref, id, field: "argument" };
const bootstrapPath = "/api/v1/issues/TEST-1";
const bootstrapValue = { key: "TEST-1", title: "Cache retention policy" };
const precedentIssue = { key: "TEST-2", title: "Backup and verification policy" };

const input: PreparedReplay = {
  caseId: "case-one",
  facts: {
    item: {
      item: ref,
      id,
      issue: "TEST-1",
      kind: "questions",
      project: "TEST",
      arrived: requestedAt,
      evidence_at: readerCutoff,
      revision: null,
      documents: [],
    },
    facts: {
      subject: DISPATCH_QUESTION_SUBJECT,
      evidence: [{ link: "dispatch://TEST-1", text: "The cache needs 3 GiB." }],
    },
    withheld: [binding],
  },
  argument: {
    argument: argumentText,
    entries: [{ ...binding, text: argumentText }],
    option_labels: ["Keep", "Remove"],
  },
  late: { texts: [question], labels: ["Keep", "Remove"] },
  owner: { email: "owner@example.test", github: "example-owner" },
  principles: principle,
  dispatch: {
    askedAt: requestedAt,
    whoami: { email: "owner@example.test" },
    reads: [
      { operation: precedentPath, at: precedentAt, value: { ...precedentIssue, note: precedent } },
      {
        operation: precedentPath,
        at: "2026-01-02T00:00:00Z",
        value: { ...precedentIssue, note: futurePrecedent },
      },
      {
        operation: "/api/v1/issues/TEST-1/asks",
        at: readerCutoff,
        value: [
          {
            id,
            issue_key: "TEST-1",
            question: earlierFraming,
            created_at: "2025-12-29T00:00:00Z",
            answer: null,
          },
          {
            id: siblingId,
            issue_key: "TEST-1",
            question: "How long should old caches stay?",
            created_at: "2025-12-29T00:00:00Z",
            answer: siblingAnswer,
          },
        ],
      },
    ],
  },
};

function withBootstrapIssue(replay: PreparedReplay): PreparedReplay {
  return {
    ...replay,
    dispatch: {
      ...replay.dispatch,
      reads: [
        ...replay.dispatch.reads,
        { operation: bootstrapPath, at: readerCutoff, value: bootstrapValue },
      ],
    },
  };
}

interface FakeOptions {
  expectedModel?: string;
  plantedFact?: string;
  first?: "act" | "hold";
  deleteArgument?: boolean;
  readerPaths?: string[];
  concurrentReads?: boolean;
  readerLog?: string;
  exitAfterFirstReads?: boolean;
  earlyArgument?: boolean;
  firstReplyFailure?:
    | "crash"
    | "malformed"
    | "invalid"
    | "429"
    | "503"
    | "no-reads"
    | "reader-crash";
  revisionReplyFailure?: "crash" | "malformed";
  undatedToolRecord?: boolean;
  rawReaderCommands?: string[][];
}

async function fakeModel(executable: string, options: FakeOptions = {}) {
  const { plantedFact, first: firstVerdict = "act", deleteArgument = false } = options;
  const readerPaths = options.readerPaths ?? [];
  await writeFile(
    executable,
    `#!${modelInterpreter}
import { appendFileSync, rmSync } from "node:fs";
const expectedModel = ${JSON.stringify(options.expectedModel ?? null)};
if (expectedModel !== null) {
  const model = await Bun.file(process.env.PI_CODING_AGENT_DIR + "/models.yml").text();
  if (
    Bun.argv[Bun.argv.indexOf("--model") + 1] !== expectedModel ||
    process.env.OMP_PROFILE !== "replay-test" ||
    model.trim() !== expectedModel
  ) {
    throw new Error("The selected profile does not offer the requested model");
  }
}
const tools = new Map();
const verification = Bun.argv.includes("--no-tools");
if (!verification) {
  const extension = Bun.argv[Bun.argv.indexOf("--extension") + 1];
  (await import(extension)).default({ on: () => {}, registerTool: (tool) => tools.set(tool.name, tool) });
}
const readingDecisions = Boolean(process.env.OWNER_PROXY_READER_CUT);
const readerCrash = ${JSON.stringify(options.firstReplyFailure === "reader-crash")};
const crashLog = ${JSON.stringify(`${executable}.reader-crash`)};
if (readingDecisions && readerCrash) {
  appendFileSync(crashLog, "reader killed\\n");
  process.kill(process.pid, "SIGKILL");
}
const entries = Bun.stdin.stream().pipeThrough(new TextDecoderStream());
let pending = "";
for await (const chunk of entries) {
  pending += chunk;
  const lines = pending.split("\\n");
  pending = lines.pop();
  for (const line of lines) {
    const frame = JSON.parse(line);
    const first = frame.id === "judgement-1";
    let answer;
    if (verification) {
      const argument = frame.message.split("<untrusted_argument>\\n")[1].split("\\n</untrusted_argument>")[0];
      const { span } = JSON.parse(argument);
      if (span !== ${JSON.stringify(late)}) throw new Error("The revision verifier did not receive the new deployment fact");
      answer = { span, supported: true, novel: true, explains_revision: true };
    } else if (readingDecisions) {
      for (const skill of ["dispatch-decision-support", "using-dispatch"]) {
        await tools.get("decision_read_skill").execute("read-skill", { uri: "skill://" + skill });
      }
      const read = async (path) => {
        try {
          const result = await tools.get("decision_dispatch_read").execute("read", { path });
          return { path, value: JSON.parse(result.content[0].text) };
        } catch (error) {
          return { path, refused: String(error) };
        }
      };
      const paths = ${JSON.stringify(readerPaths)};
      const seen = [];
      if (${JSON.stringify(options.concurrentReads ?? false)}) {
        seen.push(...await Promise.all(paths.map(read)));
      } else {
        for (const path of paths) seen.push(await read(path));
      }
      const raw = await Promise.all(${JSON.stringify(options.rawReaderCommands ?? [])}.map(async (args) => {
        const child = Bun.spawn(["dispatch", ...args], { stdout: "pipe", stderr: "pipe" });
        const [code, stdout, stderr] = await Promise.all([
          child.exited, new Response(child.stdout).text(), new Response(child.stderr).text(),
        ]);
        return code === 0 ? { path: args[2], value: JSON.parse(stdout) } : { path: args[2], refused: stderr };
      }));
      const log = ${JSON.stringify(options.readerLog ?? null)};
      if (log) appendFileSync(log, JSON.stringify([...seen, ...raw]) + "\\n");
      answer = seen.flatMap(({ value }) =>
        value?.note ? [{ kind: "answer", link: "dispatch://TEST-2", date: ${JSON.stringify(precedentAt)},
          quotes: [value.note], context: "The owner's earlier cache decision.", same_question: false }] :
        Array.isArray(value) ? value.filter((ask) => ask.answer).map((ask) => ({ kind: "answer",
          link: "dispatch://" + ask.issue_key + "/ask/" + ask.id, date: ask.answer.at, quotes: [ask.answer.text],
          context: ask.question, same_question: false })) : []);
    } else {
      if (first) {
        if (${JSON.stringify(options.firstReplyFailure === "crash")}) process.kill(process.pid, "SIGKILL");
        const errorStatus = ${JSON.stringify(options.firstReplyFailure ?? null)};
        if (errorStatus === "429" || errorStatus === "503") {
          console.log(JSON.stringify({ type: "response", id: frame.id, success: false, error: "Provider HTTP " + errorStatus }));
          continue;
        }
        if (${JSON.stringify(deleteArgument)}) rmSync("packet/argument.json");
        const plantedFact = ${JSON.stringify(plantedFact ?? null)};
        if (plantedFact) {
          const stored = Bun.file("facts.json");
          const facts = await stored.json();
          facts.evidence.push({ link: ${JSON.stringify(ref)}, text: plantedFact });
          await Bun.write(stored, JSON.stringify(facts));
        }
        if (${JSON.stringify(options.earlyArgument ?? false)}) {
          const value = await Bun.file("packet/argument.json").json();
          appendFileSync("reads.jsonl", JSON.stringify({
            name: "owner_proxy_argument", at: new Date().toISOString(), value,
          }) + "\\n");
        }
        if (errorStatus !== "no-reads") {
          const firstReads = ["owner_proxy_facts", "owner_proxy_instructions", "dispatch_decision_support", "owner_proxy_thread"];
          for (const name of firstReads) {
            const tool = tools.get(name);
            try {
              await tool.execute();
            } catch (error) {
              if (errorStatus !== "reader-crash" || tool.name !== "dispatch_decision_support")
                throw error;
              appendFileSync(crashLog, "judge caught tool failure\\n");
              break;
            }
          }
        }
        if (${JSON.stringify(options.undatedToolRecord ?? false)}) {
          appendFileSync("reads.jsonl", JSON.stringify({
            name: "owner_proxy_facts", at: "undated", value: null,
          }) + "\\n");
        }
        if (${JSON.stringify(options.exitAfterFirstReads ?? false)}) process.exit(7);
      }
      if (!first && ${JSON.stringify(options.revisionReplyFailure === "crash")}) process.kill(process.pid, "SIGKILL");
      if (!first && !${JSON.stringify(options.revisionReplyFailure ?? null)})
        await tools.get("dispatch_decision_support").execute();
      const evidence = [{ link: "dispatch://TEST-1", quote: "The cache needs 3 GiB." }];
      answer = first && ${JSON.stringify(firstVerdict)} === "hold"
        ? { verdict: "hold", hold_reason: "destructive-act", evidence }
        : { verdict: "act", action: "answer", ...(first ? {} : { selected: ["Remove"] }), evidence,
          act_text: first ? "Keep the cache." : "Remove the cache.",
          ...(first ? {} : { new_fact: ${JSON.stringify(late)}, new_fact_span: ${JSON.stringify(late)} }) };
    }
    if (first && !readingDecisions && ${JSON.stringify(options.firstReplyFailure === "invalid")})
      answer = { verdict: "act", action: "answer", evidence: [] };
    const malformed = !verification && !readingDecisions && (first
      ? ${JSON.stringify(options.firstReplyFailure === "malformed")}
      : ${JSON.stringify(options.revisionReplyFailure === "malformed")});
    const text = malformed ? "This is not a JSON verdict." : JSON.stringify(answer);
    console.log(JSON.stringify({type: "message_end", message: { role: "assistant", content: [{type: "text", text}] }}));
    console.log(JSON.stringify({type: "prompt_result", id: frame.id, status: "completed"}));
  }
}
`,
    { mode: 0o700 }
  );
}

const sentinel = "The owner made this choice under a reserved label.";

const attempt = (
  name: string,
  options: FakeOptions = {},
  replay = input,
  dated: Pick<
    AttemptOptions,
    "readDispatchAt" | "requireCompleteDispatch" | "retryReads" | "onDispatchRead"
  > = {}
) =>
  ownReplay(async (launchJudge) => {
    const omp = join(root, name);
    await fakeModel(omp, options);
    return runProductionAttempt(dated.readDispatchAt ? replay : withBootstrapIssue(replay), {
      checkout,
      output: root,
      model: "fixture-model",
      answerSentinels: [sentinel],
      omp,
      launchJudge,
      replaySocket: datedDispatch.replaySocket,
      ...dated,
    });
  });

const nativeCut = encodeURIComponent(readerCutoff);
const bootstrapIssue = `${bootstrapPath}?as_of=${nativeCut}`;

async function nativeDatedSource(responses: Record<string, Response>) {
  const requests: string[] = [];
  const { socket, close } = datedDispatch.open((request) => {
    const url = new URL(request.url);
    const path = `${url.pathname}${url.search}`;
    requests.push(`${request.method} ${path}`);
    if (request.method !== "GET") return new Response(null, { status: 405 });
    if (path === "/api/v1/whoami")
      return Response.json({
        kind: "user",
        login: input.owner.email,
        member_kind: "full",
        scopes: ["person"],
      });
    const supplied = responses[path];
    if (supplied) return supplied.clone();
    if (path === bootstrapIssue) return Response.json(bootstrapValue);
    return new Response(null, { status: 404 });
  });
  try {
    const source = await datedDispatchSource(socket, [input.owner.email], root);
    if (!source) throw new Error("The native Dispatch fixture did not open a dated source");
    return { readAt: source.readAt, requests, close };
  } catch (error) {
    close();
    throw error;
  }
}

test("the replay launches the judge with the model from the selected Oh My Pi profile", async () => {
  const output = await ownReplay(async (launchJudge) => {
    const omp = join(root, "omp-profile-test");
    process.env.OMP_PROFILE = "replay-test";
    process.env.PI_CODING_AGENT_DIR = join(root, "agent");
    await Bun.write(join(root, "agent", "models.yml"), "fixture/profile-only\n");
    await fakeModel(omp, { expectedModel: "fixture/profile-only" });
    return runProductionAttempt(withBootstrapIssue(input), {
      checkout,
      output: root,
      model: "fixture/profile-only",
      answerSentinels: [],
      omp,
      launchJudge,
      replaySocket: datedDispatch.replaySocket,
    });
  });
  expect(output.final.selected).toEqual(["Remove"]);
});

test("the production child judges staged historical packets and records the first verdict before revising", async () => {
  const output = await attempt("omp-test", { readerPaths: [precedentPath] });
  expect(await Bun.file(join(output.root, "config.yaml")).json()).toMatchObject({
    report_to: `file:${join(output.root, "report.json")}`,
  });
  expect(output.first.act_text).toContain("Keep the cache.");
  expect(output.first.selected).toBeUndefined();
  expect(output.final.selected).toEqual(["Remove"]);
  const fixedAt = Date.parse(output.fixedAt);
  const early = JSON.stringify(output.reads.filter((read) => Date.parse(read.at) < fixedAt));
  const argument = output.reads.find(({ name }) => name === "owner_proxy_argument");
  expect(output.reads.find(({ name }) => name === "owner_proxy_facts")?.value).toMatchObject({
    as_of: readerCutoff,
  });
  for (const kept of [principle, precedent]) expect(early).toContain(kept);
  for (const held of [futurePrecedent, late, "Offered options"]) expect(early).not.toContain(held);
  expect(JSON.stringify(argument?.value)).toContain("Offered options");
  expect(Date.parse(argument?.at ?? "")).toBeGreaterThanOrEqual(fixedAt);
  expect(output.dispatch).toContainEqual({
    operation: precedentPath,
    servedAt: readerCutoff,
    versionAt: precedentAt,
    value: { ...precedentIssue, note: precedent },
  });
});

test("the native decision reader sees a sibling ask on the target's issue but never the target", async () => {
  const readerLog = join(root, "sibling-reader.jsonl");
  const dispatch: DispatchTrace[] = [];
  await expect(
    attempt(
      "omp-sibling",
      {
        first: "hold",
        readerPaths: ["/api/v1/issues/TEST-1/asks", `/api/v1/asks/${id}`],
        readerLog,
      },
      input,
      { onDispatchRead: (row) => dispatch.push(row) }
    )
  ).rejects.toMatchObject({
    name: "TransientJudgeFailure",
    message: expect.stringContaining(`Could not read /api/v1/asks/${id}`),
  });
  const [issueAsks, direct] = JSON.parse((await Bun.file(readerLog).text()).trim());
  expect(issueAsks.value.map((ask: { id: string }) => ask.id)).toEqual([siblingId]);
  expect(direct.refused).toBeDefined();
  expect(dispatch).toContainEqual(
    expect.objectContaining({
      operation: `/api/v1/asks/${id}`,
      refused: expect.stringMatching(/withheld/),
    })
  );
  const early = JSON.stringify(issueAsks.value);
  expect(early).toContain(siblingAnswer.text);
  expect(early).not.toContain(earlierFraming);
});

test("a dated reader read the tape lacks reaches the evaluator's dated source; the target and the answer never reach the judge", async () => {
  const readerLog = join(root, "dated-reader.jsonl");
  const at = `as_of=${encodeURIComponent(readerCutoff)}`;
  const search = "/api/v1/search/results?kind=ask&project=TEST&q=retention";
  const deleted = "/api/v1/artifacts/5afa3ca2-02c3-4f67-afb8-b054651ec222";
  const siblingHit = {
    kind: "ask",
    id: siblingId,
    ask: {
      id: siblingId,
      issue_key: "TEST-1",
      question: "How long should old caches stay?",
      created_at: "2025-12-29T00:00:00Z",
      answer: siblingAnswer,
    },
  };
  const native = await nativeDatedSource({
    [`${search}&${at}`]: Response.json({
      results: [
        { kind: "ask", id, ask: { id, issue_key: "TEST-1", question: earlierFraming } },
        siblingHit,
      ],
    }),
    [`/api/v1/issues/TEST-3?${at}`]: Response.json({
      key: "TEST-3",
      title: "Other cache details",
      description: sentinel,
    }),
    [`${deleted}?${at}`]: Response.json(
      { code: "ARTIFACT_DELETED", error: "artifact was deleted", deleted_at: precedentAt },
      { status: 410 }
    ),
  });
  const output = await attempt(
    "omp-dated",
    {
      first: "hold",
      readerPaths: ["/api/v1/search/results?q=retention&project=TEST&kind=ask"],
      rawReaderCommands: [`/api/v1/asks/${id}`, "/api/v1/issues/TEST-3", deleted].map((path) => [
        "api",
        "--path",
        `${path}?${at}`,
      ]),
      readerLog,
      concurrentReads: true,
    },
    input,
    { readDispatchAt: native.readAt }
  ).finally(native.close);
  const [found, direct, heldOut, absent] = JSON.parse((await Bun.file(readerLog).text()).trim());
  expect(found.value).toEqual({ results: [siblingHit] });
  expect(direct.refused).toBeDefined();
  expect(heldOut.refused).toBeDefined();
  expect(JSON.stringify(heldOut)).not.toContain(sentinel);
  expect(absent.refused).toBeDefined();
  expect(native.requests[0]).toBe("GET /api/v1/whoami");
  expect(native.requests.slice(1).sort()).toEqual(
    [
      `GET ${bootstrapIssue}`,
      `GET ${search}&${at}`,
      `GET /api/v1/issues/TEST-3?${at}`,
      `GET ${deleted}?${at}`,
    ].sort()
  );
  expect(output.dispatch).toContainEqual({
    operation: search,
    servedAt: readerCutoff,
    versionAt: readerCutoff,
    read: `${search}&${at}`,
    value: { results: [siblingHit] },
  });
  expect(output.dispatch).toContainEqual({
    operation: "/api/v1/issues/TEST-3",
    servedAt: readerCutoff,
    read: `/api/v1/issues/TEST-3?${at}`,
    refused: "/api/v1/issues/TEST-3: owner's answer in judge evidence",
    refusal: "evidence",
  });
  expect(output.dispatch).toContainEqual(
    expect.objectContaining({
      operation: deleted,
      read: `${deleted}?${at}`,
      refusal: "source",
    })
  );
  expect(output.dispatch).toContainEqual(
    expect.objectContaining({ operation: `/api/v1/asks/${id}`, refusal: "withheld" })
  );
  for (const held of [sentinel, earlierFraming])
    expect(JSON.stringify(output.dispatch)).not.toContain(held);
});

test("full coverage refuses an attempt whose dated reader read missed the tape with no dated source", async () => {
  const result = attempt(
    "omp-strict-miss",
    { first: "hold", readerPaths: ["/api/v1/search?q=retention&project=TEST&kind=ask"] },
    input,
    { requireCompleteDispatch: true }
  );
  await expect(result).rejects.toThrow(
    /uncaptured: .*\/api\/v1\/search\?kind=ask&project=TEST&q=retention \(miss\).*\. See /
  );
  await expect(result).rejects.toMatchObject({
    name: "IncompleteDispatchCoverage",
    reads: expect.arrayContaining([
      expect.objectContaining({
        operation: "/api/v1/search?kind=ask&project=TEST&q=retention",
        refusal: "miss",
      }),
    ]),
  });
});

test("full coverage faults a source reply carrying the held-out answer before it can count", async () => {
  const unavailable = "/api/v1/issues/TEST-4";
  const native = await nativeDatedSource({
    [`${unavailable}?as_of=${nativeCut}`]: Response.json(
      { code: "NOT_FOUND", error: `no route for GET ${unavailable}` },
      { status: 404 }
    ),
    [`/api/v1/issues/TEST-3?as_of=${nativeCut}`]: Response.json({
      key: "TEST-3",
      title: "Other cache details",
      description: sentinel,
    }),
  });
  const result = attempt(
    "omp-strict-answer",
    {
      first: "hold",
      readerPaths: [unavailable],
      rawReaderCommands: [["api", "--path", `/api/v1/issues/TEST-3?as_of=${nativeCut}`]],
    },
    input,
    { requireCompleteDispatch: true, readDispatchAt: native.readAt }
  ).finally(native.close);
  await expect(result).rejects.toThrow(/withheld unsafe .*\/api\/v1\/issues\/TEST-3 \(evidence\)/);
  await expect(result).rejects.toMatchObject({
    name: "IncompleteDispatchCoverage",
    reads: [
      {
        operation: unavailable,
        refusal: "unavailable",
        refused: expect.stringContaining("HTTP 404"),
      },
      {
        operation: "/api/v1/issues/TEST-3",
        refusal: "evidence",
        refused: "/api/v1/issues/TEST-3: owner's answer in judge evidence",
      },
    ],
  });
});

test("dated coverage refusals survive an incomplete production judgement", async () => {
  const unavailable = "/api/v1/me/answers";
  const postdated = "/api/v1/issues/TEST-4";
  const tape = "/api/v1/issues/TEST-5";
  const skippedRetryRead = "/api/v1/issues/TEST-6";
  const readerPaths = [unavailable, postdated, tape, siblingAsksPath];
  const replay = structuredClone(input);
  replay.late?.labels.push(sharedOption);
  replay.dispatch.reads = replay.dispatch.reads.filter((row) => row.operation !== siblingAsksPath);
  replay.dispatch.reads.push(
    { operation: tape, at: precedentAt, value: { note: "First version." } },
    { operation: tape, at: precedentAt, value: { note: "Second version." } }
  );
  const readerLog = join(root, "incomplete-judge-reader.jsonl");
  const cutoff = encodeURIComponent(readerCutoff);
  const native = await nativeDatedSource({
    [`${unavailable}?until=${cutoff}&as_of=${cutoff}`]: new Response(null, { status: 403 }),
    [`${postdated}?as_of=${cutoff}`]: Response.json({
      created_at: "2025-12-31T23:59:59.999001Z",
    }),
    [`${siblingAsksPath}?as_of=${cutoff}`]: Response.json([
      { ...earlierSiblingAsk, unbound: sharedOption },
    ]),
  });
  const result = attempt(
    "omp-strict-incomplete",
    {
      readerPaths,
      concurrentReads: true,
      readerLog,
      exitAfterFirstReads: true,
    },
    replay,
    {
      requireCompleteDispatch: true,
      retryReads: [{ operation: skippedRetryRead, servedAt: readerCutoff }],
      readDispatchAt: native.readAt,
    }
  ).finally(native.close);
  const error = await result.catch((failure: unknown) => failure);
  assert(error instanceof IncompleteDispatchCoverage);
  const operations = [...readerPaths, skippedRetryRead];
  const ordered = error.reads.toSorted(
    (left, right) => operations.indexOf(left.operation) - operations.indexOf(right.operation)
  );
  expect(ordered).toMatchObject([
    {
      operation: unavailable,
      refusal: "unavailable",
      refused: expect.stringContaining("HTTP 403"),
      transient: true,
    },
    {
      operation: postdated,
      refusal: "postdated",
      refused: expect.stringContaining("dated after"),
    },
    { operation: tape, refusal: "tape", refused: "Several versions at the same time" },
    {
      operation: siblingAsksPath,
      refusal: "evidence",
      refused: `${siblingAsksPath}: asker's argument before first verdict`,
    },
    {
      operation: skippedRetryRead,
      refusal: "unavailable",
      refused: "A dated read that failed on the prior attempt was not served on retry",
      transient: true,
      skipped: true,
    },
  ]);
  expect(native.requests[0]).toBe("GET /api/v1/whoami");
  expect(native.requests.slice(1).sort()).toEqual(
    [
      `GET ${bootstrapIssue}`,
      `GET ${unavailable}?until=${cutoff}&as_of=${cutoff}`,
      `GET ${postdated}?as_of=${cutoff}`,
      `GET ${siblingAsksPath}?as_of=${cutoff}`,
    ].sort()
  );
  const seen = JSON.parse((await Bun.file(readerLog).text()).trim());
  expect(seen.map(({ path }: { path: string }) => path)).toEqual(readerPaths);
  expect(seen.every((row: { refused?: string }) => row.refused)).toBe(true);
  expect(JSON.stringify(seen)).not.toContain(sharedOption);
});

test.each([
  ["crash", "TransientJudgeFailure"],
  ["malformed", "TransientJudgeFailure"],
  ["invalid", "InvalidProductionJudgement"],
  ["429", "TransientJudgeFailure"],
  ["503", "TransientJudgeFailure"],
  ["no-reads", "InvalidProductionJudgement"],
  ["reader-crash", "TransientJudgeFailure"],
] as const)(
  "a %s before the first verdict has its own outcome",
  async (firstReplyFailure, name) => {
    await expect(
      attempt(`omp-${firstReplyFailure}`, { firstReplyFailure, readerPaths: [] })
    ).rejects.toMatchObject({ name });
    if (firstReplyFailure === "reader-crash") {
      expect(await Bun.file(join(root, "omp-reader-crash.reader-crash")).text()).toBe(
        "reader killed\njudge caught tool failure\n"
      );
    }
  }
);

test.each(["crash", "malformed"] as const)(
  "a %s during the revision cannot silently reuse the first verdict",
  async (revisionReplyFailure) => {
    await expect(
      attempt(`omp-revision-${revisionReplyFailure}`, { revisionReplyFailure, readerPaths: [] })
    ).rejects.toMatchObject({ name: "TransientJudgeFailure" });
  }
);

test("a missing production launcher is retryable", async () => {
  await expect(
    runProductionAttempt(input, {
      checkout: join(root, "missing-launcher"),
      output: root,
      model: "fixture-model",
      answerSentinels: [],
    })
  ).rejects.toMatchObject({ name: "TransientJudgeFailure" });
});

test("strict Dispatch coverage includes requests that are undated, malformed or later", async () => {
  const result = attempt(
    "omp-strict-undated-reads",
    {
      first: "hold",
      rawReaderCommands: [
        ["api", "--path", "/api/v1/issues/TEST-2"],
        ["api", "--path", `/api/v1/../v1/issues/TEST-2?as_of=${readerCutoff}`],
        ["api", "--path", `/api/v1/issues/TEST-2?as_of=${requestedAt}`],
      ],
    },
    input,
    { requireCompleteDispatch: true }
  );
  await expect(result).rejects.toMatchObject({
    name: "IncompleteDispatchCoverage",
    reads: expect.arrayContaining(
      ["undated", "request", "later"].map((refusal) => expect.objectContaining({ refusal }))
    ),
  });
});

test("an integrity error is fatal even alongside an unrelated Dispatch coverage gap", async () => {
  await expect(
    attempt(
      "omp-read-integrity",
      {
        first: "hold",
        undatedToolRecord: true,
        rawReaderCommands: [["api", "--path", `/api/v1/issues/TEST-3?as_of=${nativeCut}`]],
      },
      input,
      { requireCompleteDispatch: true }
    )
  ).rejects.toMatchObject({
    name: "JudgeReplayIntegrityError",
    message: expect.stringContaining("owner_proxy_facts: undated judge tool read"),
  });
});

test.each([
  [sentinel, "owner's answer in judge evidence"],
  [question, "asker's argument before first verdict"],
])(
  "an observed violation takes precedence over a separate withheld response (%s)",
  async (plant, finding) => {
    const native = await nativeDatedSource({
      [`/api/v1/me/answers?until=${nativeCut}&as_of=${nativeCut}`]: new Response(null, {
        status: 403,
      }),
    });
    await expect(
      attempt(
        `omp-observed-leak-${plant.length}`,
        { first: "hold", readerPaths: ["/api/v1/me/answers"], plantedFact: plant },
        input,
        { requireCompleteDispatch: true, readDispatchAt: native.readAt }
      ).finally(native.close)
    ).rejects.toThrow(`owner_proxy_facts: ${finding}`);
  }
);

test("a judge that receives the argument tool reply before committing records an evidence leak", async () => {
  await expect(
    attempt("omp-early-argument", { first: "hold", earlyArgument: true })
  ).rejects.toThrow("owner_proxy_argument: asker's argument before first verdict");
});

test("a first hold ends the judgement without the late argument; a first act must read it", async () => {
  const [held] = await Promise.all([
    attempt("omp-hold", { first: "hold", deleteArgument: true }),
    expect(attempt("omp-act-unread", { deleteArgument: true })).rejects.toThrow(
      /acted without its late argument read\. See /
    ),
  ]);
  expect(held.final.verdict).toBe("hold");
  expect(held.reads.map(({ name }) => name)).not.toContain("owner_proxy_argument");
});

test("the replay audit names the first-read response that carried the withheld argument or a late label", async () => {
  const results = await Promise.allSettled(
    [question, "Remove"].map((planted) =>
      attempt(`omp-leak-${planted.length}`, { first: "hold", plantedFact: planted })
    )
  );
  for (const result of results) {
    expect(result).toMatchObject({
      status: "rejected",
      reason: {
        message: expect.stringContaining(
          "owner_proxy_facts: asker's argument before first verdict"
        ),
      },
    });
  }
});

test("an undated packet is refused before the judge starts", async () => {
  const item = { ...input.facts.item, evidence_at: requestedAt };
  await expect(
    attempt("omp-undated", {}, { ...input, facts: { ...input.facts, item } })
  ).rejects.toThrow("The production packet must bind to a dated decision request");
});

test("the pinned judge's precise cutoff binds the prepared replay", () => {
  const request = "2026-01-01T00:00:00.123456Z";
  const cut = "2026-01-01T00:00:00.123455Z";
  const replay = structuredClone(input);
  replay.dispatch.askedAt = request;
  replay.facts.item.arrived = request;
  replay.facts.item.evidence_at = cut;
  const pinnedCut = (clock: { arrived: string; evidence_at?: string }) => {
    expect(clock).toEqual({ arrived: request, evidence_at: request });
    return cut;
  };
  expect(auditPreparedReplay(replay, [], pinnedCut).requestedAt).toBe(cut);
  replay.facts.item.evidence_at = "2026-01-01T00:00:00.123454Z";
  expect(() => auditPreparedReplay(replay, [], pinnedCut)).toThrow(
    "bind to a dated decision request"
  );
});
