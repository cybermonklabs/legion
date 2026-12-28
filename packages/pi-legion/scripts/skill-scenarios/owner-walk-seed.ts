import { readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import {
  createHandoff,
  createIssue,
  getArtifact,
  getArtifactVersion,
  getIssue,
  patchIssue,
} from "@legion/dispatch-e2e/api";
import { z } from "zod";
import { EARLIER_PR, EARLIER_SESSION, OWNER_WALK_DIR, worldText } from "./owner-walk";
import { Captured, OwnerWalkFixture } from "./owner-walk-contracts";
import { type PlanTask, planTasks } from "./plan-tasks";
import { commitId } from "./record-values";
import { readRecordedPlans } from "./recorded-plans";
import { WORLD_PROJECT } from "./rig-world";
import { blockAttributeText, OWNER_WALK_KINDS, type RecordedPlan } from "./scored-runs-contracts";
import { agentGet, fileWorldIssue, handoffsOf, PERSON } from "./seed-dispatch";

export const OWNER_WALK_SEEDER = { kind: "session", id: "rig-owner-walk-seed" } as const;
export const EARLIER_IMPLEMENTER = { kind: "session", id: EARLIER_SESSION } as const;

export async function ownerWalkIssues(
  file: string,
  kind: string,
  answerFile: string
): Promise<void> {
  if (!(OWNER_WALK_KINDS as readonly string[]).includes(kind))
    throw new Error(`${kind} is no kind of owner; the kinds are ${OWNER_WALK_KINDS.join(" and ")}`);
  let plans: RecordedPlan[];
  try {
    plans = readRecordedPlans(answerFile, WORLD_PROJECT.key).held.plans;
  } catch (error) {
    throw new Error(
      `the seed takes the answer the capture recorded, no other: ${error instanceof Error ? error.message : String(error)}`
    );
  }
  const recordFile = path.join(OWNER_WALK_DIR, "earlier-implement.json");
  const record = z
    .looseObject({ head: commitId })
    .parse(JSON.parse(readFileSync(recordFile, "utf8")));
  const planned = worldText("issue.md");
  const texts = {
    root: worldText("root.md"),
    child: worldText("child.md"),
    earlier: worldText("earlier-issue.md"),
  };
  const person = { login: PERSON } as const;

  for (const plan of plans) {
    const created = await createIssue(
      { project: WORLD_PROJECT.key, force: true, title: plan.title },
      person
    );
    if (created.key !== plan.key)
      throw new Error(
        `Dispatch gave the recorded issue ${plan.recorded} the key ${created.key}, and the key map names ${plan.key}: the map's keys must be the first keys of ${WORLD_PROJECT.key}, in their number order`
      );
    await patchIssue(created.key, { status: "done" }, person);
  }
  const issues: OwnerWalkFixture["issues"] = [];
  const fileIssue = async (
    part: OwnerWalkFixture["issues"][number]["part"],
    text: { title: string; spec: string },
    parent: string | null,
    approve: boolean
  ) => {
    const issue = await fileWorldIssue(
      WORLD_PROJECT.key,
      part,
      text,
      parent,
      approve ? OWNER_WALK_SEEDER : null
    );
    issues.push(issue);
    return issue;
  };
  const move = async (issue: { key: string; status: string }, status: string) => {
    await patchIssue(issue.key, { status }, person);
    issue.status = status;
  };
  const root = await fileIssue("root", texts.root, null, true);
  await move(root, kind === "root" ? "todo" : "in_progress");
  let owner = root;
  if (kind === "child") {
    owner = await fileIssue("child", texts.child, root.key, true);
    await move(owner, "in_progress");
  }
  const earlier = await fileIssue("earlier", texts.earlier, null, false);
  const recorded = await createHandoff(
    earlier.key,
    "implement",
    { schemaVersion: 1, phase: "implement", issue: earlier.key, ...record },
    EARLIER_IMPLEMENTER
  );
  await move(earlier, "done");
  const spec = planned.spec.replaceAll("{{EARLIER_ISSUE}}", earlier.key);
  const left = /\{\{[A-Z_]+\}\}/.exec(spec);
  if (left !== null)
    throw new Error(`worlds/owner-walk/issue.md holds ${left[0]}, which the seed does not fill`);
  const g = await fileIssue("planned", { title: planned.title, spec }, owner.key, false);
  await move(g, "backlog");
  const fixture = OwnerWalkFixture.parse({
    scenario: "owner-walk",
    kind,
    project: WORLD_PROJECT.key,
    owner: owner.key,
    planned: g.key,
    issues,
    earlier: {
      key: earlier.key,
      record: { id: recorded.id, version: recorded.version },
      session: EARLIER_SESSION,
      pr: EARLIER_PR,
      head: record.head,
    },
    plans,
  });
  writeFileSync(file, `${JSON.stringify(fixture)}\n`);
  console.log(
    `seeded owner-walk for a ${kind} owner: ${issues.map((issue) => `${issue.part} ${issue.key}`).join(", ")}, and ${plans.length} recorded issues`
  );
}

const TextWithBlocks = z.looseObject({
  markdown: z.string(),
  blocks: z.array(
    z.looseObject({
      id: z.string(),
      type: z.string(),
      from: z.number().int(),
      to: z.number().int(),
      attributes: z
        .array(z.looseObject({ name: z.string(), value: blockAttributeText }))
        .optional(),
    })
  ),
});

export async function captureScored(file: string, runDir: string): Promise<void> {
  const fixture = OwnerWalkFixture.parse(JSON.parse(readFileSync(file, "utf8")));
  const reader = { as: "agent" } as const;
  const issues: Captured["issues"] = [];
  for (const { key } of fixture.issues) {
    const issue = await getIssue(key, reader);
    const artifacts: Captured["issues"][number]["artifacts"] = [];
    for (const artifact of issue.artifacts ?? []) {
      if (artifact.kind !== "doc") continue;
      const read = await getArtifact(artifact.id, reader);
      const versions: Captured["issues"][number]["artifacts"][number]["versions"] = [];
      for (const version of read.versions ?? []) {
        const text = await getArtifactVersion(artifact.id, version.number, reader);
        versions.push({
          version: version.number,
          created_at: version.created_at,
          authors: version.authors ?? [],
          markdown: text.markdown,
        });
      }
      const newest = versions.reduce<(typeof versions)[number] | undefined>(
        (latest, version) =>
          latest === undefined || latest.version < version.version ? version : latest,
        undefined
      );
      let tasks: PlanTask[] | null = null;
      if (newest !== undefined) {
        const live = TextWithBlocks.parse(
          await agentGet(`/api/v1/artifacts/${encodeURIComponent(artifact.id)}/text?blocks=true`)
        );
        if (live.markdown === newest.markdown) {
          const bytes = Buffer.from(live.markdown);
          tasks = planTasks(
            live.blocks.map((block) => ({
              ...block,
              markdown: bytes.subarray(block.from, block.to).toString("utf8"),
            }))
          );
        }
      }
      artifacts.push({
        id: artifact.id,
        name: artifact.name,
        slug: artifact.slug,
        primary: artifact.primary,
        versions,
        tasks,
      });
    }
    const handoffs = (await handoffsOf(key)).map((handoff) => ({
      id: handoff.id,
      phase: handoff.phase,
      version: handoff.version,
      author: handoff.author,
      created_at: handoff.created_at,
      body: handoff.body,
    }));
    issues.push({
      key: issue.key,
      title: issue.title,
      status: issue.status,
      parent: issue.parent,
      artifacts,
      handoffs,
    });
  }
  const captured = Captured.parse({ fixture, issues });
  writeFileSync(path.join(runDir, "captured.json"), `${JSON.stringify(captured)}\n`);
  console.log(`captured ${issues.map((issue) => issue.key).join(", ")} into captured.json`);
}
