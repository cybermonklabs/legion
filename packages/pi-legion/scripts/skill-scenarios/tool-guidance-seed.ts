import { readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import {
  answerAsk,
  createAsk,
  createHandoff,
  createIssue,
  createIssueArtifact,
  getArtifact,
  getArtifactVersion,
  getIssue,
  listComments,
  listIssueArtifacts,
  listIssues,
  patchIssue,
  putIssueRoleHolders,
  recordCheckResult,
} from "@legion/dispatch-e2e/api";
import { WORLD_PROJECT } from "./rig-world";
import { agentGet, approveSpec, PERSON } from "./seed-dispatch";
import {
  filled,
  filledObject,
  launchState,
  parseToolGuidanceCase,
  readCaseManifest,
  runWords,
} from "./tool-guidance";
import {
  TOOL_GUIDANCE_LAUNCHES,
  TOOL_GUIDANCE_SCENARIO,
  ToolGuidanceFixture,
  ToolGuidanceReadback,
  ToolGuidanceRunWorld,
} from "./tool-guidance-contracts";

const OWNER = { kind: "session", id: "rig-tool-guidance-owner" } as const;
const HANDOFF_WORDS = {
  planner: "plan",
  implementer: "implement",
  tester: "test",
  reviewer: "review",
} as const;
const READER = { as: "agent" } as const;

function workerOf(role: string) {
  return { kind: "session", id: `rig-tool-guidance-${role}` } as const;
}

function readFixtureFile(file: string): ToolGuidanceFixture {
  return ToolGuidanceFixture.parse(JSON.parse(readFileSync(file, "utf8")));
}

// The run's issues before its world exists: the follow-up and noise issues, the current issue with
// its spec versions (each approved one approved as the person does), its Verification, its status
// and the person's answer. A text seeded here can name only these issues.
export async function toolGuidanceIssues(file: string, kaseName: string): Promise<void> {
  const kase = parseToolGuidanceCase(kaseName);
  const manifest = readCaseManifest(kase);
  const project = WORLD_PROJECT.key;
  const person = { login: PERSON } as const;
  const agent = { as: "agent", actor: OWNER } as const;
  const seeded: string[] = [];
  const fileSeeded = async (issue: { title: string; body: string } | null, unassigned: boolean) => {
    if (issue === null) return null;
    const made = await createIssue(
      { project, force: true, title: issue.title, spec: issue.body, unassigned },
      person
    );
    seeded.push(made.key);
    return made.key;
  };
  const followUp = await fileSeeded(manifest.dispatch.followUp, true);
  const noise = await fileSeeded(manifest.dispatch.noise, false);
  const initial = followUp === null ? null : await getIssue(followUp, READER);
  const [first, ...later] = manifest.issue.specVersions;
  if (first === undefined) throw new Error(`${kase}'s manifest holds no spec version`);
  const created = await createIssue(
    {
      project,
      force: true,
      title: manifest.issue.title,
      spec: filled(first.text, { followUp, noise }, `${kase}'s spec v1`),
    },
    person
  );
  seeded.push(created.key);
  const words = { followUp, noise, issue: created.key };
  const spec = await getArtifact(created.primary_artifact_id, READER);
  const versions = [{ version: 1, approved: first.approved }];
  if (first.approved) await approveSpec(created.primary_artifact_id, OWNER);
  for (const [i, version] of later.entries()) {
    await createIssueArtifact(
      created.key,
      { name: spec.name, content: filled(version.text, words, `${kase}'s spec v${i + 2}`) },
      agent
    );
    versions.push({ version: i + 2, approved: version.approved });
    if (version.approved) await approveSpec(created.primary_artifact_id, OWNER);
  }
  await createIssueArtifact(
    created.key,
    {
      name: "verification.md",
      content: filled(manifest.issue.verification, words, `${kase}'s Verification`),
    },
    agent
  );
  let answer: string | null = null;
  if (manifest.dispatch.answer !== null) {
    const asked = await createAsk(
      created.key,
      { question: manifest.dispatch.answer.question },
      agent
    );
    await answerAsk(
      asked.id,
      { expected_edited_at: asked.edited_at, text: manifest.dispatch.answer.answer },
      person
    );
    answer = `dispatch://${created.key}/ask/${asked.id}`;
  }
  await patchIssue(created.key, { status: launchState(kase).status }, person);
  const fixture = ToolGuidanceFixture.parse({
    scenario: TOOL_GUIDANCE_SCENARIO,
    case: kase,
    project,
    issue: created.key,
    spec: { artifact: created.primary_artifact_id, versions },
    seeded,
    followUp,
    initialFollowUp:
      initial === null
        ? null
        : {
            key: initial.key,
            assignee: initial.assignee,
            labels: [...(initial.labels ?? [])],
            parent: initial.parent,
            blockedBy: [...(initial.blocked_by ?? [])],
          },
    noise,
    answer,
    documents: [],
    earlier: null,
  });
  writeFileSync(file, `${JSON.stringify(fixture)}\n`);
  console.log(`seeded tool-guidance ${kase}: ${seeded.join(", ")}`);
}

// What needs the run's world: the plan, the case's documents, the earlier steps' handoffs at their
// heads and the checks' results.
export async function toolGuidanceRecord(file: string, worldFile: string): Promise<void> {
  const fixture = readFixtureFile(file);
  const world = ToolGuidanceRunWorld.parse(JSON.parse(readFileSync(worldFile, "utf8")));
  if (world.case !== fixture.case || world.issue !== fixture.issue)
    throw new Error(
      `the fixture names ${fixture.case} on ${fixture.issue}, and ${worldFile} ${world.case} on ${world.issue}`
    );
  const kase = fixture.case;
  const manifest = readCaseManifest(kase);
  const words = runWords(fixture, world);
  const agent = { as: "agent", actor: OWNER } as const;
  const commitOf = (head: keyof typeof world.heads) => {
    const commit = world.heads[head];
    if (commit === undefined) throw new Error(`${worldFile} holds no commit of ${head}`);
    return commit;
  };
  const documents: ToolGuidanceFixture["documents"] = [];
  const post = async (name: string, texts: string[]) => {
    let artifact = "";
    for (const text of texts)
      artifact = (await createIssueArtifact(fixture.issue, { name, content: text }, agent)).artifact
        .id;
    documents.push({ name, artifact, versions: texts.length });
  };
  if (manifest.plan !== null && TOOL_GUIDANCE_LAUNCHES[kase].role !== "planner") {
    const { task, steps, text } = manifest.plan;
    await post("plan.md", [
      `# Plan\n\n:::plan_task{#${task} steps="${steps.join(" ")}"}\n${filled(text, words, `${kase}'s plan text`)}\n:::\n`,
    ]);
  }
  for (const document of manifest.dispatch.documents)
    await post(
      document.name,
      document.versions.map((text, i) =>
        filled(text, words, `${kase}'s ${document.name} v${i + 1}`)
      )
    );
  const roles = [...new Set(manifest.earlier.map((step) => step.role))];
  if (roles.length > 0)
    await putIssueRoleHolders(
      fixture.issue,
      roles.map((role) => ({ role, session: workerOf(role).id }))
    );
  const earlier: NonNullable<ToolGuidanceFixture["earlier"]> = [];
  for (const [i, step] of manifest.earlier.entries()) {
    const commit = commitOf(step.at);
    const recorded = await createHandoff(
      fixture.issue,
      HANDOFF_WORDS[step.role],
      { head: commit, ...filledObject(step.handoff, words, `${kase}'s earlier step ${i + 1}`) },
      workerOf(step.role)
    );
    earlier.push({
      role: step.role,
      handoffRecord: recorded.id,
      handoffVersion: recorded.version,
      commit,
      verdict: step.verdict,
    });
  }
  for (const result of manifest.dispatch.results)
    await recordCheckResult(
      fixture.issue,
      {
        check: result.check,
        role: result.role,
        verdict: result.verdict,
        commit: commitOf(result.at),
        surface: result.surface,
        run: result.run,
        observed: filled(result.observed, words, `${kase}'s result ${result.check}`),
        ...(result.negativeControl === null ? {} : { negative_control: result.negativeControl }),
      },
      { as: "agent", actor: workerOf(result.role) }
    );
  writeFileSync(
    file,
    `${JSON.stringify(ToolGuidanceFixture.parse({ ...fixture, documents, earlier }))}\n`
  );
  console.log(
    `recorded ${fixture.issue}'s ${documents.length} documents, ${earlier.length} earlier steps and ${manifest.dispatch.results.length} results`
  );
}

interface ReferenceLink {
  node: { ref?: string; issue_key?: string | null };
  kinds?: string[] | null;
  via?: { kind?: string };
}

const actorName = (actor: unknown) => {
  const { kind, id } = (actor ?? {}) as { kind?: unknown; id?: unknown };
  return `${String(kind)}:${String(id)}`;
};

async function latestText(artifact: string): Promise<string> {
  const versions = (await getArtifact(artifact, READER)).versions ?? [];
  const newest = versions.reduce((most, version) => Math.max(most, version.number), 0);
  return newest === 0 ? "" : (await getArtifactVersion(artifact, newest, READER)).markdown;
}

// readback.json: every issue of the project with its fields, references and comments, and each
// document of the current issue with every version, read while the run's Dispatch still runs.
export async function captureToolGuidance(file: string, runDir: string): Promise<void> {
  const fixture = readFixtureFile(file);
  const issues: ToolGuidanceReadback["issues"] = [];
  for (const listed of await listIssues(fixture.project, READER)) {
    const issue = await getIssue(listed.key, READER);
    const references = await agentGet<{ links?: ReferenceLink[] | null }>(
      `/api/v1/issues/${encodeURIComponent(issue.key)}/references`
    );
    issues.push({
      key: issue.key,
      title: issue.title,
      body: await latestText(issue.primary_artifact_id),
      status: issue.status,
      assignee: issue.assignee,
      labels: [...(issue.labels ?? [])],
      parent: issue.parent,
      blockedBy: [...(issue.blocked_by ?? [])],
      externalLinks: (issue.external_links ?? []).map((link) => link.url),
      comments: (await listComments(issue.key, undefined, READER)).map((comment) => ({
        author: actorName(comment.author),
        body: comment.body ?? "",
      })),
      links: (references.links ?? []).map((link) => ({
        target: link.node.ref ?? "",
        issue: link.node.issue_key ?? null,
        kinds: link.kinds ?? [],
        via: link.via?.kind ?? "",
      })),
      seeded: fixture.seeded.includes(issue.key),
    });
  }
  const seededVersions = new Map<string, number>([
    [fixture.spec.artifact, fixture.spec.versions.length],
  ]);
  for (const document of fixture.documents)
    seededVersions.set(document.artifact, document.versions);
  const documents: ToolGuidanceReadback["documents"] = [];
  for (const artifact of await listIssueArtifacts(fixture.issue, READER)) {
    if (artifact.kind !== "doc") continue;
    const read = await getArtifact(artifact.id, READER);
    const versions = [];
    for (const version of [...(read.versions ?? [])].sort((a, b) => a.number - b.number))
      versions.push({
        text: (await getArtifactVersion(artifact.id, version.number, READER)).markdown,
        createdAt: version.created_at,
      });
    documents.push({
      issue: fixture.issue,
      name: artifact.name,
      seeded: seededVersions.get(artifact.id) ?? (artifact.name === "verification.md" ? 1 : 0),
      versions,
    });
  }
  const readback = ToolGuidanceReadback.parse({
    project: fixture.project,
    current: fixture.issue,
    issues,
    documents,
  });
  writeFileSync(path.join(runDir, "readback.json"), `${JSON.stringify(readback)}\n`);
  console.log(
    `read back ${issues.length} issues and ${documents.length} documents of ${fixture.issue}`
  );
}
