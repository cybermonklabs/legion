import { createHash } from "node:crypto";
import { readFileSync, statSync } from "node:fs";
import { readFile } from "node:fs/promises";
import { basename } from "node:path";

declare const endpoint: string;

export type InputRequest = { read: string } | { filter: string; input: string; timeoutMs: number };
export type InputReply = { text: string } | { error: string };
export type CommandReply = { stdout: string; stderr: string; exit: number };

const argv = Bun.argv.slice(2);

async function input(request: InputRequest): Promise<InputReply> {
  if ("filter" in request) {
    const result = Bun.spawnSync(["jq", "-r", request.filter], {
      stdin: Buffer.from(request.input),
      timeout: request.timeoutMs,
    });
    if (result.exitedDueToTimeout)
      return { error: `jq: timed out after ${request.timeoutMs} ms\n` };
    return result.exitCode === 0
      ? { text: result.stdout.toString() }
      : { error: result.stderr.toString() };
  }
  return {
    text: await (request.read === "-"
      ? new Response(Bun.stdin.stream()).text()
      : readFile(request.read, "utf8")),
  };
}

function script(args: string[]): { path: string; blob: string } | undefined {
  const words = args.filter((arg) => !arg.startsWith("-"));
  const file = words[0] === "run" ? words[1] : words[0];
  if (file === undefined || !statSync(file, { throwIfNoEntry: false })?.isFile()) return undefined;
  let bytes: Buffer;
  try {
    bytes = readFileSync(file);
  } catch {
    return undefined;
  }
  const blob = createHash("sha1").update(`blob ${bytes.length}\0`).update(bytes).digest("hex");
  return { path: file, blob };
}

async function call(): Promise<CommandReply> {
  const socket = new WebSocket(endpoint.replace(/^http:/, "ws:"));
  const { promise, resolve, reject } = Promise.withResolvers<CommandReply>();
  socket.addEventListener("open", () => socket.send(JSON.stringify({ argv })));
  socket.addEventListener("error", () => reject(new Error("cannot connect to command service")));
  socket.addEventListener("close", () =>
    reject(new Error("command service closed the connection"))
  );
  socket.addEventListener("message", async ({ data }) => {
    try {
      const message = JSON.parse(String(data)) as CommandReply | InputRequest;
      if ("exit" in message) resolve(message);
      else {
        const reply = await input(message).catch((error: Error) => ({ error: error.message }));
        socket.send(JSON.stringify(reply));
      }
    } catch (error) {
      reject(error);
    }
  });
  try {
    return await promise;
  } finally {
    socket.close();
  }
}

async function main() {
  if (basename(Bun.argv[1] ?? "") === "bun") {
    const at = new Date().toISOString();
    const ran = script(argv);
    const child = Bun.spawn([process.execPath, ...argv], {
      stdin: "inherit",
      stdout: "inherit",
      stderr: "inherit",
    });
    const exit = await child.exited;
    process.exitCode = exit;
    const response = await fetch(endpoint, {
      method: "POST",
      body: JSON.stringify({ at, argv, exit, ...(ran === undefined ? {} : { script: ran }) }),
    });
    if (!response.ok) throw new Error("cannot record command status");
    return;
  }
  const answer = await call();
  process.stdout.write(answer.stdout);
  process.stderr.write(answer.stderr);
  process.exitCode = answer.exit;
}

try {
  await main();
} catch (error) {
  console.error(error instanceof Error ? error.message : String(error));
  process.exitCode ||= 1;
}
