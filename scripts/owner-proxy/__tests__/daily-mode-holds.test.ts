import { expect, test } from "bun:test";
import { mkdtempSync, utimesSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { effectiveMode, loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { reconcileModeHolds } from "../../../skills/owner-proxy/scripts/lib/daily-mode-holds.ts";
import "../../../skills/owner-proxy/scripts/lib/daily-schedule.ts";
import { newEntry, type ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const owner = "owner@example.test";
const now = new Date("2026-11-09T03:05:00Z");

async function fixture() {
  const directory = mkdtempSync(join(tmpdir(), "proxy-mode-hold-"));
  const configPath = join(directory, "owner-proxy.yaml");
  writeFileSync(
    configPath,
    `owner: {email: ${owner}, github: example-owner}
ledger: ${join(directory, "ledger.md")}
report_to: dispatch://TEST-7
report_project: TEST
model: example-model
kinds: {approvals: shadow, questions: decide, code_owner_reviews: off, deployments: off}
projects:
  OTHER:
    kinds: {questions: decide}
  QUIET:
    kinds: {questions: off}
credentials: {dispatch: {read: TEST_READ, write: TEST_WRITE}}
`
  );
  const configEdit = new Date("2026-11-03T03:00:00Z");
  utimesSync(configPath, configEdit, configEdit);
  const config = loadConfig(configPath);
  const ledger = openLedger(config.ledger);
  const append = (fields: Record<string, unknown>) =>
    ledger.append(
      newEntry({
        session: "example-proxy",
        actor: "agent:example-proxy",
        at: now.toISOString(),
        ...fields,
      })
    );
  await append({
    type: "round",
    kind: "questions",
    measurement: "historical",
    state: "met",
    at: "2026-10-31T03:00:00Z",
  });
  for (const project of [undefined, "OTHER"]) {
    const report = `dispatch://${project ?? "TEST"}/artifact/shadow-round@v1`;
    const round = await append({
      type: "round",
      kind: "questions",
      measurement: "shadow",
      project,
      report,
      state: "met",
      owner_answers: 25,
      at: "2026-11-01T03:00:00Z",
    });
    await append({
      type: "shadow_report",
      kind: "questions",
      project,
      round_id: round.id,
      report,
      answered_at: "2026-11-02T03:00:00Z",
      at: "2026-11-02T03:00:00Z",
    });
  }
  const start = await append({
    type: "start",
    kind: "proxy",
    at: new Date(now.getTime() - 1_000).toISOString(),
  });
  await append({
    type: "grant_status",
    kind: "proxy",
    start_id: start.id,
    config_at: config.changed_at,
    write_grants: { TEST_WRITE: "fixture-grant" },
    write_grant_expiries: { TEST_WRITE: new Date(Date.now() + 86_400_000).toISOString() },
  });
  const notices: string[] = [];
  let answer:
    | {
        id: string;
        answeredAt: string;
        by: string;
        token?: string;
        selected: string[];
        link: string;
      }
    | undefined;
  const delivery = {
    async openAsk(input: { key: string; question: string; options?: readonly string[] }) {
      expect(input.question).toContain("questions");
      expect(input.options).toContain("Resume decide");
      return { id: "notice-ask", link: "dispatch://TEST-7/ask/notice-ask" };
    },
    async postReport(key: string, body: string) {
      expect(body).toContain("dispatch://TEST-7/ask/notice-ask");
      notices.push(key);
      return { link: "dispatch://TEST-7/comment/hold" };
    },
    async readAsk(id: string) {
      return id === "notice-ask" ? answer : undefined;
    },
  };

  async function confirmed(index: number, project: string, modeScope?: "owner" | "project") {
    return append({
      type: "confirmed",
      state: "confirmed",
      kind: "questions",
      project,
      mode: "decide",
      mode_scope: modeScope,
      judge_session: `judge-${index}`,
      token_id: `token-${index}`,
      revision: null,
      item: `dispatch://${project}-7/ask/question-${index}`,
      at: "2026-11-04T01:00:00Z",
    });
  }
  async function correction(
    act: ProxyEntry,
    at: string,
    nativeId: string,
    actor = `person:${owner}`,
    previousSession = act.judge_session,
    previousToken = act.token_id
  ) {
    return append({
      type: "owner_answer",
      trigger: "correction",
      feedback: "disagree",
      corrects: act.id,
      kind: act.kind,
      project: act.project,
      item: act.item,
      revision: act.revision,
      mode: act.mode,
      actor,
      answered_at: at,
      at,
      source: nativeId.startsWith("comment") ? "daily_review" : "dispatch",
      ...(typeof previousSession === "string" && {
        previous_answer: {
          act: { session: previousSession, token_id: previousToken, session_proven: true },
        },
      }),
      answer_event_id: nativeId,
      answer: "Overturn this answer",
      link: `dispatch://TEST-7/comment/${nativeId}`,
    });
  }

  return {
    config,
    ledger,
    append,
    delivery,
    notices,
    confirmed,
    correction,
    answer(value: typeof answer) {
      answer = value;
    },
  };
}

test("two distinct confirmed acts overturned by the owner cap all decide projects at shadow until the exact ask is answered", async () => {
  const f = await fixture();
  const first = await f.confirmed(1, "TEST");
  const second = await f.confirmed(2, "OTHER");
  const reconcileNow = (at = now) =>
    reconcileModeHolds({
      config: f.config,
      ledger: f.ledger,
      session: "example-proxy",
      now: at,
      delivery: f.delivery,
    });
  const mode = async (project?: string) =>
    effectiveMode(f.config, await f.ledger.readDays(), "questions", project);

  await f.correction(first, "2026-11-05T03:00:00Z", "comment-one");
  await f.correction(first, "2026-11-06T03:00:00Z", "event-duplicate-act");
  await f.correction(second, "2026-11-07T03:00:00Z", "event-wrong-actor", "agent:another-session");
  await f.correction(
    second,
    "2026-11-07T04:00:00Z",
    "event-reopened",
    `person:${owner}`,
    "unrelated-judge"
  );
  await f.correction(
    second,
    "2026-11-07T05:00:00Z",
    "event-wrong-token",
    `person:${owner}`,
    second.judge_session,
    first.token_id
  );
  await reconcileNow();
  expect(await mode()).toBe("decide");
  expect(await mode("OTHER")).toBe("decide");
  expect(f.notices).toHaveLength(0);

  await f.correction(second, "2026-11-08T03:00:00Z", "event-second-act");
  await reconcileNow();
  expect(await mode()).toBe("shadow");
  expect(await mode("TEST")).toBe("shadow");
  expect(await mode("OTHER")).toBe("shadow");
  expect(await mode("QUIET")).toBe("off");
  const hold = (await f.ledger.readDays()).find((row) => row.type === "mode_hold");
  expect(hold?.project).toBeUndefined();
  expect(f.notices).toHaveLength(1);

  const reply = {
    id: "answer-one",
    by: owner,
    answeredAt: "2026-11-10T03:00:00Z",
    selected: ["Resume decide"],
    link: "dispatch://TEST-7/ask/notice-ask",
  };
  const tomorrow = new Date("2026-11-10T03:05:00Z");
  f.answer({ ...reply, token: "delegated-token" });
  await reconcileNow(tomorrow);
  expect(await mode("OTHER")).toBe("shadow");
  f.answer({ ...reply, by: "agent@example.test" });
  await reconcileNow(tomorrow);
  expect(await mode()).toBe("shadow");
  f.answer({ ...reply, selected: ["Keep shadow"] });
  await reconcileNow(tomorrow);
  expect(await mode()).toBe("shadow");
  f.answer(reply);
  await reconcileNow(tomorrow);
  await reconcileNow(tomorrow);
  expect(await mode()).toBe("decide");
  expect(await mode("OTHER")).toBe("decide");
  expect(await mode("QUIET")).toBe("off");
  const history = await f.ledger.readDays();
  expect(history.filter((row) => row.type === "mode_hold")).toHaveLength(1);
  expect(
    history.filter((row) => row.type === "mode_hold_cleared").map((row) => row.hold_id)
  ).toEqual([hold?.id]);
  expect(f.notices).toHaveLength(1);
});

test("a directly answered mode hold can resume after the ask receipt is recovered", async () => {
  const f = await fixture();
  await f.correction(await f.confirmed(1, "TEST"), "2026-11-05T03:00:00Z", "comment-first");
  await f.correction(await f.confirmed(2, "OTHER"), "2026-11-08T03:00:00Z", "event-second");
  const reconcileAt = (at: Date, delivery = f.delivery) =>
    reconcileModeHolds({
      config: f.config,
      ledger: f.ledger,
      session: "example-proxy",
      now: at,
      delivery,
    });
  await expect(
    reconcileAt(now, {
      ...f.delivery,
      async openAsk() {
        throw new Error("The committed ask's receipt is unavailable");
      },
    })
  ).rejects.toThrow("receipt is unavailable");
  const first = await f.ledger.readDays();
  const hold = first.find((row) => row.type === "mode_hold");
  expect(hold?.at).toBe(now.toISOString());
  expect(first.some((row) => row.type === "mode_hold_ask")).toBe(false);

  const tomorrow = new Date("2026-11-10T03:05:00Z");
  const reply = {
    id: "recovered-answer",
    by: owner,
    answeredAt: "2026-11-09T03:06:00Z",
    selected: ["Resume decide"],
    link: "dispatch://TEST-7/ask/notice-ask",
  };
  f.answer({ ...reply, answeredAt: "2026-11-09T03:04:00Z" });
  await reconcileAt(tomorrow);
  expect(effectiveMode(f.config, await f.ledger.readDays(), "questions", "TEST")).toBe("shadow");
  f.answer(reply);
  await reconcileAt(tomorrow);
  const recovered = await f.ledger.readDays();
  expect(effectiveMode(f.config, recovered, "questions", "TEST")).toBe("decide");
  expect(recovered.filter((row) => row.type === "mode_hold_cleared")).toMatchObject([
    { hold_id: hold?.id, ask_id: "notice-ask", answer_id: reply.id },
  ]);
});

test("an overturned shadow verdict and a confirmed act cannot make a mode hold", async () => {
  const f = await fixture();
  const first = await f.confirmed(1, "TEST");
  const shadow = await f.append({
    type: "verdict",
    kind: "questions",
    project: "TEST",
    mode: "shadow",
    verdict: "act",
    revision: null,
    item: "dispatch://TEST-7/ask/shadow",
    at: "2026-11-04T01:00:00Z",
  });
  await f.correction(first, "2026-11-05T03:00:00Z", "comment-one");
  await f.correction(shadow, "2026-11-06T03:00:00Z", "comment-shadow");
  await reconcileModeHolds({
    config: f.config,
    ledger: f.ledger,
    session: "example-proxy",
    now,
    delivery: f.delivery,
  });
  expect((await f.ledger.readDays()).filter((row) => row.type === "mode_hold")).toHaveLength(0);
});

test.each([
  { measuredScope: "project" as const, holdScope: "project", siblingMode: "decide" },
  { measuredScope: "owner" as const, holdScope: "owner", siblingMode: "shadow" },
  { measuredScope: undefined, holdScope: "owner", siblingMode: "shadow" },
])(
  "two later corrections in a project hold $holdScope from recorded scope $measuredScope",
  async ({ measuredScope, holdScope, siblingMode }) => {
    const f = await fixture();
    const listed = await f.confirmed(1, "TEST", "owner");
    const first = await f.confirmed(2, "OTHER", measuredScope);
    const second = await f.confirmed(3, "OTHER", measuredScope);
    await f.append({
      type: "daily_review",
      kind: "proxy",
      state: "sent",
      entry_ids: [listed.id],
      at: "2026-11-04T03:00:00Z",
    });
    await f.correction(first, "2026-11-05T03:00:00Z", "event-unlisted-first");
    await f.correction(second, "2026-11-06T03:00:00Z", "event-unlisted-second");
    await reconcileModeHolds({
      config: f.config,
      ledger: f.ledger,
      session: "example-proxy",
      now,
      delivery: f.delivery,
    });
    const history = await f.ledger.readDays();
    const holds = history.filter((row) => row.type === "mode_hold");
    expect(holds).toMatchObject([{ scope: holdScope, overturn_ids: [first.id, second.id] }]);
    expect(holds[0]?.project).toBe(measuredScope === "project" ? "OTHER" : undefined);
    if (!measuredScope) expect(holds[0]?.reason).toMatch(/qualifying round/);
    expect(effectiveMode(f.config, history, "questions", "OTHER")).toBe("shadow");
    expect(effectiveMode(f.config, history, "questions", "TEST")).toBe(siblingMode);
    expect(effectiveMode(f.config, history, "questions", "QUIET")).toBe("off");
  }
);
