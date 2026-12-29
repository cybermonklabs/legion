import type { GhGet } from "../../../../skills/owner-proxy/scripts/kinds/graph-items/coverage.ts";
import { A, B, recordText } from "./graph-kind.ts";

export const C = "questions/c.md";

function closed(path: string): string {
  return recordText(path)
    .replace("status: open", "status: answered")
    .replace(
      "    tier: 1\n",
      '    tier: 1\n  - quote: "Done."\n    source: slack:C1/2\n    tier: 1\n'
    );
}

export const COMMITS: Record<string, { sha: string; at: string; text: string }[]> = {
  [A]: [
    { sha: "a1", at: "2026-12-01T00:00:00Z", text: recordText(A) },
    { sha: "a2", at: "2026-12-09T10:00:00Z", text: closed(A) },
  ],
  [B]: [
    { sha: "b1", at: "2026-12-01T00:00:00Z", text: recordText(B) },
    { sha: "b2", at: "2026-12-09T15:00:00Z", text: closed(B) },
  ],
  [C]: [
    { sha: "c1", at: "2026-12-01T00:00:00Z", text: recordText(C) },
    { sha: "c2", at: "2026-12-08T09:00:00Z", text: closed(C) },
  ],
};

export function recordHistory(calls: string[]): GhGet {
  return async (route) => {
    calls.push(`gh ${route}`);
    const [base, query] = route.split("?") as [string, string];
    const q = new URLSearchParams(query);
    if (base === "repos/acme/graph/commits") {
      const since = Date.parse(q.get("since") as string);
      const until = Date.parse(q.get("until") as string);
      const body = (COMMITS[q.get("path") as string] ?? [])
        .filter((c) => Date.parse(c.at) >= since && Date.parse(c.at) <= until)
        .reverse()
        .map((c) => ({ sha: c.sha, commit: { committer: { date: c.at }, message: "ingest" } }));
      return { status: 200, body };
    }
    const version = Object.values(COMMITS)
      .flat()
      .find((c) => base.endsWith(".md") && q.get("ref") === c.sha);
    if (version === undefined) return { status: 404, body: {} };
    const content = Buffer.from(version.text).toString("base64");
    return { status: 200, body: { content, encoding: "base64" } };
  };
}
