import { describe, expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { delimiter, join } from "node:path";

const marker = "start-twice-report ";

// Each start runs in a process of its own, as in Oh My Pi, where the module is loaded once and
// started once for each session.
function startTwice(env: Record<string, string>, preloads: readonly string[] = []) {
  const script = `
    const { logger } = await import("@oh-my-pi/pi-utils");
    const warnings = [];
    logger.registerLogSink((entry) => {
      if (entry.level === "warn") warnings.push(entry.message);
    });
    const { createStandInHost } = await import(${JSON.stringify(join(import.meta.dir, "..", "test", "stand-in-host.ts"))});
    const { default: envoyExtension } = await import(${JSON.stringify(join(import.meta.dir, "envoy.ts"))});
    const read = () => ({
      path: process.env.PATH ?? null,
      host: process.env.DISPATCH_HOST ?? null,
      config: process.env.ENVOY_CONFIG_FILE ?? null,
      requester: process.env.OMP_SERVICE_REQUESTER ?? null,
    });
    const loaded = { ...read(), warnings: warnings.length };
    await envoyExtension(createStandInHost().pi);
    const first = { ...read(), warnings: warnings.length };
    await envoyExtension(createStandInHost().pi);
    const second = { ...read(), warnings: warnings.length };
    console.log(${JSON.stringify(marker)} + JSON.stringify({ loaded, first, second, warnings }));
    process.exit(0);
  `;
  const hostStub = join(import.meta.dir, "..", "scripts", "role-takeover", "host-stub.ts");
  const preloaded = [hostStub, ...preloads].flatMap((preload) => ["--preload", preload]);
  const run = Bun.spawnSync([process.execPath, ...preloaded, "-e", script], {
    cwd: import.meta.dir,
    env,
    stdout: "pipe",
    stderr: "pipe",
    timeout: 30_000,
  });
  const report = run.stdout
    .toString()
    .split("\n")
    .find((line) => line.startsWith(marker));
  if (run.exitCode !== 0 || report === undefined) {
    throw new Error(`the process that started the extension reported nothing: ${run.stderr}`);
  }
  return JSON.parse(report.slice(marker.length));
}

describe("a second start of the extension in one process", () => {
  test("loading changes nothing; the first start prepares the process and the second adds nothing", () => {
    const home = mkdtempSync(join(tmpdir(), "pi-envoy-start-twice-"));
    try {
      const handed = join(home, "handed.json");
      writeFileSync(handed, "{}\n");
      const inherited = "/usr/bin:/bin";
      const report = startTwice({
        PATH: inherited,
        HOME: home,
        ENVOY_CONFIG_FILE: handed,
        OMP_SERVICE_REQUESTER: "another-boot:1:1",
        BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
      });

      expect(report.loaded).toEqual({
        path: inherited,
        host: null,
        config: handed,
        requester: "another-boot:1:1",
        warnings: 0,
      });
      const bin = join(import.meta.dir, "..", "bin");
      expect(report.first.path).toBe(`${bin}${delimiter}${inherited}`);
      expect(report.first.host).toBe("omp");
      expect(report.first.config).toBe(handed);
      if (process.platform === "linux") {
        const boot = readFileSync("/proc/sys/kernel/random/boot_id", "utf8").trim();
        expect(report.first.requester).toStartWith(`${boot}:`);
      }
      expect(report.second).toEqual(report.first);
    } finally {
      rmSync(home, { recursive: true, force: true });
    }
  });

  test.skipIf(process.platform !== "linux")(
    "where OMP_SERVICE_REQUESTER cannot name the process, the first start warns once and the second does not warn again",
    () => {
      const home = mkdtempSync(join(tmpdir(), "pi-envoy-start-twice-"));
      try {
        const report = startTwice(
          {
            PATH: "/usr/bin:/bin",
            HOME: home,
            OMP_SERVICE_REQUESTER: "another-boot:1:1",
            BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
          },
          [join(import.meta.dir, "..", "test", "proc-without-boot-id.ts")]
        );

        const unnamed = report.warnings.filter((warning: string) =>
          warning.includes("OMP_SERVICE_REQUESTER cannot name this process")
        );
        expect({
          loaded: report.loaded.warnings,
          first: report.first.warnings,
          second: report.second.warnings,
          unnamed: unnamed.length,
          requester: report.second.requester,
        }).toEqual({
          loaded: 0,
          first: report.warnings.length,
          second: report.warnings.length,
          unnamed: 1,
          requester: "",
        });
      } finally {
        rmSync(home, { recursive: true, force: true });
      }
    }
  );
});
