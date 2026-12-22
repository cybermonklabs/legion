import { expect, spyOn, test } from "bun:test";
import * as fs from "node:fs";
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

test("cleanup excludes a replacement process between reading and unlinking a proof", () => {
  const home = mkdtempSync(join(tmpdir(), "registration-cleanup-"));
  const previous = process.env.HOME;
  process.env.HOME = home;
  const session = "ses_registration_cleanup";
  const path = join(home, ".omp", "agent", "envoy-proofs", session);
  const replace = () =>
    Bun.spawnSync(
      [
        process.execPath,
        "-e",
        `import { registrationProofStore } from ${JSON.stringify(fileURLToPath(new URL("./registration-proof.ts", import.meta.url)))};
         try {
           registrationProofStore().begin(${JSON.stringify(session)})("replacement", 2n);
         } catch (error) {
           if (error.message !== "the registration proof lock is unavailable") throw error;
           process.exitCode = 42;
         }`,
      ],
      { stderr: "inherit", env: { ...process.env, HOME: home } }
    ).exitCode;
  try {
    const old = registrationProofStore();
    old.begin(session)("old", 1n);
    const unlink = fs.rmSync;
    let overlapped: number | undefined;
    const intercepted = spyOn(fs, "rmSync").mockImplementation((target, options) => {
      if (target === path) overlapped = replace();
      return unlink(target, options);
    });
    try {
      old.clear(session);
    } finally {
      intercepted.mockRestore();
    }
    // Only retry a replacement that was excluded by cleanup. A replacement that
    // was allowed through while cleanup was unlinking must already be on disk.
    if (overlapped === 42) expect(replace()).toBe(0);
    else expect(overlapped).toBe(0);
    expect(fs.existsSync(path) && readFileSync(path, "utf8")).toBe("replacement");
  } finally {
    if (previous === undefined) delete process.env.HOME;
    else process.env.HOME = previous;
    rmSync(home, { recursive: true, force: true });
  }
});

test("an overlapping reply from the old bucket cannot overwrite a reset revision", () => {
  const home = mkdtempSync(join(tmpdir(), "registration-reset-"));
  const previous = process.env.HOME;
  process.env.HOME = home;
  const session = "ses_registration_reset";
  const path = join(home, ".omp", "agent", "envoy-proofs", session);
  const firstBucket = "2026-01-01T00:00:00Z";
  const secondBucket = "2026-01-01T00:00:00.000000001Z";
  try {
    const old = registrationProofStore();
    old.begin(session)("old", 100n, firstBucket);
    const delayed = old.begin(session);
    const replacement = registrationProofStore();
    replacement.begin(session)("current", 2n, secondBucket);
    delayed("stale", 101n, firstBucket);
    expect(readFileSync(path, "utf8")).toBe("current");
    replacement.begin(session)("next", 3n, secondBucket);
    expect(readFileSync(path, "utf8")).toBe("next");
  } finally {
    if (previous === undefined) delete process.env.HOME;
    else process.env.HOME = previous;
    rmSync(home, { recursive: true, force: true });
  }
});

test("a reply from a newer bucket replaces an overlapping reply with a higher revision", () => {
  const home = mkdtempSync(join(tmpdir(), "registration-reset-"));
  const previous = process.env.HOME;
  process.env.HOME = home;
  const session = "ses_registration_reset";
  const path = join(home, ".omp", "agent", "envoy-proofs", session);
  try {
    const store = registrationProofStore();
    const olderReply = store.begin(session);
    const newerReply = store.begin(session);
    olderReply("old", 101n, "2026-01-01T00:00:00Z");
    expect(readFileSync(path, "utf8")).toBe("old");
    newerReply("current", 2n, "2026-01-01T00:00:00.000000001Z");
    expect(readFileSync(path, "utf8")).toBe("current");
  } finally {
    if (previous === undefined) delete process.env.HOME;
    else process.env.HOME = previous;
    rmSync(home, { recursive: true, force: true });
  }
});
