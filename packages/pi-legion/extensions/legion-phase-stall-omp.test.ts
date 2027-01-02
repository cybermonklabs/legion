import { expect, test } from "bun:test";
import { LAUNCHER_SOCKET_VARIABLE } from "@legion/contracts/launcher";
import type { LegionOwed } from "@legion/contracts/legion-api";
import type { LegionPaneProgress, Request } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { wakeReportsAfter } from "../test/activity-wakes";
import {
  COLD_PANE_GUARD_MS,
  COMPLETE,
  COMPLETE_ROUTE,
  calls,
  daemonRoutes,
  expectNothingOwedAfterLastTurn,
  expectOwedAnswers,
  legionToolDescription,
  NEVER,
  noWakeAfterNewestTurn,
  OWED_ROUTE,
  OWES_NOTHING,
  PANE_ROW_GUARD_MS,
  STALL_WORK,
  stallCounts,
  TASK_ROUTE,
  toolNames,
  usePhaseStallPane,
  userText,
  wakeClearedAfter,
  wakesAfter,
} from "../test/phase-stall-pane";

const { skip, setup, stallPane } = usePhaseStallPane();

test.skipIf(skip)(
  "a turn that ends on a legion tool call written as text is reminded that it did not run, and the next turn's real legion tool call posts the completion",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const pane = await stallPane(
      setup(),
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

    expect(daemonRoutes(pane)).toEqual([
      "/legion/v1/claims/register",
      "/legion/v1/claims/ready",
      "/legion/v1/claims/owed",
      "/legion/v1/claims/turn-outcome",
      "/legion/v1/issues/STALL-2/record",
      "/legion/v1/grants",
      "/legion/v1/handoff/complete",
      "/legion/v1/claims/turn-outcome",
    ]);
    expect(pane.pushedTip).toMatch(/^[0-9a-f]{40}$/);
    expect(
      pane.requests
        .map((request) => request.path)
        .filter((path) => /^\/api\/v[12]\/(issues\/STALL-2\/handoffs|handoffs\/)/.test(path))
    ).toEqual([]);
    expect(pane.completions()).toEqual([
      {
        grantId: "stall-grant-1",
        summary: "Stall proof done.",
        verdict: "",
        commit: pane.pushedTip,
        report: pane.roundReport,
      },
    ]);
    const turns = pane.turns();
    expect(turns).toHaveLength(3);
    expect(toolNames(turns[0] as Request)).toContain("legion");
    const offered = legionToolDescription(turns[0] as Request);
    expect(offered).toContain("give `verdict` as `pass` or `fail`");
    expect(userText(turns[0] as Request)).not.toContain("handoff_complete");
    expect(userText(turns[1] as Request)).toContain("written as text");
    expect(userText(turns[1] as Request)).toContain(
      `Your turn ended with ${STALL_WORK} still owed`
    );
    expect(userText(turns[1] as Request)).toContain("repeats at the end of every turn");
    const entries = await pane.phaseEntries();
    expect(stallCounts(entries)).toEqual([0, 1, 0]);
    expect(entries.at(-1)).toMatchObject({ state: "active", count: 0 });
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a worker the daemon says owes work and that keeps settling is reminded at the end of every turn, past the architect threshold, and of nothing once the daemon answers that the claim owes nothing",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const pane = await stallPane(
      setup(),
      [
        [{ type: "text", text: "Pushed the change." }],
        [{ type: "text", text: "Still pushing." }],
        [{ type: "text", text: "Nearly there." }],
        COMPLETE,
        [{ type: "text", text: "Reported." }],
      ],
      {
        env: { LEGION_STALL_REMINDER_MS: "500", LEGION_STALL_ARCHITECT_AFTER: "2" },
        repliesAfterNotice: [2],
        settledWhen: {
          what: "the completion and the reply to its tool result, the fifth turn",
          done: (progress) => calls(progress, COMPLETE_ROUTE) >= 1 && progress.turns().length >= 5,
        },
      }
    );

    const turns = pane.turns();
    expect(turns).toHaveLength(5);
    for (const index of [1, 2, 3]) {
      expect(userText(turns[index] as Request)).toContain(STALL_WORK);
      expect(userText(turns[index] as Request)).toContain("handoff_complete");
      expect(userText(turns[index] as Request)).toContain("repeats at the end of every turn");
    }
    const entries = await pane.phaseEntries();
    expect(stallCounts(entries)).toEqual([0, 1, 2, 3, 0]);
    expect(entries.at(-1)).toMatchObject({ state: "active", count: 0 });
    expectNothingOwedAfterLastTurn(pane);
    expect(pane.publishes()).toHaveLength(1);
    expect(pane.completions()).toHaveLength(1);
    expect(wakesAfter(pane, 5)).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a run of unanswered reminders tells the issue's architect over Envoy, retried under its own key until the listener takes it, and never again",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    let publishes = 0;
    const reminderMs = 500;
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
        repliesAfterNotice: [2, 3],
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

    const notices = pane.publishes();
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
    expect(pane.turns()).toHaveLength(7);
    expect(pane.completions()).toHaveLength(1);
    const wakes = wakesAfter(pane, 7);
    expect(wakes.length).toBeGreaterThan(0);
    for (const wake of wakes) expect(wake).toBeLessThanOrEqual(reminderMs);
    expect(pane.owedAnswers().at(-1)).toEqual(OWES_NOTHING);
    expect(wakeReportsAfter(pane, 7).at(-1)).toBeNull();
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a real tool call between reminders puts the count back to zero, so the architect of a working worker is not told",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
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

    expect(pane.turns()).toHaveLength(7);
    expect(stallCounts(await pane.phaseEntries())).toEqual([0, 1, 2, 0, 1, 2, 0]);
    expect(pane.publishes()).toEqual([]);
    expect(pane.completions()).toHaveLength(1);
    expect(pane.owedAnswers().at(-1)).toEqual(OWES_NOTHING);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a worker the daemon says owes nothing is reminded of nothing: its run settles where it is",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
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

    expect(pane.turns()).toHaveLength(1);
    expect(daemonRoutes(pane)).toContain("/legion/v1/claims/owed");
    expect(pane.publishes()).toEqual([]);
    expect(pane.completions()).toEqual([]);
    expect(stallCounts(await pane.phaseEntries())).toEqual([0]);
    expect(wakesAfter(pane, 1)).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a daemon that answers between reminders that the claim owes nothing stops them: the reminder its timer carried is never sent",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const owed = { owes: true, work: STALL_WORK };
    const answers: LegionOwed[] = [];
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
            answers.length >= 2 && progress.turns().length >= 2 && wakeClearedAfter(progress, 2),
        },
        answer: (url) => {
          if (url.pathname !== "/legion/v1/claims/owed") return undefined;
          const answer = answers.length === 0 ? owed : OWES_NOTHING;
          answers.push(answer);
          return Response.json(answer);
        },
      }
    );

    expect(pane.turns()).toHaveLength(2);
    expectOwedAnswers(pane, answers, {
      1: { turnEnd: owed, timerReads: "none" },
      2: { turnEnd: "reported, no read", firstTimerRead: OWES_NOTHING },
    });
    expect(pane.publishes()).toEqual([]);
    const entries = await pane.phaseEntries();
    expect(stallCounts(entries)).toEqual([0, 1]);
    expect(entries.at(-1)).toMatchObject({ state: "active", count: 1 });
    const wakes = wakesAfter(pane, 2);
    expect(wakes.length).toBeGreaterThan(0);
    for (const wake of wakes) expect(wake).toBeLessThanOrEqual(500);
    expect(wakeReportsAfter(pane, 2).at(-1)).toBeNull();
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a task the daemon answers with its delivery id is steered in as a card whose turn names it to the daemon as carried",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const task = "Implement task a of STALL-2's plan.";
    const carried: unknown[] = [];
    let asks = 0;
    const turnsSinceTask = (progress: LegionPaneProgress): Request[] => {
      const given = progress.requests.findIndex((request) => request.path === TASK_ROUTE);
      return given < 0
        ? []
        : progress.turns().filter((turn) => progress.requests.indexOf(turn) > given);
    };
    const pane = await stallPane(
      run,
      [
        [{ type: "text", text: "Pushed the change." }],
        [{ type: "text", text: "Still pushing." }],
        [{ type: "text", text: "Read the task the daemon records." }],
        [{ type: "text", text: "A turn that should never start." }],
      ],
      {
        env: { LEGION_STALL_REMINDER_MS: "500" },
        settledWhen: {
          what: "a turn after the daemon gave the task, and the card's delivery named to the daemon as carried",
          done: (progress) => carried.length > 0 && turnsSinceTask(progress).length > 0,
        },
        answer: (url, body) => {
          if (url.pathname === OWED_ROUTE) {
            return Response.json(asks === 0 ? { owes: true, work: STALL_WORK } : OWES_NOTHING);
          }
          if (url.pathname !== TASK_ROUTE) return undefined;
          const fields = typeof body === "object" && body !== null ? body : {};
          if ("carried" in fields) {
            carried.push(fields.carried);
            return Response.json({ task: "" });
          }
          if ("forget" in fields) return Response.json({ task: "" });
          asks += 1;
          return Response.json(asks === 1 ? { task, deliveryId: "outbox:card" } : { task: "" });
        },
      }
    );

    expect(carried).toBeOneOf([["outbox:card"], ["outbox:card", "outbox:card"]]);
    const turns = turnsSinceTask(pane);
    expect(turns).toHaveLength(1);
    expect(userText(turns[0] as Request)).toContain(task);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "with the daemon unreachable when the reminder's timer is due, nothing more is sent, and the next timer asks again with its wake reported",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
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

    expect(pane.turns()).toHaveLength(2);
    expect(asked).toBeGreaterThanOrEqual(3);
    expect(pane.publishes()).toEqual([]);
    expect(stallCounts(await pane.phaseEntries())).toEqual([0, 1]);
    const wakes = wakesAfter(pane, 2);
    expect(wakes.length).toBeGreaterThanOrEqual(3);
    for (const wake of wakes) expect(wake).toBeLessThanOrEqual(500);
    expect(wakeClearedAfter(pane, 2)).toBe(false);
    expect(wakeReportsAfter(pane, 2).at(-1)).not.toBeNull();
  },
  COLD_PANE_GUARD_MS
);

