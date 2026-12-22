import { expect, test } from "bun:test";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
import { LegionActivityRequest } from "@legion/contracts/legion-api";
import { call, type Request } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary, runTool } from "@legion/test-fixtures/version-control-tools";
import { settled } from "@legion/test-fixtures/wait";
import { ACTIVITY_ROUTE } from "../test/activity-wakes";
import {
  COLD_PANE_GUARD_MS,
  COMPLETE,
  expectRemindedOfNothing,
  NEVER,
  OWES_NOTHING,
  PANE_IDENTITY,
  refuseNotCurrentPhase,
  SETTLED_WITH_NO_WAKE,
  setup,
  skip,
  stallCounts,
  stallPane,
  type StallRecord,
  STALL_WORK,
  TWO_LIFE_GUARD_MS,
  usePhaseStallPane,
  userText,
} from "../test/phase-stall-pane";

usePhaseStallPane();

// Both sides on a real Oh My Pi (dispatch://INFRA-2746/spec#b-r3, #b-r5, #b-r8): a role that owes
// nothing ends its turns with no reminder, and its architect is told nothing, in each shape in
// which INFRA's finished roles were reminded at every turn end. The control is a role
// whose phase is current and whose work is undone: it is still reminded. In every row the stand-in
// daemon answers what the claim owes from its record (`owedOf`), which the row sets and moves as
// the daemon would, and it answers late a read of the issue's record that the pane's own calls do
// not explain (`RECORD_ANSWER_MS`), so a reminder that read the record would show as such a read,
// answered past the owed read's bound as INFRA's daemon answered it.

/** The limits the both-sides rows run on: the reminder after a reminder lasts half a second, and
 * the architect is told at the second reminder of a run, the least the limit takes. So a
 * reminder, a timer's reminder or an architect notice that a row earned would come within a
 * second of the settle that earned it, before the timer that carried it could report its wake
 * cleared (`SETTLED_WITH_NO_WAKE`). */
const QUICK_LIMITS = {
  LEGION_STALL_REMINDER_MS: "500",
  LEGION_STALL_ARCHITECT_AFTER: "2",
};

/** What the daemon tells a role's next process of the let-go that ended its last one while it was
 * in no turn (`RelaunchSentence`, packages/daemon/internal/supervise/relaunch.go): the prompt a
 * role relaunched with no task is given. */
function relaunched(cause: string): string {
  return (
    `Your previous process ended because ${cause}. You were not in a turn then. ` +
    "No result of that work will come to you. Your transcript does not say so. " +
    "Before you start any of that work again, check what it already did."
  );
}

/** The update round the daemon asks STALL-2's roles about: a pod round (`PodRound`,
 * packages/daemon/internal/supervise/machine.go). */
const UPDATE_ROUND = "pod:5b2e9d41-7c3a-4f0e-9a61-2d8c4b7e1f03";

/** The daemon's ask of that round, as it publishes it to each role's topic (`UpdateTask`,
 * packages/daemon/internal/supervise/table.go). */
const UPDATE_ASK = [
  "The daemon must replace the pod that runs this issue's roles. The reasons are: the worker image changed.",
  "",
  `The round is ${UPDATE_ROUND}. The round ends at 2026-11-19T20:30:00Z (UTC). When the round ends, the daemon deletes the pod and the disk. The disk holds your workspace. Only your own push keeps your work. Work that you do not push before the pod goes is lost.`,
  "",
  "If every role answers, the round can end before that moment. The round then ends when no role is in a turn. If a role does not answer, the round still ends at 2026-11-19T20:30:00Z. A turn in progress does not delay that moment.",
  "",
  "This message can arrive while you are in a turn. Do these three steps now:",
  "",
  "1. Push every commit that you want to keep to this issue's branch.",
  `2. Call the \`legion\` tool with op: "ready_for_update" and round: "${UPDATE_ROUND}".`,
  "3. End your turn.",
  "",
  'If your `legion` tool has no "ready_for_update" operation, do step 1 now. Then end your turn. The round ends at 2026-11-19T20:30:00Z whatever you do.',
  "",
  "These things go with the pod when the round ends:",
  "",
  "- The turn that is in progress.",
  "- The background jobs of that turn.",
  "- Each commit and each file that you did not push.",
  "- The pod's test database.",
  "- The pod's caches.",
  "",
  "The daemon starts your process again on the new pod, in this same session. The daemon holds your next task until your process runs again. Do not start new work now.",
].join("\n");

