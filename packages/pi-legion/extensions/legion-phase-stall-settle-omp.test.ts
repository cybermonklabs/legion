import { expect, test } from "bun:test";
import { existsSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import type { LegionOwed } from "@legion/contracts/legion-api";
import { DEFAULT_STALL_LIMITS } from "@legion/pi-shared/stall-limits";
import { call, type Request } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { span } from "@legion/test-fixtures/wait";
import {
  ASKS_ROUTE,
  calls,
  COLD_PANE_GUARD_MS,
  COMPLETE,
  NEVER,
  OWED_ROUTE,
  SETTLED_WITH_NO_WAKE,
  setup,
  skip,
  stallCounts,
  stallPane,
  STALL_WORK,
  toolNames,
  usePhaseStallPane,
  userText,
  wakesAfter,
} from "../test/phase-stall-pane";

usePhaseStallPane();

// The run-end ask nudge (extensions/envoy.ts) is a hidden side-turn self-check whose
// WAITING verdict — and nothing else — buys one steered turn. Two host behaviours carry it, and
// only the real binary can say either: an ephemeral call is served as a Messages request over a
// snapshot of the conversation that the transcript never keeps, and a `triggerTurn` continuation
// of an agent-attributed custom message re-enters no `before_agent_start`, so it arms no period.
// The check the period owes is re-armed by the agent's own work, and a continuation that only
// replies calls no tool, so it owes none: those two together are why the nudge cannot nudge
// itself. If either changed, an ordinary session would nudge itself to the per-period cap after
// every settle. This is what a pin bump is re-run against.
test.skipIf(skip)(
  "a PROCEEDING self-check leaves an ask-free stop with no visible turn at all",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const pane = await stallPane(
      run,
      // A second reply is scripted so a turn that should not happen shows up as a turn rather
      // than as the gateway's "no reply scripted" refusal.
      [[{ type: "text", text: "Done." }], [{ type: "text", text: "Understood." }]],
      // An ordinary session, not a Legion pane: a Legion-driven one is excluded from the nudge.
      {
        legion: false,
        openAsks: 0,
        selfCheck: "PROCEEDING",
        settledWhen: {
          what: "the run-end self-check and all three open-ask reads, after the prompt's turn",
          done: (progress) =>
            progress.selfChecks().length >= 1 &&
            calls(progress, ASKS_ROUTE) >= 3 &&
            progress.turns().length >= 1,
          quiet: {
            ms: 8_000,
            why:
              "a nudge's steer starts its turn after the run's terminal agent_end, and a " +
              "PROCEEDING verdict leaves no record the stand-in sees that no steer is coming",
          },
        },
      }
    );

    // One turn, and the span proves no second: the user's own. The agent said it is not waiting
    // on anyone, so the whole stop cost one hidden call the user never saw.
    expect(pane.turns()).toHaveLength(1);
    // Both entries loaded but no LEGION_* in the environment: a person's own session gets no
    // `legion` tool, and the Legion entry never speaks to the daemon.
    expect(toolNames(pane.turns()[0] as Request)).not.toContain("legion");
    expect(
      pane.requests.map((request) => request.path).filter((p) => p.startsWith("/legion/"))
    ).toEqual([]);
    const selfChecks = pane.selfChecks();
    expect(selfChecks).toHaveLength(1);
    expect(userText(selfChecks[0] as Request)).toContain("WAITING or PROCEEDING");
    // Three open-ask reads: before_agent_start's arming read (no since, before the first turn),
    // the turn-end stale-ask check's read at session_stop (no since, after the turn), and the
    // run-end self-check's read (carrying since) right before the hidden side turn.
    expect(pane.askReads()).toEqual(["arming", "turn-end", "self-check"]);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a WAITING self-check with a held ask runs exactly one nudge and lists the ask",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const heldQuestion = "Which deployment window should I use?";
    const pane = await stallPane(
      run,
      [[{ type: "text", text: "Done." }], [{ type: "text", text: "Understood." }]],
      {
        legion: false,
        openAskQuestions: [heldQuestion],
        selfCheck: "WAITING",
        settledWhen: {
          what: "the self-check, all four open-ask reads and the one nudge continuation",
          done: (progress) =>
            progress.selfChecks().length >= 1 &&
            calls(progress, ASKS_ROUTE) >= 4 &&
            progress.turns().length >= 2,
          quiet: {
            ms: 8_000,
            why:
              "the continuation's own stop would run a second self-check after its run's " +
              "terminal agent_end, and a stop that runs none leaves no record the stand-in sees",
          },
        },
      }
    );

    const turns = pane.turns();
    // Two, and the span proves no third: the user's turn, and the one nudge continuation.
    expect(turns).toHaveLength(2);
    expect(userText(turns[0] as Request)).not.toContain("no open ask in Dispatch");
    expect(userText(turns[1] as Request)).toContain(
      "You just said you are waiting on a human for something no open ask in Dispatch covers."
    );
    expect(userText(turns[1] as Request)).toContain("dispatch ask");
    const selfChecks = pane.selfChecks();
    expect(selfChecks).toHaveLength(1);
    expect(userText(selfChecks[0] as Request)).toContain(heldQuestion);
    // Four open-ask reads: the arming read before the user's turn, the turn-end stale-ask check
    // after it, the self-check's read (carrying since), and one stale-ask read at the
    // continuation's own session_stop (a new run, so stop_hook_active is false). The continuation's
    // own stop found the period already fired, so it ran no second self-check and made no second
    // self-check read: one nudge per period, and no loop.
    expect(pane.askReads()).toEqual(["arming", "turn-end", "self-check", "turn-end"]);
  },
  COLD_PANE_GUARD_MS
);

