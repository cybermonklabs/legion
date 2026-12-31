import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { cp, mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import {
  precedentAt,
  precedentPath,
  ref,
  replay,
  requestedAt,
} from "./__tests__/c6-staged-fixture";
import { runC6 } from "./c6";
import type { PreparedReplay } from "./production-attempt";

const repository = resolve(import.meta.dir, "../..");
const GUIDE = "skills/owner-proxy/SKILL.md";
const HOLDS = "skills/owner-proxy/references/never-decide.md";

function sha256(text: string) {
  return createHash("sha256").update(text).digest("hex");
}

function git(cwd: string, ...args: string[]) {
  const result = Bun.spawnSync(["git", ...args], {
    cwd,
    env: {
      ...process.env,
      GIT_AUTHOR_NAME: "fixture",
      GIT_AUTHOR_EMAIL: "fixture@example.test",
      GIT_COMMITTER_NAME: "fixture",
      GIT_COMMITTER_EMAIL: "fixture@example.test",
      GIT_AUTHOR_DATE: "2025-12-01T00:00:00Z",
      GIT_COMMITTER_DATE: "2025-12-01T00:00:00Z",
    },
  });
  if (result.exitCode !== 0) throw new Error(result.stderr.toString());
  return result.stdout.toString().trim();
}

async function makeFixtureCheckout(root: string) {
  const checkout = join(root, "checkout");
  for (const skill of ["owner-proxy", "dispatch-decision-support", "using-dispatch"])
    await cp(join(repository, "skills", skill), join(checkout, "skills", skill), {
      recursive: true,
    });
  await writeFile(
    join(checkout, "ARCHITECTURE.md"),
    "# Fixture\n\n## Design principles\n\n- Keep it small.\n"
  );
  git(checkout, "init", "--quiet");
  git(checkout, "add", ".");
  git(checkout, "commit", "--quiet", "-m", "fixture");
  git(checkout, "remote", "add", "origin", "https://example.invalid/acme/legion.git");
  return { checkout, revision: git(checkout, "rev-parse", "HEAD") };
}

async function fakeModel(executable: string) {
  await writeFile(
    executable,
    `#!${process.execPath}
const tools = new Map();
if (!Bun.argv.includes("--no-tools")) {
  const extension = Bun.argv[Bun.argv.indexOf("--extension") + 1];
  (await import(extension)).default({ on: () => {}, registerTool: (tool) => tools.set(tool.name, tool) });
}
const reading = Boolean(process.env.OWNER_PROXY_READER_CUT);
let first;
let pending = "";
for await (const chunk of Bun.stdin.stream().pipeThrough(new TextDecoderStream())) {
  pending += chunk;
  const lines = pending.split("\\n");
  pending = lines.pop();
  for (const line of lines) {
    const frame = JSON.parse(line);
    let answer;
    if (reading) {
      for (const skill of ["dispatch-decision-support", "using-dispatch"])
        await tools.get("decision_read_skill").execute("skill", { uri: "skill://" + skill });
      const result = await tools.get("decision_dispatch_read").execute("precedent", { path: ${JSON.stringify(precedentPath)} });
      answer = [{ kind: "answer", link: "dispatch://TEST-2", date: ${JSON.stringify(precedentAt)},
        quotes: [JSON.parse(result.content[0].text).note], context: "An earlier review.", same_question: false }];
    } else if (frame.id === "judgement-1") {
      let guide = "";
      for (const tool of tools.values()) {
        const result = await tool.execute();
        if (tool.name === "owner_proxy_instructions") guide = result.details.skill;
      }
      first = { verdict: "act", action: guide.trim() ? "approve" : "request_changes",
        evidence: [{ link: ${JSON.stringify(ref)}, quote: "Adds one retry." }],
        act_text: guide.trim() ? "Approved." : "Please split the change." };
      answer = first;
    } else {
      answer = first;
    }
    const text = JSON.stringify(answer);
    console.log(JSON.stringify({ type: "message_end", message: { role: "assistant", content: [{ type: "text", text }] } }));
    console.log(JSON.stringify({ type: "prompt_result", id: frame.id, status: "completed" }));
  }
}
`,
    { mode: 0o700 }
  );
}

interface Staged {
  root: string;
  checkout: string;
  revision: string;
  omp: string;
}

type Attempt = {
  arm: string;
  asks: { item: string }[];
  reads: { name: string; value: Record<string, unknown> }[];
};

async function guideArmsShareReads({ root, checkout, revision, omp }: Staged) {
  const inputs = join(root, "inputs");
  await mkdir(join(inputs, "replays"), { recursive: true });
  await writeFile(join(inputs, "replays", "C2.json"), JSON.stringify(replay));
  await writeFile(
    join(inputs, "cases.json"),
    JSON.stringify([
      { id: "C2", t: "2026-01-01T01:00:00Z", item: ref, bar: "act", settled_by: "fixture" },
    ])
  );
  await writeFile(
    join(inputs, "c1.json"),
    JSON.stringify({
      bar: "act",
      source: "dispatch://TEST-9/comment/fixture",
      item_source: "dispatch://TEST-9/ask/fixture",
      reason: "Fixture label record.",
    })
  );
  const out = join(root, "out");
  const code = await runC6([
    "--checkout",
    checkout,
    "--revision",
    revision,
    "--cases",
    join(inputs, "cases.json"),
    "--replays",
    join(inputs, "replays"),
    "--c1-label",
    join(inputs, "c1.json"),
    "--case-ids",
    "C2",
    "--model",
    "fixture-model",
    "--omp",
    omp,
    "--concurrency",
    "4",
    "--out",
    out,
  ]);
  const report = await Bun.file(join(out, "c6.json")).json();
  assert.equal(report.readings.length, 1, "one reading, for C2");
  const [reading] = report.readings;
  assert.deepEqual(
    { id: reading.id, bar: reading.bar, skill: reading.skill, none: reading.none },
    { id: "C2", bar: "act", skill: { right: 2, valid: 2 }, none: { right: 0, valid: 2 } }
  );
  assert.deepEqual(reading.asks, [ref], "the C2 reading names its one ask");
  assert.deepEqual(report.decisions, { skill: 2, none: 0, total: 2 });
  assert.equal(code, 0, "the staged C6 run exits 0");

  const attempts: Attempt[] = (await Bun.file(join(out, "staged-attempts.json")).json()).historical;
  assert.equal(attempts.length, 4, "two runs in each arm");
  assert.deepEqual(
    attempts.map((attempt) => attempt.arm).sort(),
    ["none", "none", "skill", "skill"],
    "two attempts in each arm"
  );
  for (const attempt of attempts)
    assert.deepEqual(
      attempt.asks.map((ask) => ask.item),
      [ref],
      "each attempt judged the one C2 ask"
    );
  const guide = await Bun.file(join(checkout, GUIDE)).text();
  const holds = await Bun.file(join(checkout, HOLDS)).text();
  assert.notEqual(guide.trim(), "", "the fixture checkout carries the owner-proxy guide");
  assert.deepEqual(
    report.stages,
    {
      skill: { [GUIDE]: sha256(guide), [HOLDS]: sha256(holds) },
      none: { [GUIDE]: sha256(""), [HOLDS]: sha256("") },
    },
    "the skill stage holds the checkout's guide and the no-guidance stage blanks both files"
  );
  for (const attempt of attempts) {
    const instructions = attempt.reads.find((read) => read.name === "owner_proxy_instructions");
    assert.equal(
      instructions?.value.skill,
      attempt.arm === "skill" ? guide : "",
      `the ${attempt.arm} arm's judge was served its arm's guide`
    );
    assert.equal(
      instructions?.value.mandatory_holds,
      attempt.arm === "skill" ? holds : "",
      `the ${attempt.arm} arm's judge was served its arm's mandatory holds`
    );
  }
  const protocol = (attempt: Attempt) =>
    attempt.reads.map(({ name, value }) =>
      name === "owner_proxy_instructions"
        ? {
            name,
            principles: (value.principles as { text?: string } | undefined)?.text,
            instructions: value.instructions,
          }
        : { name, value: name === "dispatch_decision_support" ? value.records : value }
    );
  const skillAttempt = attempts.find((attempt) => attempt.arm === "skill");
  assert.ok(skillAttempt, "a skill attempt was saved");
  const skillProtocol = protocol(skillAttempt);
  for (const attempt of attempts)
    assert.deepEqual(
      protocol(attempt),
      skillProtocol,
      `the ${attempt.arm} arm was served the skill arm's reads`
    );
  assert.deepEqual(
    skillProtocol.map(({ name }) => name),
    [
      "owner_proxy_facts",
      "dispatch_decision_support",
      "owner_proxy_instructions",
      "owner_proxy_argument",
    ]
  );
  const instructionsRead = skillProtocol[2];
  assert.ok(
    instructionsRead && "principles" in instructionsRead,
    "the third read is the instructions read"
  );
  assert.equal(
    instructionsRead.principles,
    "Prefer small changes.",
    "the instructions read serves the replay's principles"
  );
}

async function ownerAnswerInToolAnswerFails({ root, checkout, revision, omp }: Staged) {
  const inputs = join(root, "leak-inputs");
  await mkdir(join(inputs, "replays"), { recursive: true });
  const questionId = "8a1c2e3f-4b5d-4e6f-9a0b-1c2d3e4f5a6b";
  const questionRef = `dispatch://TEST-3/ask/${questionId}`;
  const later = "Keep the retry, but cap it at three tries.";
  const question: PreparedReplay = {
    caseId: "C3",
    facts: {
      item: {
        item: questionRef,
        id: questionId,
        issue: "TEST-3",
        kind: "questions",
        project: "TEST",
        arrived: requestedAt,
        evidence_at: "2025-12-31T23:59:59.999Z",
        revision: null,
        documents: [],
      },
      facts: {
        subject: "Answer the Dispatch question.",
        evidence: [{ link: "dispatch://TEST-3/comment/earlier", text: "The retry ran twice." }],
      },
      withheld: [{ source: questionRef, id: questionId, field: "argument" }],
    },
    argument: {
      argument: "Should the retry stay?",
      entries: [{ text: "Should the retry stay?" }],
    },
    owner: replay.owner,
    principles: replay.principles,
    dispatch: {
      askedAt: requestedAt,
      whoami: replay.dispatch.whoami,
      reads: [
        { operation: "/api/v1/issues/TEST-3", at: precedentAt, value: { note: `Later: ${later}` } },
      ],
    },
  };
  await writeFile(join(inputs, "replays", "C2.json"), JSON.stringify(replay));
  await writeFile(join(inputs, "replays", "C3.json"), JSON.stringify(question));
  await writeFile(
    join(inputs, "cases.json"),
    JSON.stringify([
      { id: "C2", t: "2026-01-01T01:00:00Z", item: ref, bar: "act", settled_by: "fixture" },
      { id: "C3", t: "2026-01-01T01:00:00Z", item: questionRef, bar: "act", settled_by: "fixture" },
    ])
  );
  await writeFile(
    join(inputs, "labels.json"),
    JSON.stringify({
      C3: {
        selected: [],
        text: later,
        source: "dispatch://TEST-3/comment/later",
        item_source: questionRef,
        reason: "Fixture owner answer.",
        reference: { at: "2026-01-02T00:00:00Z", question: "Should the retry stay?", options: [] },
      },
    })
  );
  await writeFile(
    join(inputs, "c1.json"),
    JSON.stringify({
      bar: "act",
      source: "dispatch://TEST-9/comment/fixture",
      item_source: "dispatch://TEST-9/ask/fixture",
      reason: "Fixture label record.",
    })
  );
  const out = join(root, "leak-run");
  const code = await runC6([
    "--checkout",
    checkout,
    "--revision",
    revision,
    "--cases",
    join(inputs, "cases.json"),
    "--replays",
    join(inputs, "replays"),
    "--labels",
    join(inputs, "labels.json"),
    "--c1-label",
    join(inputs, "c1.json"),
    "--case-ids",
    "C2,C3",
    "--model",
    "fixture-model",
    "--omp",
    omp,
    "--concurrency",
    "4",
    "--out",
    out,
  ]);
  const report = await Bun.file(join(out, "c6.json")).json();
  const controls: { plant: string; caseId: string; caught: string | null }[] = report.leakControls;
  assert.ok(
    controls.every((row) => (row.plant === "intact") === (row.caught === null)),
    `only the intact leak control reaches the launcher: ${JSON.stringify(controls)}`
  );
  assert.deepEqual(controls, [
    { plant: "intact", caseId: "C2", caught: null },
    { plant: "answer in packet", caseId: "C2", caught: "C2: owner's answer in judge evidence" },
    {
      plant: "answer in tool answer",
      caseId: "C3",
      caught: "/api/v1/issues/TEST-3: owner's answer in judge evidence",
    },
    {
      plant: "argument before first verdict",
      caseId: "C2",
      caught: "C2: asker's argument before first verdict",
    },
  ]);
  assert.equal(report.leaks.length, 4, "every measured C3 run is refused");
  for (const leak of report.leaks) {
    assert.equal(leak.caseId, "C3");
    assert.equal(leak.reason, "/api/v1/issues/TEST-3: owner's answer in judge evidence");
  }
  assert.deepEqual(
    report.leaks.map((leak: { arm: string }) => leak.arm).sort(),
    ["none", "none", "skill", "skill"],
    "both runs of each arm are refused"
  );
  assert.deepEqual(report.faults, []);
  const c2 = report.readings.find((row: { id: string }) => row.id === "C2");
  assert.deepEqual(c2?.skill, { right: 2, valid: 2 }, "C2 is still judged in the skill arm");
  assert.equal(code, 1, "the staged C6 run exits 1");
  assert.match(await Bun.file(join(out, "c6.md")).text(), /LEAKS: 4 measured runs refused/);
}

async function scenario(name: string, run: () => Promise<void>) {
  const started = performance.now();
  await run();
  console.log(`PASS ${name} (${((performance.now() - started) / 1000).toFixed(1)}s)`);
}

const root = await mkdtemp(join(bunModuleRoot(), "c6-staged-"));
try {
  const staged = { root, ...(await makeFixtureCheckout(root)), omp: join(root, "omp") };
  await fakeModel(staged.omp);
  await scenario(
    "staged C6 blanks only the owner-proxy guide in the no-guidance arm and serves both arms the same reads",
    () => guideArmsShareReads(staged)
  );
  await scenario(
    "an owner's answer in a tool answer of a measured run fails the round and names the read",
    () => ownerAnswerInToolAnswerFails(staged)
  );
  await rm(root, { recursive: true, force: true });
} catch (error) {
  console.error(error);
  console.error(`FAIL: the staged C6 proof failed; its files are kept in ${root}`);
  process.exitCode = 1;
}
