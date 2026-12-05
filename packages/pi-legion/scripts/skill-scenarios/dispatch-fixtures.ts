// Dispatch's answers as the rebuild and owner-cases tests plant them (rebuild.test.ts,
// owner-cases-rig.test.ts, owner-cases-score.test.ts, replay-writes.test.ts), so their worlds name
// each read one way, and the Dispatch parser those tests answer blocks with (repositoryParser).
import { mkdtempSync, rmSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { buildDispatchBlocks, type DispatchParser, ENVOY_MODULE } from "./dispatch-blocks";
import type { CapturedRead } from "./owner-cases-contracts";

let repository: DispatchParser | undefined;

/** The tests' Dispatch parser (dispatch-blocks.ts): dispatch-blocks.go built once per test process
 * from this repository's packages/envoy, at this repository's commit, in place of a case's commit,
 * which every test of the replay that reads or writes blocks answers them with, and which a test
 * hands a process it starts as SKILL_SCENARIOS_DISPATCH_BLOCKS (owner-cases-run.ts). The binary
 * goes with the process. */
export function repositoryParser(): DispatchParser {
  if (repository !== undefined) return repository;
  const directory = mkdtempSync(path.join(os.tmpdir(), "dispatch-blocks-tests-"));
  process.on("exit", () => rmSync(directory, { recursive: true, force: true }));
  const head = Bun.spawnSync(["git", "rev-parse", "HEAD"], { cwd: ENVOY_MODULE });
  const commit = head.stdout.toString().trim();
  if (head.exitCode !== 0) throw new Error(`git rev-parse HEAD exited ${head.exitCode}`);
  repository = buildDispatchBlocks(ENVOY_MODULE, commit, path.join(directory, "dispatch-blocks"));
  return repository;
}

/** The path `dispatch plans --project <project>` sends: the plans read of a project. */
export const plansPath = (project: string) =>
  `/api/v1/projects/${project}/plans?planned_or_rated=true&limit=20`;

/** A read of `path` as a staged case captures it (CapturedRead): Dispatch's 200 with `body` as
 * JSON text. */
export function capturedAnswer(path: string, body: unknown): CapturedRead {
  return { path, status: 200, contentType: "application/json", body: JSON.stringify(body) };
}

/** An issue as Dispatch's issue read answers it: `key`, its number and project, under `parent`,
 * an open issue with no claim, no route and no documents created at `created_at`, each of
 * `fields` in place of its own. */
export function dispatchIssue(
  key: string,
  parent: string | null,
  { created_at, ...fields }: { created_at: string } & Record<string, unknown>
) {
  return {
    key,
    number: Number(key.split("-")[1]),
    project: key.slice(0, key.lastIndexOf("-")),
    title: `Issue ${key}`,
    status: "open",
    priority: 2,
    resolved_priority: 2,
    priority_from: null,
    assignee: null,
    claim: null,
    components: { mode: "none", ids: null, inherited_from: null, reason: "none", unknown: null },
    advances: [],
    advances_revision: 0,
    external_links: [],
    labels: [],
    parent,
    repo: null,
    resolved_repo: "cybermonklabs/legion",
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
    due_date: null,
    last_seq: 12,
    artifacts: [] as readonly object[],
    primary_artifact_id: "",
    open_asks: [],
    children: [],
    progress: { tasks: null, children: null },
    created_at,
    updated_at: created_at,
    closed_at: null,
    ...fields,
  };
}
