import { expect, test } from "bun:test";
import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { dailyFeedbackCounts } from "../../../skills/owner-proxy/scripts/lib/daily-inbox-feedback.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";

const answeredAt = "2026-11-05T10:15:00Z";
const agreedAt = "2026-11-05T11:15:00Z";
const from = new Date("2026-11-05T03:00:00Z");
const to = new Date("2026-11-06T03:00:00Z");
const live = "01930000-0000-7000-8000-000000000021";
const offProject = "01930000-0000-7000-8000-000000000022";
const offKind = "01930000-0000-7000-8000-000000000023";
const directory = mkdtempSync(join(tmpdir(), "inbox-feedback-test-"));
const configPath = join(directory, "proxy.yaml");
writeFileSync(
  configPath,
  `owner: {email: owner@example.test, github: example-owner}
ledger: ${join(directory, "ledger.md")}
model: example-model
kinds: {questions: shadow, approvals: off, code_owner_reviews: off, deployments: off}
projects:
  QUIET:
    kinds: {questions: off}
credentials: {dispatch: TEST_READ}
`
);
const config = loadConfig(configPath);

function act(id: string, project: string, kind: string, session: string) {
  return newEntry({
    type: "confirmed",
    kind,
    project,
    mode: "decide",
    revision: null,
    item: `dispatch://${project}-1/ask/${id}`,
    at: answeredAt,
    actor: `agent:${session}`,
    session,
    judge_session: session,
  });
}

const records = [
  act(live, "LIVE", "questions", "judge-live"),
  act(offProject, "QUIET", "questions", "judge-quiet"),
  act(offKind, "LIVE", "approvals", "judge-off-kind"),
];

test("daily counts read the recorded live ask without opening the off kind or project", async () => {
  const paths: string[] = [];
  const result = await dailyFeedbackCounts(config, records, from, to, async (_config, path) => {
    const url = new URL(path, "https://dispatch.example.test");
    paths.push(url.pathname);
    if (url.pathname === `/api/v2/asks/${live}/my-answers`) {
      return {
        offset: 0,
        total: 1,
        limit: 200,
        items: [
          {
            kind: "answer",
            event_id: 743,
            ask_id: live,
            ask_kind: "decision",
            ref: `/issues/LIVE-1/asks/${live}`,
            at: answeredAt,
            owner: { issue: { key: "LIVE-1" } },
            answer: {
              user: config.owner.email,
              selected: [],
              text: "The recorded answer",
              at: answeredAt,
              act: { session: "judge-live", session_proven: true },
            },
          },
        ],
      };
    }
    if (url.pathname === "/api/v1/me/agreements" && url.searchParams.get("ask") === live) {
      return {
        offset: 0,
        total: 1,
        limit: 200,
        rows: [{ ask_id: live, answer_event_id: 743, agreed_at: agreedAt }],
      };
    }
    throw new Error(`Read outside the one live ask: ${path}`);
  });
  expect(paths.sort()).toEqual(["/api/v1/me/agreements", `/api/v2/asks/${live}/my-answers`]);
  expect(result).toEqual({ agreements: 1, disagreements: 0 });
});

test("a deployed server without exact-ask history does not trigger a broader request", async () => {
  const paths: string[] = [];
  await expect(
    dailyFeedbackCounts(config, records, from, to, async (_config, path) => {
      paths.push(path);
      if (path.startsWith(`/api/v2/asks/${live}/my-answers?`))
        throw new Error("404 exact-ask history unavailable");
      const url = new URL(path, "https://dispatch.example.test");
      if (url.pathname === "/api/v1/me/agreements" && url.searchParams.get("ask") === live) {
        return { offset: 0, total: 0, limit: 200, rows: [] };
      }
      throw new Error(`Unexpected fallback: ${path}`);
    })
  ).rejects.toThrow("404 exact-ask history unavailable");
  expect(paths.length).toBeGreaterThan(0);
  expect(
    paths.some(
      (path) =>
        path.includes(offProject) || path.includes(offKind) || path.startsWith("/api/v1/me/answers")
    )
  ).toBe(false);
});
