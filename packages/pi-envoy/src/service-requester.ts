import { readFileSync } from "node:fs";

/**
 * The variable that names, to agent-secrets-helper, the process that asked Oh My Pi's service
 * broker for a service: `<boot id>:<pid>:<start ticks>`. Oh My Pi builds a service's environment
 * from its own process environment, and the broker gives a service whose environment lacks a
 * variable the broker's own value, which is that of the omp that started the broker. Below the
 * broker the helper signs as the session of the process the service's value names
 * (`Registry.Signer`, packages/envoy/internal/cipher/helper/registry.go).
 */
export const SERVICE_REQUESTER_VAR = "OMP_SERVICE_REQUESTER";

/**
 * The value naming this process: this boot's id, its pid and its start time in clock ticks since
 * boot, field 22 of its stat, read from /proc as the helper reads them (`helper.Requester`).
 */
export function serviceRequester(
  read: (path: string) => string = (path) => readFileSync(path, "utf8")
): string {
  const boot = read("/proc/sys/kernel/random/boot_id").trim();
  const stat = read("/proc/self/stat");
  // A process sets its own comm and may put ')' and spaces in it, so the fields after it begin
  // after the last ')'; the start time is the 20th of them.
  const comm = stat.lastIndexOf(")");
  const ticks = comm < 0 ? undefined : stat.slice(comm + 2).split(" ")[19];
  if (boot === "" || boot.includes(":") || ticks === undefined || !/^\d+$/.test(ticks)) {
    throw new Error(
      `/proc names no boot id and start time for this process (boot id ${JSON.stringify(boot)}, start ticks ${JSON.stringify(ticks)})`
    );
  }
  return `${boot}:${process.pid}:${ticks}`;
}

/**
 * Sets `SERVICE_REQUESTER_VAR` in `env` to name this process, over any value it holds: an omp
 * started from another session's shell inherits that session's. Where /proc cannot name the
 * process, the value is "", which the helper refuses, rather than left unset, which would hand
 * the services the broker's value. Off Linux, where neither /proc nor the helper runs, `env` is
 * left as it is. Answers the error that left the value empty.
 */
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
