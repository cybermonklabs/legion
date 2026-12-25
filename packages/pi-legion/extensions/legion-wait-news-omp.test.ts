import { afterEach, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import type { LegionOwed } from "@legion/contracts/legion-api";
import {
  call,
  type Cleanup,
  ompNatsGuard,
  runLegionPane,
} from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const { skip, setup } = ompNatsGuard();
const releaseDirectory = temporaryDirectories("legion-wait-result");
const cleanup: Cleanup = [];
afterEach(async () => {
  for (const dispose of cleanup.splice(0).reverse()) await dispose();
});

for (const { role, name, endsWait } of [
  {
    role: "architect",
    name: "an architect's native background result reports news for its declared wait",
    endsWait: true,
  },
  {
    role: "implementer",
    name: "an ordinary worker's native background result leaves its declared wait open",
    endsWait: false,
  },
] as const) {
  test.skipIf(skip)(
    name,
    async () => {
      useRowGuard(60_000);
      const { binary, nats } = setup();
      const releaseDir = releaseDirectory();
      const release = join(releaseDir, "release");
      const issue = "WAIT-1";
      const deadline = new Date(Date.now() + 3_600_000);
      const waitId = "background-result-wait";
      const result = "native-check-finished";
      let declaration: { sessionId: string; wait: NonNullable<LegionOwed["wait"]> } | undefined;
      let standing: LegionOwed["wait"];
      let released = false;
      let resultTurn = false;
      const news: { sessionId: unknown; waitId: unknown }[] = [];

      await runLegionPane(
        binary,
        [
          [
            call("bash", {
              command: `until [ -e '${release}' ] || [ ! -d '${releaseDir}' ]; do sleep 0.2; done; echo '${result}'`,
              async: true,
            }),
          ],
          [
            call("legion", {
              op: "declare_wait",
              waiting_on: "the native check",
              wake_at: deadline.toISOString(),
            }),
          ],
          [{ type: "text", text: "Waiting for the native check." }],
          (request) => {
            const messages = Array.isArray(request.body.messages) ? request.body.messages : [];
            resultTurn = messages.some(
              (message) => message?.role === "user" && JSON.stringify(message).includes(result)
            );
            expect(resultTurn).toBe(true);
            return [{ type: "text", text: "The native check finished." }];
          },
        ],
        {
          name: "wait",
          nats,
          role,
          tree: issue,
          issue,
          env: { LEGION_PROJECT: "wait" },
          prompt: "Start the native check and wait for it.",
          onFrame: (frame) => {
            if (
              released ||
              !("type" in frame) ||
              frame.type !== "agent_end" ||
              !("awaitingAsyncWork" in frame) ||
              frame.awaitingAsyncWork !== true
            )
              return;
            expect(standing?.id).toBe(waitId);
            expect(news).toEqual([]);
            released = true;
            writeFileSync(release, "");
          },
          settledWhen: {
            what: "the turn the parked job's native result started",
            done: () => released && resultTurn,
          },
          answer: (url, body) => {
            if (url.pathname === "/legion/v1/claims/wait") {
              declaration = {
                sessionId: String(body.sessionId),
                wait: {
                  id: waitId,
                  issue,
                  generation: 1,
                  task: "default",
                  kind: "step",
                  position: 3,
                  attempt: 1,
                  claim: String(body.claimToken),
                  waitingOn: "the native check",
                  declaredAt: new Date().toISOString(),
                  wakeAt: deadline.toISOString(),
                  takenEntry: 1,
                },
              };
              standing = declaration.wait;
              return Response.json({ wait: standing });
            }
            if (url.pathname === "/legion/v1/claims/owed") {
              return Response.json({
                owes: true,
                work: "the recorded phase",
                wait: standing,
              });
            }
            if (url.pathname === "/legion/v1/claims/wait-news") {
              news.push({ sessionId: body.sessionId, waitId: body.waitId });
              const ended =
                standing !== undefined &&
                body.waitId === standing.id &&
                body.sessionId === declaration?.sessionId;
              if (ended) standing = undefined;
              return Response.json({ ended });
            }
            return undefined;
          },
        },
        cleanup
      );

      expect(resultTurn).toBe(true);
      expect(news).toEqual(endsWait ? [{ sessionId: declaration?.sessionId, waitId }] : []);
      expect(standing).toEqual(endsWait ? undefined : declaration?.wait);
      expect(Date.now()).toBeLessThan(deadline.getTime());
    },
    60_000
  );
}
