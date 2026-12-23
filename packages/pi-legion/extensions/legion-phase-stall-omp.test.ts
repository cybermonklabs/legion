import { expect, test } from "bun:test";
import type { OmpNatsRun, Request } from "@legion/pi-shared/test/omp-harness";
import { observeAction } from "@legion/test-fixtures/action-observation";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { namesMissing } from "@legion/test-fixtures/names-whole";
import { wakeReportsAfter } from "../test/activity-wakes";
import {
  COLD_PANE_GUARD_MS,
  COMPLETE,
  COMPLETE_ROUTE,
  calls,
  daemonRoutes,
  legionToolDescription,
  NEVER,
  noWakeAfterNewestTurn,
  OWED_ROUTE,
  OWES_NOTHING,
  paneRead,
  readValue,
  type SettledEntries,
  type SettledStall,
  STALL_WORK,
  settledStall,
  stallCounts,
  toolNames,
  usePhaseStallPane,
  userText,
  wakeClearedAfter,
  wakesAfter,
} from "../test/phase-stall-pane";

const { skip, setup, stallPane } = usePhaseStallPane();

const THIS_FILE = "packages/pi-legion/extensions/legion-phase-stall-omp.test.ts";

async function observeTextCallReminder(run: OmpNatsRun): Promise<SettledEntries> {
  const pane = await stallPane(
    run,
    [
      [
        {
          type: "text",
          text: 'court\n<invoke name="legion">\n<parameter name="op">handoff_complete</parameter>\n<parameter name="summary">Stall proof done.</parameter>\n</invoke>',
        },
      ],
      COMPLETE,
      [{ type: "text", text: "Reported." }],
    ],
    { slowRecord: true }
  );
  return { settled: settledStall(pane), phaseEntries: await paneRead(pane.phaseEntries()) };
}

test.skipIf(skip)(
  "a turn that ends on a legion tool call written as text is reminded that it did not run, and the next turn's real legion tool call posts the completion",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, phaseEntries } = await observeAction(
      {
        file: THIS_FILE,
        name: "a turn that ends on a legion tool call written as text is reminded that it did not run, and the next turn's real legion tool call posts the completion",
      },
      () => observeTextCallReminder(run)
    );

    expect(daemonRoutes(settled)).toEqual([
      "/legion/v1/claims/register",
      "/legion/v1/claims/ready",
      "/legion/v1/claims/owed",
      "/legion/v1/claims/turn-outcome",
      "/legion/v1/issues/STALL-2/record",
      "/legion/v1/grants",
      "/legion/v1/handoff/complete",
      "/legion/v1/claims/turn-outcome",
    ]);
    expect(settled.pushedTip).toMatch(/^[0-9a-f]{40}$/);
    expect(
      settled.requests
        .map((request) => request.path)
        .filter(
          (path) =>
            path.startsWith("/api/v1/issues/STALL-2/handoffs") ||
            path.startsWith("/api/v1/handoffs/")
        )
    ).toEqual([]);
    expect(settled.completions).toEqual([
      {
        grantId: "stall-grant-1",
        summary: "Stall proof done.",
        verdict: "",
        commit: settled.pushedTip,
        report: settled.roundReport,
      },
    ]);
    const turns = settled.turns();
    expect(turns).toHaveLength(3);
    expect(toolNames(turns[0] as Request)).toContain("legion");
    const offered = legionToolDescription(turns[0] as Request);
    expect(namesMissing(offered, ["`verdict`", "pass|fail"])).toEqual([]);
    expect(userText(turns[0] as Request)).not.toContain("handoff_complete");
    expect(userText(turns[1] as Request)).toContain("written as text");
    expect(userText(turns[1] as Request)).toContain(
      `Your turn ended with ${STALL_WORK} still owed`
    );
    expect(userText(turns[1] as Request)).toContain("repeats at the end of every turn");
    const entries = readValue(phaseEntries);
    expect(stallCounts(entries)).toEqual([0, 1, 0]);
    expect(entries.at(-1)).toMatchObject({ state: "active", count: 0 });
  },
  COLD_PANE_GUARD_MS
);

async function observeKeepsSettling(run: OmpNatsRun): Promise<SettledEntries> {
  const pane = await stallPane(
    run,
    [
      [{ type: "text", text: "Pushed the change." }],
      [{ type: "text", text: "Still pushing." }],
      [{ type: "text", text: "Nearly there." }],
      COMPLETE,
      [{ type: "text", text: "Reported." }],
    ],
    {
      env: { LEGION_STALL_REMINDER_MS: "500", LEGION_STALL_ARCHITECT_AFTER: "2" },
      settledWhen: {
        what: "the completion and the reply to its tool result, the fifth turn",
        done: (progress) => calls(progress, COMPLETE_ROUTE) >= 1 && progress.turns().length >= 5,
      },
    }
  );
  return { settled: settledStall(pane), phaseEntries: await paneRead(pane.phaseEntries()) };
}

