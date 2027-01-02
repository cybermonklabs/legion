import { describe, expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { delimiter, join } from "node:path";

const marker = "start-twice-report ";

// Each start runs in a process of its own, as in Oh My Pi, where the module is loaded once and
// started once for each session.
function startTwice(env: Record<string, string>) {
  const script = `
    const { createStandInHost } = await import(${JSON.stringify(join(import.meta.dir, "..", "test", "stand-in-host.ts"))});
    const { default: envoyExtension } = await import(${JSON.stringify(join(import.meta.dir, "envoy.ts"))});
    const read = () => ({
      path: process.env.PATH ?? null,
      host: process.env.DISPATCH_HOST ?? null,
      config: process.env.ENVOY_CONFIG_FILE ?? null,
      requester: process.env.OMP_SERVICE_REQUESTER ?? null,
    });
    const loaded = read();
    await envoyExtension(createStandInHost().pi);
    const first = read();
    await envoyExtension(createStandInHost().pi);
    const second = read();
    console.log(${JSON.stringify(marker)} + JSON.stringify({ loaded, first, second }));
    process.exit(0);
  `;
  const hostStub = join(import.meta.dir, "..", "scripts", "role-takeover", "host-stub.ts");
  const run = Bun.spawnSync([process.execPath, "--preload", hostStub, "-e", script], {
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
});
