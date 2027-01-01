import { afterAll, afterEach, beforeAll } from "bun:test";
import { join } from "node:path";
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { type ReplayDispatchSocket, startReplayDispatchSocket } from "../replay-dispatch-socket";

type DatedResponse = (request: Request) => Response | Promise<Response>;

export function datedDispatchFixture(prefix: string) {
  const replayName = "replay";
  const directory = temporaryDirectory(prefix, {
    root: socketRoot(`${prefix} socket`, (root) =>
      socketPathRefusal(join(root, `${prefix}-XXXXXX`, "dated-000000"))
    ),
  });
  const native = new Set<() => Promise<void>>();
  let nextSocket = 0;
  let server: ReplayDispatchSocket;
  beforeAll(async () => {
    server = await startReplayDispatchSocket(join(directory, replayName));
  });
  afterEach(async () => {
    server?.releaseRoutes();
    await Promise.all([...native].map((close) => close()));
  });
  afterAll(async () => {
    await server?.stop();
  });
  return {
    get replaySocket() {
      return server;
    },
    open(respond: DatedResponse) {
      const socket = join(directory, `dated-${++nextSocket}`);
      const listener = Bun.serve({ unix: socket, fetch: respond });
      const close = async () => {
        if (native.delete(close)) await listener.stop(true);
      };
      native.add(close);
      return { socket, close };
    },
  };
}
