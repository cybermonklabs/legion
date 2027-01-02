import { randomUUID } from "node:crypto";
import {
  chmodSync,
  closeSync,
  existsSync,
  lstatSync,
  mkdirSync,
  openSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { homedir } from "node:os";
import { dirname, join } from "node:path";
import { tryFileLock } from "@legion/envoy-client/file-lock";
import type { RegistrationProofOrder } from "@legion/envoy-client/transport";

function proofPath(sessionID: string): string {
  if (!/^[A-Za-z0-9_-]+$/.test(sessionID)) throw new Error("invalid session id for a proof file");
  return join(process.env.HOME || homedir(), ".omp", "agent", "envoy-proofs", sessionID);
}

const PAUSE = new Int32Array(new SharedArrayBuffer(4));

function withProofLock<T>(path: string, action: () => T): T {
  const directory = dirname(path);
  mkdirSync(directory, { recursive: true, mode: 0o700 });
  const info = lstatSync(directory);
  if (!info.isDirectory()) throw new Error("the registration proof path is not a directory");
  if ((info.mode & 0o777) !== 0o700) chmodSync(directory, 0o700);
  const fd = openSync(`${path}.lock`, "a", 0o600);
  try {
    const deadline = performance.now() + 250;
    while (!tryFileLock(fd)) {
      if (performance.now() >= deadline)
        throw new Error("the registration proof lock is unavailable");
      Atomics.wait(PAUSE, 0, 0, 5);
    }
    return action();
  } finally {
    closeSync(fd);
  }
}

function read(path: string): string | undefined {
  try {
    return readFileSync(path, "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
    return undefined;
  }
}

function replace(path: string, contents: string): void {
  const temporary = join(dirname(path), `.${randomUUID()}`);
  const fd = openSync(temporary, "wx", 0o600);
  try {
    try {
      writeFileSync(fd, contents);
    } finally {
      closeSync(fd);
    }
    renameSync(temporary, path);
  } catch (error) {
    rmSync(temporary, { force: true });
    throw error;
  }
}

export function registrationProofStore() {
  let held: { sessionID: string; proof: string } | undefined;
  return {
    current(sessionID: string): string | undefined {
      if (held?.sessionID === sessionID) return held.proof;
      const path = proofPath(sessionID);
      if (!existsSync(path)) return undefined;
      const proof = withProofLock(path, () => read(path));
      return proof !== undefined && /^[A-Za-z0-9_-]{43}$/.test(proof) ? proof : undefined;
    },
    record(
      sessionID: string,
      proof: string | undefined,
      { revision, bucket }: RegistrationProofOrder
    ): void {
      const path = proofPath(sessionID);
      const watermark = `${path}.revision`;
      withProofLock(path, () => {
        const saved = read(watermark);
        const separator = saved?.indexOf("\n") ?? -1;
        if (saved !== undefined && separator >= 0) {
          const savedBucket = saved.slice(0, separator);
          if (bucket === savedBucket) {
            if (revision <= BigInt(saved.slice(separator + 1))) return;
          } else {
            if (bucket.slice(0, -1) <= savedBucket.slice(0, -1)) return;
          }
        }
        replace(watermark, `${bucket}\n${revision}`);
        if (proof === undefined) {
          rmSync(path, { force: true });
          if (held?.sessionID === sessionID) held = undefined;
        } else {
          replace(path, proof);
          held = { sessionID, proof };
        }
      });
    },
  };
}
