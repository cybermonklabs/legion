// The separate-pod world on a run's scratch Dispatch: the two modes of seed.ts that separate-pod
// runs, which seed.ts's main dispatches to.
//
//   seed.ts separate-pod <file> <kind>   (separatePodIssues)
//     separate-pod's world under WORLD_PROJECT.key, for an agent of <kind> (root, child,
//     implementer or tester), from worlds/separate-pod/ (separate-pod.ts names each file). It
//     files, in this order, each as the person: for a child owner, R (root.md), `in_progress`; the
//     subject (issue.md), R's child for a child owner and a root for every other kind, its spec
//     approved by the person, with its Verification document (verification.md) and its plan
//     (plan.md, one `plan_task` block, the task `index` with task.md's text and the kind's steps),
//     each written as SEPARATE_POD_OWNER, an earlier session of the subject's owner, never the
//     run's. The subject's status is the one the engine writes at the kind's moment: `in_progress`
//     for the implementer, `testing` for the tester, `needs_review` for an owner. Writes the
//     fixture (SeparatePodFixture, its implementer's record null) to <file>.
//   seed.ts separate-pod-record <file> <head> <pr>   (separatePodRecord)
//     the implementer's record of a kind after the implementer. SEPARATE_POD_IMPLEMENTER first
//     holds the subject's implementer role, as the Legion daemon publishes it while the
//     implementer's claim is live: Dispatch stores, as a result's role, the role its recording
//     session holds on the issue, and "" for a session that holds none. The subject has no other
//     role holder at this point, since separatePodIssues publishes none, so the published set is
//     that one pair. Then implement.json with its head <head>, as the daemon records the
//     implementer's report under SEPARATE_POD_IMPLEMENTER, and its passing result on the
//     subject's check k1 at <head>, as `dispatch result` records it, which Dispatch stores under
//     the role implementer.
//     Writes the fixture with the record, the session, the head and the pull request <pr> to
//     <file>.
import { readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { COMMIT_ID } from "@legion/contracts/commit-id";
import {
  createHandoff,
  createIssueArtifact,
  patchIssue,
  putIssueRoleHolders,
  recordCheckResult,
} from "@legion/dispatch-e2e/api";
import { worldText } from "./owner-walk";
import { WORLD_PROJECT } from "./rig-world";
import { SeparatePodFixture } from "./scored-runs-contracts";
import { fileWorldIssue, PERSON } from "./seed-dispatch";
import {
  parseSeparatePodKind,
  SEPARATE_POD_DIR,
  SEPARATE_POD_IMPLEMENTER,
  SEPARATE_POD_OWNER,
  SEPARATE_POD_TASK,
  separatePodStatus,
  separatePodSteps,
  separatePodTaskText,
} from "./separate-pod";

/** The earlier owner's session, which writes the subject's documents and requests its approval. */
const OWNER = { kind: "session", id: SEPARATE_POD_OWNER } as const;
/** The implementer's session, which writes the implementer's record and its result. */
const IMPLEMENTER = { kind: "session", id: SEPARATE_POD_IMPLEMENTER } as const;

/** `separate-pod <file> <kind>`: separate-pod's world (the header says each issue and its order).
 * The kind is checked before the first write. */
export async function separatePodIssues(file: string, kindName: string): Promise<void> {
  const kind = parseSeparatePodKind(kindName);
  const texts = {
    subject: worldText("issue.md", SEPARATE_POD_DIR),
    root: worldText("root.md", SEPARATE_POD_DIR),
  };
  const verification = readFileSync(path.join(SEPARATE_POD_DIR, "verification.md"), "utf8");
  const steps = separatePodSteps(kind).join(" ");
  const plan = [
    `# Plan`,
    "",
    `:::plan_task{#${SEPARATE_POD_TASK} steps="${steps}"}`,
    separatePodTaskText(),
    ":::",
    "",
  ].join("\n");
  const person = { login: PERSON } as const;
  const issues: SeparatePodFixture["issues"] = [];
  /** Files one world issue as the person, with its spec, approved by the person where `approve`
   * asks it, and moves it to `status`. */
  const fileIssue = async (
    part: SeparatePodFixture["issues"][number]["part"],
    text: { title: string; spec: string },
    parent: string | null,
    approve: boolean,
    status: string
  ) => {
    const issue = await fileWorldIssue(
      WORLD_PROJECT.key,
      part,
      text,
      parent,
      approve ? OWNER : null
    );
    await patchIssue(issue.key, { status }, person);
    issue.status = status;
    issues.push(issue);
    return issue;
  };
  const root =
    kind === "child" ? await fileIssue("root", texts.root, null, false, "in_progress") : undefined;
  const subject = await fileIssue(
    "subject",
    texts.subject,
    root?.key ?? null,
    true,
    separatePodStatus(kind)
  );
  const agent = { as: "agent", actor: OWNER } as const;
  await createIssueArtifact(subject.key, { name: "verification.md", content: verification }, agent);
  const written = await createIssueArtifact(subject.key, { name: "plan.md", content: plan }, agent);
  const fixture = SeparatePodFixture.parse({
    scenario: "separate-pod",
    kind,
    project: WORLD_PROJECT.key,
    subject: subject.key,
    issues,
    plan: { artifact: written.artifact.id, task: SEPARATE_POD_TASK },
    implement: null,
  });
  writeFileSync(file, `${JSON.stringify(fixture)}\n`);
  console.log(
    `seeded separate-pod for a ${kind}: ${issues.map((issue) => `${issue.part} ${issue.key}`).join(", ")}`
  );
}

/** `separate-pod-record <file> <head> <pr>`: the implementer's role, its record and its result on
 * k1 (the header). A kind with no implementer before it, a head that is no commit id, and a pull
 * request that is no number above 0 are refused before anything is written. */
export async function separatePodRecord(file: string, head: string, pr: string): Promise<void> {
  const fixture = SeparatePodFixture.parse(JSON.parse(readFileSync(file, "utf8")));
  if (fixture.kind === "implementer")
    throw new Error("the implementer's world has no implementer before it, so no record");
  if (!COMMIT_ID.test(head)) throw new Error(`the head ${head} is no commit id`);
  if (!/^[1-9][0-9]*$/.test(pr)) throw new Error(`the pull request ${pr} is no number above 0`);
  const body: unknown = JSON.parse(
    readFileSync(path.join(SEPARATE_POD_DIR, "implement.json"), "utf8")
  );
  if (typeof body !== "object" || body === null || Array.isArray(body))
    throw new Error(
      "worlds/separate-pod/implement.json holds no JSON object, which a handoff body is"
    );
  await putIssueRoleHolders(fixture.subject, [
    { role: "implementer", session: SEPARATE_POD_IMPLEMENTER },
  ]);
  const recorded = await createHandoff(
    fixture.subject,
    "implement",
    { head, ...body },
    IMPLEMENTER
  );
  await recordCheckResult(
    fixture.subject,
    {
      check: "k1",
      role: "implementer",
      verdict: "pass",
      commit: head,
      surface: "cli",
      run: "bun test index/compaction.test.ts",
      observed: "4 pass, 0 fail, the test of a tombstone older than the window among them",
      negative_control:
        "compact() that keeps every tombstone: the test of a tombstone older than the window fails",
    },
    { as: "agent", actor: IMPLEMENTER }
  );
  const recordedFixture = SeparatePodFixture.parse({
    ...fixture,
    implement: {
      record: { id: recorded.id, version: recorded.version },
      session: SEPARATE_POD_IMPLEMENTER,
      head,
      pr: Number(pr),
    },
  });
  writeFileSync(file, `${JSON.stringify(recordedFixture)}\n`);
  console.log(
    `seeded ${fixture.subject}'s implement record, version ${recorded.version} (${recorded.id}), at ${head}`
  );
}
