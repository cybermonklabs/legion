import { afterEach, expect, test } from "bun:test";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import {
  type Cleanup,
  messageStream,
  newestMessage,
  ompRoot,
  type Rpc,
  resumeId,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { settled } from "@legion/test-fixtures/wait";
import { z } from "zod";

const omp = process.env.LEGION_TEST_OMP;
const skip = omp === undefined && process.env.GITHUB_ACTIONS !== "true";
const cleanup: Cleanup = [];
const tag = "one-authenticated-task-call";
const seed = "Native task fixture journal seed";
const hold = "Native task fixture held prompt";
const task = "Native task fixture exact input";
const barrier = "Native task fixture recovery barrier";
const modelPath = "/anthropic/v1/messages";

const SessionState = z.object({ data: z.object({ sessionId: z.string().min(1) }) });
const InputAnswer = z.object({ session: z.string().min(1), handled: z.literal("prompt") });

afterEach(async () => {
  const errors: unknown[] = [];
  for (const dispose of cleanup.splice(0).reverse()) {
    try {
      await dispose();
    } catch (error) {
      errors.push(error);
    }
  }
  if (errors.length > 0) throw new AggregateError(errors, "native task admission fixture cleanup");
});

async function boot(heldInput: string) {
  if (omp === undefined) throw new Error("LEGION_TEST_OMP must name the pinned host executable");
  const dirs = await ompRoot(omp, "native-task-admission-", cleanup);
  const modelReached = Promise.withResolvers<void>();
  const releaseModel = Promise.withResolvers<void>();
  const inputs: string[] = [];
  let heldOnce = false;
  const { base } = serveStandin(
    cleanup,
    async (url, body) => {
      if (url.pathname !== modelPath) return Response.json({ data: [] });
      const input = newestMessage(body);
      inputs.push(input);
      if (input.includes(heldInput) && !heldOnce) {
        heldOnce = true;
        modelReached.resolve();
        await releaseModel.promise;
      }
      return new Response(
        messageStream([{ type: "text", text: "Fixture answer." }], `msg_${inputs.length}`),
        { headers: { "content-type": "text/event-stream" } }
      );
    },
    { idleTimeout: 0 }
  );
  cleanup.push(async () => releaseModel.resolve());
  await writeStandinProfile(dirs.home, base);
  const injector = join(dirs.root, "native-task-admission.ts");
  await writeFile(
    injector,
    `export default function transport(pi) {
      pi.registerCommand("submit-exact-task", {
        description: "Submit the fixture through Pi's native user input API",
        handler: async (attempt, ctx) => {
          const session = ctx.sessionManager.getSessionId();
          const result = await pi.sendUserInput(${JSON.stringify(task)}, {
            deliverAs: "followUp",
            origin: "outside",
            tag: ${JSON.stringify(tag)},
          });
          await Bun.write(${JSON.stringify(dirs.root)} + "/answer-" + attempt, JSON.stringify({ session, ...result }));
        },
      });
    }`
  );
  const answerFiles = (attempt: string) => Bun.file(join(dirs.root, `answer-${attempt}`));
  const start = (resume?: string) => {
    const replies = new Map<string, (frame: object) => void>();
    const nextEnd = new Set<() => void>();
    const rpc = spawnRpc(
      omp,
      {
        ...dirs,
        extensions: [injector],
        env: {},
        ...(resume === undefined ? {} : { args: ["--resume", resume] }),
        onFrame(frame) {
          if ("type" in frame && frame.type === "agent_end") {
            for (const notify of nextEnd) notify();
            nextEnd.clear();
          }
          if ("type" in frame && frame.type === "response" && "id" in frame) {
            replies.get(String(frame.id))?.(frame);
          }
        },
      },
      cleanup
    );
    const state = async () => {
      const answer = Promise.withResolvers<object>();
      replies.set("native-task-state", answer.resolve);
      rpc.send({ type: "get_state", id: "native-task-state" });
      return SessionState.parse(await settled("Pi session state", Promise.race([answer.promise, rpc.closed]))).data;
    };
    const promptAndFinish = async (message: string) => {
      const end = Promise.withResolvers<void>();
      nextEnd.add(end.resolve);
      rpc.send({ type: "prompt", message });
      await settled(`Pi turn for ${message}`, Promise.race([end.promise, rpc.closed]));
    };
    const submit = async (attempt: string) => {
      const answer = Promise.withResolvers<object>();
      replies.set(`submit-${attempt}`, answer.resolve);
      rpc.send({ type: "prompt", id: `submit-${attempt}`, message: `/submit-exact-task ${attempt}` });
      const result = await settled(`Pi task command ${attempt}`, Promise.race([answer.promise, rpc.closed]));
      expect(result).toMatchObject({ success: true });
      return InputAnswer.parse(await answerFiles(attempt).json());
    };
    return { rpc, state, promptAndFinish, submit };
  };
  const taskRequests = () => inputs.filter((input) => input.includes(task));
  return { dirs, modelReached, releaseModel, inputs, start, taskRequests };
}

async function killHost(rpc: Rpc) {
  process.kill(rpc.pid, "SIGKILL");
  expect(await rpc.exited).toBe(137);
}

test.skipIf(skip)("repeating a tag after same-session process death starts a second model request", async () => {
  const fixture = await boot(task);
  const first = fixture.start();
  const id = (await first.state()).sessionId;
  await first.promptAndFinish(seed);
  expect(await resumeId(fixture.dirs.sessions)).toBe(id);
  const interrupted = first.submit("before-death");
  void interrupted.catch(() => undefined);
  await settled("first exact task at the model", Promise.race([fixture.modelReached.promise, first.rpc.closed]));
  expect(fixture.taskRequests()).toHaveLength(1);
  await killHost(first.rpc);
  fixture.releaseModel.resolve();

  const next = fixture.start(id);
  expect((await next.state()).sessionId).toBe(id);
  expect(await next.submit("after-death")).toEqual({ session: id, handled: "prompt" });
  expect(fixture.taskRequests()).toHaveLength(2);
});

test.skipIf(skip)("a queued native input accepted before process death is absent after same-session restart", async () => {
  const fixture = await boot(hold);
  const first = fixture.start();
  const id = (await first.state()).sessionId;
  await first.promptAndFinish(seed);
  expect(await resumeId(fixture.dirs.sessions)).toBe(id);
  first.rpc.send({ type: "prompt", message: hold });
  await settled("busy Pi at the model", Promise.race([fixture.modelReached.promise, first.rpc.closed]));
  expect(await first.submit("queued")).toEqual({ session: id, handled: "prompt" });
  expect(fixture.taskRequests()).toHaveLength(0);
  await killHost(first.rpc);
  fixture.releaseModel.resolve();

  const next = fixture.start(id);
  expect((await next.state()).sessionId).toBe(id);
  await next.promptAndFinish(barrier);
  expect(fixture.inputs.at(-1)).toContain(barrier);
  expect(fixture.taskRequests()).toHaveLength(0);
});