test.skipIf(skip)(
  "a worker the daemon says owes work and that keeps settling is reminded at the end of every turn, past the architect threshold, and of nothing once the daemon answers that the claim owes nothing",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, phaseEntries } = await observeAction(
      {
        file: THIS_FILE,
        name: "a worker the daemon says owes work and that keeps settling is reminded at the end of every turn, past the architect threshold, and of nothing once the daemon answers that the claim owes nothing",
      },
      () => observeKeepsSettling(run)
    );

    const turns = settled.turns();
    expect(turns).toHaveLength(5);
    for (const index of [1, 2, 3]) {
      expect(userText(turns[index] as Request)).toContain(STALL_WORK);
      expect(userText(turns[index] as Request)).toContain("handoff_complete");
      expect(userText(turns[index] as Request)).toContain("repeats at the end of every turn");
    }
    const entries = readValue(phaseEntries);
    expect(stallCounts(entries)).toEqual([0, 1, 2, 3, 0]);
    expect(entries.at(-1)).toMatchObject({ state: "active", count: 0 });
    expect(
      daemonRoutes(settled)
        .filter((route) => route !== "/legion/v1/claims/turn-outcome")
        .at(-1)
    ).toBe("/legion/v1/claims/owed");
    expect(settled.publishes).toHaveLength(1);
    expect(settled.completions).toHaveLength(1);
    expect(wakesAfter(settled, 5)).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

async function observeArchitectNotice(run: OmpNatsRun, reminderMs: number): Promise<SettledStall> {
  let publishes = 0;
  const pane = await stallPane(
    run,
    [
      [{ type: "text", text: "Pushed the change." }],
      [{ type: "text", text: "Still pushing." }],
      [{ type: "text", text: "The architect has not answered my question yet." }],
      [{ type: "tool_use", name: "legion", input: { op: "read_record", issue: "STALL-2" } }],
      [{ type: "text", text: "The record still says implementing." }],
      COMPLETE,
      [{ type: "text", text: "Reported." }],
    ],
    {
      env: { LEGION_STALL_REMINDER_MS: String(reminderMs), LEGION_STALL_ARCHITECT_AFTER: "2" },
      settledWhen: {
        what: "the notice the listener took, the completion, the reply to its tool result, and the report that the reminder its settle armed was cleared",
        done: (progress) =>
          calls(progress, "/v1/messages/publish") >= 2 &&
          calls(progress, COMPLETE_ROUTE) >= 1 &&
          progress.turns().length >= 7 &&
          wakeClearedAfter(progress, 7),
      },
      answer: (url) => {
        if (url.pathname !== "/v1/messages/publish") return undefined;
        publishes += 1;
        return publishes === 1
          ? Response.json({ reason: "unclaimed" }, { status: 404 })
          : undefined;
      },
    }
  );
  return settledStall(pane);
}

test.skipIf(skip)(
  "a run of unanswered reminders tells the issue's architect over Envoy, retried under its own key until the listener takes it, and never again",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const reminderMs = 500;
    const settled = await observeAction(
      {
        file: THIS_FILE,
        name: "a run of unanswered reminders tells the issue's architect over Envoy, retried under its own key until the listener takes it, and never again",
      },
      () => observeArchitectNotice(run, reminderMs)
    );

    const notices = settled.publishes;
    expect(notices).toHaveLength(2);
    expect(notices[1]?.idempotency_key).toBe(String(notices[0]?.idempotency_key));
    expect(notices[1]?.topic).toBe("notifications.role.legion-stall-stall-1-architect");
    expect(String(notices[1]?.message)).toContain("STALL-2");
    expect(String(notices[1]?.message)).toContain(
      `its turns keep ending with ${STALL_WORK} still owed`
    );
    expect(String(notices[1]?.message)).toContain(
      "The architect has not answered my question yet."
    );
    expect(JSON.parse(String(notices[1]?.payload))).toMatchObject({
      issue: "STALL-2",
      role: "implementer",
      work: STALL_WORK,
      reminders: 3,
    });
    expect(settled.turns()).toHaveLength(7);
    expect(settled.completions).toHaveLength(1);
    const wakes = wakesAfter(settled, 7);
    expect(wakes.length).toBeGreaterThan(0);
    for (const wake of wakes) expect(wake).toBeLessThanOrEqual(reminderMs);
    expect(settled.owedAnswers.at(-1)).toEqual(OWES_NOTHING);
    expect(wakeReportsAfter(settled, 7).at(-1)).toBeNull();
  },
  COLD_PANE_GUARD_MS
);

