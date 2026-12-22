import { expect, test } from "bun:test";
import type { Request } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { namesMissing } from "@legion/test-fixtures/names-whole";
import { wakeReportsAfter } from "../test/activity-wakes";
import {
  calls,
  COLD_PANE_GUARD_MS,
  COMPLETE,
  COMPLETE_ROUTE,
  daemonRoutes,
  legionToolDescription,
  NEVER,
  noWakeAfterNewestTurn,
  OWED_ROUTE,
  OWES_NOTHING,
  setup,
  skip,
  stallCounts,
  stallPane,
  STALL_WORK,
  toolNames,
  usePhaseStallPane,
  userText,
  wakeClearedAfter,
  wakesAfter,
} from "../test/phase-stall-pane";

usePhaseStallPane();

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
      // The stand-in answers this pane's own read of the record late too, past the owed read's
      // bound (`RECORD_ANSWER_MS`), so the completion below shows that `handoff_complete` reads
      // the record with no bound that short.
      { slowRecord: true }
    );

    // The worker registered through the daemon's routes; the reminder asked the daemon what the
    // claim owes before it was sent, and the handoff_complete read the issue's record, held the
    // head its report names to the commit the pane's workspace stands on, pushed to
    // legion/STALL-2@origin, with the pane's jj, minted a grant in-process and posted the
    // completion at that head with the report: no grant file, no `legion` command, and no handoff
    // file. Each of the two runs the host settled also reported the turn it ended to the daemon
    // (`src/turn-outcome.ts`); the turn that ended on the tool call ends no run of its own, so it
    // earns no report.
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
    // The completion read no handoff record in Dispatch and wrote none: it carried its report.
    expect(
      pane.requests
        .map((request) => request.path)
        .filter(
          (path) =>
            path.startsWith("/api/v1/issues/STALL-2/handoffs") ||
            path.startsWith("/api/v1/handoffs/")
        )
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
    // Three turns in one run: the text-only one, the reminder's continuation, and the reply to
    // the tool result. None after: the run had had its one continuation, so the last settle armed
    // the ordinary timer, minutes away.
    expect(turns).toHaveLength(3);
    // A Legion pane, both entries loaded: the host offers the model the `legion` tool.
    expect(toolNames(turns[0] as Request)).toContain("legion");
    // The tool text the model is offered names the report's `verdict` and its two values. The
    // roles the daemon takes it from, the tester and a role of the issue's plan, are not held: the
    // text names them in other sentences too, so a check of them could not fail.
    const offered = legionToolDescription(turns[0] as Request);
    expect(namesMissing(offered, ["`verdict`", "pass|fail"])).toEqual([]);
    expect(userText(turns[0] as Request)).not.toContain("handoff_complete");
    // The sentence the settling message earned still leads the reminder it earned.
    expect(userText(turns[1] as Request)).toContain("written as text");
    expect(userText(turns[1] as Request)).toContain(
      `Your turn ended with ${STALL_WORK} still owed`
    );
    expect(userText(turns[1] as Request)).toContain("repeats at the end of every turn");
    // The transcript holds every change, which a worker relaunched with --resume restores: one
    // reminder was counted, and the completion's tool call put the count back to zero. The record
    // holds the rhythm alone: what is owed is the daemon's to answer.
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
        // The two reminders after the first come on the pane's own timer, each after its run has
        // settled, so the run ends on the turn the completion leads to: the completion made the
        // daemon answer that nothing is owed, which leaves no reminder to follow that turn.
        settledWhen: {
          what: "the completion and the reply to its tool result, the fifth turn",
          done: (progress) => calls(progress, COMPLETE_ROUTE) >= 1 && progress.turns().length >= 5,
        },
      }
    );

    const turns = pane.turns();
    // One turn per reminder: the prompt's own, three the reminders started — the first the
    // `session_stop` continuation, the two after it the host's own timer, each of which lets the
    // run settle first — and the reply to the tool result.
    expect(turns).toHaveLength(5);
    for (const index of [1, 2, 3]) {
      expect(userText(turns[index] as Request)).toContain(STALL_WORK);
      expect(userText(turns[index] as Request)).toContain("handoff_complete");
      expect(userText(turns[index] as Request)).toContain("repeats at the end of every turn");
    }
    // One entry per delivered reminder is what proves each landed at a turn boundary of its own,
    // which the continuation alone does not show: the count climbs 1, 2, 3, and the completion
    // puts it back to 0. The reply to the tool result settled a fresh run, whose continuation
    // asked the daemon again and was answered that nothing is owed: no sixth turn.
    const entries = await pane.phaseEntries();
    expect(stallCounts(entries)).toEqual([0, 1, 2, 3, 0]);
    expect(entries.at(-1)).toMatchObject({ state: "active", count: 0 });
    // The run that settled reported its turn's end too (`src/turn-outcome.ts`), which is no
    // question of what is owed: past those reports, the daemon's last word was the owed answer.
    expect(
      daemonRoutes(pane)
        .filter((route) => route !== "/legion/v1/claims/turn-outcome")
        .at(-1)
    ).toBe("/legion/v1/claims/owed");
    // The threshold was crossed at the second reminder; the notice the architect took there
    // stopped nothing, and the third reminder earned no second notice.
    expect(pane.publishes()).toHaveLength(1);
    expect(pane.completions()).toHaveLength(1);
    // And no reminder follows the fifth turn: the report its settle sent names no live wake
    // (`phaseWake`), so that settle armed no timer, which is what the case settled on rather than
    // on a quiet window.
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
    /** The pace of the reminders after a run's first. */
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
        // The reminders after the first come on the pane's own timer, each after its run has
        // settled, so the run ends on the turn the completion leads to, once the listener has
        // taken the notice. That turn's settle arms one more reminder, whose timer asks the daemon
        // when it is due: the completion made the daemon answer that nothing is owed, so the
        // timer sends nothing, clears the wake and reports that it did, and the case settles on
        // that report.
        settledWhen: {
          what: "the notice the listener took, the completion, the reply to its tool result, and the report that the reminder its settle armed was cleared",
          done: (progress) =>
            calls(progress, "/v1/messages/publish") >= 2 &&
            calls(progress, COMPLETE_ROUTE) >= 1 &&
            progress.turns().length >= 7 &&
            wakeClearedAfter(progress, 7),
        },
        // No live session holds the architect's role the first time, as the listener answers
        // while that architect is between sessions; the second is taken.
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
    // The refused notice is sent again under the key it was minted with, so a listener that took
    // one whose answer was lost does not deliver it twice.
    expect(notices[1]?.idempotency_key).toBe(String(notices[0]?.idempotency_key));
    // The stand-in's owed answer names no architect as the claim's owner, so the tree's architect
    // is told.
    expect(notices[1]?.topic).toBe("notifications.role.legion-stall-stall-1-architect");
    expect(String(notices[1]?.message)).toContain("STALL-2");
    // The notice names the work the daemon answered was owed.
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
    // The worker then called a tool, which put the count back to zero: the reminder after it is
    // a run's first again, so it told the architect nothing.
    expect(pane.turns()).toHaveLength(7);
    expect(pane.completions()).toHaveLength(1);
    // The seventh turn's settle arms the next reminder's timer, at the reminders' pace: the fifth
    // turn's settle continued this run (`continued` in pi-shared's phase-reminder.ts), and the
    // sixth turn's tool call put the count back to zero but not that, so the run's next reminder
    // is the timer's, which asks the daemon what is owed only when it is due. Its settle's activity
    // report names that wake: the reminders' pace, less what the pane did between arming it and
    // reporting.
    const wakes = wakesAfter(pane, 7);
    expect(wakes.length).toBeGreaterThan(0);
    for (const wake of wakes) expect(wake).toBeLessThanOrEqual(reminderMs);
    // And that reminder is never sent: the timer's question was answered that nothing is owed,
    // since the completion has landed, so it cleared the wake and reported no wake at all
    // (`armReminder` in phase-reminder.ts), which leaves no timer to remind the worker; the
    // seventh turn is the last.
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
        // The timer's reminder is answered with a real tool call: the worker is working.
        [{ type: "tool_use", name: "bash", input: { command: "echo ran" } }],
        [{ type: "text", text: "Ran the check." }],
        [{ type: "text", text: "Nothing new." }],
        COMPLETE,
        [{ type: "text", text: "Reported." }],
        NEVER,
      ],
      {
        env: { LEGION_STALL_REMINDER_MS: "500", LEGION_STALL_ARCHITECT_AFTER: "3" },
        // The reminders after a run's first come on the pane's own timer, each after its run has
        // settled, so the run ends on the seventh turn, the reply to the completion's tool result:
        // the completion made the daemon answer that nothing is owed, so that turn's settle arms
        // no timer and reports no wake.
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
    // Two reminders, the tool call putting the count back to zero, two more, and the completion's
    // tool call putting it back to zero again: never three unanswered in a row, so the threshold
    // is never reached.
    expect(stallCounts(await pane.phaseEntries())).toEqual([0, 1, 2, 0, 1, 2, 0]);
    expect(pane.publishes()).toEqual([]);
    expect(pane.completions()).toHaveLength(1);
    // The seventh turn's settle asked the daemon, which answered that nothing is owed.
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
      // A second reply is scripted so a turn that should not happen shows up as a turn rather
      // than as the gateway's "no reply scripted" refusal.
      [
        [{ type: "text", text: "I completed this from the shell." }],
        [{ type: "text", text: "Understood." }],
      ],
      {
        // The owed check runs in `session_stop`, whose follow-up the host starts under the same
        // run (the first case's three turns in one run), so the host ending the run after its one
        // turn is its own word that the check started no continuation.
        settledWhen: {
          what: "the owed check that answered nothing is owed, after the prompt's turn",
          done: (progress) => calls(progress, OWED_ROUTE) >= 1 && progress.turns().length >= 1,
        },
        answer: (url) =>
          url.pathname === "/legion/v1/claims/owed" ? Response.json(OWES_NOTHING) : undefined,
      }
    );

    // One turn, the prompt's own, and no second: the daemon answered that the claim owes
    // nothing, so `session_stop` ran no continuation at all.
    expect(pane.turns()).toHaveLength(1);
    expect(daemonRoutes(pane)).toContain("/legion/v1/claims/owed");
    expect(pane.publishes()).toEqual([]);
    expect(pane.completions()).toEqual([]);
    // Nothing was put in front of the worker, so nothing was counted.
    expect(stallCounts(await pane.phaseEntries())).toEqual([0]);
    // And no timer carries one: the report the turn's settle sent names no live wake.
    expect(wakesAfter(pane, 1)).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a daemon that answers between reminders that the claim owes nothing stops them: the reminder its timer carried is never sent",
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
        // The timer fires once the second run has settled, and its owed check is the stand-in's
        // second owed answer. A timer whose check decides not to remind clears its wake and
        // reports that it did (`armReminder` in pi-shared's phase-reminder.ts), so that report is
        // the pane's own word that the reminder was dropped and that no timer is left to send one.
        settledWhen: {
          what: "the timer's owed check after the continuation reminder's turn, and the report that it cleared the wake",
          done: (progress) =>
            asked >= 2 && progress.turns().length >= 2 && wakeClearedAfter(progress, 2),
        },
        answer: (url) => {
          if (url.pathname !== "/legion/v1/claims/owed") return undefined;
          asked += 1;
          // The first question is the continuation reminder's own; by the timer's the daemon's
          // record has moved on.
          return Response.json(asked === 1 ? { owes: true, work: STALL_WORK } : OWES_NOTHING);
        },
      }
    );

    // Two turns: the prompt's and the continuation reminder's. The timer the second settle armed
    // was answered that nothing is owed, sent the reminder it carried to nobody, and reported that
    // no reminder is due: the second turn's settle reported the reminders' half second, and the
    // last report names no wake.
    expect(pane.turns()).toHaveLength(2);
    expect(asked).toBe(2);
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

