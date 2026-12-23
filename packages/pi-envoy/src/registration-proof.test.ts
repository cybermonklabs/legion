import { expect, spyOn, test } from "bun:test";
import * as fs from "node:fs";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { registrationProofStore } from "./registration-proof";

const bucket = "2026-01-01T00:00:00Z";

test("a restarted process reads the newer proof and rejects an older reply", async () => {
  const home = mkdtempSync(join(tmpdir(), "registration-order-"));
  const previous = process.env.HOME;
  process.env.HOME = home;
  const session = "ses_registration_race";
  const path = join(home, ".omp", "agent", "envoy-proofs", session);
  const newer = "N".repeat(43);
  try {
    const old = registrationProofStore();
    old.record(session, "A".repeat(43), { revision: 1n, bucket });
    const isolated = Bun.spawn(
      [
        process.execPath,
        "-e",
        `import { registrationProofStore } from ${JSON.stringify(fileURLToPath(new URL("./registration-proof.ts", import.meta.url)))};
       registrationProofStore().record(${JSON.stringify(session)}, ${JSON.stringify(newer)}, { revision: 3n, bucket: ${JSON.stringify(bucket)} });`,
      ],
      { stderr: "inherit", env: { ...process.env, HOME: home } }
    );
    expect(await isolated.exited).toBe(0);
    expect(readFileSync(path, "utf8") === newer).toBe(true);
    old.record(session, "B".repeat(43), { revision: 2n, bucket });
    expect(readFileSync(path, "utf8") === newer).toBe(true);
    expect(registrationProofStore().current(session)).toBe(newer);
  } finally {
    if (previous === undefined) delete process.env.HOME;
    else process.env.HOME = previous;
    rmSync(home, { recursive: true, force: true });
  }
});

test("an ordered proof removal excludes a replacement process until the file is unlinked", () => {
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
           registrationProofStore().record(${JSON.stringify(session)}, "replacement", { revision: 3n, bucket: ${JSON.stringify(bucket)} });
         } catch (error) {
           if (error.message !== "the registration proof lock is unavailable") throw error;
           process.exitCode = 42;
         }`,
      ],
      { stderr: "inherit", env: { ...process.env, HOME: home } }
    ).exitCode;
  try {
    const old = registrationProofStore();
    old.record(session, "old", { revision: 1n, bucket });
    const unlink = fs.rmSync;
    let overlapped: number | undefined;
    const intercepted = spyOn(fs, "rmSync").mockImplementation((target, options) => {
      if (target === path) overlapped = replace();
      return unlink(target, options);
    });
    try {
      old.record(session, undefined, { revision: 2n, bucket });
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
    old.record(session, "old", { revision: 100n, bucket: firstBucket });
    const replacement = registrationProofStore();
    replacement.record(session, "current", { revision: 2n, bucket: secondBucket });
    old.record(session, "stale", { revision: 101n, bucket: firstBucket });
    expect(readFileSync(path, "utf8")).toBe("current");
    replacement.record(session, "next", { revision: 3n, bucket: secondBucket });
    expect(readFileSync(path, "utf8")).toBe("next");
    replacement.record(session, undefined, { revision: 4n, bucket: secondBucket });
    old.record(session, "stale", { revision: 3n, bucket: secondBucket });
    expect(fs.existsSync(path)).toBe(false);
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
    store.record(session, "old", { revision: 101n, bucket });
    expect(readFileSync(path, "utf8")).toBe("old");
    store.record(session, "current", { revision: 2n, bucket: "2026-01-01T00:00:00.000000001Z" });
    expect(readFileSync(path, "utf8")).toBe("current");
  } finally {
    if (previous === undefined) delete process.env.HOME;
    else process.env.HOME = previous;
    rmSync(home, { recursive: true, force: true });
  }
});