async function observeToolCallResets(run: OmpNatsRun): Promise<SettledEntries> {
  const pane = await stallPane(
    run,
    [
      [{ type: "text", text: "Pushed." }],
      [{ type: "text", text: "Still pushing." }],
      [{ type: "tool_use", name: "bash", input: { command: "echo ran" } }],
      [{ type: "text", text: "Ran the check." }],
      [{ type: "text", text: "Nothing new." }],
      COMPLETE,
      [{ type: "text", text: "Reported." }],
      NEVER,
    ],
    {
      env: { LEGION_STALL_REMINDER_MS: "500", LEGION_STALL_ARCHITECT_AFTER: "3" },
      settledWhen: {
        what: "the completion, the reply to its tool result, and an activity report after that reply that names no reminder wake",
        done: (progress) =>
          calls(progress, COMPLETE_ROUTE) >= 1 &&
          progress.turns().length >= 7 &&
          noWakeAfterNewestTurn(progress),
      },
    }
  );
  return { settled: settledStall(pane), phaseEntries: await paneRead(pane.phaseEntries()) };
}

test.skipIf(skip)(
  "a real tool call between reminders puts the count back to zero, so the architect of a working worker is not told",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, phaseEntries } = await observeAction(
      {
        file: THIS_FILE,
        name: "a real tool call between reminders puts the count back to zero, so the architect of a working worker is not told",
      },
      () => observeToolCallResets(run)
    );

    expect(settled.turns()).toHaveLength(7);
    expect(stallCounts(readValue(phaseEntries))).toEqual([0, 1, 2, 0, 1, 2, 0]);
    expect(settled.publishes).toEqual([]);
    expect(settled.completions).toHaveLength(1);
    expect(settled.owedAnswers.at(-1)).toEqual(OWES_NOTHING);
  },
  COLD_PANE_GUARD_MS
);

async function observeOwesNothing(run: OmpNatsRun): Promise<SettledEntries> {
  const pane = await stallPane(
    run,
    [
      [{ type: "text", text: "I completed this from the shell." }],
      [{ type: "text", text: "Understood." }],
    ],
    {
      settledWhen: {
        what: "the owed check that answered nothing is owed, after the prompt's turn",
        done: (progress) => calls(progress, OWED_ROUTE) >= 1 && progress.turns().length >= 1,
      },
      answer: (url) =>
        url.pathname === "/legion/v1/claims/owed" ? Response.json(OWES_NOTHING) : undefined,
    }
  );
  return { settled: settledStall(pane), phaseEntries: await paneRead(pane.phaseEntries()) };
}

test.skipIf(skip)(
  "a worker the daemon says owes nothing is reminded of nothing: its run settles where it is",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, phaseEntries } = await observeAction(
      {
        file: THIS_FILE,
        name: "a worker the daemon says owes nothing is reminded of nothing: its run settles where it is",
      },
      () => observeOwesNothing(run)
    );

    expect(settled.turns()).toHaveLength(1);
    expect(daemonRoutes(settled)).toContain("/legion/v1/claims/owed");
    expect(settled.publishes).toEqual([]);
    expect(settled.completions).toEqual([]);
    expect(stallCounts(readValue(phaseEntries))).toEqual([0]);
    expect(wakesAfter(settled, 1)).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

interface OwedAsked extends SettledEntries {
  readonly asked: number;
}

async function observeOwedStops(run: OmpNatsRun): Promise<OwedAsked> {
  let asked = 0;
  const pane = await stallPane(
    run,
    [
      [{ type: "text", text: "Pushed the change." }],
      [{ type: "text", text: "Still pushing." }],
      [{ type: "text", text: "A turn that should never start." }],
    ],
    {
      env: { LEGION_STALL_REMINDER_MS: "500" },
      settledWhen: {
        what: "the timer's owed check after the continuation reminder's turn, and the report that it cleared the wake",
        done: (progress) =>
          asked >= 2 && progress.turns().length >= 2 && wakeClearedAfter(progress, 2),
      },
      answer: (url) => {
        if (url.pathname !== "/legion/v1/claims/owed") return undefined;
        asked += 1;
        return Response.json(asked === 1 ? { owes: true, work: STALL_WORK } : OWES_NOTHING);
      },
    }
  );
  return {
    settled: settledStall(pane),
    asked,
    phaseEntries: await paneRead(pane.phaseEntries()),
  };
}