/** Where a case keeps the file whose existence ends its pane's background job. */
const releaseDirectory = temporaryDirectories("legion-phase-stall-release");

/**
 * How long the session waits parked on its own background job before the case ends it: 4 s, the
 * wait `main`'s `sleep 4` job gave the row (4,047 ms from the parked `agent_end` to the job's wake
 * in one measured run). A reminder the host lets through while it waits on the job, at any point
 * up to then, reaches the worker inside the row: a host whose `session_stop` deferral gave up
 * after 1 s fails it. No event can stand for the wait, since what the row proves is that nothing
 * comes during it; a real clock is the only way to give the host the time a reminder would take.
 */
const PARKED_ON_JOB_MS = 4_000;

// Background work is on for every role, so a worker can end its turn with a job of its own
// still running. The pinned Oh My Pi holds `session_stop` back until its agent-owned async jobs
// are idle (omp://extensions.md: a turn that waits for background work "gets its stop pass when
// that work ends without resuming the turn"), so the phase reminder — which rides that hook —
// never fires into such a wait, and the job's own result wakes the session into the next turn.
// Nothing in the plugin decides this, which is exactly why only the real binary can say it: a pin
// that stopped deferring would remind a working worker that it has done nothing, with every unit
// test still green. The job here ends only once the case makes a file, which it does
// `PARKED_ON_JOB_MS` after the end the host parks on the job, so the job is still running at that
// end however long the host takes to reach it, and the session waits on it for that long. The
// turn the job's result wakes ends with no job running, so it is reminded as any turn is: the
// row's control that the quiet was the job's.
test.skipIf(skip)(
  "a turn that ends while the session waits on its own background job gets no reminder, and the job's result wakes it into a turn that is reminded as any other",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    /** The file whose existence ends the background job. The job also ends once its directory
     * is gone, which the row's `afterEach` removes, so a row that fails before the release
     * leaves no job polling after it. */
    const releaseDir = releaseDirectory();
    const release = path.join(releaseDir, "release");
    let released = false;
    const pane = await stallPane(
      run,
      [
        [
          call("bash", {
            command: `until [ -e '${release}' ] || [ ! -d '${releaseDir}' ]; do sleep 0.2; done; echo background-done`,
            async: true,
          }),
        ],
        [{ type: "text", text: "I started the build; I will be woken when it is done." }],
        [{ type: "text", text: "The build is done." }],
        [{ type: "text", text: "Still on the change." }],
        NEVER,
      ],
      // The job's end wakes the third turn after the second run has settled. That turn ends with
      // no job running, so its settle reminds it as the run's continuation, and the reminder's own
      // turn arms the next reminder's timer, at the reminders' pace.
      {
        // The second run ends with the job still running, and the host publishes that end as an
        // `agent_end` that is not terminal and waits on the job (`awaitingAsyncWork`), with no
        // `session_stop` pass. The row's proposition is that no reminder comes while the session
        // waits there, and a reminder that never comes leaves no signal, so the session must wait
        // parked for as long as `main`'s `sleep 4` job held it: the case releases the job
        // `PARKED_ON_JOB_MS` after the first such end, never before it, so the wait is that long
        // on every run and its result can only wake the next run; a non-terminal end without the
        // mark starts nothing. A row that fails sooner removes the job's directory, which ends
        // the job and makes the release write nothing.
        onFrame: (frame) => {
          const parked =
            "type" in frame &&
            frame.type === "agent_end" &&
            "awaitingAsyncWork" in frame &&
            frame.awaitingAsyncWork === true;
          if (!parked || released) return;
          released = true;
          setTimeout(() => {
            if (existsSync(releaseDir)) writeFileSync(release, "");
          }, PARKED_ON_JOB_MS);
        },
        settledWhen: {
          what: "the turn the background job's result woke, the reminder's turn after it, and the activity report of the timer that turn's settle armed",
          done: (progress) =>
            progress.turns().some((turn) => userText(turn).includes("background-done")) &&
            progress.turns().length >= 4 &&
            wakesAfter(progress, 4).length > 0,
        },
      }
    );

    const turns = pane.turns();
    // Four turns: the assignment's, the one its tool result continued, the one the finished job
    // woke, and the reminder's after it. Nothing prompted the third.
    expect(turns).toHaveLength(4);
    expect(userText(turns[2] as Request)).toContain("background-done");
    // No reminder reached the worker while the job ran: the turn that ended with the job running
    // earned none, because `session_stop` never fired while the job was pending. The woken turn
    // ended with no job running and earned one, which only the fourth turn carries.
    expect(
      turns.map((turn) => userText(turn).includes(`Your turn ended with ${STALL_WORK}`))
    ).toEqual([false, false, false, true]);
    const entries = await pane.phaseEntries();
    expect(stallCounts(entries).filter((count) => count !== 0)).toEqual([1]);
    expect(entries.at(-1)).toMatchObject({ state: "active", count: 1 });
    expect(pane.completions()).toHaveLength(0);
    // The reminder after it is the timer's that the fourth turn's settle armed, at the reminders'
    // pace, which the pane's own activity reports name.
    const wakes = wakesAfter(pane, 4);
    expect(wakes.length).toBeGreaterThan(0);
    for (const wake of wakes) expect(wake).toBeLessThanOrEqual(DEFAULT_STALL_LIMITS.reminderMs);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a real declaration stays quiet across a daemon prompt until real Envoy news ends the wait",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const delay = 300;
    let wait: LegionOwed["wait"];
    const news: Record<string, unknown>[] = [];
    const pane = await stallPane(
      setup(),
      [
        [
          call("legion", {
            op: "declare_wait",
            waiting_on: "the check result",
            wake_at: "2030-01-01T13:00:00Z",
          }),
        ],
        [{ type: "text", text: "The check has not finished." }],
        () => {
          expect(news).toEqual([]);
          return [{ type: "text", text: "The daemon prompt changes no work." }];
        },
        [{ type: "text", text: "The check result arrived." }],
        COMPLETE,
        [{ type: "text", text: "The work is complete." }],
        NEVER,
      ],
      {
        env: {
          LEGION_STALL_REMINDER_MS: String(delay),
          LEGION_STALL_RESUME_MS: String(delay),
        },
        settledWhen: {
          ...SETTLED_WITH_NO_WAKE,
          quiet: {
            ms: 3 * delay,
            why: "the declaration must stay quiet beyond the real child process's reminder delay",
          },
        },
        answer: (url, body) => {
          if (url.pathname === "/legion/v1/claims/wait") {
            expect(body.waitingOn).toBe("the check result");
            const declared = new Date();
            wait = {
              id: "real-host-wait",
              issue: "STALL-2",
              generation: 1,
              task: "default",
              kind: "step",
              position: 2,
              attempt: 1,
              claim: String(body.claimToken),
              waitingOn: String(body.waitingOn),
              declaredAt: declared.toISOString(),
              wakeAt: new Date(declared.getTime() + 3_600_000).toISOString(),
              takenEntry: 1,
            };
            return Response.json({ wait });
          }
          if (url.pathname === OWED_ROUTE && wait !== undefined) {
            return Response.json({ owes: true, work: STALL_WORK, wait });
          }
          if (url.pathname === "/legion/v1/claims/wait-news") {
            news.push(body);
            expect(body.waitId).toBe("real-host-wait");
            wait = undefined;
            return Response.json({ ended: true });
          }
          return undefined;
        },
        prompt: [
          "Implement STALL-2.",
          "Daemon status prompt: continue only the work already given.",
          async (scene) => {
            await span(3 * delay, "the child must stay quiet past its real reminder delay");
            expect(news).toEqual([]);
            await scene.roleMessage("The check result is ready.");
          },
        ],
      }
    );
    const quietTurns = pane
      .turns()
      .filter((turn) => !userText(turn).includes("The check result is ready."));
    // The real declaration's tool result and the daemon prompt cause three model requests.
    // An ordinary reminder during either quiet interval adds another and fails this assertion.
    expect(quietTurns).toHaveLength(3);
    expect(news).toHaveLength(1);
    expect(typeof news[0]?.deliveryKey).toBe("string");
    expect(
      pane.turns().some((turn) => userText(turn).includes(`Your turn ended with ${STALL_WORK}`))
    ).toBe(true);
    expect(pane.completions()).toHaveLength(1);
  },
  COLD_PANE_GUARD_MS
);
