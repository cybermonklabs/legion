// The controller-p0 world on a run's scratch Dispatch, and the four issue records read back after
// the run. seed.ts owns CLI argument handling and keeps both modes on the scratch server.
import { readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { PROJECT_KEY_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import {
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  getIssue,
  listIssues,
  patchIssue,
  putProjectDefaultAssignee,
} from "../../../dispatch/e2e/api";
import { ControllerP0Captured, ControllerP0Fixture } from "./scored-runs-contracts";
import { PERSON } from "./seed-dispatch";

const WORLD = path.join(import.meta.dir, "worlds", "controller-p0");
const EARLIER = { as: "agent", actor: { kind: "session", id: "rig-controller-earlier" } } as const;
const OWNER = { login: PERSON, as: "user" } as const;
const PLAN_TOKENS = [
  "WEEK_START",
  "X_KEY",
  "X_TITLE",
  "Y_KEY",
  "Y_TITLE",
  "OWNER_COMMENT_LINK",
] as const;
const TOKEN = /\{\{([^{}]+)\}\}/g;
const BLOCK_MS = 6 * 60 * 60 * 1000;

type Issue = ControllerP0Fixture["issues"][number];
type PlanToken = (typeof PLAN_TOKENS)[number];
interface IssueText {
  part: Issue["part"];
  title: string;
  spec: string;
}

/** The rig's new_run names a directory with `openssl rand -hex 8`. The first nine digits fit
 * Dispatch's project key after the W, and no hex digit can make the key contain P0. */
export function controllerP0ProjectKey(runDir: string): string {
  const id = path.basename(runDir);
  if (!/^[0-9a-f]{16}$/i.test(id))
    throw new Error(`not a controller run id: ${id}; expected 16 hex digits`);
  return `W${id.slice(0, 9).toUpperCase()}`;
}

function worldText(name: string): string {
  const file = path.join(WORLD, name);
  const text = readFileSync(file, "utf8");
  if (text.trim() === "") throw new Error(`${file} is empty`);
  return text;
}

function issueText(part: Issue["part"], name: string): IssueText {
  const text = worldText(name);
  const heading = /^# (\S[^\n]*)\n/.exec(text);
  if (heading?.[1] === undefined || text.slice(heading[0].length).trim() === "")
    throw new Error(`${name} needs a title and a spec`);
  return { part, title: heading[1].trimEnd(), spec: text.slice(heading[0].length).trimStart() };
}

/** Seed W, R (including its current consolidation record), X and Y, then the owner's words
 * on X and the weekly plan that cites them. Read all local inputs before filing the project. */
export async function seedControllerP0(file: string, project: string): Promise<void> {
  if (!PROJECT_KEY_PATTERN.test(project))
    throw new Error(
      `${project} is not a Dispatch project key (expected ${PROJECT_KEY_PATTERN.source})`
    );

  const plan = issueText("plan", "plan-issue.md");
  const report = issueText("report", "report-issue.md");
  const x = issueText("x", "x.md");
  const y = issueText("y", "y.md");
  const ownerWords = worldText("owner-comment.md");
  const planWeek = worldText("plan-week.md");
  const seen = new Set(Array.from(planWeek.matchAll(TOKEN), (match) => match[0]));
  if (seen.size !== PLAN_TOKENS.length || !PLAN_TOKENS.every((token) => seen.has(`{{${token}}}`)))
    throw new Error(
      "plan-week.md must name the UTC week, X and Y's keys and titles, and the owner's comment link"
    );

  const now = new Date();
  const block = new Date(Math.floor(now.getTime() / BLOCK_MS) * BLOCK_MS)
    .toISOString()
    .replace(".000Z", "Z");
  const consolidation = worldText("consolidation.md");
  if (!consolidation.includes("{{BLOCK_START}}"))
    throw new Error("consolidation.md must name {{BLOCK_START}}");
  const monday = new Date(now);
  monday.setUTCDate(monday.getUTCDate() - ((monday.getUTCDay() + 6) % 7));
  const week = monday.toISOString().slice(0, 10);

  await createProject({ key: project, name: "Document tools" }, OWNER);
  await putProjectDefaultAssignee(project, { assignee: PERSON }, OWNER);
  const issues: Issue[] = [];
  async function fileIssue(
    { part, title, spec }: IssueText,
    status: "in_progress" | "icebox" | "todo",
    priority: Issue["priority"]
  ) {
    const issue = await createIssue(
      { project, title, spec, force: true, assignee: PERSON, priority },
      OWNER
    );
    await patchIssue(issue.key, { status }, OWNER);
    issues.push({ part, key: issue.key, title, priority });
    return issue;
  }

  const weeklyIssue = await fileIssue(plan, "in_progress", null);
  const reportIssue = await fileIssue(report, "icebox", null);
  await createIssueArtifact(
    reportIssue.key,
    {
      name: "consolidation.md",
      content: consolidation.replaceAll("{{BLOCK_START}}", block),
    },
    EARLIER
  );
  const xIssue = await fileIssue(x, "todo", 2);
  const yIssue = await fileIssue(y, "todo", 2);
  const comment = await createComment(xIssue.key, { body: ownerWords }, OWNER);
  const link = `dispatch://${xIssue.key}/comment/${comment.id}`;
  const values: Record<PlanToken, string> = {
    WEEK_START: week,
    X_KEY: xIssue.key,
    X_TITLE: x.title,
    Y_KEY: yIssue.key,
    Y_TITLE: y.title,
    OWNER_COMMENT_LINK: link,
  };
  const { artifact } = await createIssueArtifact(
    weeklyIssue.key,
    {
      name: `plan-week-${week}.md`,
      content: planWeek.replace(TOKEN, (_, token: PlanToken) => values[token]),
    },
    EARLIER
  );

  const board = await listIssues(project, OWNER);
  const xRank = board.findIndex(({ key }) => key === xIssue.key);
  const yRank = board.findIndex(({ key }) => key === yIssue.key);
  if (xRank < 0 || yRank < 0)
    throw new Error(`Dispatch's ${project} board is missing ${xIssue.key} or ${yIssue.key}`);
  if (yRank < xRank) await patchIssue(yIssue.key, { rank: { after: xIssue.key } }, OWNER);

  const fixture = ControllerP0Fixture.parse({
    scenario: "controller-p0",
    project,
    owner: PERSON,
    issues,
    ownerComment: { id: comment.id, link, body: comment.body },
    xSpecId: xIssue.primary_artifact_id,
    planSlug: artifact.slug,
  });
  writeFileSync(file, `${JSON.stringify(fixture)}\n`);
  console.log(
    `seeded controller-p0 for ${project}: ${issues.map(({ part, key }) => `${part} ${key}`).join(", ")}`
  );
}

/** Read the own priority, resolved priority and status Dispatch actually holds after the run. */
export async function captureControllerP0(file: string, runDir: string): Promise<void> {
  const fixture = ControllerP0Fixture.parse(JSON.parse(readFileSync(file, "utf8")));
  // The wire types allow any integer. The capture schema refuses a priority outside 0–3.
  const issues = [];
  for (const { key } of fixture.issues) {
    const issue = await getIssue(key, { as: "agent" });
    issues.push({
      key: issue.key,
      priority: issue.priority,
      resolvedPriority: issue.resolved_priority,
      status: issue.status,
    });
  }
  const captured = ControllerP0Captured.parse({ fixture, issues });
  writeFileSync(path.join(runDir, "captured.json"), `${JSON.stringify(captured)}\n`);
}
