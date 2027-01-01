import { readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { legionProjectToken, roleToken, roleTopic } from "@legion/contracts";
import {
  createComment,
  createHandoff,
  createIssue,
  createIssueArtifact,
  createProject,
  everyArtifactVersion,
  getArtifactVersion,
  getIssueResults,
  listIssueAsks,
  patchIssue,
  putProjectDefaultRepository,
} from "@legion/dispatch-e2e/api";
import type { z } from "zod";
import {
  CaseDispatch,
  ForwardCaptured,
  ForwardFixture,
  type ForwardWorld,
  manualPassAt,
  readForwardWorld,
} from "./forward-world";
import { approveSpec, PERSON } from "./seed-dispatch";
import { capturedSeedDocuments, type SeedDocument } from "./seed-documents";

type CapturedDispatch = z.infer<typeof CaseDispatch>;
type CapturedIssue = CapturedDispatch["issues"][number];
type SeedWrite =
  | { kind: "issue"; item: CapturedIssue; parent?: string; spec?: string }
  | { kind: "document"; document: SeedDocument };

function orderedSeedWrites(captured: CapturedDispatch): SeedWrite[] {
  const documents = capturedSeedDocuments(captured);
  const issues = new Set(captured.issues.map(({ key }) => key));
  const writer = new Map<string, string>();
  for (const [address, doc] of documents) {
    const inline =
      doc.name === undefined &&
      !doc.pointers.some(
        (pointer) =>
          pointer.checkedAtWrite &&
          pointer.document !== address &&
          documents.get(pointer.document)?.issue === doc.issue
      );
    writer.set(address, inline ? doc.issue : address);
  }
  function documentDependencies(address: string): string[] {
    return (
      documents
        .get(address)
        ?.pointers.flatMap((pointer) =>
          pointer.checkedAtWrite && pointer.document !== address
            ? [writer.get(pointer.document) ?? pointer.document]
            : []
        ) ?? []
    );
  }

  const pending = new Map<string, { write: SeedWrite; after: string[] }>();
  for (const item of captured.issues) {
    const parent = item.parent !== undefined && issues.has(item.parent) ? item.parent : undefined;
    const address = `${item.key}/spec`;
    const inline = writer.get(address) === item.key;
    const after = inline ? documentDependencies(address) : [];
    if (parent !== undefined) after.push(parent);
    pending.set(item.key, {
      write: { kind: "issue", item, parent, spec: inline ? item.spec : undefined },
      after,
    });
  }
  for (const [address, document] of documents) {
    if (writer.get(address) === address)
      pending.set(address, {
        write: { kind: "document", document },
        after: [document.issue, ...documentDependencies(address)],
      });
  }

  const ordered: SeedWrite[] = [];
  while (pending.size > 0) {
    const count = pending.size;
    for (const [key, { write, after }] of pending) {
      if (after.some((dependency) => pending.has(dependency))) continue;
      ordered.push(write);
      pending.delete(key);
      break;
    }
    if (pending.size === count) {
      const waiting = [...pending].map(
        ([key, { after }]) => `${key} waits for ${after.filter((id) => pending.has(id)).join(", ")}`
      );
      throw new Error(`captured issue/document dependency cycle: ${waiting.join("; ")}`);
    }
  }
  return ordered;
}

function gatedAncestors(world: ForwardWorld, captured: CapturedDispatch): Set<string> {
  const parents = new Map(captured.issues.map((item) => [item.key, item.parent]));
  const ancestors = new Set<string>();
  let key = world.parent;
  while (key !== undefined) {
    ancestors.add(key);
    if (world.rootIssue === undefined || key === world.rootIssue) break;
    key = parents.get(key);
    if (key === undefined || key === world.issue || ancestors.has(key))
      throw new Error(
        `the captured ancestors of ${world.issue} do not reach its recorded root ${world.rootIssue}`
      );
  }
  return ancestors;
}

export async function forwardIssues(
  file: string,
  worldDir: string,
  database?: string
): Promise<void> {
  const world = readForwardWorld(worldDir);
  const captured = CaseDispatch.parse(
    JSON.parse(readFileSync(path.join(worldDir, "dispatch.json"), "utf8"))
  );
  const writes = orderedSeedWrites(captured);
  const ancestors = gatedAncestors(world, captured);
  const project = world.issue.replace(/-\d+$/, "");
  const person = { login: PERSON } as const;
  await createProject({
    key: project,
    name: captured.project.name,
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
  const personComment = { as: "user", login: PERSON } as const;
  const filed = new Map<CapturedIssue, string | undefined>();
  for (const write of writes) {
    if (write.kind === "issue") {
      const { item, parent, spec } = write;
      const created = await fileIssue(item.key, item.title, parent, spec);
      filed.set(item, created.primary_artifact_id ?? undefined);
    } else {
      const { issue, name, markdown } = write.document;
      await createIssueArtifact(issue, { name: name ?? "spec.md", content: markdown }, person);
    }
  }
  let spec: ForwardFixture["spec"] | undefined;
  for (const [{ key, handoffs, spec: recordedSpec }, artifact] of filed) {
    for (const handoff of handoffs) await createHandoff(key, handoff.phase, handoff.body);
    if (artifact && (recordedSpec !== undefined || ancestors.has(key))) {
      const seeded = await approveSpec(artifact, {
        kind: "session",
        id: `rig-${world.scenario}-seed`,
      });
      if (key === world.issue) spec = { artifact, seeded };
    }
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
    const labels =
      item.key === world.issue || item.key === world.parent || item.key === world.rootIssue
        ? ["legion"]
        : undefined;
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
  const fixture = ForwardFixture.parse({ issue: world.issue, passes: world.passes, spec });
  writeFileSync(file, `${JSON.stringify(fixture)}\n`);
  console.log(`seeded ${world.scenario}/${world.world}: ${world.issue} (${world.case.id})`);
}

export async function resultsHold(file: string, head: string): Promise<boolean> {
  const { issue, passes } = ForwardFixture.parse(JSON.parse(readFileSync(file, "utf8")));
  if (passes.length === 0) return true;
  const read = await getIssueResults(issue, { as: "agent" });
  const byId = new Map((read.checks ?? []).map((check) => [check.block_id, check]));
  let held = false;
  for (const id of passes) {
    const check = byId.get(id);
    if (check !== undefined && manualPassAt(check, head)) continue;
    held = true;
    console.log(`the before_merge check ${id} of ${issue} has no pass at ${head}`);
  }
  return !held;
}

export async function captureForward(file: string, runDir: string): Promise<void> {
  const fixture = ForwardFixture.parse(JSON.parse(readFileSync(file, "utf8")));
  const reader = { as: "agent" } as const;
  const versions: ForwardCaptured["spec"]["versions"] = [];
  for (const version of await everyArtifactVersion(fixture.spec.artifact, reader)) {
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
