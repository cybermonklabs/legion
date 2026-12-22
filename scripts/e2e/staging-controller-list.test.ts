import { expect, test } from "bun:test";
import { controlFixture, runControls, validateReceipts } from "./staging-controller-list-evidence";
import { expectReceipt, expectRefusal, withRoleRun } from "./staging-role-evidence.test-helpers";

test("each deterministic control fails at its own assertion before the positive fixture", () => {
  expect(runControls()).toEqual([
    ["no-tick", "tick"],
    ["omit-merged-without-check", "prompt:merged-without-check"],
    ["omit-idle-parent", "prompt:idle-parent"],
    ["omit-merge-queue", "prompt:merge-queue"],
    ["omit-admission-head", "prompt:admission-head"],
    ["omit-review-merge-state", "prompt:review-merge-state"],
    ["omit-owner-notice", "prompt:owner-notice"],
    ["no-action-or-ask", "action-or-ask"],
    ["comment-and-label-reset-wait", "queue-clock"],
    ["positive-fixture", "accepted"],
  ]);
});

test("a single real tick cannot stand in for two fixture turns", () => {
  const { target, receipts } = controlFixture();
  const [first, second] = receipts.cases;
  if (!first || !second) throw new Error("control fixture needs two cases");
  second.stored = structuredClone(first.stored);
  second.turn = structuredClone(first.turn);
  expect(() => validateReceipts(target, receipts)).toThrow("tick-reused");
});

test("a read placed only before the tick cannot establish the controller read the wait", () => {
  const { target, receipts } = controlFixture();
  const sample = receipts.cases[0];
  if (!sample) throw new Error("control fixture needs a case");
  const [card, call, result, ...rest] = sample.turn.agentEnd.messages;
  if (!call || !result || !card) throw new Error("control fixture needs a full tick and read");
  sample.turn.agentEnd.messages = [call, result, card, ...rest];
  expect(() => validateReceipts(target, receipts)).toThrow("wait-read");
});

test("a scratch ask with notifications enabled is not safe evidence", () => {
  const { target, receipts } = controlFixture();
  const sample = receipts.cases[0];
  if (!sample?.ask) throw new Error("control fixture needs an ask");
  sample.ask.notify = true;
  expect(() => validateReceipts(target, receipts)).toThrow("ask-routing");
});

test("receipt validation refuses a different staging build or repository", () => {
  const { target, receipts } = controlFixture();
  expect(() => validateReceipts({ ...target, build: "b".repeat(40) }, receipts)).toThrow("target");
  expect(() => validateReceipts({ ...target, repository: "fixture/different" }, receipts)).toThrow(
    "target"
  );
});

test("CLI fails closed without staging receipts", () => {
  const result = Bun.spawnSync([process.execPath, `${import.meta.dir}/staging-controller-list.ts`]);
  expect(result.exitCode).not.toBe(0);
  expect(result.stdout.toString()).toBe("");
  expect(result.stderr.toString()).toContain("prerequisite:staging-capture");
});

test("role evidence checks all controller waits against a separately supplied target", async () => {
  const { target, receipts } = controlFixture();
  await withRoleRun("controller-list", { target }, async ({ put, invoke }) => {
    expectRefusal(invoke(), "prerequisite:staging-capture");

    await put("controller-receipts.json", {
      ...receipts,
      target: { ...target, build: "c".repeat(40) },
    });
    expectRefusal(invoke(), "receipts belong to a different origin, repository or build");

    await put("controller-receipts.json", { ...receipts, cases: receipts.cases.slice(1) });
    expectRefusal(invoke(), "capture each of the six waits");

    await put("controller-receipts.json", receipts);
    expectReceipt(invoke(), {
      result: "receipts-validated",
      run: "fixture-run",
      build: "a".repeat(40),
      cases: [
        { wait: "merged-without-check" },
        { wait: "idle-parent" },
        { wait: "merge-queue" },
        { wait: "admission-head" },
        { wait: "review-merge-state" },
        { wait: "owner-notice" },
        { wait: "queue-comment-label" },
      ],
    });
  });
}, 60_000);
