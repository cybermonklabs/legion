import { dlopen, FFIType } from "bun:ffi";
import { randomUUID } from "node:crypto";
import {
  chmodSync,
  closeSync,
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

function proofPath(sessionID: string): string {
  if (!/^[A-Za-z0-9_-]+$/.test(sessionID)) throw new Error("invalid session id for a proof file");
  return join(process.env.HOME || homedir(), ".omp", "agent", "envoy-proofs", sessionID);
}

let flock: ((fd: number, operation: number) => number) | undefined;
const LOCK_EX = 2;
const LOCK_NB = 4;
const PAUSE = new Int32Array(new SharedArrayBuffer(4));

function withProofLock<T>(path: string, action: () => T): T {
  const directory = dirname(path);
  mkdirSync(directory, { recursive: true, mode: 0o700 });
  const info = lstatSync(directory);
  if (!info.isDirectory()) throw new Error("the registration proof path is not a directory");
  if ((info.mode & 0o777) !== 0o700) chmodSync(directory, 0o700);
  flock ??= dlopen(process.platform === "darwin" ? "/usr/lib/libSystem.B.dylib" : "libc.so.6", {
    flock: { args: [FFIType.i32, FFIType.i32], returns: FFIType.i32 },
  }).symbols.flock;
  // Never unlink the lock: another process could already have opened the same inode. The kernel
  // releases the lock on close and on process exit, even if the process cannot run cleanup.
  const fd = openSync(`${path}.lock`, "a", 0o600);
  try {
    const deadline = performance.now() + 250;
    while (flock(fd, LOCK_EX | LOCK_NB) !== 0) {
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

// The move launcher reads only the raw proof file. The private sidecar keeps the bucket identity
// and revision even after cleanup, so in-flight replies cannot undo a newer registration.
export function registrationProofStore() {
  let held: { sessionID: string; path: string; proof: string } | undefined;
  let started = 0;
  let latest: { sessionID: string; request: number; through: number } | undefined;
  return {
    clear(sessionID: string): void {
      const owned = held;
      if (owned?.sessionID !== sessionID) return;
      withProofLock(owned.path, () => {
        if (read(owned.path) === owned.proof) rmSync(owned.path, { force: true });
      });
      held = undefined;
    },
    begin(
      sessionID: string
    ): (proof: string | undefined, revision: bigint | undefined, bucket?: string) => void {
      const path = proofPath(sessionID);
      const watermark = `${path}.revision`;
      const request = ++started;
      let before: { proof: string | undefined; revision: string | undefined };
      try {
        before = withProofLock(path, () => ({ proof: read(path), revision: read(watermark) }));
      } catch (error) {
        // A local file failure must not prevent the session's registration.
        return () => {
          throw error;
        };
      }
      return (proof, revision, bucket) =>
        withProofLock(path, () => {
          const saved = read(watermark);
          const current = read(path);
          const replaced = before.revision !== saved || before.proof !== current;
          const overlapped = latest?.sessionID === sessionID && request <= latest.through;
          const olderRequest = latest?.sessionID === sessionID && request < latest.request;
          if (revision !== undefined && saved !== undefined) {
            const separator = saved.indexOf("\n");
            const savedBucket = separator < 0 ? undefined : saved.slice(0, separator);
            const savedRevision = BigInt(saved.slice(separator + 1));
            if (savedBucket !== bucket) {
              if (savedBucket === undefined) {
                if (replaced || overlapped) return;
              } else {
                // The server uses UTC RFC3339Nano creation times. Drop the final Z so an
                // exact second sorts before the same second with a fractional part.
                if (bucket === undefined || bucket.slice(0, -1) <= savedBucket.slice(0, -1))
                  return;
              }
            } else if (
              (bucket !== undefined || replaced || overlapped) &&
              revision <= savedRevision
            )
              return;
          } else if (replaced || olderRequest) return;
          if (revision !== undefined)
            replace(watermark, bucket === undefined ? String(revision) : `${bucket}\n${revision}`);
          if (proof === undefined) {
            rmSync(path, { force: true });
            if (held?.sessionID === sessionID) held = undefined;
          } else {
            replace(path, proof);
            held = { sessionID, path, proof };
          }
          latest = { sessionID, request, through: started };
        });
    },
  };
}
