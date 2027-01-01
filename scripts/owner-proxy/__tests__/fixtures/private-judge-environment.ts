import { join } from "node:path";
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
