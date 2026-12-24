import { readFileSync } from "node:fs";

export const SERVICE_REQUESTER_VAR = "OMP_SERVICE_REQUESTER";

export function serviceRequester(
  read: (path: string) => string = (path) => readFileSync(path, "utf8")
): string {
  const boot = read("/proc/sys/kernel/random/boot_id").trim();
  const stat = read("/proc/self/stat");
  const comm = stat.lastIndexOf(")");
  const ticks = comm < 0 ? undefined : stat.slice(comm + 2).split(" ")[19];
  if (boot === "" || boot.includes(":") || ticks === undefined || !/^\d+$/.test(ticks)) {
    throw new Error(
      `/proc names no boot id and start time for this process (boot id ${JSON.stringify(boot)}, start ticks ${JSON.stringify(ticks)})`
    );
  }
  return `${boot}:${process.pid}:${ticks}`;
}

export function bindServiceRequester(
  env: Record<string, string | undefined> = process.env,
  platform: NodeJS.Platform = process.platform,
  name: () => string = serviceRequester
): Error | undefined {
  if (platform !== "linux") return undefined;
  try {
    env[SERVICE_REQUESTER_VAR] = name();
    return undefined;
  } catch (error) {
    env[SERVICE_REQUESTER_VAR] = "";
    return error instanceof Error ? error : new Error(String(error));
  }
}
