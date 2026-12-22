import { describe, expect, test } from "bun:test";
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { bindServiceRequester, SERVICE_REQUESTER_VAR, serviceRequester } from "./service-requester";

/** `value` read as the helper's parseRequester reads it (`<boot id>:<pid>:<start ticks>`), or
 *  undefined where the helper takes it for no value. */
function readAsTheHelper(value: string | undefined) {
  const parts = (value ?? "").split(":");
  if (parts.length !== 3 || parts[0] === "") return undefined;
  if (!/^\d+$/.test(parts[1]) || Number(parts[1]) <= 0 || !/^\d+$/.test(parts[2])) return undefined;
  return { boot: parts[0], pid: Number(parts[1]), ticks: parts[2] };
}

describe.if(process.platform === "linux")("on Linux", () => {
  // The helper signs a service under Oh My Pi's service broker as the session of the process its
  // OMP_SERVICE_REQUESTER names, pinned by pid and start ticks on this boot. A shell reads this
  // process's start time apart from the module: field 22 of its stat, as the helper's tests read it
  // (bun's comm holds no space).
  test("the value names this process: this boot's id, its pid and its start ticks", () => {
    const named = readAsTheHelper(serviceRequester());
    const boot = readFileSync("/proc/sys/kernel/random/boot_id", "utf8").trim();
    const ticks = execFileSync("sh", ["-c", `cut -d' ' -f22 /proc/$PPID/stat`], {
      encoding: "utf8",
    }).trim();
    expect(named).toEqual({ boot, pid: process.pid, ticks });
  });

  // An omp started from another session's shell inherits that session's value; its services must
  // carry its own, or the helper signs them as the other session.
  test("the value replaces an inherited one, and every other variable stays", () => {
    const env: Record<string, string | undefined> = {
      HOME: "/home/ada",
      [SERVICE_REQUESTER_VAR]: "another-boot:1:1",
    };
    expect(bindServiceRequester(env)).toBeUndefined();
    expect(env).toEqual({ HOME: "/home/ada", [SERVICE_REQUESTER_VAR]: serviceRequester() });
  });

  // A variable a service's environment lacks takes the broker's own value, so where this process
  // cannot be named the value is set empty, which the helper refuses, and the error says why.
  test("a process /proc cannot name gets an empty value in place of the inherited one", () => {
    const env: Record<string, string | undefined> = { [SERVICE_REQUESTER_VAR]: "another-boot:1:1" };
    const error = bindServiceRequester(env, "linux", () =>
      serviceRequester(() => {
        throw new Error("ENOENT: /proc/sys/kernel/random/boot_id");
      })
    );
    expect(error?.message).toBe("ENOENT: /proc/sys/kernel/random/boot_id");
    expect(env).toEqual({ [SERVICE_REQUESTER_VAR]: "" });
    expect(readAsTheHelper(env[SERVICE_REQUESTER_VAR])).toBeUndefined();
  });

  test("a stat with no start time or a boot id that is no id names nothing", () => {
    const files = (boot: string, stat: string) => (path: string) =>
      path === "/proc/sys/kernel/random/boot_id" ? boot : stat;
    const stat = readFileSync("/proc/self/stat", "utf8");
    expect(() => serviceRequester(files("", stat))).toThrow("boot id");
    expect(() => serviceRequester(files("a:b", stat))).toThrow("boot id");
    expect(() => serviceRequester(files("boot", "123 (bun) S 1 2"))).toThrow("start ticks");
    expect(() => serviceRequester(files("boot", "no comm here"))).toThrow("start ticks");
  });
});

// Off Linux there is no /proc and no helper: the environment is left as it is.
test("off Linux the environment is left as it is", () => {
  const env: Record<string, string | undefined> = { [SERVICE_REQUESTER_VAR]: "another-boot:1:1" };
  expect(bindServiceRequester(env, "darwin")).toBeUndefined();
  expect(env).toEqual({ [SERVICE_REQUESTER_VAR]: "another-boot:1:1" });
});
