import { expect, test } from "bun:test";
import { LegionActivityRequest, type LegionPhase } from "@legion/contracts/legion-api";
import { call, type OmpNatsRun, type Request } from "@legion/pi-shared/test/omp-harness";
import { observeAction } from "@legion/test-fixtures/action-observation";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { settled } from "@legion/test-fixtures/wait";
import { ACTIVITY_ROUTE } from "../test/activity-wakes";
import {
  COLD_PANE_GUARD_MS,
  COMPLETE,
  expectRemindedOfNothing,
  NEVER,
  OWES_NOTHING,
  paneRead,
  QUICK_LIMITS,
  readReminders,
  readValue,
  SETTLED_WITH_NO_WAKE,
  type SettledEntries,
  type SettledNothing,
  STALL_WORK,
  type StallRecord,
  settledStall,
  stallCounts,
  usePhaseStallPane,
  userText,
} from "../test/phase-stall-pane";

const TWO_LIFE_GUARD_MS = 360_000;
const { skip, setup, stallPane } = usePhaseStallPane();

function relaunched(cause: string): string {
  return (
    `Your previous process ended because ${cause}. You were not in a turn then. ` +
    "No result of that work will come to you. Your transcript does not say so. " +
    "Before you start any of that work again, check what it already did."
  );
}

const UPDATE_ROUND = "pod:5b2e9d41-7c3a-4f0e-9a61-2d8c4b7e1f03";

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

const ROLE_MESSAGE_WAKE =
  "Your issue's pod had been released while it was idle, and this wake brought it back. " +
  "Your session, your workspace and any work you had not pushed are as you left them. " +
  "The wake is a message somebody published to your role topic (legion-stall-stall-2-implementer) " +
  "while your pod was gone. Envoy keeps a role message for one hour: a message kept for your role " +
  "reaches this session as an Envoy card that shows kept_at, possibly before this task, unless its " +
  "hour ended before you came back, and Envoy tells its sender when it drops one. " +
  "A message sent with keep: false is not kept, and its sender sends it again.";

const THIS_FILE = "packages/pi-legion/extensions/legion-phase-stall-completed-omp.test.ts";

interface Relaunched extends SettledNothing {
  readonly firstLifePhase: LegionPhase;
}

async function observeRelaunched(run: OmpNatsRun, record: StallRecord): Promise<Relaunched> {
  const pane = await stallPane(run, [COMPLETE, [{ type: "text", text: "Planned STALL-2." }]], {
    role: "planner",
    record,
    env: QUICK_LIMITS,
    settledWhen: SETTLED_WITH_NO_WAKE,
    prompt: "Plan STALL-2.",
  });
  const firstLifePhase = record.phase;

  await pane.resume(
    [
      [call("bash", { command: "jj log -r @- --no-graph -T description" })],
      [{ type: "text", text: "My plan stands, and nothing of planning is open." }],
      NEVER,
    ],
    [relaunched("role planner reports generation 5 exited (code 1)")]
  );
  return { firstLifePhase, settled: settledStall(pane), reads: await readReminders(pane) };
}

