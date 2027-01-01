import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { relayDispatch } from "./github-wire-wake-process.fixture.ts";

interface DispatchCall {
  args: string[];
  origin: string;
  run: number;
  stdin: string;
}

type DispatchResult = Awaited<ReturnType<typeof relayDispatch>>;

export async function sendDispatchCall(
  socket: string,
  call: DispatchCall,
  signal: AbortSignal,
  send: typeof fetch
) {
  const response = await send("http://localhost/dispatch", {
    unix: socket,
    method: "POST",
    body: JSON.stringify(call),
    signal,
  });
  if (!response.ok)
    throw new Error(`Dispatch relay rejected the command: ${await response.text()}`);
  return (await response.json()) as DispatchResult;
}

export async function startDispatchRelay() {
  const directory = await mkdtemp(join(tmpdir(), "wire-dispatch-"));
  const socket = join(directory, "relay.sock");
  const child = Bun.spawn([process.execPath, import.meta.path, socket], {
    stdout: "pipe",
    stderr: "pipe",
  });
  const stderr = new Response(child.stderr).text();
  const close = async () => {
    child.kill();
    await child.exited;
    await rm(directory, { recursive: true, force: true });
  };
  try {
    const stdout = child.stdout.getReader();
    try {
      const ready = await stdout.read();
      if (ready.done) throw new Error(`Could not start the Dispatch relay: ${await stderr}`);
      if (Buffer.from(ready.value).toString() !== "ready\n") {
        throw new Error("Unexpected readiness signal from the Dispatch relay");
      }
    } finally {
      stdout.releaseLock();
    }
    return { socket, close };
  } catch (error) {
    await close();
    throw error;
  }
}

if (import.meta.main) {
  const socket = Bun.argv[2];
  if (!socket) throw new Error("The Dispatch relay requires a private socket path");
  Bun.serve({
    unix: socket,
    async fetch(request) {
      if (request.method !== "POST" || new URL(request.url).pathname !== "/dispatch") {
        return new Response(null, { status: 404 });
      }
      const { args, stdin, origin, run } = (await request.json()) as DispatchCall;
      const result = await relayDispatch(
        args,
        () => Promise.resolve(stdin),
        fetch,
        request.signal,
        { origin, run }
      );
      return Response.json(result);
    },
  });
  await Bun.write(Bun.stdout, "ready\n");
}