test.skipIf(skip)(
  "a daemon that answers between reminders that the claim owes nothing stops them: the reminder its timer carried is never sent",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, asked, phaseEntries } = await observeAction(
      {
        file: THIS_FILE,
        name: "a daemon that answers between reminders that the claim owes nothing stops them: the reminder its timer carried is never sent",
      },
      () => observeOwedStops(run)
    );

    expect(settled.turns()).toHaveLength(2);
    expect(asked).toBe(2);
    expect(settled.publishes).toEqual([]);
    const entries = readValue(phaseEntries);
    expect(stallCounts(entries)).toEqual([0, 1]);
    expect(entries.at(-1)).toMatchObject({ state: "active", count: 1 });
    const wakes = wakesAfter(settled, 2);
    expect(wakes.length).toBeGreaterThan(0);
    for (const wake of wakes) expect(wake).toBeLessThanOrEqual(500);
    expect(wakeReportsAfter(settled, 2).at(-1)).toBeNull();
  },
  COLD_PANE_GUARD_MS
);

interface CarriedCard {
  readonly settled: SettledStall;
  readonly carried: readonly unknown[];
}

async function observeCarriedCard(run: OmpNatsRun): Promise<CarriedCard> {
  const carried: unknown[] = [];
  let asks = 0;
  const pane = await stallPane(
    run,
    [
      [{ type: "text", text: "Pushed the change." }],
      [{ type: "text", text: "Still pushing." }],
      [{ type: "text", text: "Read the task the daemon records." }],
      [{ type: "text", text: "A turn that should never start." }],
    ],
    {
      env: { LEGION_STALL_REMINDER_MS: "20000" },
      settledWhen: {
        what: "the card's turn naming its delivery to the daemon as carried",
        done: () => carried.length >= 1,
      },
      answer: (url, body) => {
        if (url.pathname === "/legion/v1/claims/owed") {
          return Response.json({ owes: true, work: STALL_WORK });
        }
        if (url.pathname !== "/legion/v1/claims/task") return undefined;
        const fields = typeof body === "object" && body !== null ? body : {};
        if ("carried" in fields) {
          carried.push(fields.carried);
          return Response.json({ task: "" });
        }
        if ("forget" in fields) return Response.json({ task: "" });
        asks += 1;
        return Response.json(
          asks === 1
            ? { task: "Implement task a of STALL-2's plan.", deliveryId: "outbox:card" }
            : { task: "" }
        );
      },
    }
  );
  return { settled: settledStall(pane), carried: [...carried] };
}

test.skipIf(skip)(
  "a task the daemon answers with its delivery id is steered in as a card whose turn names it to the daemon as carried",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, carried } = await observeAction(
      {
        file: THIS_FILE,
        name: "a task the daemon answers with its delivery id is steered in as a card whose turn names it to the daemon as carried",
      },
      () => observeCarriedCard(run)
    );

    expect(carried).toEqual(["outbox:card"]);
    expect(settled.turns().length).toBeGreaterThan(0);
  },
  COLD_PANE_GUARD_MS
);

async function observeDaemonUnreachable(run: OmpNatsRun): Promise<OwedAsked> {
  let asked = 0;
  const pane = await stallPane(
    run,
    [
      [{ type: "text", text: "Pushed the change." }],
      [{ type: "text", text: "Still pushing." }],
      [{ type: "text", text: "A turn that should never start." }],
    ],
    {
      env: { LEGION_STALL_REMINDER_MS: "500" },
      settledWhen: {
        what: "two timers' failed owed reads after the continuation reminder's turn, each reporting the next timer's wake",
        done: (progress) =>
          asked >= 3 && progress.turns().length >= 2 && wakesAfter(progress, 2).length >= 3,
      },
      answer: (url) => {
        if (url.pathname !== OWED_ROUTE) return undefined;
        asked += 1;
        return asked === 1
          ? Response.json({ owes: true, work: STALL_WORK })
          : new Response("upstream connect error", { status: 503 });
      },
    }
  );
  return {
    settled: settledStall(pane),
    asked,
    phaseEntries: await paneRead(pane.phaseEntries()),
  };
}

test.skipIf(skip)(
  "with the daemon unreachable when the reminder's timer is due, nothing more is sent, and the next timer asks again with its wake reported",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, asked, phaseEntries } = await observeAction(
      {
        file: THIS_FILE,
        name: "with the daemon unreachable when the reminder's timer is due, nothing more is sent, and the next timer asks again with its wake reported",
      },
      () => observeDaemonUnreachable(run)
    );

    expect(settled.turns()).toHaveLength(2);
    expect(asked).toBeGreaterThanOrEqual(3);
    expect(settled.publishes).toEqual([]);
    expect(stallCounts(readValue(phaseEntries))).toEqual([0, 1]);
    const wakes = wakesAfter(settled, 2);
    expect(wakes.length).toBeGreaterThanOrEqual(3);
    for (const wake of wakes) expect(wake).toBeLessThanOrEqual(500);
    expect(wakeClearedAfter(settled, 2)).toBe(false);
    expect(wakeReportsAfter(settled, 2).at(-1)).not.toBeNull();
  },
  COLD_PANE_GUARD_MS
);
