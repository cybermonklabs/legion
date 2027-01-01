import { afterAll, afterEach, beforeAll } from "bun:test";
import { constants, readFileSync } from "node:fs";
import { chmod, copyFile, symlink } from "node:fs/promises";
import { join } from "node:path";
import { killProcess, processesWhere } from "@legion/test-fixtures/process-end";
import type { LaunchReplayJudge } from "../replay-judge-process";
import type { JudgeWorkerReply } from "./replay-judge-worker";

export function replayJudgeFixture(runtimeDir?: string) {
  const executable = runtimeDir ? join(runtimeDir, "bun") : process.execPath;
  type Result = Awaited<ReturnType<LaunchReplayJudge>>;
  const requests = new Map<number, ReturnType<typeof Promise.withResolvers<Result>>>();
  const attempts = new Set<Promise<unknown>>();
  let nextId = 0;
  let worker: Worker;
  let failed: Error | undefined;
  let draining = false;
  let launched = false;
  const replayId = crypto.randomUUID();
  const marker = `LEGION_REPLAY_JUDGE_FIXTURE=${replayId}`;

  function hasMarker(pid: number) {
    try {
      return readFileSync(`/proc/${pid}/environ`, "utf8").split("\0").includes(marker);
    } catch {
      return false;
    }
  }

  async function drain() {
    draining = true;
    try {
      if (launched || failed) {
        const deadline = performance.now() + 4_000;
        for (;;) {
          const owned = processesWhere(hasMarker);
          for (const child of owned) {
            if (hasMarker(child.pid)) killProcess(child);
          }
          if (requests.size === 0 && owned.length === 0) break;
          if (performance.now() >= deadline) throw new Error("Could not reap the replay judge");
          await Bun.sleep(10);
        }
      }
      await Promise.allSettled(attempts);
      launched = false;
    } finally {
      draining = false;
    }
  }

  beforeAll(async () => {
    if (runtimeDir) {
      await copyFile(process.execPath, executable, constants.COPYFILE_EXCL);
      await chmod(executable, 0o700);
      for (const command of ["timeout", "flock"]) {
        const target = Bun.which(command);
        if (target) await symlink(target, join(runtimeDir, command));
      }
    }
    const ready = Promise.withResolvers<void>();
    worker = new Worker(new URL("./replay-judge-worker.ts", import.meta.url).href);
    worker.onmessage = ({ data }: MessageEvent<JudgeWorkerReply>) => {
      if ("ready" in data) {
        ready.resolve();
        return;
      }
      const reply = requests.get(data.id);
      requests.delete(data.id);
      if ("result" in data) reply?.resolve(data.result);
      else reply?.reject(new Error(data.error));
    };
    worker.onerror = (error) => {
      failed = new Error(error.message);
      ready.reject(failed);
      for (const reply of requests.values()) reply.reject(failed);
      requests.clear();
    };
    await ready.promise;
  });
  afterEach(drain);
  afterAll(async () => {
    try {
      await drain();
    } finally {
      worker?.terminate();
    }
  });

  const launchJudge: LaunchReplayJudge = async (launch) => {
    if (failed) throw failed;
    if (draining) throw new Error("The replay judge fixture is draining the current case");
    const id = ++nextId;
    const reply = Promise.withResolvers<Result>();
    requests.set(id, reply);
    launched = true;
    try {
      const command = runtimeDir ? [executable, ...launch.command.slice(1)] : launch.command;
      const env: NodeJS.ProcessEnv = { ...launch.env, LEGION_REPLAY_JUDGE_FIXTURE: replayId };
      if (runtimeDir) env.PATH = `${runtimeDir}:${launch.env.PATH ?? ""}`;
      worker.postMessage({ id, launch: { ...launch, command, env } });
      return await reply.promise;
    } finally {
      requests.delete(id);
    }
  };
  return <T>(run: (launch: LaunchReplayJudge) => Promise<T>) => {
    const attempt = run(launchJudge);
    attempts.add(attempt);
    const done = () => attempts.delete(attempt);
    void attempt.then(done, done);
    return attempt;
  };
}
