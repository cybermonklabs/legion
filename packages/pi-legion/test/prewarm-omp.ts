import { mkdir, mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { linkOmpNatives } from "@legion/pi-shared/test/omp-natives";
import { keepParseCache, keptParseCache } from "@legion/pi-shared/test/omp-parse-cache";

const DEADLINE_MARGIN_MS = 5_000;
const { LEGION_DEADLINE_END, LEGION_PROOF_DEADLINE_MS } = process.env;
if (!LEGION_PROOF_DEADLINE_MS && LEGION_DEADLINE_END) {
  process.env.LEGION_PROOF_DEADLINE_MS = String(
    Number(LEGION_DEADLINE_END) * 1000 - DEADLINE_MARGIN_MS
  );
}

const binary = process.env.LEGION_TEST_OMP;
if (!binary) throw new Error("Oh My Pi cache setup requires the pinned binary (LEGION_TEST_OMP)");

const home = await mkdtemp(path.join(tmpdir(), "pi-legion-warm-"));
try {
  await mkdir(path.join(home, ".omp", "agent"), { recursive: true });
  await linkOmpNatives(binary, home);
  const probe = Bun.spawn(
    [
      binary,
      "models",
      "anthropic",
      "--json",
      "--kind",
      "all",
      "--no-extensions",
      "-e",
      path.resolve(import.meta.dir, "../../pi-envoy/extensions/envoy.ts"),
      "-e",
      path.resolve(import.meta.dir, "../extensions/legion.ts"),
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