test.skipIf(skip)(
  "a finished role relaunched over its transcript is reminded of nothing",
  async () => {
    useRowGuard(TWO_LIFE_GUARD_MS);
    const record: StallRecord = { phase: "planning", completionPhase: "planning" };
    const run = setup();
    const { firstLifePhase, settled, reads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a finished role relaunched over its transcript is reminded of nothing",
      },
      () => observeRelaunched(run, record)
    );
    expect(firstLifePhase).toBe("implementing");

    expect(
      settled.requests.filter((request) => request.path === "/legion/v1/claims/register")
    ).toHaveLength(2);
    expect(settled.turns()).toHaveLength(4);
    expect(settled.completions).toHaveLength(1);
    expect(settled.owedAnswers).toEqual([OWES_NOTHING, OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  TWO_LIFE_GUARD_MS
);

interface Replaced extends SettledNothing {
  readonly firstLifeRequests: readonly Request[];
}

async function observeUpdateRoundReplaced(run: OmpNatsRun): Promise<Replaced> {
  const pane = await stallPane(
    run,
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
  const firstLifeRequests = [...pane.requests];

  await pane.resume(
    [[{ type: "text", text: "STALL-2 stands in testing; nothing of it is mine to do." }], NEVER],
    [relaunched(`the daemon replaced the pod in update round ${UPDATE_ROUND}`)]
  );
  return { firstLifeRequests, settled: settledStall(pane), reads: await readReminders(pane) };
}

test.skipIf(skip)(
  "a role that answered an update round in a phase that is not current runs in the replacement process with no reminder, and its architect gets no notice",
  async () => {
    useRowGuard(TWO_LIFE_GUARD_MS);
    const run = setup();
    const { firstLifeRequests, settled, reads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a role that answered an update round in a phase that is not current runs in the replacement process with no reminder, and its architect gets no notice",
      },
      () => observeUpdateRoundReplaced(run)
    );
    expect(
      firstLifeRequests
        .filter((request) => request.path === "/legion/v1/claims/ready-for-update")
        .map((request) => request.body.round)
    ).toEqual([UPDATE_ROUND]);

    expect(
      settled.requests.filter((request) => request.path === "/legion/v1/claims/register")
    ).toHaveLength(2);
    expect(settled.turns()).toHaveLength(5);
    expect(settled.completions).toHaveLength(1);
    expect(settled.owedAnswers).toEqual([OWES_NOTHING, OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  TWO_LIFE_GUARD_MS
);

async function observeRoleTopicWake(run: OmpNatsRun): Promise<SettledNothing> {
  const pane = await stallPane(
    run,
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
  return { settled: settledStall(pane), reads: await readReminders(pane) };
}

test.skipIf(skip)(
  "a finished role woken by a role-topic message after its accepted completion, holding a task with no phase, is reminded of nothing and its architect is told nothing",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, reads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a finished role woken by a role-topic message after its accepted completion, holding a task with no phase, is reminded of nothing and its architect is told nothing",
      },
      () => observeRoleTopicWake(run)
    );

    expect(settled.turns()).toHaveLength(4);
    expect(settled.completions).toHaveLength(1);
    expect(settled.owedAnswers).toEqual([OWES_NOTHING, OWES_NOTHING, OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  COLD_PANE_GUARD_MS
);

async function observeFinishedPlannerWork(run: OmpNatsRun): Promise<SettledNothing> {
  const pane = await stallPane(
    run,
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
  return { settled: settledStall(pane), reads: await readReminders(pane) };
}

test.skipIf(skip)(
  "a finished planner that ends a turn of work its architect asked for is reminded of nothing",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, reads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a finished planner that ends a turn of work its architect asked for is reminded of nothing",
      },
      () => observeFinishedPlannerWork(run)
    );

    expect(settled.turns()).toHaveLength(4);
    expect(settled.completions).toEqual([]);
    expect(settled.toolResults.map((result) => result.text)).toContainEqual(
      expect.stringContaining("The CI time")
    );
    expect(settled.owedAnswers).toEqual([OWES_NOTHING, OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  COLD_PANE_GUARD_MS
);

const FRESH_LIMITS = { ...QUICK_LIMITS, LEGION_STALL_RESUME_MS: "500" };

interface BootReminder {
  readonly answer: (url: URL, body: Record<string, unknown>) => undefined;
  readonly asked: () => Promise<void>;
  readonly cleared: () => Promise<void>;
}

function bootReminder(): BootReminder {
  const asked = Promise.withResolvers<void>();
  const cleared = Promise.withResolvers<void>();
  let question = false;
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

async function observeFreshOtherPhase(
  run: OmpNatsRun,
  boot: BootReminder
): Promise<SettledNothing> {
  const pane = await stallPane(
    run,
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
  return { settled: settledStall(pane), reads: await readReminders(pane) };
}

test.skipIf(skip)(
  "a fresh session whose record already stands in another role's phase is reminded of nothing at startup or at a later turn end, and its architect is told nothing",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const boot = bootReminder();
    const run = setup();
    const { settled, reads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a fresh session whose record already stands in another role's phase is reminded of nothing at startup or at a later turn end, and its architect is told nothing",
      },
      () => observeFreshOtherPhase(run, boot)
    );

    expect(settled.turns()).toHaveLength(1);
    expect(settled.completions).toEqual([]);
    expect(settled.owedAnswers).toEqual([OWES_NOTHING, OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
    const reports = settled.requests
      .filter((request) => request.path === ACTIVITY_ROUTE)
      .map((request) => request.body);
    expect(reports.at(-1)).toMatchObject({ activity: { phase: { nextReminderAt: null } } });
  },
  COLD_PANE_GUARD_MS
);

interface FreshControl extends SettledEntries {
  readonly phase: LegionPhase;
}

async function observeFreshOwnPhase(
  run: OmpNatsRun,
  boot: BootReminder,
  record: StallRecord
): Promise<FreshControl> {
  const pane = await stallPane(
    run,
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
  return {
    settled: settledStall(pane),
    phase: record.phase,
    phaseEntries: await paneRead(pane.phaseEntries()),
  };
}

test.skipIf(skip)(
  "the control of a fresh session: one whose record stands in its own phase is reminded at startup and at its turn end, and its architect is told",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const boot = bootReminder();
    const owed = { owes: true, work: STALL_WORK };
    const record: StallRecord = { phase: "implementing", completionPhase: "implementing" };
    const run = setup();
    const { settled, phase, phaseEntries } = await observeAction(
      {
        file: THIS_FILE,
        name: "the control of a fresh session: one whose record stands in its own phase is reminded at startup and at its turn end, and its architect is told",
      },
      () => observeFreshOwnPhase(run, boot, record)
    );

    const turns = settled.turns();
    expect(turns).toHaveLength(3);
    expect(userText(turns[0] as Request)).toContain(
      `Your turn ended with ${STALL_WORK} still owed`
    );
    expect(userText(turns[0] as Request)).toContain("repeats at the end of every turn");
    expect(userText(turns[1] as Request).split("repeats at the end of every turn")).toHaveLength(3);
    expect(settled.owedAnswers).toEqual([owed, owed, OWES_NOTHING]);
    expect(settled.completions).toHaveLength(1);
    expect(phase).toBe("testing");
    expect(stallCounts(readValue(phaseEntries)).filter((count) => count !== 0)).toEqual([1, 2]);
    expect(settled.publishes).toHaveLength(1);
  },
  COLD_PANE_GUARD_MS
);