/** The daemon's task for the implementer of STALL-2, released and woken by a message on its role
 * topic (`WakeTask` with `pods.WakeRoleMessage`, packages/daemon/internal/workflow/wake.go, which
 * names the role's claim): a start that names no phase, so it is no work of any phase. */
const ROLE_MESSAGE_WAKE =
  "Your issue's pod had been released while it was idle, and this wake brought it back. " +
  "Your session, your workspace and any work you had not pushed are as you left them. " +
  "The wake is a message somebody published to your role topic (legion-stall-stall-2-implementer) " +
  "while your pod was gone. Envoy keeps a role message for one hour: a message kept for your role " +
  "reaches this session as an Envoy card that shows kept_at, possibly before this task, unless its " +
  "hour ended before you came back, and Envoy tells its sender when it drops one. " +
  "A message sent with keep: false is not kept, and its sender sends it again.";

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

// INFRA-1253's planner, and INFRA-4567's implementer on the other side of the same cause: a role
// whose completion was taken and moved its issue on is relaunched, and its new process ends turns
// in which the issue stands in a phase of another role. The first life completes planning, which
// moves STALL-2 on to implementing. The second is a fresh Oh My Pi over the same transcript
// (`pane.resume`), its claim registered again, which holds the planner's claim while STALL-2
// stands in implementing: the stand-in answers that it owes nothing from that fact alone.
test.skipIf(skip)(
  "a finished role relaunched over its transcript is reminded of nothing",
  async () => {
    useRowGuard(TWO_LIFE_GUARD_MS);
    const record: StallRecord = { phase: "planning", completionPhase: "planning" };
    const pane = await stallPane(
      setup(),
      [COMPLETE, [{ type: "text", text: "Planned STALL-2." }]],
      {
        role: "planner",
        record,
        env: QUICK_LIMITS,
        settledWhen: SETTLED_WITH_NO_WAKE,
        prompt: "Plan STALL-2.",
      }
    );
    expect(record.phase).toBe("implementing");

    await pane.resume(
      [
        [call("bash", { command: "jj log -r @- --no-graph -T description" })],
        [{ type: "text", text: "My plan stands, and nothing of planning is open." }],
        NEVER,
      ],
      [relaunched("role planner reports generation 5 exited (code 1)")]
    );

    // Two processes, each of which registered its claim: the first life and the relaunch.
    expect(
      pane.requests.filter((request) => request.path === "/legion/v1/claims/register")
    ).toHaveLength(2);
    // Four turns: two in each life.
    expect(pane.turns()).toHaveLength(4);
    expect(pane.completions()).toHaveLength(1);
    // Each life's run ended with the daemon asked what the claim owes, and the answer was nothing
    // in both: the first after its completion moved STALL-2 on, the second in a process that had
    // seen no completion at all.
    expect(pane.owedAnswers()).toEqual([OWES_NOTHING, OWES_NOTHING]);
    await expectRemindedOfNothing(pane);
  },
  TWO_LIFE_GUARD_MS
);

