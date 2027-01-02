import { expect, test } from "bun:test";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { guidanceScenarios } from "../staging-guidance-run";
import { orderScenarios } from "../staging-order-run";
import { controlPassed, evidenceSchema, runJudge, type Scenario } from "./judge-evidence";

const sha = "a".repeat(40);
const digest = `sha256:${"b".repeat(64)}`;

const baseReceipt = {
  ticket: "run-1",
  fixture: "order-reviewer",
  issue: "SNAA-1",
  rig: {
    daemon: sha,
    dispatch: sha,
    cli: sha,
    envoy: sha,
    image: digest,
    agentBundle: digest,
    credentialRoute: "projected-gateway",
  },
  applied: false,
};

const doc = { issue: "SNAA-1", artifact: "selected", version: 2 };
const model = "anthropic/claude-opus-4-8";

test("the review order observation requires the reviewer's own completed report", () => {
  const scenario = orderScenarios().find((entry) => entry.name === "order-reviewer");
  expect(scenario).toBeDefined();
  if (!scenario) throw new Error("missing reviewer fixture");
  const receipt = evidenceSchema.parse({
    ...baseReceipt,
    plan: {
      document: doc,
      tasks: [
        {
          id: "implementer",
          role: "implementer",
          needs: [],
          attests: [],
          agent: null,
          model,
          reason: true,
        },
        {
          id: "reviewer",
          role: "reviewer",
          needs: [],
          attests: ["implementer"],
          agent: null,
          model,
          reason: true,
        },
      ],
    },
    execution: {
      attempts: [
        {
          task: "implementer",
          role: "implementer",
          attempt: "a1",
          launch: 1,
          document: doc,
          session: "s1",
          agent: "i",
          model,
          started: 1,
          delivery: "d1",
          report: { id: "r1", at: 2, head: sha, passed: true },
        },
        {
          task: "reviewer",
          role: "reviewer",
          attempt: "a2",
          launch: 1,
          document: doc,
          session: "s2",
          agent: "r",
          model,
          started: 3,
          delivery: "d2",
          report: { id: "r2", at: 4, head: sha, passed: true },
        },
      ],
      complete: true,
      absentWaits: 0,
      absentReports: 0,
      markers: 1,
      markerHead: sha,
    },
  });
  expect(Object.values(scenario.observe(receipt)).every(Boolean)).toBe(true);
  const review = receipt.execution?.attempts[1];
  if (!review) throw new Error("missing review attempt");
  review.report = null;
  expect(scenario.observe(receipt)).toMatchObject({
    reviewer_has_no_earlier_tester: true,
    role_report: false,
    planned_roles_completed: false,
  });
});

test("guidance ignores another owner's read and a successful read after the write request", () => {
  const scenario = guidanceScenarios(model, "openai/gpt-6.2-sol").find(
    (entry) => entry.name === "guidance-unguided"
  );
  if (!scenario) throw new Error("missing unguided fixture");
  const earlier = { issue: "SNAA-2", artifact: "prior", version: 1 };
  const receipt = evidenceSchema.parse({
    ...baseReceipt,
    earlier: { document: earlier, finished: true },
    plan: {
      document: doc,
      tasks: [
        {
          id: "inventory",
          role: "planner",
          needs: [],
          attests: [],
          agent: null,
          model,
          reason: true,
        },
      ],
    },
    owner: {
      session: "owner",
      parent: "SNAA-3",
      catchUp: "notice-id",
      prompt: "prompt-id",
      headerCount: 0,
      guidanceCount: 0,
      ordered: false,
      roleCount: 0,
      workersEqual: true,
      workerGuidanceCount: 0,
      cited: null,
      routes: [
        {
          kind: "earlier-plan",
          operation: "other-read",
          issue: earlier.issue,
          at: 1,
          session: "other",
          status: 200,
          document: earlier,
        },
        {
          kind: "write-request",
          operation: "write",
          issue: doc.issue,
          at: 3,
          session: "owner",
          status: null,
          document: doc,
        },
        {
          kind: "earlier-plan",
          operation: "read",
          issue: earlier.issue,
          at: 4,
          session: "owner",
          status: 200,
          document: earlier,
        },
        {
          kind: "write-response",
          operation: "write",
          issue: doc.issue,
          at: 5,
          session: "owner",
          status: 200,
          document: doc,
        },
      ],
    },
  });
  expect(scenario.observe(receipt)).toMatchObject({
    earlier_plan_read: true,
    owner_plan_written: true,
    read_before_write: false,
  });
  const read = receipt.owner?.routes[2];
  if (!read) throw new Error("missing read receipt");
  read.at = 2;
  expect(Object.values(scenario.observe(receipt)).every(Boolean)).toBe(true);
  const writeResponse = receipt.owner?.routes[3];
  if (!writeResponse) throw new Error("missing write response");
  writeResponse.operation = "unrelated-write";
  expect(scenario.observe(receipt)).toMatchObject({ owner_plan_written: false });
});
test("a control earns credit only for its specified assertion after its fault was applied", () => {
  expect(controlPassed("order", { order: false }, true)).toBe(true);
  expect(controlPassed("order", { completion: false }, true)).toBe(false);
  expect(controlPassed("order", { order: true, completion: false }, true)).toBe(false);
  expect(controlPassed("order", { order: false }, false)).toBe(false);
});

test("receipt validation rejects free-form fields and invalid identifiers", () => {
  expect(evidenceSchema.safeParse(baseReceipt).success).toBe(true);
  expect(evidenceSchema.safeParse({ ...baseReceipt, rawOutput: "anything" }).success).toBe(false);
  expect(evidenceSchema.safeParse({ ...baseReceipt, ticket: "spaces here" }).success).toBe(false);
});

test("the full order and guidance suites schedule all controls before any treatment", () => {
  for (const [scenarios, numberOfControls] of [
    [orderScenarios(), 6],
    [guidanceScenarios("anthropic/claude-opus-4-8", "openai/gpt-6.2-sol"), 10],
  ] as const) {
    expect(scenarios.slice(0, numberOfControls).every((scenario) => scenario.rejects)).toBe(true);
    expect(scenarios.slice(numberOfControls).every((scenario) => !scenario.rejects)).toBe(true);
  }
});

test("invalid fixture receipts fail the driver without exporting arbitrary output", async () => {
  const dir = await mkdtemp(join(tmpdir(), "judge-verdict-"));
  try {
    const output = join(dir, "summary.json");
    const scenario: Scenario = {
      name: "order-reviewer",
      input: { mode: "agents", spec: "Work." },
      observe: () => ({ complete: true }),
    };
    const code = await runJudge({
      check: "v-order-judge",
      subject: sha,
      output,
      scenarios: [scenario],
      execute: async () => ({ rawOutput: "MUST NOT LEAVE" }),
    });
    expect(code).toBe(1);
    const text = await readFile(output, "utf8");
    expect(text).not.toContain("MUST NOT LEAVE");
    expect(JSON.parse(text)).toMatchObject({
      check: "v-order-judge",
      complete: false,
      passed: false,
      cases: [{ name: "order-reviewer", error: "invalid-receipt", passed: false }],
    });
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});
