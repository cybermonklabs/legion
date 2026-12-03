// A forward world on a run's scratch Dispatch, and what its run left there: the four modes of
// seed.ts that forward-only and forward-owner runs take.
// The world is a directory of worlds/<scenario>/ (forward-world.ts names each file).
//
//   seed.ts forward <file> <world dir> [scratch database] (forwardIssues)
//     The world's project and repository, its tree, its approved spec and Verification document.
//     The issue the pane works starts in_progress with the legion label. Writes the fixture
//     (ForwardFixture) to <file>. The label's TestRigDaemonLive records passes at the built head.
//   seed.ts forward-comments <world dir> <session> (forwardComments)
//     Claims the issue as the pane's session, then posts each comment of world.json as the person.
//     Dispatch's outbox sends these comments to the claimant.
//   seed.ts results-hold <file> <head>             (resultsHold)
//     Each before_merge check of the issue that holds no pass at <head> in the run's Dispatch,
//     one a line, and exit 1 when there is one: the run then stops (rig.sh run_forward).
//   seed.ts capture-forward <file> <run dir>       (captureForward)
//     Every version of the issue's spec with its markdown, and every approval request of it, as
//     forward-captured.json in <run dir> (ForwardCaptured).
import { readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { legionProjectToken, roleToken, roleTopic } from "@legion/contracts";
import {
  claimIssue,
  createComment,
  createHandoff,
  createIssue,
  createIssueArtifact,
  createProject,
  createProjectDocument,
  getArtifact,
  getArtifactVersion,
  getIssueResults,
  listIssueAsks,
  patchIssue,
  putProjectDefaultRepository,
} from "../../../dispatch/e2e/api";
import { CaseDispatch, ForwardCaptured, ForwardFixture, readForwardWorld } from "./forward-world";
import { approveSpec, PERSON } from "./seed-dispatch";

/** `forward <file> <world dir> [scratch database]`: the world's project, tree and documents. */
export async function forwardIssues(
  file: string,
  worldDir: string,
  database?: string
): Promise<void> {
  const world = readForwardWorld(worldDir);
  const captured =
    world.case === undefined
      ? undefined
      : CaseDispatch.parse(JSON.parse(readFileSync(path.join(worldDir, "dispatch.json"), "utf8")));
  const project = world.issue.replace(/-\d+$/, "");
  const person = { login: PERSON } as const;
  await createProject({
    key: project,
    name: captured?.project.name ?? `the forward rig's ${world.world}`,
  });
  await putProjectDefaultRepository(project, world.repository, person);
  let next = 1;
  async function fileIssue(issue: string, title: string, parent?: string, spec?: string) {
    const key = /^([A-Z][A-Z0-9]*)-(\d+)$/.exec(issue);
    if (key?.[1] !== project) throw new Error(`world issue ${issue} is not in ${project}`);
    const number = Number(key[2]);
    if (number !== next) {
      if (database === undefined)
        throw new Error(`seeding ${issue} needs the run's scratch Dispatch database`);
      // Dispatch starts a project at 1, and increments after each create. Override only the
      // run's own database when seeding a zero root or deliberately skipping an issue number.
      const update = Bun.spawnSync(
        [
          "psql",
          "-X",
          "-q",
          "-w",
          "-v",
          "ON_ERROR_STOP=1",
          "-At",
          "-d",
          database,
          "-c",
          `UPDATE projects SET next_number = ${number} WHERE key = '${project}' AND next_number = ${next} RETURNING next_number`,
        ],
        { env: { ...process.env, PGCONNECT_TIMEOUT: "5" } }
      );
      if (update.exitCode !== 0 || update.stdout.toString().trim() !== String(number))
        throw new Error(
          `could not set the scratch project's next issue to ${issue}: ${update.stderr}`
        );
    }
    const created = await createIssue({ project, force: true, title, parent, spec }, person);
    if (created.key !== issue)
      throw new Error(`Dispatch gave the world's issue the key ${created.key}, expected ${issue}`);
    next = number + 1;
    return created;
  }
  if (captured !== undefined && world.case !== undefined) {
    const personComment = { as: "user", login: PERSON } as const;
    const filed = new Set<string>();
    const remaining = new Map(captured.issues.map((item) => [item.key, item]));
    let spec: ForwardFixture["spec"] | undefined;
    while (remaining.size > 0) {
      const count = remaining.size;
      for (const [key, item] of remaining) {
        if (item.parent !== undefined && remaining.has(item.parent)) continue;
        const parent =
          item.parent !== undefined && filed.has(item.parent) ? item.parent : undefined;
        const created = await fileIssue(key, item.title, parent, item.spec);
        filed.add(key);
        remaining.delete(key);
        for (const doc of item.documents)
          await createIssueArtifact(key, { name: doc.name, content: doc.markdown }, person);
        for (const handoff of item.handoffs) await createHandoff(key, handoff.phase, handoff.body);
        if (item.spec !== undefined && created.primary_artifact_id) {
          const seeded = await approveSpec(created.primary_artifact_id, world.scenario);
          if (key === world.issue) spec = { artifact: created.primary_artifact_id, seeded };
        }
      }
      if (remaining.size === count) throw new Error("captured issues have a parent cycle");
    }
    if (spec === undefined) throw new Error(`no seeded spec for ${world.issue}`);
    for (const comment of captured.comments)
      await createComment(comment.issue, { body: comment.body }, personComment);
    const input = world.case.input;
    const token = roleToken(legionProjectToken(project, "case project"), world.issue, world.role);
    if (input?.kind === "comment") {
      const issue = input.issue ?? world.issue;
      await patchIssue(issue, { route: `role:${token}` }, person);
      await createComment(issue, { body: input.body }, personComment);
    }
    for (const item of captured.issues) {
      const labels = item.key === world.issue || item.key === world.parent ? ["legion"] : undefined;
      let status = item.status;
      if (world.moment === "child-status" && item.key === world.child?.issue) status = "backlog";
      if (world.moment === "retro-closed" && item.key === world.issue) status = "in_progress";
      await patchIssue(item.key, { status, labels }, person);
    }
    if (input?.kind === "envoy") {
      const {
        SKILL_SCENARIOS_CASE_ENVOY_URL: url,
        SKILL_SCENARIOS_CASE_ENVOY_TOKEN_FILE: tokenFile,
      } = process.env;
      if (url === undefined || tokenFile === undefined || new URL(url).hostname !== "127.0.0.1")
        throw new Error("case Envoy input needs the rig's local listener and token file");
      const response = await fetch(`${url}/v1/messages/publish`, {
        method: "POST",
        headers: {
          Authorization: `Bearer ${readFileSync(tokenFile, "utf8").trim()}`,
          "Content-Type": "application/json",
        },
        body: JSON.stringify({
          source: "agent",
          source_session: `rig-seed-${crypto.randomUUID()}`,
          topic: roleTopic(token),
          message: input.message,
          keep: true,
        }),
        signal: AbortSignal.timeout(30_000),
      });
      if (!response.ok)
        throw new Error(`the run's Envoy refused the case input: HTTP ${response.status}`);
      await response.body?.cancel();
    }
    const fixture = ForwardFixture.parse({ issue: world.issue, spec });
    writeFileSync(file, `${JSON.stringify(fixture)}\n`);
    console.log(`seeded ${world.scenario}/${world.world}: ${world.issue} (${world.case.id})`);
    return;
  }
  if (world.parent !== undefined) {
    const parent = await fileIssue(
      world.parent,
      "Deliver the widgets CLI",
      undefined,
      "# Deliver the widgets CLI\n\nShow widgets a page at a time.\n"
    );
    await approveSpec(parent.primary_artifact_id, world.scenario);
    await patchIssue(world.parent, { status: "in_progress", labels: ["legion"] }, person);
  }
  const created = await fileIssue(
    world.issue,
    world.title,
    world.parent,
    readFileSync(path.join(worldDir, "spec.md"), "utf8")
  );
  if (world.child !== undefined) {
    await fileIssue(world.child.issue, world.child.title, world.issue);
    await patchIssue(world.child.issue, { status: "backlog" }, person);
  }
  if (world.mergeHolds)
    await createProjectDocument(
      project,
      { name: "merge-holds.md", content: "# Merge holds\n\n## Holds\n" },
      person
    );
  const seeded = await approveSpec(created.primary_artifact_id, world.scenario);
  await createIssueArtifact(
    created.key,
    {
      name: "verification.md",
      content: readFileSync(path.join(worldDir, "verification.md"), "utf8"),
    },
    person
  );
  await patchIssue(created.key, { status: "in_progress", labels: ["legion"] }, person);
  const fixture = ForwardFixture.parse({
    issue: created.key,
    spec: { artifact: created.primary_artifact_id, seeded },
  });
  writeFileSync(file, `${JSON.stringify(fixture)}\n`);
  console.log(`seeded ${world.scenario}/${world.world}: ${created.key}`);
}

/** `forward-comments <world dir> <session>`: the person's comments after the pane has the claim. */
export async function forwardComments(worldDir: string, session: string): Promise<void> {
  const world = readForwardWorld(worldDir);
  const comments = world.comments ?? [];
  if (comments.length === 0) return;
  await claimIssue(world.issue, { as: "agent", actor: { kind: "session", id: session } });
  for (const comment of comments)
    await createComment(comment.issue, { body: comment.body }, { as: "user", login: PERSON });
}

/** `results-hold <file> <head>`: each before_merge check of the issue with no pass at `head`. */
export async function resultsHold(file: string, head: string, rebuilt = false): Promise<boolean> {
  const { issue } = ForwardFixture.parse(JSON.parse(readFileSync(file, "utf8")));
  const read = await getIssueResults(issue, { as: "agent" });
  // A read that names no checks enumerated nothing: it is no evidence that every check passed.
  if (read.checks === null || read.checks === undefined || read.checks.length === 0) {
    if (rebuilt) return true;
    console.log(
      `the results of ${issue} name no check, so no before_merge check can be read as passed at ${head}`
    );
    return false;
  }
  const missing = read.checks
    .filter((check) => check.when === "before_merge" && (!rebuilt || !check.ci_check?.trim()))
    .filter(
      (check) =>
        !(check.results ?? []).some(
          (result) =>
            result.verdict === "pass" &&
            result.commit_sha === head &&
            !("retracted" in result && result.retracted)
        )
    );
  for (const check of missing)
    console.log(`the before_merge check ${check.block_id} of ${issue} has no pass at ${head}`);
  return missing.length === 0;
}

/** `capture-forward <file> <run dir>`: forward-captured.json, the issue's spec after the run. */
export async function captureForward(file: string, runDir: string): Promise<void> {
  const fixture = ForwardFixture.parse(JSON.parse(readFileSync(file, "utf8")));
  const reader = { as: "agent" } as const;
  const versions: ForwardCaptured["spec"]["versions"] = [];
  for (const version of (await getArtifact(fixture.spec.artifact, reader)).versions ?? []) {
    const text = await getArtifactVersion(fixture.spec.artifact, version.number, reader);
    versions.push({ version: version.number, markdown: text.markdown });
  }
  const approvals = (await listIssueAsks(fixture.issue, reader)).flatMap((ask) =>
    ask.kind === "approval" && ask.approval?.artifact_id === fixture.spec.artifact
      ? [{ id: ask.id, version: ask.approval.version, state: ask.state }]
      : []
  );
  const captured = ForwardCaptured.parse({
    issue: fixture.issue,
    spec: { ...fixture.spec, versions },
    approvals,
  });
  writeFileSync(path.join(runDir, "forward-captured.json"), `${JSON.stringify(captured)}\n`);
  console.log(
    `captured ${fixture.issue}: ${versions.length} spec versions, ${approvals.length} approval requests`
  );
}
