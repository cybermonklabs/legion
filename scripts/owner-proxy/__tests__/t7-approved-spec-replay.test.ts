import { expect, test } from "bun:test";
import { replaySpecEdit } from "../../../skills/owner-proxy/scripts/lib/learning-version-replay.ts";

const original = "Restore after cutover.\n\nKeep a rollback record.\n";
const replacement = "Restore before cutover.";

test("Spec replay preserves every byte outside the exact substituted paragraph", () => {
  expect(replaySpecEdit(original, "Restore after cutover.", replacement)).toBe(
    "Restore before cutover.\n\nKeep a rollback record.\n"
  );
  expect(
    replaySpecEdit(original + original, "Restore after cutover.", replacement)
  ).toBeUndefined();
  expect(replaySpecEdit(original, "Restore sometime after cutover.", replacement)).toBeUndefined();
});

test("Spec replay appends exactly one separated paragraph", () => {
  expect(replaySpecEdit(original, null, replacement)).toBe(`${original}\n${replacement}\n`);
  expect(replaySpecEdit("", null, replacement)).toBe(`${replacement}\n`);
});
