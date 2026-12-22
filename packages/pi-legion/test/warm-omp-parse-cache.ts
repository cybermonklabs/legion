import { mkdir, mkdtemp, rm, stat } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { linkOmpNatives } from "@legion/pi-shared/test/omp-natives";
import { keepParseCache, keptParseCache } from "@legion/pi-shared/test/omp-parse-cache";

const binary = process.env.LEGION_TEST_OMP;
if (!binary) throw new Error("The pinned Oh My Pi binary is required to seed its parse cache");
const home = await mkdtemp(path.join(tmpdir(), "pi-legion-warm-"));
try {
  await mkdir(path.join(home, ".omp", "agent"), { recursive: true });
  await linkOmpNatives(binary, home);
  const kept = await keptParseCache(binary);
  // Explicit extensions load even without discovery, as in the real model registry test.
  const extensions = process.argv.slice(2).flatMap((file) => ["-e", path.resolve(file)]);
  const probe = Bun.spawn(
    [binary, "models", "anthropic", "--json", "--kind", "all", "--no-extensions", ...extensions],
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
  if (code !== 0) throw new Error(`Oh My Pi cache warm-up exited ${code}: ${stderr}`);
  await keepParseCache(kept, home);
  console.log(`Oh My Pi parse cache: ${(await stat(kept)).size} bytes`);
} finally {
  await rm(home, { recursive: true, force: true });
}
