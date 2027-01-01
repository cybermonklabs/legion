import { constants } from "node:fs";
import { access, chmod, copyFile } from "node:fs/promises";
import { dirname, isAbsolute, join } from "node:path";

type ReplayFetch = (request: Request) => Response | Promise<Response>;
const historyPrefix = "/historical-dispatch/";

export type ReplayDispatchSocket = Awaited<ReturnType<typeof startReplayDispatchSocket>>;

async function stageReplayDispatch(bin: string) {
  const { BUN_RUNNER_RUNFILE_ONLY_REPLAY_DISPATCH: runfile, TEST_SRCDIR: runfiles } = process.env;
  const source =
    runfile && runfiles ? join(runfiles, runfile) : process.env.OWNER_PROXY_REPLAY_DISPATCH_BIN;
  if (!source || !isAbsolute(source)) {
    throw new Error(
      "Set OWNER_PROXY_REPLAY_DISPATCH_BIN to the absolute executable from bazel build //tools/replay-dispatch when running without its Bazel runfile"
    );
  }
  const command = join(bin, "dispatch");
  try {
    await access(source, constants.X_OK);
    await copyFile(source, command, constants.COPYFILE_EXCL);
    await chmod(command, 0o700);
  } catch (cause) {
    throw new Error(`Could not stage the historical Dispatch forwarder from ${source}`, { cause });
  }
}

export async function startReplayDispatchSocket(socket: string) {
  const bin = dirname(socket);
  await stageReplayDispatch(bin);
  const routes = new Map<string, ReplayFetch>();
  const server = Bun.serve({
    unix: socket,
    fetch(request, server) {
      server.timeout(request, 0);
      const path = new URL(request.url).pathname;
      return routes.get(path)?.(request) ?? new Response(null, { status: 404 });
    },
  });
  return {
    socket,
    bin,
    route(serve: (args: string[]) => Promise<unknown>, abandoned: (args: string[]) => void) {
      const path = `${historyPrefix}${crypto.randomUUID()}`;
      const pending = new Set<Promise<Response>>();
      async function answer(request: Request) {
        const signal = request.signal;
        const args = new URLSearchParams(await request.text()).getAll("arg");
        let value: unknown;
        let refusal: string | undefined;
        try {
          value = await serve(args);
        } catch (error) {
          refusal = error instanceof Error ? error.message : String(error);
        }
        if (signal.aborted) abandoned(args);
        if (refusal !== undefined) {
          const header = refusal.replace(/\s+/g, " ").replace(/[^ -~]/gu, encodeURIComponent);
          return new Response(null, { status: 422, headers: { "X-Replay-Refusal": header } });
        }
        const text = typeof value === "string" ? value : JSON.stringify(value);
        return new Response(`${text}\n`);
      }
      routes.set(path, (request) => {
        if (request.method !== "POST") return new Response(null, { status: 405 });
        const reply = answer(request);
        pending.add(reply);
        const done = () => pending.delete(reply);
        void reply.then(done, done);
        return reply;
      });
      return {
        path,
        async close() {
          routes.delete(path);
          await Promise.allSettled(pending);
        },
      };
    },
    releaseRoutes: () => routes.clear(),
    stop: () => server.stop(),
  };
}