// Where the daemon's answer does not arrive the worker is reminded of nothing (`UNREAD_CHECK` in
// packages/pi-shared/src/phase-reminder.ts): a stalled worker is sent its task again by the
// daemon's own silence sweep. The stand-in answers the continuation reminder's question that the
// claim owes its phase, and every later `claims/owed` as a proxy does for a daemon it cannot
// reach: a 503 whose body is not the daemon's (`daemonUnreachable` in
// packages/pi-shared/src/daemon-client.ts). The turn after that reminder arms the next reminder's
// timer, whose read fails: the timer clears the wake it armed, and the session reports at once
// that no reminder is due, so no wake past its time holds the pod from its idle release.
test.skipIf(skip)(
  "with the daemon unreachable when the reminder's timer is due, nothing more is sent and the session reports no reminder wake",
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
          what: "the timer's failed owed read after the continuation reminder's turn, and the report that it cleared the wake",
          done: (progress) =>
            asked >= 2 && progress.turns().length >= 2 && wakeClearedAfter(progress, 2),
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

    // Two turns: the prompt's and the continuation reminder's. The timer the second settle armed
    // asked the daemon, read no answer and sent nothing: the second turn's settle reported the
    // reminders' half second, and the last report names no wake.
    expect(pane.turns()).toHaveLength(2);
    expect(asked).toBe(2);
    expect(pane.publishes()).toEqual([]);
    expect(stallCounts(await pane.phaseEntries())).toEqual([0, 1]);
    const wakes = wakesAfter(pane, 2);
    expect(wakes.length).toBeGreaterThan(0);
    for (const wake of wakes) expect(wake).toBeLessThanOrEqual(500);
    expect(wakeReportsAfter(pane, 2).at(-1)).toBeNull();
  },
  COLD_PANE_GUARD_MS
);
