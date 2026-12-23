import { afterAll, describe, expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { registerPlanAnswer } from "./plan-answer";

const refusal =
  "409 PLAN_REFUSED: Legion refused this plan and recorded nothing: task joined runs the steps tester+reviewer together";
const line = (message: unknown) => JSON.stringify({ type: "message", message });
const call = (id: string, op: string) =>
  line({
    role: "assistant",
    content: [{ type: "toolCall", id, name: "legion", arguments: { op } }],
  });
const result = (id: string, text: string, toolName = "legion") =>
  line({ role: "toolResult", toolCallId: id, toolName, content: [{ type: "text", text }] });

describe("registerPlanAnswer", () => {
  test("the answer is the legion result whose call id is a register_plan call's", () => {
    const transcript = [call("c1", "register_plan"), result("c1", refusal)].join("\n");
    expect(registerPlanAnswer(transcript)).toBe(refusal);
  });

  test("an unrelated legion result holding the refusal text is no answer", () => {
    const transcript = [
      call("c2", "register_gate"),
      result("c2", refusal),
      result("c9", refusal),
    ].join("\n");
    expect(registerPlanAnswer(transcript)).toBeUndefined();
  });

  test("beside an unrelated result holding the refusal text, the register_plan result is the answer", () => {
    const transcript = [
      call("c2", "claims"),
      result("c2", refusal),
      call("c3", "register_plan"),
      result("c3", "registered plan-md version 1"),
    ].join("\n");
    expect(registerPlanAnswer(transcript)).toBe("registered plan-md version 1");
  });

  test("the last register_plan answer wins, and a result of another tool with that call id is none", () => {
    const transcript = [
      call("c1", "register_plan"),
      result("c1", "first"),
      call("c4", "register_plan"),
      result("c4", "second"),
      result("c4", "from bash", "bash"),
    ].join("\n");
    expect(registerPlanAnswer(transcript)).toBe("second");
  });
});

describe("plan-answer.ts", () => {
  const dir = mkdtempSync(join(tmpdir(), "plan-answer-"));
  afterAll(() => rmSync(dir, { recursive: true, force: true }), 200_000);
  const run = (file: string) => {
    const proc = Bun.spawnSync([process.execPath, join(import.meta.dir, "plan-answer.ts"), file]);
    return { code: proc.exitCode, out: proc.stdout.toString() };
  };

  test("prints the answer and exits 0, exits 1 while there is none, and 1 for a session file not yet written", () => {
    const answered = join(dir, "answered.jsonl");
    writeFileSync(answered, [call("c1", "register_plan"), result("c1", refusal)].join("\n"));
    expect(run(answered)).toEqual({ code: 0, out: `${refusal}\n` });
    const waiting = join(dir, "waiting.jsonl");
    writeFileSync(waiting, call("c1", "register_plan"));
    expect(run(waiting).code).toBe(1);
    expect(run(join(dir, "absent.jsonl")).code).toBe(1);
  });
});
