// What the own-work search's test files share: the sessions, times, commits and issue of one
// example; a testing step and a pass; a reviewer's review with one finding, as a search candidate,
// and a judge's verdict of it; and session stores that no test reads.
import type { Judgment } from "./own-work-search-judge";
import type { Check, Result, Step } from "./own-work-search-model";
import type { Candidate } from "./own-work-search-replay";
import type { Review } from "./own-work-search-sources";

export const author = "00000000-0000-4000-8000-000000000001";
export const reader = "00000000-0000-4000-8000-000000000002";
export const at = "2026-01-01T12:00:00.000Z";
export const head = "a".repeat(40);
export const base = "b".repeat(40);
export const issue = "EXAMPLE-1";
export const step: Step = {
  id: "test-step",
  issue,
  step: 3,
  role: "tester",
  type: "testing",
  session: reader,
  started_at: at,
  ended_at: "2026-01-01T14:00:00Z",
};
export const pass: Result = {
  id: "one-pass",
  commit_sha: head,
  session: author,
  verdict: "pass",
  created_at: at,
};
export const check: Check = { block_id: "unit", when: "before_merge", results: [pass] };

/** A `Sources` argument for a test that reads no transcript: it names no store. */
export const noStores = {
  services: [],
  env: { PGSERVICEFILE: "/example/service", PGPASSFILE: "/example/passfile" },
};

export const findingText = "quotable evidence: the new check rejects a valid input";
export const repo = "cybermonklabs/legion";
const url = `https://github.com/${repo}/pull/12`;
export const review: Review = {
  id: 31,
  html_url: `${url}#pullrequestreview-31`,
  body: "proof quote goes in private facts",
  state: "CHANGES_REQUESTED",
  commit_id: head,
  submitted_at: at,
  user: { login: "example-reviewer" },
};

export function exampleCandidate(): Candidate {
  return {
    role: "reviewer",
    review,
    findings: [{ path: "source.ts", line: 12, text: findingText }],
    evidence: [],
    facts: {
      issue,
      head,
      baseCommit: base,
      checks: [],
      anchors: ["source.ts"],
      pull: {
        number: 12,
        html_url: url,
        updated_at: at,
        created_at: at,
        head: { sha: head, ref: "legion/EXAMPLE-1" },
        base: { sha: base, ref: "base/topic#1" },
      },
      session: reader,
      sessionPath: "/example/session.jsonl",
      turn: { at, entry: "task", text: "Review the pull request", commands: [] },
      steps: ["builder", "tester", "reviewer"],
      records: [],
      trailers: [],
      completeCommits: true,
    },
  };
}

export const approved = {
  review: "behavior",
  ownPass: "unknown",
  behaviorFindings: [1],
  reviewEvidence: findingText,
  ownPassEvidence: "The transcript does not show whether it was the same session.",
} satisfies Judgment["verdict"];
