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

function act(
  id: string,
  project: string,
  kind: string,
  judge: string,
  eventId: number,
  tokenId = `token-${judge}`
) {
  return newEntry({
    type: "confirmed",
    kind,
    project,
    mode: "decide",
    revision: null,
    item: `dispatch://${project}-1/ask/${id}`,
    at: answeredAt,
    actor: "agent:recovery-worker",
    session: "recovery-worker",
    judge_session: judge,
    token_id: tokenId,
    source_event_id: eventId,
    source_id: String(eventId),
    source_id_kind: "event",
  });
}

const records = [
  act(live, "LIVE", "questions", "judge-live", 743),
  act(live, "LIVE", "questions", "judge-second", 746, "other-token"),
  act(offProject, "QUIET", "questions", "judge-quiet", 800),
  act(offKind, "LIVE", "approvals", "judge-off-kind", 801),
];

test("daily counts read the recorded live ask without opening the off kind or project", async () => {
  const paths: string[] = [];
  const answers = [
    {
      event: 743,
      time: answeredAt,
      act: { session: "judge-live", token_id: "token-judge-live", session_proven: true },
    },
    {
      event: 744,
      time: "2026-11-05T10:16:00Z",
      act: { session: "judge-live", token_id: "other-token", session_proven: true },
    },
    {
      event: 745,
      time: "2026-11-05T10:17:00Z",
      act: { session: "judge-live", session_proven: true },
    },
    {
      event: 747,
      time: "2026-11-05T10:18:00Z",
      act: { session: "judge-live", token_id: "token-judge-live", session_proven: true },
    },
  ].map(({ event, time, act }) => ({
    kind: "answer",
    event_id: event,
    ask_id: live,
    ask_kind: "decision",
    ref: `/issues/LIVE-1/asks/${live}`,
    at: time,
    owner: { issue: { key: "LIVE-1" } },
    answer: { user: config.owner.email, selected: [], text: "The recorded answer", at: time, act },
  }));
  const result = await dailyFeedbackCounts(config, records, from, to, async (_config, path) => {
    const url = new URL(path, "https://dispatch.example.test");
    paths.push(url.pathname);
    if (url.pathname === `/api/v2/asks/${live}/my-answers`) {
      return { offset: 0, total: answers.length, limit: 200, items: answers };
    }
    if (url.pathname === "/api/v1/me/agreements" && url.searchParams.get("ask") === live) {
      return {
        offset: 0,
        total: 4,
        limit: 200,
        rows: [743, 744, 745, 747].map((event) => ({
          ask_id: live,
          answer_event_id: event,
          agreed_at: agreedAt,
        })),
      };
    }
    if (url.pathname === "/api/v1/issues/LIVE-1/events") {
      expect(url.searchParams.get("ids")).toBe("744,745,747");
      return answers.slice(1).map(({ event_id, answer }) => ({
        id: event_id,
        type: "ask.answered",
        actor: { id: answer.user, kind: "user", proven: true, act: answer.act },
        payload: { id: live, answer },
      }));
    }
    throw new Error(`Read outside the one live ask: ${path}`);
  });
  expect(paths.sort()).toEqual([
    "/api/v1/issues/LIVE-1/events",
    "/api/v1/me/agreements",
    `/api/v2/asks/${live}/my-answers`,
  ]);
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

test("no eligible confirmed Dispatch acts give zero feedback with no source reads", async () => {
  const counts = await dailyFeedbackCounts(
    config,
    records.slice(2),
    from,
    to,
    async (_config, path) => {
      throw new Error(`Read feedback for a disabled scope: ${path}`);
    }
  );
  expect(counts).toEqual({ agreements: 0, disagreements: 0 });
});
