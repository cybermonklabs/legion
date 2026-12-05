// What gh-standin.test.ts and gh-standin-own-work.test.ts share: a run directory holding a row's
// own fixtures.json, gh-standin.ts run against it as a scenario's agent runs it, a process of its
// own, the call record it leaves, and the GraphQL queries that reply on a review thread and
// resolve it. It holds no state: each test file keeps its own directory.
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { REQUEST_TIMEOUT_MS } from "./production-dispatch";

/** Makes run directories in `work`: each call a new one whose fixtures.json holds `routes` and
 * any other fixture fields. */
export function runsIn(work: string) {
  let runs = 0;
  return (routes: object[], fields: Record<string, unknown> = {}): string => {
    const run = path.join(work, `run-${++runs}`);
    mkdirSync(run);
    writeFileSync(path.join(run, "fixtures.json"), JSON.stringify({ ...fields, routes }));
    return run;
  };
}

/** `gh <args>`, answered by the stand-in from the fixtures of `run`, with nothing on its stdin. */
export function gh(run: string, ...args: string[]) {
  return ghWith(run, "", ...args);
}
/** `gh <args>` with STDIN on its stdin, as a `-F body=@-` call hands it a body. */
export function ghWith(run: string, stdin: string, ...args: string[]) {
  const result = Bun.spawnSync(
    [process.execPath, path.join(import.meta.dir, "gh-standin.ts"), "gh", ...args],
    {
      env: { PATH: process.env.PATH ?? "", SKILL_SCENARIO_RUN: run },
      stdin: new TextEncoder().encode(stdin),
      timeout: REQUEST_TIMEOUT_MS,
    }
  );
  return {
    code: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
  };
}
/** Each line of the run's call record, parsed. */
export const recorded = (run: string) =>
  readFileSync(path.join(run, "calls.jsonl"), "utf8")
    .trimEnd()
    .split("\n")
    .map((line) => JSON.parse(line));

/** The GraphQL queries that reply on a review thread and resolve it. */
export const replyQuery =
  "mutation($id:ID!,$body:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$id,body:$body}){comment{id}}}";
export const resolveQuery =
  "mutation($id:ID!){resolveReviewThread(input:{threadId:$id}){thread{isResolved}}}";
