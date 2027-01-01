import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { Worker } from "node:worker_threads";

export function privateJudgeEnvironment(
  directory: string,
  overrides: NodeJS.ProcessEnv = {}
): NodeJS.ProcessEnv {
  return {
    ...process.env,
    PATH: `${directory}:${process.env.PATH}`,
    XDG_STATE_HOME: join(directory, "state"),
    OWNER_PROXY_OMP: "/bin/false",
    ...overrides,
  };
}

export function runInPrivateJudgeWorker<T>(
  script: string,
  env: NodeJS.ProcessEnv,
  workerData?: unknown
): Promise<T> {
  const { promise, resolve, reject } = Promise.withResolvers<T>();
  const worker = new Worker(
    `import { parentPort, workerData } from "node:worker_threads";\n${script}`,
    { eval: true, env, workerData }
  );
  worker.once("message", resolve);
  worker.once("error", reject);
  worker.once("exit", (code) => reject(new Error(`Private judge worker exited with code ${code}`)));
  return promise;
}

export function stageFixtureProcess(
  command: string[],
  options: { cwd?: string; env: NodeJS.ProcessEnv; timeout?: number }
) {
  const gate = fileURLToPath(new URL("./fixture-process-start.ts", import.meta.url));
  const stagedCommand = command.slice();
  stagedCommand.splice(1, 0, "--preload", gate);
  const child = Bun.spawn(stagedCommand, {
    ...options,
    stdin: "pipe",
    stdout: "pipe",
    stderr: "pipe",
  });
  const completion = Promise.all([
    child.exited,
    new Response(child.stdout).arrayBuffer(),
    new Response(child.stderr).arrayBuffer(),
  ]);
  return {
    start() {
      child.stdin.end();
      return completion;
    },
    async stop() {
      if (child.exitCode === null && child.signalCode === null) child.kill();
      await completion;
    },
  };
}
