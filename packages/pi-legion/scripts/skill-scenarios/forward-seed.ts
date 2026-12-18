// A forward world on a run's scratch Dispatch, and what its run left there: the three modes of
// seed.ts that forward-only and forward-owner runs take.
// case-world.ts stages the case files this module reads.
//
//   seed.ts forward <file> <world dir> [scratch database] (forwardIssues)
//     The world's project and repository, its tree, its approved spec and Verification document,
//     and the approved spec of each ancestor the label rig gates (gatedAncestors).
//     Each issue starts in its captured status: only a retro-closed issue is forced to
//     in_progress, and a child-status world's child to backlog (case-world.ts). The issue the
//     pane works, its parent and its root carry the legion label. Writes the fixture
//     (ForwardFixture) to <file>. The label's TestRigDaemonLive records passes at the built head.
//   seed.ts results-hold <file> <head>             (resultsHold)
//     Prints each captured pass that does not stand in the run's Dispatch. Checks that did not
//     pass in the captured case are not a rig error.
//   seed.ts capture-forward <file> <run dir>       (captureForward)
//     Every version of the issue's spec with its markdown, and every approval request of it, as
//     forward-captured.json in <run dir> (ForwardCaptured).
import { readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { legionProjectToken, roleToken, roleTopic } from "@legion/contracts";
import {
  createComment,
  createHandoff,
  createIssue,
  createIssueArtifact,
  createProject,
  getArtifact,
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

/** Keep specs inline and file the whole tree before posting its other documents if possible.
 * A spec that points at another document of its own issue must be written after filing. */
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
    // Issue writes come first in pending. Only post a document before all issues have been
    // filed if an inline spec (or the spec of its parent) is waiting on another document.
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

/** The issues above the world's issue whose specs the label rig records approved
 * (TestRigDaemonLive's ancestors, rig_daemon_live_test.go, and their design gates, seedAt in
 * rig_daemon_test.go): its parent and, when the world names a root, each captured parent up to
 * that root. The daemon starts the issue's first role only once Dispatch shows each one approved,
 * an ancestor whose captured issue holds no spec too. */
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

/** Sets a seeded record's creation time to its captured one in the run's own scratch database:
 * Dispatch stamps each write with the time it was made, and a rebuilt case needs the time its
 * history gave, as when a person's decision came before the head's later commits. `sql` takes
 * `:'created_at'` and the named `values`, and prints `expected` alone where it changed that
 * record; anything else stops the seed. */
function restoreCreatedAt(
  database: string,
  what: string,
  createdAt: string,
  values: Record<string, string>,
  sql: string,
  expected: string
): void {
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
      "-v",
      `created_at=${createdAt}`,
      ...Object.entries(values).flatMap(([name, value]) => ["-v", `${name}=${value}`]),
    ],
    { env: { ...process.env, PGCONNECT_TIMEOUT: "5" }, stdin: Buffer.from(sql) }
  );
  if (update.exitCode !== 0 || update.stdout.toString().trim() !== expected)
    throw new Error(
      `could not restore ${what}'s captured creation time in the scratch Dispatch database: ${update.stderr}`
    );
}

/** A comment's creation time is its row's, and the time of its blocks and of its node in the
 * graph store, which reads of one comment show; its event keeps the seed's time. */
const RESTORE_COMMENT_TIME = `BEGIN;
UPDATE comments SET created_at = :'created_at'::timestamptz WHERE id = :'comment'::uuid AND issue_key = :'issue' RETURNING id;
UPDATE comment_blocks SET made_at = :'created_at'::timestamptz, changed_at = :'created_at'::timestamptz WHERE comment_id = :'comment'::uuid;
UPDATE graph_nodes SET made_at = :'created_at'::timestamptz WHERE kind = 'comment' AND id = :'comment';
COMMIT;
`;

/** `forward <file> <world dir> [scratch database]`: the world's project, tree and documents. */
export async function forwardIssues(
  file: string,
  worldDir: string,
  database?: string
): Promise<void> {
  const world = readForwardWorld(worldDir);
  const captured = CaseDispatch.parse(
    JSON.parse(readFileSync(path.join(worldDir, "dispatch.json"), "utf8"))
  );
  const dated =
    captured.issues.find((issue) => issue.createdAt !== undefined)?.key ??
    captured.comments.find((comment) => comment.createdAt !== undefined)?.issue;
  if (dated !== undefined && !database?.trim())
    throw new Error(
      `restoring ${dated}'s captured creation time needs the run's explicit scratch Dispatch database`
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
  async function fileIssue(
    { key: issue, title, createdAt }: CapturedIssue,
    parent?: string,
    spec?: string
  ) {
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
    if (createdAt !== undefined)
      restoreCreatedAt(
        database as string,
        issue,
        createdAt,
        { issue: created.key, project },
        "UPDATE issues SET created_at = :'created_at'::timestamptz WHERE key = :'issue' AND project_key = :'project' RETURNING key;\n",
        created.key
      );
    next = number + 1;
    return created;
  }
  const personComment = { as: "user", login: PERSON } as const;
  const filed = new Map<CapturedIssue, string | undefined>();
  for (const write of writes) {
    if (write.kind === "issue") {
      const { item, parent, spec } = write;
      const created = await fileIssue(item, parent, spec);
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
  for (const comment of captured.comments) {
    const made = await createComment(comment.issue, { body: comment.body }, personComment);
    if (comment.createdAt !== undefined)
      restoreCreatedAt(
        database as string,
        `${comment.issue}'s comment ${made.id}`,
        comment.createdAt,
        { comment: made.id, issue: comment.issue },
        RESTORE_COMMENT_TIME,
        made.id
      );
  }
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

/** Whether all of the case's captured passes stand in the run's own Dispatch. */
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
