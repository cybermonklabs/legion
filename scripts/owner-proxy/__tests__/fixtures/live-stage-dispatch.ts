import { existsSync, writeFileSync } from "node:fs";

export interface LiveStageDispatchRoute {
  paths: string[];
  response: unknown;
  matchesAsOf?: string | true;
  before?: string;
  notBefore?: string;
  requiresFile?: string;
  writeFiles?: { path: string; text: string; once?: boolean }[];
}

function dispatchReply(routes: LiveStageDispatchRoute[], cmd: string[]) {
  const [, command, flag, path] = cmd;
  try {
    if (cmd.length !== 4 || command !== "api" || flag !== "--path" || !path)
      throw new Error(`Unexpected Dispatch command ${JSON.stringify(cmd)}`);
    const asOf = /[?&]as_of=([^&]*)/.exec(path)?.[1] ?? "";
    const before = (cut: string) => asOf !== "" && asOf < cut;
    const route = routes.find(
      (route) =>
        route.paths.some((pattern) =>
          pattern.endsWith("*") ? path.startsWith(pattern.slice(0, -1)) : path === pattern
        ) &&
        (route.matchesAsOf === undefined ||
          (route.matchesAsOf === true ? asOf !== "" : asOf === route.matchesAsOf)) &&
        (route.before === undefined || before(route.before)) &&
        (route.notBefore === undefined || !before(route.notBefore)) &&
        (route.requiresFile === undefined || existsSync(route.requiresFile))
    );
    if (!route) throw new Error(`Unexpected Dispatch route ${path}`);
    for (const file of route.writeFiles ?? []) {
      if (!file.once || !existsSync(file.path)) writeFileSync(file.path, file.text);
    }
    return { code: 0, stdout: `${JSON.stringify(route.response)}\n`, stderr: "" };
  } catch (error) {
    return { code: 1, stdout: "", stderr: `${error}\n` };
  }
}

function stream(text: string): ReadableStream<Uint8Array> {
  return new ReadableStream({
    start(controller) {
      if (text) controller.enqueue(Buffer.from(text));
      controller.close();
    },
  });
}

const serialized = process.env.OWNER_PROXY_LIVE_STAGE_ROUTES;
if (serialized === undefined) throw new Error("Missing live-stage Dispatch fixture");
const routes: LiveStageDispatchRoute[] = JSON.parse(serialized);
const spawn = Bun.spawn;
const fixtureLauncher = process.env.OWNER_PROXY_OMP;
const fixtureModel = process.env.OWNER_PROXY_LIVE_STAGE_MODEL;
Bun.spawn = ((...args: unknown[]) => {
  const options = args[0] as { cmd?: string[] } | string[] | undefined;
  const cmd = Array.isArray(options) ? options : options?.cmd;
  if (
    cmd?.[0] === "timeout" &&
    cmd[1] === "--kill-after=1s" &&
    cmd[2]?.endsWith("s") &&
    fixtureLauncher !== undefined &&
    cmd[3] === fixtureLauncher &&
    cmd[4] === "--model"
  ) {
    const timeout = Math.max(1, Math.round(Number(cmd[2].slice(0, -1)) * 1_000));
    if (Number.isFinite(timeout)) {
      const launch =
        fixtureModel && !cmd.includes("--skills=dispatch-decision-support,using-dispatch")
          ? [process.execPath, fixtureModel]
          : [fixtureLauncher];
      const child = spawn([...launch, ...cmd.slice(4)], {
        ...(args[1] as object),
        timeout,
        killSignal: "SIGTERM",
      });
      const forceKill = setTimeout(() => child.kill("SIGKILL"), timeout + 1_000).unref();
      void child.exited.then(() => clearTimeout(forceKill));
      return child;
    }
  }
  if (cmd?.[0] !== "dispatch") return Reflect.apply(spawn, Bun, args);
  const result = dispatchReply(routes, cmd);
  return {
    exited: Promise.resolve(result.code),
    stdout: stream(result.stdout),
    stderr: stream(result.stderr),
    kill() {},
  };
}) as typeof Bun.spawn;
