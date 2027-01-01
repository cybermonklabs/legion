import {
  type LaunchReplayJudge,
  type ReplayJudgeLaunch,
  spawnReplayJudge,
} from "../replay-judge-process";

export type JudgeWorkerReply =
  | { ready: true }
  | ({ id: number } & ({ result: Awaited<ReturnType<LaunchReplayJudge>> } | { error: string }));

self.onmessage = ({ data }: MessageEvent<{ id: number; launch: ReplayJudgeLaunch }>) => {
  const { id, launch } = data;
  void spawnReplayJudge(launch).then(
    (result) => postMessage({ id, result } satisfies JudgeWorkerReply),
    (error: unknown) => postMessage({ id, error: String(error) } satisfies JudgeWorkerReply)
  );
};

postMessage({ ready: true } satisfies JudgeWorkerReply);
