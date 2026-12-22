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

// One store per extension instance. The move launcher reads only the file of the session it moves.
export function registrationProofStore() {
  let held: { sessionID: string; path: string; proof: string } | undefined;
  let started = 0;
  let latest:
    | { sessionID: string; request: number; through: number; revision: bigint | undefined }
    | undefined;
  const clear = (sessionID: string): void => {
    if (held?.sessionID !== sessionID) return;
    try {
      // A new process may already have replaced the file. Leave its proof alone.
      if (readFileSync(held.path, "utf8") === held.proof) rmSync(held.path, { force: true });
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
    }
    held = undefined;
  };
  const write = (sessionID: string, proof: string): void => {
    const path = proofPath(sessionID);
    const directory = dirname(path);
    mkdirSync(directory, { recursive: true, mode: 0o700 });
    const info = lstatSync(directory);
    if (!info.isDirectory()) throw new Error("the registration proof path is not a directory");
    if ((info.mode & 0o777) !== 0o700) chmodSync(directory, 0o700);
    const temporary = join(directory, `.${randomUUID()}`);
    const fd = openSync(temporary, "wx", 0o600);
    try {
      try {
        writeFileSync(fd, proof);
      } finally {
        closeSync(fd);
      }
      renameSync(temporary, path);
    } catch (error) {
      rmSync(temporary, { force: true });
      throw error;
    }
    held = { sessionID, path, proof };
  };
  return {
    clear,
    begin(sessionID: string): (proof: string | undefined, revision: bigint | undefined) => void {
      const request = ++started;
      return (proof, revision) => {
        if (latest?.sessionID === sessionID && request <= latest.through) {
          // Overlapping registrations can finish in reverse order. Compare their store revisions
          // when both have one; a late proofless answer cannot supersede a newer request's proof.
          if (revision !== undefined && latest.revision !== undefined) {
            if (revision <= latest.revision) return;
          } else if (request < latest.request) return;
        }
        if (proof === undefined) {
          if (latest?.sessionID !== sessionID) {
            // A restart may find the proof file of a process that could not clean up.
            rmSync(proofPath(sessionID), { force: true });
          } else clear(sessionID);
        } else write(sessionID, proof);
        // A request started after the last answer can use a lower revision if the bucket was rebuilt.
        latest = { sessionID, request, through: started, revision };
      };
    },
  };
}
