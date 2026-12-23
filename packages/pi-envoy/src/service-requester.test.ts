import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { bindServiceRequester, SERVICE_REQUESTER_VAR, serviceRequester } from "./service-requester";

function readAsTheHelper(value: string | undefined) {
  const parts = (value ?? "").split(":");
  if (parts.length !== 3 || parts[0] === "") return undefined;
  if (!/^\d+$/.test(parts[1]) || Number(parts[1]) <= 0 || !/^\d+$/.test(parts[2])) return undefined;
  return { boot: parts[0], pid: Number(parts[1]), ticks: parts[2] };
}

describe.if(process.platform === "linux")("on Linux", () => {
  test("the value names this process: this boot's id, its pid and its start ticks", () => {
    const named = readAsTheHelper(serviceRequester());
    const boot = readFileSync("/proc/sys/kernel/random/boot_id", "utf8").trim();
    const stat = readFileSync(`/proc/${process.pid}/stat`, "utf8");
    const ticks = /^\d+ \(.*\) \S+(?: \S+){18} (\d+) /.exec(stat)?.[1];
    if (ticks === undefined) throw new Error("the kernel did not report a process start time");
    expect(named).toEqual({ boot, pid: process.pid, ticks });
  });

  test("the value replaces an inherited one, and every other variable stays", () => {
    const env: Record<string, string | undefined> = {
      HOME: "/home/ada",
      [SERVICE_REQUESTER_VAR]: "another-boot:1:1",
    };
    expect(bindServiceRequester(env)).toBeUndefined();
    expect(env).toEqual({ HOME: "/home/ada", [SERVICE_REQUESTER_VAR]: serviceRequester() });
  });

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

test("off Linux the environment is left as it is", () => {
  const env: Record<string, string | undefined> = { [SERVICE_REQUESTER_VAR]: "another-boot:1:1" };
  expect(bindServiceRequester(env, "darwin")).toBeUndefined();
  expect(env).toEqual({ [SERVICE_REQUESTER_VAR]: "another-boot:1:1" });
});
