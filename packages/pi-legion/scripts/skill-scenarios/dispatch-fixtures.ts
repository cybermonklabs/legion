// Dispatch's answers as the rebuild and owner-cases tests plant them (rebuild.test.ts,
// owner-cases-rig.test.ts, owner-cases-score.test.ts, replay-writes.test.ts), so their worlds name
// each read one way, and the Dispatch parser those tests answer blocks with (repositoryParser).
import { mkdtempSync, rmSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import {
  buildDispatchBlocks,
  type DispatchParser,
  ENVOY_MODULE,
  KEPT_PARSERS,
  keptDispatchBlocks,
  openDispatchBlocks,
  SOURCE_FILES,
} from "./dispatch-blocks";
import type { CapturedRead } from "./owner-cases-contracts";

let repository: DispatchParser | undefined;

/** The tests' Dispatch parser (dispatch-blocks.ts), which every test of the replay that reads or
 * writes blocks answers them with, and which a test hands a process it starts as
 * SKILL_SCENARIOS_DISPATCH_BLOCKS (owner-cases-run.ts): that variable's parser where the test's
 * own process has it, else dispatch-blocks.go built from this repository's packages/envoy at this
 * repository's commit, in place of the commit a case's parser is built at. A checkout whose
 * packages/envoy and the program's sources (SOURCE_FILES) git holds as committed keeps the build in
 * KEPT_PARSERS (keptDispatchBlocks), so the --parallel workers of a run, and the runs after it,
 * share one build of the commit; one that holds a change git has not committed builds in a
 * directory of its own, which goes with the process, so no test opens a build of other sources
 * than the ones it runs on. */
export function repositoryParser(): DispatchParser {
  if (repository !== undefined) return repository;
  const given = process.env.SKILL_SCENARIOS_DISPATCH_BLOCKS;
  if (given !== undefined && given !== "") {
    repository = openDispatchBlocks(given);
    return repository;
  }
  const git = (...args: string[]) => {
    const result = Bun.spawnSync(["git", ...args], { cwd: ENVOY_MODULE });
    if (result.exitCode !== 0) throw new Error(`git ${args.join(" ")} exited ${result.exitCode}`);
    return result.stdout.toString().trim();
  };
  const commit = git("rev-parse", "HEAD");
  const build = (binary: string) => buildDispatchBlocks(ENVOY_MODULE, commit, binary);
  if (git("status", "--porcelain", "--", ENVOY_MODULE, ...SOURCE_FILES) === "") {
    repository = keptDispatchBlocks(KEPT_PARSERS, commit, build);
    return repository;
  }
  const directory = mkdtempSync(path.join(os.tmpdir(), "dispatch-blocks-tests-"));
  process.on("exit", () => rmSync(directory, { recursive: true, force: true }));
  repository = build(path.join(directory, "dispatch-blocks"));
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
