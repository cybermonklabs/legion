import { readdir, readFile, stat } from "node:fs/promises";
import { dirname, join } from "node:path";
import { isDescendantOf } from "./peer-check";
import { HOST_ABI_POINTER_PREFIX, HOST_ABI_POINTER_SUFFIX } from "./types";

function parsePointerPid(filename: string): number | undefined {
  if (!filename.startsWith(HOST_ABI_POINTER_PREFIX)) return undefined;
  if (!filename.endsWith(HOST_ABI_POINTER_SUFFIX)) return undefined;
  const pidStr = filename.slice(
    HOST_ABI_POINTER_PREFIX.length,
    filename.length - HOST_ABI_POINTER_SUFFIX.length
  );
  if (!/^[1-9][0-9]*$/.test(pidStr)) return undefined;
  return Number(pidStr);
}

/**
 * Find the validated pointer file for the ancestor host in a single directory.
 *
 * Scans `dir` for `host-abi.<pid>.pointer` files with a canonical PID that is
 * an ancestor of this process, then checks that the pointer's content names a
 * live Unix domain socket. Returns the pointer file path, not the socket path.
 */
export async function findHostAbiPointerFile(dir: string): Promise<string | undefined> {
  let entries: string[];
  try {
    entries = await readdir(dir);
  } catch {
    return undefined;
  }
  for (const entry of entries) {
    const pid = parsePointerPid(entry);
    if (pid === undefined) continue;
    if (!isDescendantOf(process.pid, pid)) continue;
    const pointerPath = join(dir, entry);
    const socket = await readPointer(pointerPath);
    if (socket !== undefined) return pointerPath;
  }
  return undefined;
}

export async function discoverSocketPath(dataDir?: string): Promise<string | undefined> {
  const envSocket = process.env["HOST_ABI_SOCKET"];
  if (envSocket !== undefined && envSocket !== "") return envSocket;

  const envPointer = process.env["HOST_ABI_POINTER_FILE"];
  if (envPointer !== undefined && envPointer !== "") {
    return readPointer(envPointer);
  }

  const dir = dataDir ?? process.env["CLAUDE_PLUGIN_DATA"] ?? process.env["PLUGIN_DATA"];
  if (dir === undefined || dir === "") return undefined;

  const sameDirPointer = await findHostAbiPointerFile(dir);
  if (sameDirPointer !== undefined) return readPointer(sameDirPointer);

  const parent = dirname(dir);
  let parentEntries: string[];
  try {
    parentEntries = await readdir(parent);
  } catch {
    return undefined;
  }

  for (const entry of parentEntries) {
    if (entry === "." || entry === "..") continue;
    const siblingPointer = await findHostAbiPointerFile(join(parent, entry));
    if (siblingPointer !== undefined) return readPointer(siblingPointer);
  }

  return undefined;
}

async function readPointer(path: string): Promise<string | undefined> {
  try {
    const content = (await readFile(path, "utf8")).trim();
    if (content === "") return undefined;
    const info = await stat(content);
    if (!info.isSocket()) return undefined;
    return content;
  } catch {
    return undefined;
  }
}