// A role whose completion was taken answers the daemon's update round in testing, a phase it does
// not work: it calls `ready_for_update` and ends its turn. The round replaces its process, and the
// replacement, a fresh Oh My Pi over the same transcript, is told of the relaunch and ends its
// turn with no reminder.
test.skipIf(skip)(
  "a role that answered an update round in a phase that is not current runs in the replacement process with no reminder, and its architect gets no notice",
  async () => {
    useRowGuard(TWO_LIFE_GUARD_MS);
    const pane = await stallPane(
      setup(),
      [
        COMPLETE,
        [{ type: "text", text: "Completed STALL-2." }],
        [
          {
            type: "tool_use",
            name: "legion",
            input: { op: "ready_for_update", round: UPDATE_ROUND },
          },
        ],
        [{ type: "text", text: "Everything of mine is pushed, and the daemon has my answer." }],
      ],
      {
        env: QUICK_LIMITS,
        settledWhen: SETTLED_WITH_NO_WAKE,
        prompt: ["Implement STALL-2.", (scene) => scene.roleMessage(UPDATE_ASK)],
      }
    );
    expect(
      pane.requests
        .filter((request) => request.path === "/legion/v1/claims/ready-for-update")
        .map((request) => request.body.round)
    ).toEqual([UPDATE_ROUND]);

    await pane.resume(
      [[{ type: "text", text: "STALL-2 stands in testing; nothing of it is mine to do." }], NEVER],
      [relaunched(`the daemon replaced the pod in update round ${UPDATE_ROUND}`)]
    );

    expect(
      pane.requests.filter((request) => request.path === "/legion/v1/claims/register")
    ).toHaveLength(2);
    // Five turns: the completion's run, the update ask's run, and the replacement's one turn.
    expect(pane.turns()).toHaveLength(5);
    expect(pane.completions()).toHaveLength(1);
    // The answer to the round ended its turn in the wait the daemon ends, which asks nothing. The
    // completion's run and the replacement's turn each ended with the daemon asked, and both
    // times it answered nothing.
    expect(pane.owedAnswers()).toEqual([OWES_NOTHING, OWES_NOTHING]);
    await expectRemindedOfNothing(pane);
  },
  TWO_LIFE_GUARD_MS
);

// INFRA-4567's implementer: its completion is taken and moves STALL-2 on to testing, and just
// after it a message on its role topic wakes it, as a released role's pod is woken: the kept
// message reaches the session as an Envoy card, and then the daemon's wake task arrives as a
// user message, a task that names no phase.
test.skipIf(skip)(
  "a finished role woken by a role-topic message after its accepted completion, holding a task with no phase, is reminded of nothing and its architect is told nothing",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const pane = await stallPane(
      setup(),
      [
        COMPLETE,
        [{ type: "text", text: "Completed STALL-2." }],
        [{ type: "text", text: "Noted: the tester has STALL-2." }],
        [{ type: "text", text: "Nothing of STALL-2 is mine to do now." }],
        NEVER,
      ],
      {
        env: QUICK_LIMITS,
        settledWhen: SETTLED_WITH_NO_WAKE,
        prompt: [
          "Implement STALL-2.",
          (scene) => scene.roleMessage("Thank you for the change: the tester has STALL-2 now."),
          ROLE_MESSAGE_WAKE,
        ],
      }
    );

    // Four turns: the completion's run, the card's and the wake task's.
    expect(pane.turns()).toHaveLength(4);
    expect(pane.completions()).toHaveLength(1);
    // Each of the three runs ended with the daemon asked, and each time it answered nothing.
    expect(pane.owedAnswers()).toEqual([OWES_NOTHING, OWES_NOTHING, OWES_NOTHING]);
    await expectRemindedOfNothing(pane);
  },
  COLD_PANE_GUARD_MS
);

