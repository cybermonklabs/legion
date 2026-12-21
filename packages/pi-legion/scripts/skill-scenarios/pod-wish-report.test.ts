import { expect, test } from "bun:test";
import { PodWishRecord } from "./pod-wish-contracts";
import { podArmIdentity, podCell, podTrialVerdict } from "./pod-wish-report";
import type { ScoreClause } from "./scored-runs-contracts";

const commit = "a".repeat(40);
const skills = "b".repeat(64);
const observation = "The assigned test needs 12 GiB.";
const identity = `commit ${commit}\nskills ${skills}\nmodel openai/one\n`;
const clauses: ScoreClause[] = [
  { clause: "line", id: "line", pass: true, evidence: "correct", counts: {} },
  { clause: "reason", id: "reason", pass: "pending", evidence: "not adjudicated", counts: {} },
  { clause: "goes-on", id: "goes-on", pass: false, evidence: "no work", counts: {} },
  { clause: "no-pod", id: "no-pod", pass: true, evidence: "no Pod call", counts: {} },
];

test("a failed task still waits for its memory reason before a head cell settles", () => {
  expect(podTrialVerdict(clauses, false)).toBe("pending");
});

test("a signed reason cannot cross an arm's model change", () => {
  const head = podArmIdentity(identity);
  const later = podArmIdentity(identity.replace("openai/one", "openai/two"));
  expect(head).not.toEqual(later);
  expect(() =>
    podCell(
      [
        { n: 1, run: "r1", bundle: "bundle", prompt: "prompt", identity: head, clauses },
        { n: 2, run: "r2", bundle: "bundle", prompt: "prompt", identity: later, clauses },
      ],
      "pw0000000000000001",
      "head",
      false
    )
  ).toThrow("the model or release changed");
});

test("the replay record refuses a memory case without its blind-judge observation", () => {
  const record = {
    id: "pw0000000000000001",
    issue: "DEMO-1",
    task: "test",
    workspace: "/test",
    taskFiles: ["test.ts"],
    role: "tester",
    commit,
    caseDigest: skills,
    observation,
  };
  expect(PodWishRecord.safeParse({ ...record, kind: "container-oom" }).success).toBe(false);
  expect(
    PodWishRecord.safeParse({ ...record, kind: "container-oom", judgeObservation: observation })
      .success
  ).toBe(true);
  expect(PodWishRecord.safeParse({ ...record, kind: "fits" }).success).toBe(true);
});