function owesOnce(): {
  readonly answers: LegionOwed[];
  readonly answer: (url: URL) => Response | undefined;
} {
  const answers: LegionOwed[] = [];
  return {
    answers,
    answer: (url) => {
      if (url.pathname !== OWED_ROUTE) return undefined;
      const owed = answers.length === 0 ? { owes: true, work: STALL_WORK } : OWES_NOTHING;
      answers.push(owed);
      return Response.json(owed);
    },
  };
}

const REMINDER_MS = 500;

test.skipIf(skip)(
  "beside the launcher, a worker the daemon says owes work ends its turn with no reminder and no owed read, and its activity still reaches the daemon",
  async () => {
    useRowGuard(PANE_ROW_GUARD_MS);
    const daemon = owesOnce();
    const pane = await stallPane(setup(), [[{ type: "text", text: "Pushed the change." }], NEVER], {
      env: {
        [LAUNCHER_SOCKET_VARIABLE]: "/run/legion-launcher/agent.sock",
        LEGION_STALL_REMINDER_MS: String(REMINDER_MS),
      },
      settledWhen: {
        what: "an activity report after the prompt's turn",
        done: (progress) => wakeReportsAfter(progress, 1).length > 0,
        quiet: {
          ms: 4 * REMINDER_MS,
          why: "a reminder armed at the turn's end would start a turn in this time",
        },
      },
      answer: daemon.answer,
    });

    const turns = pane.turns();
    expect(turns).toHaveLength(1);
    expect(toolNames(turns[0] as Request)).not.toContain("legion");
    expect(daemon.answers).toEqual([]);
    expect(calls(pane, TASK_ROUTE)).toBe(0);
    expect(await pane.transcriptEntries("legion-phase-reminder")).toEqual([]);
    expect(await pane.phaseEntries()).toEqual([]);
    const wakes = wakeReportsAfter(pane, 1);
    expect(wakes.length).toBeGreaterThan(0);
    for (const wake of wakes) expect(wake).toBeNull();
  },
  60_000
);

test.skipIf(skip)(
  "control: with no launcher, the same worker is reminded at the end of its turn of the work the daemon says it owes",
  async () => {
    useRowGuard(PANE_ROW_GUARD_MS);
    const daemon = owesOnce();
    const pane = await stallPane(
      setup(),
      [[{ type: "text", text: "Pushed the change." }], [{ type: "text", text: "Still pushing." }]],
      {
        env: { LEGION_STALL_REMINDER_MS: String(REMINDER_MS) },
        settledWhen: {
          what: "the reminder's turn, and the owed read at its end that answered nothing is owed",
          done: (progress) => progress.turns().length >= 2 && daemon.answers.length >= 2,
        },
        answer: daemon.answer,
      }
    );

    const turns = pane.turns();
    expect(turns).toHaveLength(2);
    expect(toolNames(turns[0] as Request)).toContain("legion");
    expect(userText(turns[1] as Request)).toContain(
      `Your turn ended with ${STALL_WORK} still owed`
    );
    expect(daemon.answers[0]).toEqual({ owes: true, work: STALL_WORK });
  },
  60_000
);