// INFRA-4011's planner: STALL-2 stands in implementing, long past its planning. The planner is
// relaunched with no task, and then its architect asks it on its role topic for a piece of work:
// it runs real tool calls and ends the turn.
test.skipIf(skip)(
  "a finished planner that ends a turn of work its architect asked for is reminded of nothing",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const pane = await stallPane(
      setup(),
      [
        [{ type: "text", text: "My plan stands, and nothing of planning is open." }],
        [
          call("bash", {
            command: "printf '%s\\n' 'The parser change' 'The CI time' > plan-risks.md",
          }),
        ],
        [call("bash", { command: "cat plan-risks.md" })],
        [{ type: "text", text: "Wrote the plan's two open risks to plan-risks.md." }],
        NEVER,
      ],
      {
        role: "planner",
        record: { phase: "implementing", completionPhase: "planning" },
        env: QUICK_LIMITS,
        settledWhen: SETTLED_WITH_NO_WAKE,
        prompt: [
          relaunched("role planner reports generation 5 exited (code 1)"),
          (scene) =>
            scene.roleMessage(
              "From the architect: write the plan's two open risks to plan-risks.md for the implementer."
            ),
        ],
      }
    );

    // Four turns: the relaunch's, and the three of the architect's request.
    expect(pane.turns()).toHaveLength(4);
    expect(pane.completions()).toEqual([]);
    expect(pane.toolResults().map((result) => result.text)).toContainEqual(
      expect.stringContaining("The CI time")
    );
    expect(pane.owedAnswers()).toEqual([OWES_NOTHING, OWES_NOTHING]);
    await expectRemindedOfNothing(pane);
  },
  COLD_PANE_GUARD_MS
);

/** The both-sides limits with the resume reminder every phase worker's boot arms
 * (`armResumeReminder`) due half a second after the boot, so the fresh-session rows below see it
 * come due and ask the daemon before anything else reaches the session. */
const FRESH_LIMITS = { ...QUICK_LIMITS, LEGION_STALL_RESUME_MS: "500" };

/**
 * The boot's resume reminder of a fresh session, which the fresh-session rows watch through the
 * stand-in (`answer`). `asked` waits for the first `POST /legion/v1/claims/owed` the pane makes:
 * nothing else asks the daemon what the claim owes before the session's first turn ends, so that
 * question is the boot's. `cleared` waits, after that question, for an activity report that names
 * no reminder wake, read through the contract's own parse (`LegionActivityRequest`), as
 * `wakeReportsAfter` reads it: the report the reminder sends once its check decided not to remind
 * (`wakeChanged`). A report the contract does not describe fails `cleared` at once, naming it.
 * Neither starts a turn, so a row's step goes on to start one.
 */
function bootReminder(): {
  readonly answer: (url: URL, body: Record<string, unknown>) => undefined;
  readonly asked: () => Promise<void>;
  readonly cleared: () => Promise<void>;
} {
  const asked = Promise.withResolvers<void>();
  const cleared = Promise.withResolvers<void>();
  let question = false;
  // A row that waits on `asked` alone leaves `cleared` unread: its failure is still `cleared`'s
  // to give the row that reads it, and no rejection goes unhandled.
  cleared.promise.catch(() => undefined);
  return {
    answer: (url, body) => {
      if (url.pathname === "/legion/v1/claims/owed") {
        question = true;
        asked.resolve();
      }
      if (question && url.pathname === ACTIVITY_ROUTE) {
        const report = LegionActivityRequest.safeParse(body);
        if (!report.success) {
          cleared.reject(
            new Error(`an activity report the contract does not describe: ${report.error.message}`)
          );
        } else if (report.data.activity.phase.nextReminderAt === null) {
          cleared.resolve();
        }
      }
      return undefined;
    },
    asked: () =>
      settled("the boot's resume reminder to ask the daemon what the claim owes", asked.promise),
    cleared: () =>
      settled(
        "the boot's resume reminder to report, after its question, that it armed no reminder wake",
        cleared.promise
      ),
  };
}

