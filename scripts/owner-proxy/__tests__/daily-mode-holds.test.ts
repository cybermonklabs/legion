import { expect, test } from "bun:test";
import { mkdtempSync, utimesSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  effectiveMode,
  loadConfig,
  type ProxyConfig,
} from "../../../skills/owner-proxy/scripts/lib/config.ts";
import {
  type ModeHoldAnswer,
  type ModeHoldInput,
  reconcileModeHolds,
} from "../../../skills/owner-proxy/scripts/lib/daily-mode-holds.ts";
import "../../../skills/owner-proxy/scripts/lib/daily-schedule.ts";
import { DispatchCreateRefused } from "../../../skills/owner-proxy/scripts/lib/dispatch-create-outcome.ts";
import { newEntry, type ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const owner = "owner@example.test";
const now = new Date("2026-11-09T03:05:00Z");
const tomorrow = new Date("2026-11-10T03:05:00Z");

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
    async qualifyHold(scope: "owner" | "project", project: string, index: number) {
      await correction(
        await confirmed(index, project, scope),
        "2026-11-05T03:00:00Z",
        `comment-${index}`
      );
      await correction(
        await confirmed(index + 1, project, scope),
        "2026-11-06T03:00:00Z",
        `comment-${index + 1}`
      );
    },
    answer(value: typeof answer) {
      answer = value;
    },
  };
}

function holdWake(
  config: ProxyConfig,
  delivery: ModeHoldInput["delivery"],
  beforeReport?: () => void
) {
  const failures: Parameters<NonNullable<ModeHoldInput["reportFailure"]>>[0][] = [];
  return {
    failures,
    wake: (at = now, currentConfig = config) => {
      const ledger = openLedger(config.ledger);
      return reconcileModeHolds({
        config: currentConfig,
        ledger,
        session: "example-proxy",
        now: at,
        delivery,
        async reportFailure(failure) {
          beforeReport?.();
          failures.push(failure);
          await ledger.append(
            newEntry({
              type: "report",
              kind: "proxy",
              at: at.toISOString(),
              session: "example-proxy",
              actor: "agent:example-proxy",
              state: failure.state ?? "reported",
              failure_key: failure.key,
              failure_type: failure.type,
              write_operation: failure.operation,
              delivery_pending: ["owner"],
            })
          );
        },
      });
    },
  };
}

test("a refused owner hold ask keeps both holds and the project notice", async () => {
  const f = await fixture();
  await f.qualifyHold("owner", "TEST", 1);
  await f.qualifyHold("project", "OTHER", 3);
  let ownerAttempts = 0;
  const { wake, failures } = holdWake(f.config, {
    ...f.delivery,
    async openAsk(input) {
      if (input.question.includes("across your projects")) {
        ownerAttempts++;
        throw new DispatchCreateRefused("FORBIDDEN");
      }
      return f.delivery.openAsk(input);
    },
  });

  await wake();
  await wake(tomorrow);

  const history = await f.ledger.readDays();
  expect(history.filter((row) => row.type === "mode_hold")).toMatchObject([
    { scope: "owner" },
    { scope: "project", project: "OTHER" },
  ]);
  expect(effectiveMode(f.config, history, "questions", "TEST")).toBe("shadow");
  expect(effectiveMode(f.config, history, "questions", "OTHER")).toBe("shadow");
  expect(f.notices).toHaveLength(1);
  expect(ownerAttempts).toBe(1);
  expect(failures).toMatchObject([
    { operation: "mode_hold_ask", message: expect.stringContaining("FORBIDDEN") },
  ]);
});

test("a refused hold report leaves the saved ask available to clear that hold", async () => {
  const f = await fixture();
  await f.qualifyHold("owner", "TEST", 1);
  await f.qualifyHold("project", "OTHER", 3);
  const ownerAsk = { id: "owner-hold", link: "dispatch://TEST-7/ask/owner-hold" };
  let ownerReports = 0;
  let ownerAnswer: ModeHoldAnswer | undefined;
  const { wake, failures } = holdWake(f.config, {
    ...f.delivery,
    openAsk: (input) =>
      input.question.includes("across your projects")
        ? Promise.resolve(ownerAsk)
        : f.delivery.openAsk(input),
    async postReport(key, body) {
      if (body.includes(ownerAsk.link)) {
        ownerReports++;
        throw new DispatchCreateRefused("FORBIDDEN");
      }
      return f.delivery.postReport(key, body);
    },
    async readAsk(id) {
      return id === ownerAsk.id ? ownerAnswer : undefined;
    },
  });

  await wake();
  ownerAnswer = {
    id: "owner-resume",
    by: owner,
    answeredAt: tomorrow.toISOString(),
    selected: ["Resume decide"],
    link: ownerAsk.link,
  };
  await wake(tomorrow);
  await wake(tomorrow);

  const history = await f.ledger.readDays();
  const hold = history.find((row) => row.type === "mode_hold" && row.scope === "owner");
  expect(history.filter((row) => row.type === "mode_hold_cleared")).toMatchObject([
    { hold_id: hold?.id, ask_id: ownerAsk.id, answer_id: ownerAnswer.id },
  ]);
  expect(effectiveMode(f.config, history, "questions", "TEST")).toBe("decide");
  expect(effectiveMode(f.config, history, "questions", "OTHER")).toBe("shadow");
  expect(ownerReports).toBe(1);
  expect(f.notices).toHaveLength(1);
  expect(failures).toMatchObject([{ operation: "mode_hold_notice" }]);
});

