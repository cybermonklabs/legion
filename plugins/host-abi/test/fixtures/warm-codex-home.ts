import { mkdirSync } from "node:fs";
import { join } from "node:path";

const home = process.argv[2];
if (!home) {
  process.stderr.write("warm-codex-home: usage: warm-codex-home.ts <codex home>\n");
  process.exit(2);
}

const codexBin = process.env.CODEX_BIN || process.env.LEGION_TEST_CODEX || Bun.which("codex");
if (!codexBin) {
  process.stderr.write(
    "warm-codex-home: no Codex binary in CODEX_BIN, LEGION_TEST_CODEX or PATH\n"
  );
  process.exit(2);
}

mkdirSync(home, { recursive: true });
const driver = Bun.spawn(["bun", "run", join(import.meta.dir, "codex-driver.ts")], {
  env: {
    ...process.env,
    CODEX_BIN: codexBin,
    CODEX_HOME: home,
    CODEX_DRIVER_TIMEOUT_MS: "15000",
    CODEX_DRIVER_EXPECTED_FILES: "",
  },
  stdout: "pipe",
  stderr: "inherit",
});
const line = (await new Response(driver.stdout).text()).trim().split("\n")[0] ?? "";
const exitCode = await driver.exited;
const result = line === "" ? {} : JSON.parse(line);
if (result.error || exitCode !== 0 || line === "") {
  process.stderr.write(
    `warm-codex-home: ${result.error ?? `codex-driver exited ${exitCode} with no result`}\n`
  );
  process.exit(1);
}
