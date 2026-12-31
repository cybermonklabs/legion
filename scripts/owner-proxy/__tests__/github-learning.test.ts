import { expect, test } from "bun:test";
import {
  type DispatchItem,
  dispatchFacts,
} from "../../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import { requireDispatchReadAnswer } from "../../../skills/owner-proxy/scripts/lib/judge-read-failures.ts";

const askId = "139736cc-b6cf-47b5-91b1-45792f5318fa";
const cut = "2026-01-02T11:00:00.000386Z";

async function judgeIssue(issue: string, details?: { repo: string | null; resolved_repo: string }) {
  const root = `/api/v1/issues/${issue}`;
  const item: DispatchItem = {
    id: askId,
    item: `dispatch://${issue}/ask/${askId}`,
    issue,
    project: "SMOKE",
    kind: "questions",
    arrived: "2026-01-02T11:00:00.000387Z",
    revision: null,
    documents: [],
  };
  return dispatchFacts(item, "owner@example.test", {
    ask: { id: askId, issue_key: issue, kind: "question" },
    async read(path, asOf) {
      if (asOf !== cut) throw new Error(`Unexpected evidence cut: ${asOf}`);
      if (!details && path === root)
        return requireDispatchReadAnswer(path, { status: 404, body: null });
      if (details && path === root) {
        return {
          key: issue,
          title: "Review the rollout",
          status: "todo",
          parent: null,
          labels: [],
          primary_artifact_id: "11111111-1111-4111-8111-111111111111",
          ...details,
        };
      }
      if (details && path === `${root}/comments`) return [];
      throw new Error(`Unexpected Dispatch GET: ${path}`);
    },
  });
}

test("a Dispatch issue's resolved repository takes precedence over its project default", async () => {
  const [resolved, fallback, refused] = await Promise.all([
    judgeIssue("SMOKE-297", { repo: "example/override", resolved_repo: "example/override" }),
    judgeIssue("SMOKE-298", { repo: null, resolved_repo: "example/default" }),
    judgeIssue("SMOKE-299"),
  ]);
  expect(resolved.cannotRead).toBeUndefined();
  expect(resolved.evidence).toHaveLength(1);
  expect(resolved.evidence[0]?.link).toBe("dispatch://SMOKE-297");
  expect(JSON.parse(resolved.evidence[0]?.text ?? "{}").resolved_repo).toBe("example/override");
  expect(fallback.cannotRead).toBeUndefined();
  expect(fallback.evidence).toHaveLength(1);
  expect(fallback.evidence[0]?.link).toBe("dispatch://SMOKE-298");
  expect(JSON.parse(fallback.evidence[0]?.text ?? "{}").resolved_repo).toBe("example/default");
  expect(refused.cannotRead).toBe("Dispatch answered 404 for /api/v1/issues/SMOKE-299");
  expect(refused.evidence).toEqual([]);
});
