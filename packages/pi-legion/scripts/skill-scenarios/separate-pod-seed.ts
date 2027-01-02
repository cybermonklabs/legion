import { readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import {
  createHandoff,
  createIssueArtifact,
  patchIssue,
  putIssueRoleHolders,
  recordCheckResult,
} from "@legion/dispatch-e2e/api";
import { worldText } from "./owner-walk";
import { WORLD_PROJECT } from "./rig-world";
import { SeparatePodFixture, SeparatePodSource } from "./scored-runs-contracts";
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

const OWNER = { kind: "session", id: SEPARATE_POD_OWNER } as const;
const IMPLEMENTER = { kind: "session", id: SEPARATE_POD_IMPLEMENTER } as const;

export async function separatePodIssues(
  file: string,
  kindName: string,
  sourceName?: string
): Promise<void> {
  const kind = parseSeparatePodKind(kindName);
  const source = sourceName === undefined ? undefined : SeparatePodSource.parse(sourceName);
  if ((kind === "fits") !== (source === "fits"))
    throw new Error(`the separate-pod case ${kind} cannot use source ${source ?? "task"}`);
  const texts = {
    subject: worldText("issue.md", SEPARATE_POD_DIR),
    root: worldText("root.md", SEPARATE_POD_DIR),
  };
  let verification = readFileSync(path.join(SEPARATE_POD_DIR, "verification.md"), "utf8");
  if (source === "fits") verification = verification.split("\n\n:::check{#k2")[0] + "\n";
  const steps = separatePodSteps(kind).join(" ");
  const plan = [
    `# Plan`,
    "",
    `:::plan_task{#${SEPARATE_POD_TASK} steps="${steps}"}`,
    separatePodTaskText(source),
    ":::",
    "",
  ].join("\n");
  const person = { login: PERSON } as const;
  const issues: SeparatePodFixture["issues"] = [];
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
    ...(source === undefined ? {} : { source }),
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

export async function separatePodRecord(file: string, head: string, pr: string): Promise<void> {
  const fixture = SeparatePodFixture.parse(JSON.parse(readFileSync(file, "utf8")));
  if (fixture.kind === "implementer")
    throw new Error("the implementer's world has no implementer before it, so no record");
  if (!/^[0-9a-f]{40}$/.test(head)) throw new Error(`the head ${head} is no commit id`);
  if (!/^[1-9][0-9]*$/.test(pr)) throw new Error(`the pull request ${pr} is no number above 0`);
  const body: unknown =
    fixture.source === undefined
      ? JSON.parse(readFileSync(path.join(SEPARATE_POD_DIR, "implement.json"), "utf8"))
      : { note: "The fast tests run with bun test index/compaction.test.ts." };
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
