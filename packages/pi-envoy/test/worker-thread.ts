import path from "node:path";
import { Worker } from "node:worker_threads";
import type { WorkerReply, WorkerRequest, WorkerTask } from "./envoy-session-worker";

export interface WorkerThread {
  ask(task: WorkerTask): Promise<string>;
  stop(): Promise<unknown>;
}

export function startWorkerThread(): WorkerThread {
  const worker = new Worker(path.join(import.meta.dir, "envoy-session-worker.ts"));
  let sent = 0;
  return {
    ask(task) {
      const request: WorkerRequest = { ...task, id: ++sent };
      const { promise, resolve, reject } = Promise.withResolvers<string>();
      const answered = (message: WorkerReply): void => {
        if (message.id !== request.id) return;
        stop();
        if ("error" in message) reject(new Error(message.error));
        else resolve(message.address);
      };
      const failed = (error: Error): void => {
        stop();
        reject(error);
      };
      const stop = (): void => {
        worker.off("message", answered);
        worker.off("error", failed);
      };
      worker.on("message", answered);
      worker.on("error", failed);
      worker.postMessage(request);
      return promise;
    },
    stop: () => worker.terminate(),
  };
}
