import { expect, test } from "bun:test";
import { existsSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import type { LegionOwed } from "@legion/contracts/legion-api";
import { DEFAULT_STALL_LIMITS } from "@legion/pi-shared/stall-limits";
import { call, type OmpNatsRun, type Request } from "@legion/pi-shared/test/omp-harness";
import { observeAction } from "@legion/test-fixtures/action-observation";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { span } from "@legion/test-fixtures/wait";
import { reminderTimesAfter } from "../test/activity-wakes";
import {
  ASKS_ROUTE,
  type AskReadKind,
  COLD_PANE_GUARD_MS,
  COMPLETE,
  calls,
  NEVER,
  noWakeAfterNewestTurn,
  OWED_ROUTE,
  PANE_ROW_GUARD_MS,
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
  wakesAfter,
} from "../test/phase-stall-pane";

const { skip, setup, stallPane } = usePhaseStallPane();

const THIS_FILE = "packages/pi-legion/extensions/legion-phase-stall-settle-omp.test.ts";

interface SettledAskReads {
  readonly settled: SettledStall;
  readonly askReads: readonly AskReadKind[];
}

async function observeProceedingSelfCheck(run: OmpNatsRun): Promise<SettledAskReads> {
  const pane = await stallPane(
    run,
    [[{ type: "text", text: "Done." }], [{ type: "text", text: "Understood." }]],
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
  return { settled: settledStall(pane), askReads: pane.askReads() };
}

test.skipIf(skip)(
  "a PROCEEDING self-check leaves an ask-free stop with no visible turn at all",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, askReads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a PROCEEDING self-check leaves an ask-free stop with no visible turn at all",
      },
      () => observeProceedingSelfCheck(run)
    );

    expect(settled.turns()).toHaveLength(1);
    expect(toolNames(settled.turns()[0] as Request)).not.toContain("legion");
    expect(
      settled.requests.map((request) => request.path).filter((p) => p.startsWith("/legion/"))
    ).toEqual([]);
    const selfChecks = settled.selfChecks();
    expect(selfChecks).toHaveLength(1);
    expect(userText(selfChecks[0] as Request)).toContain("WAITING or PROCEEDING");
    expect(askReads).toEqual(["arming", "turn-end", "self-check"]);
  },
  COLD_PANE_GUARD_MS
);

async function observeWaitingSelfCheck(
  run: OmpNatsRun,
  heldQuestion: string
): Promise<SettledAskReads> {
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
  return { settled: settledStall(pane), askReads: pane.askReads() };
}

test.skipIf(skip)(
  "a WAITING self-check with a held ask runs exactly one nudge and lists the ask",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const heldQuestion = "Which deployment window should I use?";
    const { settled, askReads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a WAITING self-check with a held ask runs exactly one nudge and lists the ask",
      },
      () => observeWaitingSelfCheck(run, heldQuestion)
    );

    const turns = settled.turns();
    expect(turns).toHaveLength(2);
    expect(userText(turns[0] as Request)).not.toContain("no open ask in Dispatch");
    expect(userText(turns[1] as Request)).toContain(
      "You just said you are waiting on a human for something no open ask in Dispatch covers."
    );
    expect(userText(turns[1] as Request)).toContain("dispatch ask");
    const selfChecks = settled.selfChecks();
    expect(selfChecks).toHaveLength(1);
    expect(userText(selfChecks[0] as Request)).toContain(heldQuestion);
    expect(askReads).toEqual(["arming", "turn-end", "self-check", "turn-end"]);
  },
  COLD_PANE_GUARD_MS
);

const releaseDirectory = temporaryDirectories("legion-phase-stall-release");

const PARKED_ON_JOB_MS = 4_000;

async function observeBackgroundJob(run: OmpNatsRun, releaseDir: string): Promise<SettledEntries> {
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
    {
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
  return { settled: settledStall(pane), phaseEntries: await paneRead(pane.phaseEntries()) };
}

test.skipIf(skip)(
  "a turn that ends while the session waits on its own background job gets no reminder, and the job's result wakes it into a turn that is reminded as any other",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const releaseDir = releaseDirectory();
    const { settled, phaseEntries } = await observeAction(
      {
        file: THIS_FILE,
        name: "a turn that ends while the session waits on its own background job gets no reminder, and the job's result wakes it into a turn that is reminded as any other",
      },
      () => observeBackgroundJob(run, releaseDir)
    );

    const turns = settled.turns();
    expect(turns).toHaveLength(4);
    expect(userText(turns[2] as Request)).toContain("background-done");
    expect(
      turns.map((turn) => userText(turn).includes(`Your turn ended with ${STALL_WORK}`))
    ).toEqual([false, false, false, true]);
    const entries = readValue(phaseEntries);
    expect(stallCounts(entries).filter((count) => count !== 0)).toEqual([1]);
    expect(entries.at(-1)).toMatchObject({ state: "active", count: 1 });
    expect(settled.completions).toHaveLength(0);
    const wakes = wakesAfter(settled, 4);
    expect(wakes.length).toBeGreaterThan(0);
    for (const wake of wakes) expect(wake).toBeLessThanOrEqual(DEFAULT_STALL_LIMITS.reminderMs);
  },
  COLD_PANE_GUARD_MS
);

const REPORTED_WAKE_SLACK_MS = 1_000;

test.skipIf(skip)(
  "a real declaration stays quiet across a daemon prompt until real Envoy news ends the wait",
  async () => {
    useRowGuard(PANE_ROW_GUARD_MS);
    const delay = 300;
    let wait: LegionOwed["wait"];
    let declaredWake = Number.NaN;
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
          what: "the newest turn's settle, and an activity report after that turn that names the declared wait's wake while the wait stands, or no reminder wake once Envoy news ended the wait",
          done: (progress) => {
            if (wait === undefined) return noWakeAfterNewestTurn(progress);
            const reminderAt = reminderTimesAfter(progress, progress.turns().length).at(-1);
            return (
              typeof reminderAt === "number" &&
              Math.abs(reminderAt - declaredWake) <= REPORTED_WAKE_SLACK_MS
            );
          },
          quiet: {
            ms: 3 * delay,
            why: "the declaration must stay quiet beyond the real child process's reminder delay",
          },
        },
        answer: (url, body) => {
          if (url.pathname === "/legion/v1/claims/wait") {
            expect(body.waitingOn).toBe("the check result");
            const declared = new Date();
            const wakeAt = new Date(declared.getTime() + 3_600_000);
            declaredWake = wakeAt.getTime();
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
              wakeAt: wakeAt.toISOString(),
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
    expect(quietTurns).toHaveLength(3);
    expect(news).toHaveLength(1);
    expect(typeof news[0]?.deliveryKey).toBe("string");
    expect(
      pane.turns().some((turn) => userText(turn).includes(`Your turn ended with ${STALL_WORK}`))
    ).toBe(true);
    expect(pane.completions()).toHaveLength(1);
    for (const turn of [2, 3]) {
      const named = reminderTimesAfter(pane, turn, turn + 1).filter(
        (reminderAt): reminderAt is number => reminderAt !== null
      );
      expect(named.length).toBeGreaterThan(0);
      for (const reminderAt of named) {
        expect(Math.abs(reminderAt - declaredWake)).toBeLessThanOrEqual(REPORTED_WAKE_SLACK_MS);
      }
    }
    expect(reminderTimesAfter(pane, pane.turns().length).at(-1)).toBeNull();
  },
  60_000
);
