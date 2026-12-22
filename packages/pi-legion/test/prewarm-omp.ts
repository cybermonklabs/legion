import { mkdir, mkdtemp, rm } from "node:fs/promises";
import { homedir, tmpdir } from "node:os";
import path from "node:path";
import { linkOmpNatives } from "@legion/pi-shared/test/omp-natives";
import { keepParseCache, keptParseCache } from "@legion/pi-shared/test/omp-parse-cache";

const binary = process.env.LEGION_TEST_OMP;
if (!binary) throw new Error("Oh My Pi cache setup requires the pinned binary (LEGION_TEST_OMP)");

switch (process.argv[2]) {
  case "natives":
    // The controller rig links its disposable profile to the operator's native modules.
    await linkOmpNatives(binary, homedir());
    break;
  case "extensions": {
    // Give each hosted test's separate home the same starting loader cache.
    const home = await mkdtemp(path.join(tmpdir(), "pi-legion-warm-"));
    try {
      await mkdir(path.join(home, ".omp", "agent"), { recursive: true });
      await linkOmpNatives(binary, home);
      const extensions = [
        path.resolve(import.meta.dir, "../../pi-envoy/extensions/envoy.ts"),
        path.resolve(import.meta.dir, "../extensions/legion.ts"),
      ];
      const probe = Bun.spawn(
        [
          binary,
          "models",
          "anthropic",
          "--json",
          "--kind",
          "all",
          "--no-extensions",
          ...extensions.flatMap((file) => ["-e", file]),
        ],
        {
          cwd: home,
          env: {
            HOME: home,
            PATH: "/usr/local/bin:/usr/bin:/bin",
            PI_NOTIFICATIONS: "off",
            PI_NO_TITLE: "1",
            HTTPS_PROXY: "http://127.0.0.1:9",
            NO_PROXY: "127.0.0.1,localhost",
          },
          stdin: "ignore",
          stdout: "ignore",
          stderr: "pipe",
          timeout: 60_000,
        }
      );
      const [code, stderr] = await Promise.all([probe.exited, new Response(probe.stderr).text()]);
      if (code !== 0) throw new Error(`Oh My Pi cache setup exited ${code}: ${stderr}`);
      await keepParseCache(await keptParseCache(binary), home);
    } finally {
      await rm(home, { recursive: true, force: true });
    }
    break;
  }
  default:
    throw new Error("Specify the Oh My Pi cache to prepare: natives or extensions");
}
