import { expect, test } from "bun:test";
import { writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { DISPATCH_QUESTION_SUBJECT } from "../../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import { DispatchSourceRefusal } from "../judge-replay";
import {
  type AttemptOptions,
  auditPreparedReplay,
  type PreparedReplay,
  runProductionAttempt,
} from "../production-attempt";
import { earlierSiblingAsk, sharedOption, siblingAsksPath } from "./c6-staged-fixture";

const root = temporaryDirectory("production judge [replay] 'q' ", { root: bunModuleRoot() });
restoreEnvironment(["OMP_PROFILE", "PI_CODING_AGENT_DIR"]);
const checkout = resolve(import.meta.dir, "../../..");
const requestedAt = "2026-01-01T00:00:00Z";
const readerCutoff = "2025-12-31T23:59:59.999Z";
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
  argument: { argument: argumentText, entries: [{ ...binding, text: argumentText }] },
  late: { texts: [question], labels: ["Keep", "Remove"] },
  owner: { email: "owner@example.test", github: "example-owner" },
  principles: principle,
  dispatch: {
    askedAt: requestedAt,
    whoami: { email: "owner@example.test" },
    reads: [
      { operation: precedentPath, at: precedentAt, value: { note: precedent } },
      { operation: precedentPath, at: "2026-01-02T00:00:00Z", value: { note: futurePrecedent } },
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

interface FakeOptions {
  plantedFact?: string;
  first?: "act" | "hold";
  deleteArgument?: boolean;
  readerPaths?: string[];
  readerLog?: string;
  exitAfterFirstReads?: boolean;
  earlyArgument?: boolean;
}

async function fakeModel(executable: string, options: FakeOptions = {}) {
  const { plantedFact, first: firstVerdict = "act", deleteArgument = false } = options;
  const readerPaths = options.readerPaths ?? [precedentPath];
  await writeFile(
    executable,
    `#!${process.execPath}
import { appendFileSync, rmSync } from "node:fs";
if (Bun.argv.includes("fixture/profile-only")) {
  const model = await Bun.file(process.env.PI_CODING_AGENT_DIR + "/models.yml").text();
  if (process.env.OMP_PROFILE !== "replay-test" || model.trim() !== "fixture/profile-only") {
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
      const seen = [];
      for (const path of ${JSON.stringify(readerPaths)}) {
        try {
          const result = await tools.get("decision_dispatch_read").execute("read", { path });
          seen.push({ path, value: JSON.parse(result.content[0].text) });
        } catch (error) {
          seen.push({ path, refused: String(error) });
        }
      }
      const log = ${JSON.stringify(options.readerLog ?? null)};
      if (log) appendFileSync(log, JSON.stringify(seen) + "\\n");
      answer = seen.flatMap(({ value }) =>
        value?.note ? [{ kind: "answer", link: "dispatch://TEST-2", date: ${JSON.stringify(precedentAt)},
          quotes: [value.note], context: "The owner's earlier cache decision.", same_question: false }] :
        Array.isArray(value) ? value.filter((ask) => ask.answer).map((ask) => ({ kind: "answer",
          link: "dispatch://" + ask.issue_key + "/ask/" + ask.id, date: ask.answer.at, quotes: [ask.answer.text],
          context: ask.question, same_question: false })) : []);
    } else {
      if (first) {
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
        for (const tool of tools.values()) await tool.execute();
        if (${JSON.stringify(options.exitAfterFirstReads ?? false)}) process.exit(7);
      }
      const evidence = [{ link: "dispatch://TEST-1", quote: "The cache needs 3 GiB." }];
      answer = first && ${JSON.stringify(firstVerdict)} === "hold"
        ? { verdict: "hold", hold_reason: "destructive-act", evidence }
        : { verdict: "act", action: "answer", ...(first ? {} : { selected: ["Remove"] }), evidence,
          act_text: first ? "Keep the cache." : "Remove the cache.",
          ...(first ? {} : { new_fact: ${JSON.stringify(late)}, new_fact_span: ${JSON.stringify(late)} }) };
    }
    const text = JSON.stringify(answer);
    console.log(JSON.stringify({type: "message_end", message: { role: "assistant", content: [{type: "text", text}] }}));
    console.log(JSON.stringify({type: "prompt_result", id: frame.id, status: "completed"}));
  }
}
`,
    { mode: 0o700 }
  );
}

const sentinel = "The owner made this choice under a reserved label.";

const attempt = async (
  name: string,
  options: FakeOptions = {},
  replay = input,
  dated: Pick<AttemptOptions, "readDispatchAt" | "requireCompleteDispatch" | "retryReads"> = {}
) => {
  const omp = join(root, name);
  await fakeModel(omp, options);
  return runProductionAttempt(replay, {
    checkout,
    output: root,
    model: "fixture-model",
    answerSentinels: [sentinel],
    omp,
    ...dated,
  });
};

test("the replay launches the judge with the model from the selected Oh My Pi profile", async () => {
  const omp = join(root, "omp-profile-test");
  process.env.OMP_PROFILE = "replay-test";
  process.env.PI_CODING_AGENT_DIR = join(root, "agent");
  await Bun.write(join(root, "agent", "models.yml"), "fixture/profile-only\n");
  await fakeModel(omp);
  const output = await runProductionAttempt(input, {
    checkout,
    output: root,
    model: "fixture/profile-only",
    answerSentinels: [],
    omp,
  });
  expect(output.final.selected).toEqual(["Remove"]);
});

test("the production child judges staged historical packets and records the first verdict before revising", async () => {
  const output = await attempt("omp-test");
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
    value: { note: precedent },
  });
});

test("the native decision reader sees a sibling ask on the target's issue but never the target", async () => {
  const readerLog = join(root, "sibling-reader.jsonl");
  const output = await attempt("omp-sibling", {
    readerPaths: ["/api/v1/issues/TEST-1/asks", `/api/v1/asks/${id}`],
    readerLog,
  });
  const [issueAsks, direct] = JSON.parse((await Bun.file(readerLog).text()).trim());
  expect(issueAsks.value.map((ask: { id: string }) => ask.id)).toEqual([siblingId]);
  expect(direct.refused).toBeDefined();
  expect(output.dispatch).toContainEqual(
    expect.objectContaining({
      operation: `/api/v1/asks/${id}`,
      refused: expect.stringMatching(/withheld/),
    })
  );
  const early = JSON.stringify(output.reads.filter(({ name }) => name !== "owner_proxy_argument"));
  expect(early).toContain(siblingAnswer.text);
  expect(early).not.toContain(earlierFraming);
});

test("a dated reader read the tape lacks reaches the evaluator's dated source; the target and the answer never reach the judge", async () => {
  const readerLog = join(root, "dated-reader.jsonl");
  const at = `as_of=${encodeURIComponent(readerCutoff)}`;
  const search = "/api/v1/search?kind=ask&project=TEST&q=retention";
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
  const answers: Record<string, unknown> = {
    [`${search}&${at}`]: {
      results: [
        { kind: "ask", id, ask: { id, issue_key: "TEST-1", question: earlierFraming } },
        siblingHit,
      ],
    },
    [`/api/v1/issues/TEST-3?${at}`]: { key: "TEST-3", description: sentinel },
  };
  const sent: string[] = [];
  const output = await attempt(
    "omp-dated",
    {
      readerPaths: [
        "/api/v1/search?q=retention&project=TEST&kind=ask",
        `/api/v1/asks/${id}`,
        "/api/v1/issues/TEST-3",
        "/api/v1/issues/TEST-4",
      ],
      readerLog,
    },
    input,
    {
      readDispatchAt: async (path) => {
        sent.push(path);
        if (path in answers) return answers[path];
        throw new DispatchSourceRefusal(`HTTP 404 for ${path}`, 404);
      },
    }
  );
  const [found, direct, heldOut, absent] = JSON.parse((await Bun.file(readerLog).text()).trim());
  expect(found.value).toEqual({ results: [siblingHit] });
  expect(direct.refused).toBeDefined();
  expect(heldOut.refused).toBeDefined();
  expect(JSON.stringify(heldOut)).not.toContain(sentinel);
  expect(absent.refused).toBeDefined();
  expect(sent).toContain(`${search}&${at}`);
  expect(sent).toContain(`/api/v1/issues/TEST-4?${at}`);
  expect(sent.filter((path) => path.includes(id))).toEqual([]);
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
      operation: "/api/v1/issues/TEST-4",
      read: `/api/v1/issues/TEST-4?${at}`,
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
    { readerPaths: ["/api/v1/search?q=retention&project=TEST&kind=ask"] },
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
  const result = attempt("omp-strict-answer", { readerPaths: ["/api/v1/issues/TEST-3"] }, input, {
    requireCompleteDispatch: true,
    readDispatchAt: async (path) => {
      if (new URL(path, "http://dispatch").pathname === "/api/v1/issues/TEST-3")
        return { key: "TEST-3", description: sentinel };
      throw new DispatchSourceRefusal("The fixture has no record for this route", 404);
    },
  });
  await expect(result).rejects.toThrow(/withheld unsafe .*\/api\/v1\/issues\/TEST-3 \(evidence\)/);
  await expect(result).rejects.toMatchObject({
    name: "IncompleteDispatchCoverage",
    reads: [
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
  const replay = structuredClone(input);
  replay.late?.labels.push(sharedOption);
  replay.dispatch.reads = replay.dispatch.reads.filter((row) => row.operation !== siblingAsksPath);
  replay.dispatch.reads.push(
    { operation: tape, at: precedentAt, value: { note: "First version." } },
    { operation: tape, at: precedentAt, value: { note: "Second version." } }
  );
  const readerLog = join(root, "incomplete-judge-reader.jsonl");
  const result = attempt(
    "omp-strict-incomplete",
    {
      readerPaths: [unavailable, postdated, tape, siblingAsksPath],
      readerLog,
      exitAfterFirstReads: true,
    },
    replay,
    {
      requireCompleteDispatch: true,
      retryReads: [{ operation: skippedRetryRead, servedAt: readerCutoff }],
      readDispatchAt: async (path) => {
        switch (new URL(path, "http://dispatch").pathname) {
          case unavailable:
            throw new Error("Fixture dated history returned HTTP 403");
          case postdated:
            return { created_at: "2026-01-02T00:00:00Z" };
          case siblingAsksPath:
            return [earlierSiblingAsk];
          default:
            throw new DispatchSourceRefusal("The fixture has no record for this route", 404);
        }
      },
    }
  );
  await expect(result).rejects.toMatchObject({
    name: "IncompleteDispatchCoverage",
    reads: [
      {
        operation: unavailable,
        refusal: "unavailable",
        refused: expect.stringContaining("HTTP 403"),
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
      },
    ],
  });
  const seen = JSON.parse((await Bun.file(readerLog).text()).trim());
  expect(seen.map(({ path }: { path: string }) => path)).toEqual([
    unavailable,
    postdated,
    tape,
    siblingAsksPath,
  ]);
  expect(seen.every((row: { refused?: string }) => row.refused)).toBe(true);
  expect(JSON.stringify(seen)).not.toContain(sharedOption);
});

test.each([
  [sentinel, "owner's answer in judge evidence"],
  [question, "asker's argument before first verdict"],
])(
  "an observed violation takes precedence over a separate withheld response (%s)",
  async (plant, finding) => {
    await expect(
      attempt(
        `omp-observed-leak-${plant.length}`,
        { readerPaths: ["/api/v1/me/answers"], plantedFact: plant },
        input,
        {
          requireCompleteDispatch: true,
          readDispatchAt: async (path) => {
            if (new URL(path, "http://dispatch").pathname === "/api/v1/me/answers")
              throw new Error("Fixture dated history returned HTTP 403");
            throw new DispatchSourceRefusal("The fixture has no record for this route", 404);
          },
        }
      )
    ).rejects.toThrow(`owner_proxy_facts: ${finding}`);
  }
);

test("a judge that receives the argument tool reply before committing records an evidence leak", async () => {
  await expect(attempt("omp-early-argument", { earlyArgument: true })).rejects.toThrow(
    "owner_proxy_argument: asker's argument before first verdict"
  );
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
  await Promise.all(
    [question, "Remove"].map((planted) =>
      expect(attempt(`omp-leak-${planted.length}`, { plantedFact: planted })).rejects.toThrow(
        "owner_proxy_facts: asker's argument before first verdict"
      )
    )
  );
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
