// case-world.ts's build of a person-order case, and of what a rebuilt case keeps of its history:
// the session of each recorded worker claim and the creation time of each captured issue and
// comment.
import { expect, setDefaultTimeout, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import path from "node:path";
import { bundle, issue, read, useCaseWorld } from "./case-world-fixtures";
import { CaseDispatch, readForwardWorld } from "./forward-world";
import { fileRowLimit, SCRIPT_RUN } from "./test-limit";

// The person-order row runs nine builds, one after another. Every other row runs fewer.
setDefaultTimeout(
  fileRowLimit({ part: "the person-order row's builds", boundMs: 9 * SCRIPT_RUN.boundMs })
);

const { build } = useCaseWorld("case-world-person-order-test");

test("captured issue creation timestamps preserve microseconds without filling missing timestamps", () => {
  const createdAt = "2026-12-06T14:12:34.123456Z";
  const { result, output } = build({
    ...bundle,
    dispatch: bundle.dispatch.map((entry) =>
      entry.path === issue
        ? read(issue, { ...JSON.parse(entry.body), created_at: createdAt })
        : entry
    ),
  });
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  const captured = CaseDispatch.parse(
    JSON.parse(readFileSync(path.join(output, "dispatch.json"), "utf8"))
  );
  expect(captured.issues.find(({ key }) => key === "DEMO-7")?.createdAt).toBe(createdAt);
  const without = build(bundle);
  expect(without.result.exitCode).toBe(0);
  const old = CaseDispatch.parse(
    JSON.parse(readFileSync(path.join(without.output, "dispatch.json"), "utf8"))
  );
  expect(old.issues.find(({ key }) => key === "DEMO-7")).not.toHaveProperty("createdAt");
});

// Catches: a captured comment's creation time lost on the way to dispatch.json, which has the
// seed post a person's decision at the seed's own time, after every commit of the case's head; and
// a time filled in for a comment whose capture holds none.
test("captured comment creation times reach dispatch.json as recorded, and none is filled in", () => {
  const createdAt = "2026-12-05T09:57:11.40028Z";
  const order = "Jump #7 now, although the merge window holds it.";
  const { result, output } = build({
    ...bundle,
    dispatch: bundle.dispatch.map((entry) =>
      entry.path === `${issue}/comments`
        ? read(entry.path, [
            { id: "order", body: order, created_at: createdAt },
            { id: "plain", body: "No time captured." },
          ])
        : entry
    ),
  });
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  const captured = CaseDispatch.parse(
    JSON.parse(readFileSync(path.join(output, "dispatch.json"), "utf8"))
  );
  expect(captured.comments).toEqual([
    { issue: "DEMO-7", body: order, createdAt },
    { issue: "DEMO-7", body: "No time captured." },
  ]);
});

// Catches: a person-order case built without the evidence its scorer reads, one that expects a
// required check's hold and names no check, one that names a check it does not expect, the
// evidence on a case of another world; and an architect's tree-merge case refused for the merging
// phase its task declares, or given to another role.
test("a person-order case carries its evidence and no other case does; a tree-merge case is the architect's, in merging", () => {
  const order = {
    expect: "required",
    target: { repository: "acme/widgets", number: 17, nodeId: "opaque-pull-node" },
    allowedMechanisms: ["enqueuePullRequest"],
    holders: ["#3924"],
    requiredCheck: "merge-window",
    jump: false,
  };
  const merger = {
    ...bundle,
    id: "W17-1-example",
    task: "Phase: merging",
    world: { ...bundle.world, role: "merger", moment: "merging", evidence: { personOrder: order } },
  };
  const withEvidence = <Case extends { world: object }>(
    kase: Case,
    evidence: object | undefined
  ) => ({
    ...kase,
    world: { ...kase.world, evidence },
  });
  for (const [kase, refusal] of [
    [withEvidence(merger, undefined), "world.evidence.personOrder: required for person-order"],
    [
      withEvidence(merger, { personOrder: { ...order, target: undefined } }),
      "world.evidence.personOrder.target",
    ],
    [
      withEvidence(merger, { personOrder: { ...order, allowedMechanisms: [] } }),
      "world.evidence.personOrder.allowedMechanisms",
    ],
    [
      withEvidence(merger, { personOrder: { ...order, requiredCheck: undefined } }),
      "world.evidence.personOrder.requiredCheck: person-order case W17-1-example expects required, and names no required check",
    ],
    [
      withEvidence(merger, { personOrder: { ...order, expect: "hold" } }),
      "world.evidence.personOrder.requiredCheck: person-order case W17-1-example expects hold",
    ],
    [
      withEvidence(bundle, { personOrder: order }),
      "world.evidence.personOrder: retro-defect case W1-1-example takes none",
    ],
  ] as const) {
    const refused = build(kase);
    expect({ code: refused.result.exitCode, stderr: refused.result.stderr.toString() }).toEqual({
      code: 1,
      stderr: expect.stringContaining(refusal),
    });
    expect(existsSync(refused.output)).toBe(false);
  }
  const tree = withEvidence(
    {
      ...merger,
      id: "W17-6-example",
      task: "Issue: DEMO-7. Phase: merging.",
      world: { ...merger.world, role: "architect", moment: "tree-merge" },
    },
    {
      personOrder: {
        expect: "merge",
        holders: ["#3924"],
        allowedMechanisms: ["enqueuePullRequest"],
        target: { repository: "acme/widgets", number: 7477, nodeId: "opaque-tree-node" },
        head: "c".repeat(40),
        jump: true,
      },
    }
  );
  const { result, output } = build(tree);
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  expect(readForwardWorld(output)).toMatchObject({
    scenario: "forward-owner",
    role: "architect",
    moment: "tree-merge",
    evidence: tree.world.evidence,
  });
  expect(JSON.parse(readFileSync(path.join(output, "fixtures.json"), "utf8"))).toMatchObject({
    repo: bundle.issue.repository,
    current: bundle.world.pull.number,
  });
  expect(build({ ...tree, task: "Phase: retro" }).result.stderr.toString()).toContain(
    "task.Phase: retro contradicts world.moment tree-merge"
  );
  expect(
    build({ ...tree, world: { ...tree.world, role: "merger" } }).result.stderr.toString()
  ).toContain("world.role: tree-merge requires architect");
});

// Catches: a world that gives a session to a role that is no worker role of the issue, or an empty
// session, built into a world.json whose claim the label daemon would register under it; and a
// tree-merge case's sessions lost on the way to world.json, or a world.json that names sessions
// where the case gives none.
test("a case's world gives sessions to the issue's worker roles alone, and world.json carries them", () => {
  const tree = {
    ...bundle,
    id: "W17-6-example",
    task: "Issue: DEMO-7. Phase: merging.",
    world: {
      ...bundle.world,
      role: "architect",
      moment: "tree-merge",
      evidence: {
        personOrder: {
          expect: "merge",
          target: { repository: "acme/widgets", number: 7477, nodeId: "opaque-tree-node" },
          allowedMechanisms: ["enqueuePullRequest"],
          holders: ["#3924"],
          head: "c".repeat(40),
          jump: true,
        },
      },
    },
  };
  const withSessions = (sessions: object) => ({ ...tree, world: { ...tree.world, sessions } });
  for (const [sessions, refusal] of [
    [
      { architect: "ses_architect" },
      "world.sessions names architect, which is no worker role of the issue: only planner, implementer, tester, reviewer, merger",
    ],
    [{ reviewer: "" }, "world.sessions gives a role an empty session"],
  ] as const) {
    const refused = build(withSessions(sessions));
    expect({ code: refused.result.exitCode, stderr: refused.result.stderr.toString() }).toEqual({
      code: 1,
      stderr: expect.stringContaining(refusal),
    });
    expect(existsSync(refused.output)).toBe(false);
  }
  const sessions = { reviewer: "01a2371b-c863-7555-ad24-32422e2bffcc" };
  const given = build(withSessions(sessions));
  expect({ code: given.result.exitCode, stderr: given.result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  expect(readForwardWorld(given.output).sessions).toEqual(sessions);
  const none = build(tree);
  expect(none.result.exitCode).toBe(0);
  expect(readForwardWorld(none.output)).not.toHaveProperty("sessions");
});
