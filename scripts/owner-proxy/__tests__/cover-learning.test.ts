import { expect, test } from "bun:test";
import { coverHadStopped } from "../../../skills/owner-proxy/scripts/lib/learning-github-answer.ts";

const ownerCutoff =
  '{"kind":"code_owner_reviews","project":null,"at":"2026-01-01T11:00:00.000Z","retained_projects":["RETAINED"]}';
const retainedCutoff =
  '{"kind":"code_owner_reviews","project":"RETAINED","at":"2026-01-03T11:00:00.000Z"}';
const decision = {
  kind: "code_owner_reviews",
  project: "RETAINED",
  at: "2026-01-02T11:00:00.000Z",
} as const;

test("the shared login remains ambiguous until the specific project's cover actually stops", () => {
  const cutoffs = `${ownerCutoff}\n${retainedCutoff}\n`;
  expect(coverHadStopped(cutoffs, decision)).toBe(false);
  expect(coverHadStopped(cutoffs, { ...decision, at: "2026-01-03T11:00:00.000Z" })).toBe(false);
  expect(coverHadStopped(cutoffs, { ...decision, at: "2026-01-03T11:00:00.001Z" })).toBe(true);
});

test("an owner-wide cutoff applies to a known project it did not retain, and bad evidence teaches nothing", () => {
  const other = { ...decision, project: "OTHER" };
  expect(coverHadStopped(ownerCutoff, other)).toBe(true);
  expect(coverHadStopped(`${ownerCutoff}\nnot JSON`, other)).toBe(false);
  expect(coverHadStopped("", other)).toBe(false);
  expect(coverHadStopped(ownerCutoff, { ...other, project: "github:example/unmapped" })).toBe(
    false
  );
  expect(coverHadStopped(ownerCutoff, { ...other, kind: "deployments" })).toBe(false);
});
