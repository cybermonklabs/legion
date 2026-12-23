import { expect, test } from "bun:test";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
import type { LegionPhase } from "@legion/contracts/legion-api";
import { call, type OmpNatsRun } from "@legion/pi-shared/test/omp-harness";
import { observeAction } from "@legion/test-fixtures/action-observation";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary, runTool } from "@legion/test-fixtures/version-control-tools";
import {
  COLD_PANE_GUARD_MS,
  COMPLETE,
  expectRemindedOfNothing,
  NEVER,
  OWES_NOTHING,
  PANE_IDENTITY,
  type PaneRead,
  paneRead,
  QUICK_LIMITS,
  readReminders,
  readValue,
  refuseNotCurrentPhase,
  SETTLED_WITH_NO_WAKE,
  type SettledNothing,
  type StallRecord,
  settledStall,
  usePhaseStallPane,
} from "../test/phase-stall-pane";

const { skip, setup, stallPane } = usePhaseStallPane();

async function pushAsAnotherRole(origin: string): Promise<string> {
  const scratch = path.dirname(origin);
  const clone = path.join(scratch, "another-role");
  const binary = await gitBinary(scratch);
  const env = {
    PATH: process.env.PATH ?? "",
    ...versionControlEnvironment(path.join(scratch, "fixture-home")),
    ...PANE_IDENTITY,
  };
  await runTool(binary, scratch, env, [
    "clone",
    "--quiet",
    "--branch",
    "legion/STALL-2",
    origin,
    clone,
  ]);
  await writeFile(path.join(clone, "test_main.py"), "import main\n");
  const gitArgs = [
    "-c",
    `user.name=${PANE_IDENTITY.JJ_USER}`,
    "-c",
    `user.email=${PANE_IDENTITY.JJ_EMAIL}`,
  ];
  await runTool(binary, clone, env, [...gitArgs, "add", "test_main.py"]);
  await runTool(binary, clone, env, [...gitArgs, "commit", "--quiet", "-m", "test: the stall"]);
  await runTool(binary, clone, env, [
    ...gitArgs,
    "push",
    "--quiet",
    "origin",
    "HEAD:legion/STALL-2",
  ]);
  return runTool(binary, clone, env, ["rev-parse", "HEAD"]);
}

const THIS_FILE = "packages/pi-legion/extensions/legion-phase-stall-transitions-omp.test.ts";

async function observeRefusedCompletion(run: OmpNatsRun): Promise<SettledNothing> {
  const pane = await stallPane(
    run,
    [
      COMPLETE,
      [
        {
          type: "text",
          text: "The daemon refused the completion HANDOFF_NOT_CURRENT_PHASE; the daemon sends my next task.",
        },
      ],
      [{ type: "text", text: "Nothing of STALL-2 is mine until the daemon sends my next task." }],
      NEVER,
    ],
    {
      record: { phase: "testing", completionPhase: "implementing" },
      complete: refuseNotCurrentPhase,
      env: QUICK_LIMITS,
      settledWhen: SETTLED_WITH_NO_WAKE,
      prompt: [
        "Implement STALL-2.",
        (scene) => scene.roleMessage("The tester has taken STALL-2 and runs its tests now."),
      ],
    }
  );
  return { settled: settledStall(pane), reads: await readReminders(pane) };
}

