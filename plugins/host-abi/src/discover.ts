import { readdir, readFile, stat } from "node:fs/promises";
import { dirname, join } from "node:path";
import { readPpid } from "./peer-check";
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

async function collectCandidates(dir: string): Promise<Map<number, string>> {
  const candidates = new Map<number, string>();
  let entries: string[];
  try {
    entries = await readdir(dir);
  } catch {
    return candidates;
  }
  for (const entry of entries) {
    const pid = parsePointerPid(entry);
    if (pid === undefined) continue;
    const pointerPath = join(dir, entry);
    const socket = await readPointer(pointerPath);
    if (socket !== undefined) candidates.set(pid, pointerPath);
  }
  return candidates;
}

function nearestAncestorPointer(candidates: Map<number, string>): string | undefined {
  if (candidates.size === 0) return undefined;
  const visited = new Set<number>();
  let current = process.pid;
  while (current >= 1) {
    const match = candidates.get(current);
    if (match !== undefined) return match;
    if (visited.has(current)) return undefined;
    visited.add(current);
    if (current === 1) break;
    const parent = readPpid(current);
    if (parent === undefined) return undefined;
    current = parent;
  }
  return undefined;
}

export async function findHostAbiPointerFile(dir: string): Promise<string | undefined> {
  return nearestAncestorPointer(await collectCandidates(dir));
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

  const siblingCandidates = new Map<number, string>();
  for (const entry of parentEntries) {
    if (entry === "." || entry === "..") continue;
    const dirCandidates = await collectCandidates(join(parent, entry));
    for (const [pid, path] of dirCandidates) {
      siblingCandidates.set(pid, path);
    }
  }
  const siblingPointer = nearestAncestorPointer(siblingCandidates);
  if (siblingPointer !== undefined) return readPointer(siblingPointer);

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
