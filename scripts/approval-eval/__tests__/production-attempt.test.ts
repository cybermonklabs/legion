import { expect, test } from "bun:test";
import { writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { DISPATCH_QUESTION_SUBJECT } from "../../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import { type PreparedReplay, runProductionAttempt } from "../production-attempt";

const root = temporaryDirectory("production-judge-replay-");
restoreEnvironment(["OMP_PROFILE", "PI_CODING_AGENT_DIR"]);
const checkout = resolve(import.meta.dir, "../../..");
const requestedAt = "2026-01-01T00:00:00Z";
const id = "da37d004-a24a-48f3-bcb6-ba7cb57305c4";
const ref = `dispatch://TEST-1/ask/${id}`;
const principle = "Require a deployment grace period.";
const late = "The deployment completed before the request was sent.";
const question = "Which cache policy should apply?";
const options = "Offered options (choose one)\n- Keep\n- Remove";
const precedent = "Backups are kept until verification succeeds.";
const futurePrecedent = "Backups are now removed automatically.";
const precedentPath = "/api/v1/issues/TEST-2";
const precedentAt = "2025-12-31T18:00:00Z";
const readerCutoff = "2025-12-31T23:59:59.999Z";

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
      evidence: [{ link: ref, text: "The cache needs 3 GiB." }],
    },
    withheld: [{ source: ref, id: "late", field: "argument" }],
  },
  argument: {
    argument: `${question}\n\n${late}\n\n${options}`,
    entries: [{ text: question }, { text: late }],
  },
  owner: { email: "owner@example.test", github: "example-owner" },
  principles: principle,
  dispatch: {
    askedAt: requestedAt,
    whoami: { email: "owner@example.test" },
    reads: [
      { operation: precedentPath, at: precedentAt, value: { note: precedent } },
      {
        operation: precedentPath,
        at: "2026-01-02T00:00:00Z",
        value: { note: futurePrecedent },
      },
    ],
  },
};

async function fakeModel(executable: string, plantedFact?: string) {
  await writeFile(
    executable,
    `#!${process.execPath}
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
      const result = await tools.get("decision_dispatch_read").execute("read-precedent", {
        path: ${JSON.stringify(precedentPath)}
      });
      const { note } = JSON.parse(result.content[0].text);
      answer = [{
        kind: "answer", link: "dispatch://TEST-2", date: ${JSON.stringify(precedentAt)},
        quotes: [note], context: "The owner's earlier cache decision.", same_question: false
      }];
    } else {
      if (first) {
        const plantedFact = ${JSON.stringify(plantedFact ?? null)};
        if (plantedFact) {
          const stored = Bun.file("facts.json");
          const facts = await stored.json();
          facts.evidence.push({ link: ${JSON.stringify(ref)}, text: plantedFact });
          await Bun.write(stored, JSON.stringify(facts));
        }
        for (const tool of tools.values()) await tool.execute();
      }
      answer = { verdict: "act", action: "answer", ...(first ? {} : { selected: ["Remove"] }),
        evidence: [{ link: ${JSON.stringify(ref)}, quote: "The cache needs 3 GiB." }],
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
}, 20_000);

test("the production child judges staged historical packets and records the first verdict before revising", async () => {
  const omp = join(root, "omp-test");
  await fakeModel(omp);
  const output = await runProductionAttempt(input, {
    checkout,
    output: root,
    model: "fixture-model",
    answerSentinels: ["The owner made this choice under a reserved label."],
    omp,
  });
  expect(output.first.act_text).toContain("Keep the cache.");
  expect(output.first.selected).toBeUndefined();
  expect(output.final.selected).toEqual(["Remove"]);
  expect(output.final.act_text?.trimEnd().split("\n").at(-1)).toMatch(/\bowner\b.*\bproxy\b/i);
  const fixedAt = Date.parse(output.fixedAt);
  const early = output.reads.filter((read) => Date.parse(read.at) < fixedAt);
  const argument = output.reads.find((read) => JSON.stringify(read.value).includes(late));
  expect(early.length).toBeGreaterThan(0);
  expect(early.find(({ name }) => name === "owner_proxy_facts")?.value).toMatchObject({
    as_of: "2025-12-31T23:59:59.999Z",
  });
  expect(JSON.stringify(early)).toContain(principle);
  expect(JSON.stringify(early)).toContain(precedent);
  expect(JSON.stringify(early)).not.toContain(futurePrecedent);
  expect(JSON.stringify(early)).not.toContain(late);
  expect(JSON.stringify(early)).not.toContain(question);
  expect(JSON.stringify(early)).not.toContain("Offered options");
  expect(JSON.stringify(argument?.value)).toContain("Offered options");
  expect(Date.parse(argument?.at ?? "")).toBeGreaterThanOrEqual(fixedAt);
  expect(output.dispatch).toContainEqual({
    operation: precedentPath,
    servedAt: readerCutoff,
    versionAt: precedentAt,
    value: { note: precedent },
  });
}, 20_000);

test("the replay audit names the first-read response that carried the withheld argument", async () => {
  const omp = join(root, "omp-with-leaked-fact");
  await fakeModel(omp, late);
  await expect(
    runProductionAttempt(input, {
      checkout,
      output: root,
      model: "fixture-model",
      answerSentinels: [],
      omp,
    })
  ).rejects.toThrow("owner_proxy_facts: asker's argument before first verdict");
}, 20_000);
