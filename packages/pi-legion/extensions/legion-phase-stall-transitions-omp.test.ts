import { expect, test } from "bun:test";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
import { call } from "@legion/pi-shared/test/omp-harness";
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
  QUICK_LIMITS,
  refuseNotCurrentPhase,
  SETTLED_WITH_NO_WAKE,
  setup,
  skip,
  stallPane,
  type StallRecord,
  usePhaseStallPane,
} from "../test/phase-stall-pane";

usePhaseStallPane();

/**
 * Pushes one commit to `legion/STALL-2` at `origin` from a clone of its own, as another role of
 * the issue pushes from its own checkout: a child of the branch's tip, made as the pane's
 * identity. Answers the commit it pushed.
 */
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

// INFRA-4567's implementer, whose second completion was refused: STALL-2 stands in testing, which
// the implementer does not work, so the daemon refuses its completion HANDOFF_NOT_CURRENT_PHASE
// and answers that it owes nothing. The turn after the refusal ends with a plain reply, and so
// does the turn an Envoy message starts: each turn's end asks the daemon, and nothing is sent.
test.skipIf(skip)(
  "a role whose completion was refused HANDOFF_NOT_CURRENT_PHASE is reminded of nothing at the turn ends after it",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const pane = await stallPane(
      setup(),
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

    // Three turns: the completion's, the reply to its refusal, and the Envoy message's.
    expect(pane.turns()).toHaveLength(3);
    expect(pane.completions()).toHaveLength(1);
    expect(pane.toolResults()).toContainEqual(
      expect.objectContaining({
        is_error: true,
        text: expect.stringContaining("HANDOFF_NOT_CURRENT_PHASE"),
      })
    );
    // Each turn's end asked the daemon what the claim owes, and both times it answered nothing.
    expect(pane.owedAnswers()).toEqual([OWES_NOTHING, OWES_NOTHING]);
    await expectRemindedOfNothing(pane);
  },
  COLD_PANE_GUARD_MS
);

// INFRA-3082's tester and reviewer: a role's completion was taken, STALL-2 moved on to testing,
// and then the tester pushed to `legion/STALL-2` from its own checkout and told the implementer
// so on its role topic. The implementer reads the new head and ends its turn.
test.skipIf(skip)(
  "a role whose completion is recorded while another role pushes the head is reminded of nothing and its architect is told nothing",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    let origin = "";
    let pushed = "";
    const pane = await stallPane(
      setup(),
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

    // Four turns: the completion's, the reply to it, and the two of the Envoy message's run.
    expect(pane.turns()).toHaveLength(4);
    expect(pane.completions()).toHaveLength(1);
    // The head moved after the completion was taken: the branch at origin is the other role's
    // commit, and not the one the completion named.
    expect(pushed).not.toBe(pane.pushedTip);
    expect(
      await runTool(await gitBinary(path.dirname(origin)), origin, undefined, [
        "--git-dir",
        origin,
        "rev-parse",
        "refs/heads/legion/STALL-2",
      ])
    ).toBe(pushed);
    // Both runs ended with the daemon asked what the claim owes, and both times it answered
    // nothing: the completion had moved STALL-2 on to testing.
    expect(pane.owedAnswers()).toEqual([OWES_NOTHING, OWES_NOTHING]);
    await expectRemindedOfNothing(pane);
  },
  COLD_PANE_GUARD_MS
);

// INFRA-4337's tester: the daemon moves STALL-2 back to implementing while the tester's turn runs
// (the move a hold, an architect or a review makes), so the owed answer the tester's turn end reads
// is nothing, though it owed its testing phase when the turn began. Then the daemon's card on the
// tester's role topic starts one more turn.
test.skipIf(skip)(
  "a tester the daemon moves out of its phase while in a turn is reminded of nothing at its next turn end, with no handoff_complete call",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const record: StallRecord = { phase: "testing", completionPhase: "testing" };
    const pane = await stallPane(
      setup(),
      [
        [call("bash", { command: "echo ran the suite" })],
        // The move lands while the turn runs, between its two tool calls.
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

    // Four turns: the three of the task's run, and the card's.
    expect(pane.turns()).toHaveLength(4);
    expect(pane.completions()).toEqual([]);
    // The task's run ended after the move, and so did the card's: the daemon was asked at each end,
    // and both times it answered nothing.
    expect(pane.owedAnswers()).toEqual([OWES_NOTHING, OWES_NOTHING]);
    await expectRemindedOfNothing(pane);
  },
  COLD_PANE_GUARD_MS
);

// OSSV-732's reviewer: the reviewer reads the change, finds it wrong and sends STALL-2 back to
// implementing with its own `request_backward_move`, which the daemon takes. It made no
// completion call, and from the move on the daemon answers that it owes nothing.
test.skipIf(skip)(
  "a reviewer whose own request_backward_move moved the issue back is reminded of nothing",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const record: StallRecord = { phase: "reviewing", completionPhase: "reviewing" };
    const pane = await stallPane(
      setup(),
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

    expect(pane.turns()).toHaveLength(3);
    expect(pane.completions()).toEqual([]);
    expect(
      pane.requests
        .filter((request) => request.path === "/legion/v1/phase/backward")
        .map((request) => request.body.to)
    ).toEqual(["implementing"]);
    expect(record.phase).toBe("implementing");
    // The run's end asked the daemon once, after the move, and it answered nothing.
    expect(pane.owedAnswers()).toEqual([OWES_NOTHING]);
    await expectRemindedOfNothing(pane);
  },
  COLD_PANE_GUARD_MS
);
