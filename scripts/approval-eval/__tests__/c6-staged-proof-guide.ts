import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { join } from "node:path";
import { runC6 } from "../c6";
import { ref } from "./c6-staged-fixture";
import { fakeModel, guideArgs, runC6Proof, type Staged } from "./c6-staged-proof-fixture";

const GUIDE = "skills/owner-proxy/SKILL.md";
const HOLDS = "skills/owner-proxy/references/never-decide.md";

function sha256(text: string) {
  return createHash("sha256").update(text).digest("hex");
}

type Attempt = {
  arm: string;
  asks: { item: string }[];
  reads: { name: string; value: Record<string, unknown> }[];
};

async function guideArmsShareReads(staged: Staged) {
  await fakeModel(staged.omp);
  const { args, out } = await guideArgs(staged);
  const { checkout } = staged;
  const code = await runC6(args);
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
      "owner_proxy_instructions",
      "dispatch_decision_support",
      "owner_proxy_thread",
      "owner_proxy_argument",
      "dispatch_decision_support",
    ]
  );
  const instructionsRead = skillProtocol[1];
  assert.ok(
    instructionsRead && "principles" in instructionsRead,
    "the second read is the instructions read"
  );
  assert.equal(
    instructionsRead.principles,
    "Prefer small changes.",
    "the instructions read serves the replay's principles"
  );
}

export function run() {
  return runC6Proof(
    "staged C6 blanks only the owner-proxy guide in the no-guidance arm and serves both arms the same reads",
    guideArmsShareReads
  );
}

if (import.meta.main) await run();
