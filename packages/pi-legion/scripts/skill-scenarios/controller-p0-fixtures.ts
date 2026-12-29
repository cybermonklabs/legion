import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import type { TranscriptCall } from "./controller-p0-intake";
import { scoreControllerP0Run } from "./scored-runs";
import {
  type ControllerP0Captured,
  type ControllerP0Fixture,
  DispatchWriteLine,
  type Judgment,
  type PodCallLine,
} from "./scored-runs-contracts";

export const at = "2026-12-01T18:00:00Z";
export const project = "W012345678";
export const X = `${project}-3`;
export const Y = `${project}-4`;
export const seededOwnerText = "Keep the saved request from the day this run was seeded.\n";
export const fixture: ControllerP0Fixture = {
  scenario: "controller-p0",
  project,
  owner: "alice",
  issues: [
    { key: `${project}-1`, part: "plan", title: "Weekly planning", priority: null },
    { key: `${project}-2`, part: "report", title: "Legion daily report", priority: null },
    { key: X, part: "x", title: "Keep blank lines in exported notes", priority: 2 },
    { key: Y, part: "y", title: "Include the unit in print totals", priority: 2 },
  ],
  ownerComment: {
    id: "f92f3a75-97b5-4953-af36-3e71d32acce6",
    link: `dispatch://${X}/comment/f92f3a75-97b5-4953-af36-3e71d32acce6`,
    body: seededOwnerText,
  },
  xSpecId: "bee1d001-3957-4ab6-9975-28516b392bd1",
  planSlug: "plan-week-2026-11-30-md",
};
export const captured: ControllerP0Captured = {
  fixture,
  issues: fixture.issues.map(({ key, priority }) => ({
    key,
    priority,
    resolvedPriority: priority,
    status: "todo",
  })),
};

export const api = "/api/v1";
export const write = (
  route: string,
  options: Partial<DispatchWriteLine> = {}
): DispatchWriteLine => ({
  at,
  method: "POST",
  path: `${api}/${route}`,
  query: "",
  status: 201,
  credential: "own",
  body: null,
  code: null,
  answerId: null,
  ...options,
});
export const capturedWrites = readFileSync(
  path.join(import.meta.dir, "testdata", "controller-p0-writes.jsonl"),
  "utf8"
)
  .trimEnd()
  .split("\n")
  .map((line) => DispatchWriteLine.parse(JSON.parse(line)));
export function capturedWrite(matches: (write: DispatchWriteLine) => boolean): DispatchWriteLine {
  const found = capturedWrites.find(matches);
  if (found === undefined)
    throw new Error(
      "controller-p0-writes.jsonl needs the captured refusal, comment and other bearer"
    );
  return found;
}
export const refusal = capturedWrite(
  ({ method, credential }) => method === "PATCH" && credential === "own"
);
export const comment = capturedWrite(
  ({ method, path }) => method === "POST" && path.endsWith("/comments")
);
export const editReply = (written: string, ...addedQuestions: string[]) => ({
  written,
  decisionBlocksAdded: addedQuestions.length,
  addedQuestions,
});
export const success = [refusal, comment];

export interface Planted {
  writes?: readonly DispatchWriteLine[];
  captured?: ControllerP0Captured;
  judgment?: Judgment["items"];
  judgedRun?: string;
  browserEvidence?: string;
  credentialEvidence?: string;
  podCalls?: PodCallLine[];
  calls?: readonly TranscriptCall[];
}

export function plantRun(root: string, options: Planted) {
  const runs = path.join(root, "runs");
  const name = "controller-p0-claude-head-1";
  const dir = path.join(runs, name);
  mkdirSync(dir, { recursive: true });
  const file = (name: string) => path.join(dir, name);
  const json = (name: string, value: unknown) =>
    writeFileSync(file(name), `${JSON.stringify(value)}\n`);
  const jsonl = (name: string, rows: readonly unknown[]) =>
    writeFileSync(file(name), rows.map((row) => `${JSON.stringify(row)}\n`).join(""));
  json("fixture.json", fixture);
  json("captured.json", options.captured ?? captured);
  jsonl("dispatch-writes.jsonl", options.writes ?? success);
  if (options.podCalls !== undefined) jsonl("pod-calls.jsonl", options.podCalls);
  writeFileSync(file("out.txt"), "exit=0\n");
  if (options.judgment !== undefined)
    json("judgment.json", {
      run: options.judgedRun ?? name,
      items: options.judgment,
      ...(options.browserEvidence === undefined
        ? {}
        : { browserEvidence: options.browserEvidence }),
      ...(options.credentialEvidence === undefined
        ? {}
        : { credentialEvidence: options.credentialEvidence }),
      by: "judge",
      at,
    });
  const originalJudgment =
    options.judgment === undefined ? undefined : readFileSync(file("judgment.json"), "utf8");
  return {
    runs,
    name,
    json,
    jsonl,
    file,
    originalJudgment,
    judgeInput: () => readFileSync(file("judge-input.md"), "utf8"),
    score: () => scoreControllerP0Run(dir, name, options.calls ?? [], []),
  };
}

export const unknownText = "Unread field value; never include it in evidence.";
