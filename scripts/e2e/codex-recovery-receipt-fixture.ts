import assert from "node:assert/strict";
import { appendFileSync, existsSync, renameSync as nativeRenameSync } from "node:fs";
import { readFile, rename as nativeRename, writeFile as nativeWriteFile } from "node:fs/promises";
import { basename, dirname, join } from "node:path";
import { list, now, object, parseJSON } from "./codex-recovery-io.ts";

export { mkdir, readFile, rmdir, unlink } from "node:fs/promises";
export { unlinkSync } from "node:fs";

const work = process.env.CODEX_INTEGRATION_WORK;
const request = parseJSON(process.env.CODEX_RECOVERY_HOOK_REQUEST ?? "null");
assert(typeof work === "string" && work.startsWith("/") && process.env.CODEX_INTEGRATION_SCENARIO === "expires-receipt");
assert(object(request) && request.work === work && typeof request.deadline === "number" && Number.isFinite(request.deadline));
const deadline = request.deadline;
const directory = join(work, "staging");
const receipt = join(directory, "cleanup.json");
const trace = join(work, "calls.jsonl");

function note(row: object): void {
  appendFileSync(trace, `${JSON.stringify(row)}\n`, { mode: 0o600 });
}

export const writeFile: typeof nativeWriteFile = async (path, data, options) => {
  const started = now();
  await nativeWriteFile(path, data, options);
  if (typeof path !== "string" || dirname(path) !== directory || !basename(path).startsWith(".")) return;
  const candidate = parseJSON(await readFile(path));
  if (!object(candidate) || candidate.issue !== "TEST-1" || candidate.status !== "backlog" || candidate.last_seq !== 202
    || !list(candidate.pulls) || candidate.pulls.length !== 0 || !list(candidate.branches) || candidate.branches.length !== 0
    || typeof candidate.at !== "string") return;
  const temp = basename(path);
  const written = now();
  note({ action: "receipt-temp-written", temp, started, written, deadline });
  while (now() <= deadline) await Bun.sleep(Math.max(1, Math.ceil((deadline - now()) * 1000)));
  note({ action: "receipt-temp-released", temp, released: now(), deadline, tempExists: existsSync(path), receiptExists: existsSync(receipt) });
};

export const rename: typeof nativeRename = async (source, destination) => {
  if (destination === receipt) note({ action: "receipt-publish-attempt", at: now(), deadline });
  await nativeRename(source, destination);
};

export const renameSync: typeof nativeRenameSync = (source, destination) => {
  if (destination === receipt) note({ action: "receipt-publish-attempt", at: now(), deadline });
  nativeRenameSync(source, destination);
};
