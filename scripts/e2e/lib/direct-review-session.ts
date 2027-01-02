import { appendFile, rename } from "node:fs/promises";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { setTimeout as delay } from "node:timers/promises";

export type ReviewToolResult = { present: boolean; text: string; error: boolean };
export type ReviewToolCall = (args: unknown) => Promise<ReviewToolResult>;

export async function runReviewTools(
  directory: string,
  call: ReviewToolCall,
  signal: AbortSignal,
  pid: number
) {
  const started = join(directory, "turn-started");
  await Bun.write(`${started}.tmp`, String(pid));
  await rename(`${started}.tmp`, started);
  for (let index = 1; !signal.aborted; index++) {
    const request = join(directory, `request-${index}.json`);
    while (!(await Bun.file(request).exists()) && !signal.aborted) await delay(25);
    if (signal.aborted) break;
    let result: ReviewToolResult;
    try {
      const args = (await Bun.file(request).json()) as { shell?: string };
      if (args.shell !== undefined) {
        const command = Bun.spawn(["/bin/sh", "-c", args.shell], {
          stdin: "ignore",
          stdout: "pipe",
          stderr: "pipe",
        });
        const [exit, stdout, stderr] = await Promise.all([
          command.exited,
          new Response(command.stdout).text(),
          new Response(command.stderr).text(),
        ]);
        result = { present: true, text: stdout + stderr, error: exit !== 0 };
      } else {
        result = await call(args);
      }
    } catch (error) {
      result = { present: false, text: String(error), error: true };
    }
    const file = join(directory, `answer-${index}.json`);
    await Bun.write(`${file}.tmp`, JSON.stringify(result));
    await rename(`${file}.tmp`, file);
  }
}

export async function serveReviewer(directory: string, firstTurn: () => Promise<ReviewToolCall>) {
  const input = createInterface({ input: process.stdin, crlfDelay: Infinity });
  const send = (frame: object) => process.stdout.write(`${JSON.stringify(frame)}\n`);
  const stop = new AbortController();
  let running: Promise<void> | undefined;
  let dialogueError: unknown;
  const dialogue = async () => {
    const call = await firstTurn();
    send({ type: "agent_start" });
    await runReviewTools(directory, call, stop.signal, process.pid);
  };
  try {
    for await (const line of input) {
      const frame = JSON.parse(line) as { id?: string; type: string };
      const response = { type: "response", id: frame.id, command: frame.type, success: true };
      switch (frame.type) {
        case "negotiate_protocol":
          send(response);
          break;
        case "get_state": {
          const isStreaming = running !== undefined;
          send({ ...response, data: { isStreaming } });
          await appendFile(
            join(directory, "host-state.log"),
            `pid=${process.pid} isStreaming=${isStreaming}\n`
          );
          break;
        }
        case "prompt":
          if (running) throw new Error("the retained reviewer already holds a turn");
          send(response);
          running = dialogue().catch(async (error: unknown) => {
            dialogueError = error;
            await Bun.write(join(directory, "driver-error"), String(error));
            input.close();
          });
          break;
        default:
          send({ ...response, success: false, error: `unsupported RPC ${frame.type}` });
      }
    }
  } finally {
    input.close();
    stop.abort();
    await running;
    if (running && dialogueError === undefined) send({ type: "agent_end" });
  }
  if (dialogueError !== undefined) throw dialogueError;
}