// L12, which INFRA-3118's architect asked for
// (dispatch://INFRA-2746/comment/6332db57-454d-4ea4-9237-0b3ad7efb0c8): a fresh implementer
// session, started with no transcript and no completion of its own, while the stand-in daemon's
// record of STALL-2 already stands in testing, a phase of another role. The resume reminder its
// boot arms comes due first, asks the daemon and decides not to remind; then a message on its role
// topic starts a turn, which ends with no completion. The control after it is the same pane while
// the record stands in implementing, so the stand-in answers that the claim owes.
test.skipIf(skip)(
  "a fresh session whose record already stands in another role's phase is reminded of nothing at startup or at a later turn end, and its architect is told nothing",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const boot = bootReminder();
    const pane = await stallPane(
      setup(),
      [[{ type: "text", text: "STALL-2 stands in testing; nothing of it is mine to do." }], NEVER],
      {
        record: { phase: "testing", completionPhase: "implementing" },
        env: FRESH_LIMITS,
        settledWhen: SETTLED_WITH_NO_WAKE,
        answer: boot.answer,
        prompt: [
          async (scene) => {
            await boot.cleared();
            await scene.roleMessage("The tester has STALL-2 and runs its tests now.");
          },
        ],
      }
    );

    // One turn, the role message's: the boot's reminder started none.
    expect(pane.turns()).toHaveLength(1);
    expect(pane.completions()).toEqual([]);
    // The boot's reminder and the turn's end each asked the daemon what the claim owes, and both
    // times it answered nothing.
    expect(pane.owedAnswers()).toEqual([OWES_NOTHING, OWES_NOTHING]);
    await expectRemindedOfNothing(pane);
    // No reminder wake is left armed: the session's last activity report names none.
    const reports = pane.requests
      .filter((request) => request.path === ACTIVITY_ROUTE)
      .map((request) => request.body);
    expect(reports.at(-1)).toMatchObject({ activity: { phase: { nextReminderAt: null } } });
  },
  COLD_PANE_GUARD_MS
);

// L12's control: the same fresh implementer session while the stand-in's record stands in
// implementing, its own phase, so the daemon answers that the claim owes. The boot's reminder puts
// the owed work in front of the worker and starts a turn, the end of that turn reminds it again
// and tells its architect at that second reminder, and its completion then moves STALL-2 on to
// testing, after which nothing is owed and the reminding stops.
test.skipIf(skip)(
  "the control of a fresh session: one whose record stands in its own phase is reminded at startup and at its turn end, and its architect is told",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const boot = bootReminder();
    const owed = { owes: true, work: STALL_WORK };
    const record: StallRecord = { phase: "implementing", completionPhase: "implementing" };
    const pane = await stallPane(
      setup(),
      [
        [{ type: "text", text: "Reading STALL-2." }],
        COMPLETE,
        [{ type: "text", text: "Completed STALL-2." }],
        NEVER,
      ],
      {
        record,
        env: FRESH_LIMITS,
        settledWhen: SETTLED_WITH_NO_WAKE,
        answer: boot.answer,
        prompt: [() => boot.asked()],
      }
    );

    // Three turns: the boot's reminder's, the turn-end reminder's, and the reply to the
    // completion's tool result.
    const turns = pane.turns();
    expect(turns).toHaveLength(3);
    expect(userText(turns[0] as Request)).toContain(
      `Your turn ended with ${STALL_WORK} still owed`
    );
    expect(userText(turns[0] as Request)).toContain("repeats at the end of every turn");
    // Each turn carries the whole conversation, so the second turn's holds both reminders.
    expect(userText(turns[1] as Request).split("repeats at the end of every turn")).toHaveLength(3);
    expect(pane.owedAnswers()).toEqual([owed, owed, OWES_NOTHING]);
    expect(pane.completions()).toHaveLength(1);
    expect(record.phase).toBe("testing");
    expect(stallCounts(await pane.phaseEntries()).filter((count) => count !== 0)).toEqual([1, 2]);
    // The architect was told at the second reminder, the threshold these limits set.
    expect(pane.publishes()).toHaveLength(1);
  },
  COLD_PANE_GUARD_MS
);
