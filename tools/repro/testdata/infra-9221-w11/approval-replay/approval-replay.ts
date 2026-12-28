import assert from "node:assert/strict";
const { ArtifactApprovalSchema: oldParser } = await import(`${process.env.W11_OLD_SOURCE}/packages/contracts/src/dispatch-api-documents.ts`);
const { ArtifactApprovalSchema: newParser } = await import(`${process.env.W11_NEW_SOURCE}/packages/contracts/src/dispatch-api-documents.ts`);

const capture = await Bun.file(process.env.W11_APPROVAL_CAPTURE!).json();
const realMarkedApproval = capture.approval;
const extraMembers = ["current_sha256", "digest_owed", "query_revision"];
const sourceScenarios = ["awaiting", "carried", "changes_requested", "draft", "own", "plan_review", "stale"];
function unexpectedKeys(value: unknown): string[] {
  const result = oldParser.safeParse(value);
  assert.equal(result.success, false);
  if (result.success) throw new Error("old parser unexpectedly accepted the value");
  return result.error.issues.flatMap((issue) => {
    assert.equal(issue.code, "unrecognized_keys");
    assert.deepEqual(issue.path, []);
    if (issue.code !== "unrecognized_keys") throw new Error("expected a strict-key refusal");
    return issue.keys;
  }).sort();
}

assert.deepEqual(unexpectedKeys(realMarkedApproval), extraMembers);
const legacyShape = { ...realMarkedApproval };
for (const member of extraMembers) delete legacyShape[member];
assert.deepEqual(oldParser.parse(legacyShape), legacyShape);
for (const member of extraMembers) {
  assert.deepEqual(unexpectedKeys({ ...legacyShape, [member]: realMarkedApproval[member] }), [member]);
}
assert.deepEqual(newParser.parse(realMarkedApproval), realMarkedApproval);
console.log("Actual marked approval: old parser rejects exactly the three new members; old parser accepts the same approval after removal; newer parser accepts it as captured.");

for (const version of ["v1", "v2"]) {
  const file = `${process.env.W11_OLD_SOURCE}/packages/contracts/fixtures/approval-readers/${version}-artifact.json`;
  const recorded = await Bun.file(new URL(file, import.meta.url)).json();
  assert.deepEqual(Object.keys(recorded).sort(), sourceScenarios);
  for (const { approval } of Object.values(recorded) as { approval: unknown }[]) {
    assert.deepEqual(oldParser.parse(approval), approval);
    assert.deepEqual(newParser.parse(approval), approval);
  }
  console.log(`${version}: seven captured older approvals replayed without any changes in either parser.`);
}
