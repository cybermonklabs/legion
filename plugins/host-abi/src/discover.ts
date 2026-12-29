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

async function collectPointerEntries(dir: string): Promise<Map<number, string>> {
  const entries = new Map<number, string>();
  let dirEntries: string[];
  try {
    dirEntries = await readdir(dir);
  } catch {
    return entries;
  }
  for (const entry of dirEntries) {
    const pid = parsePointerPid(entry);
    if (pid === undefined) continue;
    entries.set(pid, join(dir, entry));
  }
  return entries;
}

async function walkNearestPointer(
  candidates: Map<number, string[]>,
): Promise<{ pointer: string; socket: string } | undefined> {
  if (candidates.size === 0) return undefined;
  const visited = new Set<number>();
  let current = process.pid;
  while (current > 1) {
    const paths = candidates.get(current);
    if (paths !== undefined) {
      for (const path of paths) {
        const socket = await readPointer(path);
        if (socket !== undefined) return { pointer: path, socket };
      }
    }
    if (visited.has(current)) return undefined;
    visited.add(current);
    const parent = readPpid(current);
    if (parent === undefined) return undefined;
    current = parent;
  }
  return undefined;
}

export async function findHostAbiPointerFile(
  dir: string,
): Promise<string | undefined> {
  const entries = await collectPointerEntries(dir);
  const candidates = new Map<number, string[]>();
  for (const [pid, path] of entries) {
    candidates.set(pid, [path]);
  }
  return (await walkNearestPointer(candidates))?.pointer;
}

export async function discoverSocketPath(
  dataDir?: string,
): Promise<string | undefined> {
  const envSocket = process.env["HOST_ABI_SOCKET"];
  if (envSocket !== undefined && envSocket !== "") return envSocket;

  const envPointer = process.env["HOST_ABI_POINTER_FILE"];
  if (envPointer !== undefined && envPointer !== "") {
    return readPointer(envPointer);
  }

  const dir = dataDir ?? process.env["CLAUDE_PLUGIN_DATA"] ?? process.env["PLUGIN_DATA"];
  if (dir === undefined || dir === "") return undefined;

  const sameDirEntries = await collectPointerEntries(dir);

  const parent = dirname(dir);
  let parentDirEntries: string[];
  try {
    parentDirEntries = await readdir(parent);
  } catch {
    parentDirEntries = [];
  }

  const candidates = new Map<number, string[]>();
  for (const [pid, path] of sameDirEntries) {
    candidates.set(pid, [path]);
  }
  for (const entry of parentDirEntries) {
    if (entry === "." || entry === "..") continue;
    const dirEntries = await collectPointerEntries(join(parent, entry));
    for (const [pid, path] of dirEntries) {
      const list = candidates.get(pid);
      if (list !== undefined) {
        if (!list.includes(path)) list.push(path);
      } else {
        candidates.set(pid, [path]);
      }
    }
  }

  return (await walkNearestPointer(candidates))?.socket;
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
