import { expect, test } from "bun:test";
import { closeSync, constants, openSync, writeSync } from "node:fs";
import * as path from "node:path";
import { LegionActivityRequest, type LegionOwed } from "@legion/contracts/legion-api";
import { ASYNC_JOB_KIND } from "@legion/pi-shared/session-activity";
import { DEFAULT_STALL_LIMITS } from "@legion/pi-shared/stall-limits";
import { call, type Request } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { span } from "@legion/test-fixtures/wait";
import { ACTIVITY_ROUTE, wakeReportsAfter } from "../test/activity-wakes";
import {
  ASKS_ROUTE,
  COLD_PANE_GUARD_MS,
  COMPLETE,
  calls,
  NEVER,
  OWED_ROUTE,
  SETTLED_WITH_NO_WAKE,
  STALL_WORK,
  stallCounts,
  toolNames,
  usePhaseStallPane,
  userText,
  wakesAfter,
} from "../test/phase-stall-pane";

const { skip, setup, stallPane } = usePhaseStallPane();

test.skipIf(skip)(
  "a PROCEEDING self-check leaves an ask-free stop with no visible turn at all",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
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

    expect(pane.turns()).toHaveLength(1);
    expect(toolNames(pane.turns()[0] as Request)).not.toContain("legion");
    expect(
      pane.requests.map((request) => request.path).filter((p) => p.startsWith("/legion/"))
    ).toEqual([]);
    const selfChecks = pane.selfChecks();
    expect(selfChecks).toHaveLength(1);
    expect(userText(selfChecks[0] as Request)).toContain("WAITING or PROCEEDING");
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
    expect(turns).toHaveLength(2);
    expect(userText(turns[0] as Request)).not.toContain("no open ask in Dispatch");
    expect(userText(turns[1] as Request)).toContain(
      "You just said you are waiting on a human for something no open ask in Dispatch covers."
    );
    expect(userText(turns[1] as Request)).toContain("dispatch ask");
    const selfChecks = pane.selfChecks();
    expect(selfChecks).toHaveLength(1);
    expect(userText(selfChecks[0] as Request)).toContain(heldQuestion);
    expect(pane.askReads()).toEqual(["arming", "turn-end", "self-check", "turn-end"]);
  },
  COLD_PANE_GUARD_MS
);

const releaseDirectory = temporaryDirectories("legion-phase-stall-release");

test.skipIf(skip)(
  "a turn that ends while the session waits on its own background job gets no reminder, and the job's result wakes it into a turn that is reminded as any other",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const releaseDir = releaseDirectory();
    const release = path.join(releaseDir, "release");
    const fifo = Bun.spawnSync(["mkfifo", release]);
    if (fifo.exitCode !== 0) throw new Error(`mkfifo ${release}: ${fifo.stderr.toString()}`);
    const releaseFd = openSync(release, constants.O_RDWR | constants.O_NONBLOCK);
    let parked = false;
    let reportedJob = false;
    let released = false;
    let closed = false;
    const releaseWhenParked = () => {
      if (closed || !parked || !reportedJob || released) return;
      writeSync(releaseFd, "\n");
      released = true;
    };
    try {
      const pane = await stallPane(
        run,
        [
          [
            call("bash", {
              command: `IFS= read -r _ < '${release}' && echo background-done`,
              async: true,
            }),
          ],
          [{ type: "text", text: "I started the build; I will be woken when it is done." }],
          [{ type: "text", text: "The build is done." }],
          [{ type: "text", text: "Still on the change." }],
          NEVER,
        ],
        {
          answer: (url, body) => {
            if (url.pathname !== ACTIVITY_ROUTE) return undefined;
            const { activity } = LegionActivityRequest.parse(body);
            if (activity.backgroundWork.kinds.includes(ASYNC_JOB_KIND)) {
              reportedJob = true;
              releaseWhenParked();
            }
            return undefined;
          },
          onFrame: (frame) => {
            if (
              "type" in frame &&
              frame.type === "agent_end" &&
              "awaitingAsyncWork" in frame &&
              frame.awaitingAsyncWork === true
            ) {
              parked = true;
              releaseWhenParked();
            }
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
      expect(turns).toHaveLength(4);
      expect(userText(turns[2] as Request)).toContain("background-done");
      expect(
        turns.map((turn) => userText(turn).includes(`Your turn ended with ${STALL_WORK}`))
      ).toEqual([false, false, false, true]);
      const parkedWakes = wakeReportsAfter(pane, 1, 3);
      expect(parkedWakes).toContain(null);
      expect(parkedWakes.filter((wake) => wake !== null)).toEqual([]);
      const entries = await pane.phaseEntries();
      expect(stallCounts(entries).filter((count) => count !== 0)).toEqual([1]);
      expect(entries.at(-1)).toMatchObject({ state: "active", count: 1 });
      expect(pane.completions()).toHaveLength(0);
      const wakes = wakesAfter(pane, 4);
      expect(wakes.length).toBeGreaterThan(0);
      for (const wake of wakes) expect(wake).toBeLessThanOrEqual(DEFAULT_STALL_LIMITS.reminderMs);
    } finally {
      closed = true;
      closeSync(releaseFd);
    }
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