test("a refused hold keeps its diagnostic pending while failure intake is unavailable", async () => {
  const f = await fixture();
  await f.qualifyHold("owner", "TEST", 1);
  await f.qualifyHold("project", "OTHER", 3);
  let ownerAttempts = 0;
  let intakeAvailable = false;
  const { wake, failures } = holdWake(
    f.config,
    {
      ...f.delivery,
      async openAsk(input) {
        if (input.question.includes("across your projects")) {
          ownerAttempts++;
          throw new DispatchCreateRefused("FORBIDDEN");
        }
        return f.delivery.openAsk(input);
      },
    },
    () => {
      if (!intakeAvailable) throw new Error("Failure intake is temporarily unavailable");
    }
  );

  await wake();
  expect(f.notices).toHaveLength(1);
  expect(failures).toHaveLength(0);
  intakeAvailable = true;
  await wake(tomorrow);
  await wake(tomorrow);
  expect(ownerAttempts).toBe(1);
  expect(failures).toMatchObject([{ operation: "mode_hold_ask" }]);
});

test("a transient hold ask error lets the project notice through and the owner ask recover", async () => {
  const f = await fixture();
  await f.qualifyHold("owner", "TEST", 1);
  await f.qualifyHold("project", "OTHER", 3);
  let ownerReachable = false;
  const { wake } = holdWake(f.config, {
    ...f.delivery,
    async openAsk(input) {
      if (!ownerReachable && input.question.includes("across your projects"))
        throw new Error("Dispatch is temporarily unavailable");
      return f.delivery.openAsk(input);
    },
  });

  await wake();
  expect(f.notices).toHaveLength(1);
  ownerReachable = true;
  await wake(tomorrow);
  await wake(tomorrow);
  expect(f.notices).toHaveLength(2);
  expect(f.notices[0]).not.toBe(f.notices[1]);
});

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

test.each([{ state: "committed_unattributed" }, { state: "unknown" }] as const)(
  "a directly answered mode hold can resume after the ask receipt is recovered ($state)",
  async ({ state }) => {
    const f = await fixture();
    await f.qualifyHold("owner", "TEST", 1);
    let receiptAvailable = false;
    const { wake, failures } = holdWake(f.config, {
      ...f.delivery,
      async openAsk(input) {
        if (receiptAvailable) return f.delivery.openAsk(input);
        const onMissingReceipt =
          state === "unknown" ? input.onUnknown : input.onCommittedUnattributed;
        if (!onMissingReceipt) throw new Error("The hold ask receipt is unavailable");
        await onMissingReceipt("fixture-request");
      },
    });

    await wake();
    await wake(tomorrow);
    const first = await f.ledger.readDays();
    const hold = first.find((row) => row.type === "mode_hold");
    expect(hold?.at).toBe(now.toISOString());
    expect(effectiveMode(f.config, first, "questions", "TEST")).toBe("shadow");
    expect(f.notices).toHaveLength(0);
    expect(first.filter((row) => row.type === "report")).toMatchObject([
      { state, write_operation: "mode_hold_ask", delivery_pending: ["owner"] },
    ]);

    const reply = {
      id: "recovered-answer",
      by: owner,
      answeredAt: "2026-11-09T03:06:00Z",
      selected: ["Resume decide"],
      link: "dispatch://TEST-7/ask/notice-ask",
    };
    receiptAvailable = true;
    await wake(tomorrow, { ...f.config, report_to: "dispatch://TEST-8" });
    expect(f.notices).toHaveLength(0);
    f.answer({ ...reply, answeredAt: "2026-11-09T03:04:00Z" });
    await wake(tomorrow);
    expect(effectiveMode(f.config, await f.ledger.readDays(), "questions", "TEST")).toBe("shadow");
    f.answer(reply);
    await wake(tomorrow);
    const recovered = await f.ledger.readDays();
    expect(effectiveMode(f.config, recovered, "questions", "TEST")).toBe("decide");
    expect(recovered.filter((row) => row.type === "mode_hold_cleared")).toMatchObject([
      { hold_id: hold?.id, ask_id: "notice-ask", answer_id: reply.id },
    ]);
    expect(failures).toHaveLength(1);
  }
);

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
