import { fileURLToPath } from "node:url";
import { runCommand } from "../../../../skills/owner-proxy/scripts/lib/cli.ts";
import { registerLoopCommands } from "../../../../skills/owner-proxy/scripts/lib/loop-commands.ts";
import { registerOwnerProxyMonitoring } from "../../../../skills/owner-proxy/scripts/lib/monitoring-lifecycle.ts";
import { wakeCommand } from "../../../../skills/owner-proxy/scripts/lib/wake.ts";
import { installHeartbeatTransport } from "./heartbeat-transport.ts";
import { installSourceReportTransport } from "./source-report-transport.ts";

type Request = { args: string[]; env: Record<string, string> };
type Reply = { exit: number; stdout: string };

export function ownerProxyWorker(
  env: Record<string, string>,
  fixture: "heartbeat" | "source-reports"
) {
  let pending: ReturnType<typeof Promise.withResolvers<Reply>> | undefined;
  let ended: Error | undefined;
  const child = Bun.spawn(
    [process.execPath, "--no-install", "--no-env-file", fileURLToPath(import.meta.url), fixture],
    {
      env,
      stderr: "inherit",
      ipc(message: Reply) {
        pending?.resolve(message);
        pending = undefined;
      },
    }
  );
  void child.exited.then((exit) => {
    ended = new Error(`Owner proxy fixture worker exited ${exit}`);
    pending?.reject(ended);
    pending = undefined;
  });
  return {
    [Symbol.dispose]() {
      child.kill();
    },
    async run(args: string[], env: Record<string, string>) {
      if (ended) throw ended;
      if (pending) throw new Error("Owner proxy fixture commands must run in order");
      const response = Promise.withResolvers<Reply>();
      pending = response;
      try {
        child.send({ args, env } satisfies Request);
      } catch (error) {
        pending = undefined;
        throw error;
      }
      const { exit, stdout } = await response.promise;
      if (!stdout) throw new Error(`${args[0]} produced no output`);
      return { exit, output: JSON.parse(stdout) };
    },
  };
}

if (import.meta.main) {
  const fixture = Bun.argv[2];
  if (fixture === "heartbeat") {
    installHeartbeatTransport();
    registerOwnerProxyMonitoring();
  } else if (fixture === "source-reports") installSourceReportTransport();
  else throw new Error("Owner proxy fixture worker needs a transport");
  registerLoopCommands();
  process.on("message", async ({ args, env }: Request) => {
    Object.assign(process.env, env);
    if (fixture === "source-reports") {
      try {
        process.send?.({
          exit: 0,
          stdout: JSON.stringify(await wakeCommand([], args[0])),
        } satisfies Reply);
      } catch (error) {
        process.send?.({
          exit: 1,
          stdout: JSON.stringify({ error: String(error) }),
        } satisfies Reply);
      }
      return;
    }
    process.exitCode = 0;
    const output: string[] = [];
    const log = console.log;
    console.log = (line: string) => output.push(line);
    try {
      await runCommand(args);
      process.send?.({ exit: Number(process.exitCode), stdout: output.join("\n") } satisfies Reply);
    } finally {
      console.log = log;
    }
  });
}
