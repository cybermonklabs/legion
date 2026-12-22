import { expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { registrationProofStore } from "./registration-proof";

test("another process's newer registration survives a delayed reply and old-process cleanup", async () => {
  const home = mkdtempSync(join(tmpdir(), "registration-order-"));
  const previous = process.env.HOME;
  process.env.HOME = home;
  const session = "ses_registration_race";
  const path = join(home, ".omp", "agent", "envoy-proofs", session);
  const newer = "N".repeat(43);
  try {
    const old = registrationProofStore();
    old.begin(session)("A".repeat(43), 1n);
    const delayed = old.begin(session);
    const isolated = Bun.spawn(
      [
        process.execPath,
        "-e",
        `import { registrationProofStore } from ${JSON.stringify(fileURLToPath(new URL("./registration-proof.ts", import.meta.url)))};
       registrationProofStore().begin(${JSON.stringify(session)})(${JSON.stringify(newer)}, 3n);`,
      ],
      { stderr: "inherit", env: { ...process.env, HOME: home } }
    );
    expect(await isolated.exited).toBe(0);
    expect(readFileSync(path, "utf8") === newer).toBe(true);
    delayed("B".repeat(43), 2n);
    expect(readFileSync(path, "utf8") === newer).toBe(true);
    old.clear(session);
    expect(readFileSync(path, "utf8") === newer).toBe(true);
  } finally {
    if (previous === undefined) delete process.env.HOME;
    else process.env.HOME = previous;
    rmSync(home, { recursive: true, force: true });
  }
});
