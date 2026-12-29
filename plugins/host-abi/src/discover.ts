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
  const pid = Number(pidStr);
  return Number.isFinite(pid) && pid > 0 ? pid : undefined;
}

async function findAncestorPointer(dir: string): Promise<string | undefined> {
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
    const result = await readPointer(join(dir, entry));
    if (result !== undefined) return result;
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

  const sameDirResult = await findAncestorPointer(dir);
  if (sameDirResult !== undefined) return sameDirResult;

  const parent = dirname(dir);
  let parentEntries: string[];
  try {
    parentEntries = await readdir(parent);
  } catch {
    return undefined;
  }

  for (const entry of parentEntries) {
    if (entry === "." || entry === "..") continue;
    const result = await findAncestorPointer(join(parent, entry));
    if (result !== undefined) return result;
  }

  return undefined;
}

async function readPointer(path: string): Promise<string | undefined> {
  try {
    const content = (await readFile(path, "utf8")).trim();
    if (content === "") return undefined;
    await stat(content);
    return content;
  } catch {
    return undefined;
  }
}
