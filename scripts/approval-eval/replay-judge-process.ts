export interface ReplayJudgeLaunch {
  command: string[];
  cwd: string;
  env: NodeJS.ProcessEnv;
  work: string;
  timeoutMs: number;
}

export type LaunchReplayJudge = (launch: ReplayJudgeLaunch) => Promise<{
  out: string;
  err: string;
  code: number;
  signal: string | number | null;
  timedOut: boolean;
}>;

export const spawnReplayJudge: LaunchReplayJudge = async ({
  command,
  cwd,
  env,
  work,
  timeoutMs,
}) => {
  const deadline = performance.now() + timeoutMs;
  const child = Bun.spawn(command, {
    cwd,
    env,
    stdin: new Blob([work]),
    stdout: "pipe",
    stderr: "pipe",
    timeout: timeoutMs,
  });
  const [out, err, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  const signal = child.signalCode;
  return { out, err, code, signal, timedOut: signal !== null && performance.now() >= deadline };
};
