import { afterEach, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import * as path from "node:path";
import {
  type Block,
  type Cleanup,
  call,
  isRequestOf,
  type LegionPaneProgress,
  messageStream,
  ompNatsGuard,
  runLegionPane,
} from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { STOPPED_BEFORE_REQUEST } from "../src/turn-outcome";
import { PANE_ROW_GUARD_MS } from "../test/phase-stall-pane";
import { roleCards } from "../test/role-card";

const { skip, setup } = ompNatsGuard();
const cleanup: Cleanup = [];

afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
});

function outcomes({ requests }: Pick<LegionPaneProgress, "requests">): Record<string, unknown>[] {
  return requests
    .filter((request) => request.path === "/legion/v1/claims/turn-outcome")
    .map((request) => request.body);
}

const resultDirectory = temporaryDirectories("legion-late-result");
const isSubagentRequest = isRequestOf(
  path.resolve(import.meta.dir, "..", "agents", "deep-worker.md")
);
const ROLE_TASK = "Work WAKE-2.";
const RESULT = "LATE-RESULT: the scratch check passed.";

function roleTurnsHoldResult({ turns }: Pick<LegionPaneProgress, "turns">): boolean[] {
  return turns()
    .map((request) => JSON.stringify(request.body.messages))
    .filter((messages) => messages.includes(ROLE_TASK))
    .map((messages) => messages.includes(RESULT));
}

test.skipIf(skip).each<[string, (resultFile: string) => Block]>([
  [
    "a subagent",
    () =>
      call("task", {
        context: "The scratch check of WAKE-2.",
        tasks: [
          {
            name: "DeepWorker",
            agent: "deep-worker",
            task: "Run the scratch check in the workspace and report what it printed.",
            solutionSpace: "one check: the command is given",
          },
        ],
      }),
  ],
  [
    "an async command",
    (resultFile) =>
      call("bash", {
        command: `for _ in $(seq 100); do [ -s '${resultFile}' ] && break; sleep 0.1; done; cat '${resultFile}'`,
        async: true,
      }),
  ],
])(
  "a result after the end of the turn wakes the role: %s",
  async (_work, start) => {
    useRowGuard(PANE_ROW_GUARD_MS);
    const { binary, nats } = setup();
    const resultFile = path.join(resultDirectory(), "result");
    const turnEnded = Promise.withResolvers<void>();
    const run = await runLegionPane(
      binary,
      [
        [start(resultFile)],
        [{ type: "text", text: "The check runs; its result will wake me." }],
        [{ type: "text", text: "The check passed." }],
      ],
      {
        name: "woken",
        nats,
        role: "implementer",
        tree: "WAKE-1",
        issue: "WAKE-2",
        prompt: ROLE_TASK,
        answer: (url, body) =>
          isSubagentRequest({ path: url.pathname, body })
            ? turnEnded.promise.then(
                () =>
                  new Response(messageStream([{ type: "text", text: RESULT }], "msg_subagent"), {
                    headers: { "content-type": "text/event-stream" },
                  })
              )
            : undefined,
        onFrame: (frame) => {
          if (!("type" in frame) || frame.type !== "agent_end") return;
          writeFileSync(resultFile, RESULT);
          turnEnded.resolve();
        },
        settledWhen: {
          what: "a turn that holds the result",
          done: (progress) => roleTurnsHoldResult(progress).includes(true),
        },
      },
      cleanup
    );

    expect(roleTurnsHoldResult(run)).toEqual([false, false, true]);
  },
  60_000
);

test.skipIf(skip)(
  "a run that the cost cap stops before its first request is reported refused, not clean",
  async () => {
    useRowGuard(PANE_ROW_GUARD_MS);
    const { binary, nats } = setup();
    const card = roleCards(cleanup, nats, "legion-capped-cap-2-implementer");
    let ended = 0;
    const run = await runLegionPane(
      binary,
      [[{ type: "text", text: "Understood." }], [{ type: "text", text: "A reply past the cap." }]],
      {
        name: "capped",
        nats,
        role: "implementer",
        tree: "CAP-1",
        issue: "CAP-2",
        providers: [
          { provider: "standin", models: ["standin-model"], usdPerMillionTokens: 1_000_000 },
        ],
        config: ["session:", "  maxCost: 1"],
        prompt: [
          "Work CAP-2.",
          async (requests) => {
            ended = 1;
            await card(requests, "The tester has read the change.");
          },
        ],
        settledWhen: {
          what: "the run's outcome",
          done: (progress) => outcomes(progress).length > ended,
        },
      },
      cleanup
    );

    expect(run.turns()).toHaveLength(1);
    expect(outcomes(run)).toMatchObject([
      { sequence: 1, outcome: "clean" },
      { sequence: 2, outcome: "refused", message: STOPPED_BEFORE_REQUEST, unprompted: true },
    ]);
  },
  60_000
);
