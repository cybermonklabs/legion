import { readdir, readFile, stat } from "node:fs/promises";
import { dirname, join } from "node:path";
import { HOST_ABI_POINTER_FILENAME } from "./types";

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

  const sameDir = join(dir, HOST_ABI_POINTER_FILENAME);
  const sameDirResult = await readPointer(sameDir);
  if (sameDirResult !== undefined) return sameDirResult;

  const parent = dirname(dir);
  let entries: string[];
  try {
    entries = await readdir(parent);
  } catch {
    return undefined;
  }

  for (const entry of entries) {
    if (entry === "." || entry === "..") continue;
    const siblingPointer = join(parent, entry, HOST_ABI_POINTER_FILENAME);
    const result = await readPointer(siblingPointer);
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