test.skipIf(skip)(
  "a role whose completion was refused HANDOFF_NOT_CURRENT_PHASE is reminded of nothing at the turn ends after it",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, reads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a role whose completion was refused HANDOFF_NOT_CURRENT_PHASE is reminded of nothing at the turn ends after it",
      },
      () => observeRefusedCompletion(run)
    );

    expect(settled.turns()).toHaveLength(3);
    expect(settled.completions).toHaveLength(1);
    expect(settled.toolResults).toContainEqual(
      expect.objectContaining({
        is_error: true,
        text: expect.stringContaining("HANDOFF_NOT_CURRENT_PHASE"),
      })
    );
    expect(settled.owedAnswers).toEqual([OWES_NOTHING, OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  COLD_PANE_GUARD_MS
);

interface HeadPushed extends SettledNothing {
  readonly pushed: string;
  readonly originHead: PaneRead<string>;
}

async function observeHeadPushedByAnother(run: OmpNatsRun): Promise<HeadPushed> {
  let origin = "";
  let pushed = "";
  const pane = await stallPane(
    run,
    [
      COMPLETE,
      [{ type: "text", text: "Completed STALL-2." }],
      [call("bash", { command: "jj git fetch" })],
      [{ type: "text", text: "The tester's commit is on legion/STALL-2; it is the tester's." }],
      NEVER,
    ],
    {
      env: QUICK_LIMITS,
      settledWhen: SETTLED_WITH_NO_WAKE,
      prompt: [
        "Implement STALL-2.",
        async (scene) => {
          origin = scene.origin;
          pushed = await pushAsAnotherRole(scene.origin);
          await scene.roleMessage("I pushed a test of the change to legion/STALL-2.");
        },
      ],
    }
  );
  const settled = settledStall(pane);
  const originHead = await paneRead(
    gitBinary(path.dirname(origin)).then((git) =>
      runTool(git, origin, undefined, [
        "--git-dir",
        origin,
        "rev-parse",
        "refs/heads/legion/STALL-2",
      ])
    )
  );
  return { settled, pushed, originHead, reads: await readReminders(pane) };
}

test.skipIf(skip)(
  "a role whose completion is recorded while another role pushes the head is reminded of nothing and its architect is told nothing",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, pushed, originHead, reads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a role whose completion is recorded while another role pushes the head is reminded of nothing and its architect is told nothing",
      },
      () => observeHeadPushedByAnother(run)
    );

    expect(settled.turns()).toHaveLength(4);
    expect(settled.completions).toHaveLength(1);
    expect(pushed).not.toBe(settled.pushedTip);
    expect(readValue(originHead)).toBe(pushed);
    expect(settled.owedAnswers).toEqual([OWES_NOTHING, OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  COLD_PANE_GUARD_MS
);

async function observeMovedOutInTurn(
  run: OmpNatsRun,
  record: StallRecord
): Promise<SettledNothing> {
  const pane = await stallPane(
    run,
    [
      [call("bash", { command: "echo ran the suite" })],
      () => {
        record.phase = "implementing";
        return [call("bash", { command: "echo read the results" })];
      },
      [{ type: "text", text: "The suite passed; the test report comes next." }],
      [
        {
          type: "text",
          text: "STALL-2 is back in implementing: its testing waits for the change.",
        },
      ],
      NEVER,
    ],
    {
      role: "tester",
      record,
      env: QUICK_LIMITS,
      settledWhen: SETTLED_WITH_NO_WAKE,
      prompt: [
        "Test STALL-2.",
        (scene) =>
          scene.roleMessage(
            "STALL-2 went back to implementing: the architect asked for a change first."
          ),
      ],
    }
  );
  return { settled: settledStall(pane), reads: await readReminders(pane) };
}

test.skipIf(skip)(
  "a tester the daemon moves out of its phase while in a turn is reminded of nothing at its next turn end, with no handoff_complete call",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const record: StallRecord = { phase: "testing", completionPhase: "testing" };
    const run = setup();
    const { settled, reads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a tester the daemon moves out of its phase while in a turn is reminded of nothing at its next turn end, with no handoff_complete call",
      },
      () => observeMovedOutInTurn(run, record)
    );

    expect(settled.turns()).toHaveLength(4);
    expect(settled.completions).toEqual([]);
    expect(settled.owedAnswers).toEqual([OWES_NOTHING, OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  COLD_PANE_GUARD_MS
);

interface MovedBack extends SettledNothing {
  readonly phase: LegionPhase;
}

async function observeBackwardMove(run: OmpNatsRun, record: StallRecord): Promise<MovedBack> {
  const pane = await stallPane(
    run,
    [
      [call("bash", { command: "cat main.py" })],
      [
        {
          type: "tool_use",
          name: "legion",
          input: {
            op: "request_backward_move",
            to: "implementing",
            reason: "main.py prints the wrong word.",
          },
        },
      ],
      [
        {
          type: "text",
          text: "Sent STALL-2 back to implementing: main.py prints the wrong word.",
        },
      ],
      NEVER,
    ],
    {
      role: "reviewer",
      record,
      env: QUICK_LIMITS,
      settledWhen: SETTLED_WITH_NO_WAKE,
      prompt: "Review STALL-2.",
    }
  );
  return { settled: settledStall(pane), phase: record.phase, reads: await readReminders(pane) };
}

test.skipIf(skip)(
  "a reviewer whose own request_backward_move moved the issue back is reminded of nothing",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const record: StallRecord = { phase: "reviewing", completionPhase: "reviewing" };
    const run = setup();
    const { settled, phase, reads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a reviewer whose own request_backward_move moved the issue back is reminded of nothing",
      },
      () => observeBackwardMove(run, record)
    );

    expect(settled.turns()).toHaveLength(3);
    expect(settled.completions).toEqual([]);
    expect(
      settled.requests
        .filter((request) => request.path === "/legion/v1/phase/backward")
        .map((request) => request.body.to)
    ).toEqual(["implementing"]);
    expect(phase).toBe("implementing");
    expect(settled.owedAnswers).toEqual([OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  COLD_PANE_GUARD_MS
);
