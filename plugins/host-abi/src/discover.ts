import { readdir, readFile, stat } from "node:fs/promises";
import { dirname, join } from "node:path";
import { HOST_ABI_POINTER_FILENAME } from "./types";

/**
 * Discover the host-abi socket path from the pointer file.
 *
 * Session-safe: each plugin data directory has at most one pointer file.
 * The function never reads directories outside the plugin data parent.
 *
 * Discovery order:
 * 1. HOST_ABI_SOCKET env var (direct socket path, used in tests)
 * 2. HOST_ABI_POINTER_FILE env var (explicit pointer file path)
 * 3. Same data directory (Claude Code: CLAUDE_PLUGIN_DATA, Codex: PLUGIN_DATA)
 * 4. Sibling directories under the data directory's parent (Codex convention:
 *    each plugin gets its own subdirectory under a shared parent)
 *
 * Returns the socket path, or undefined if no pointer file is found.
 */
export async function discoverSocketPath(
  dataDir?: string,
): Promise<string | undefined> {
  // 1. Direct socket path from env
  const envSocket = process.env["HOST_ABI_SOCKET"];
  if (envSocket !== undefined && envSocket !== "") return envSocket;

  // 2. Explicit pointer file from env
  const envPointer = process.env["HOST_ABI_POINTER_FILE"];
  if (envPointer !== undefined && envPointer !== "") {
    return readPointer(envPointer);
  }

  // Resolve the data directory from env if not provided
  const dir = dataDir ?? process.env["CLAUDE_PLUGIN_DATA"] ?? process.env["PLUGIN_DATA"];
  if (dir === undefined || dir === "") return undefined;

  // 3. Same data directory (Claude Code convention)
  const sameDir = join(dir, HOST_ABI_POINTER_FILENAME);
  const sameDirResult = await readPointer(sameDir);
  if (sameDirResult !== undefined) return sameDirResult;

  // 4. Sibling directories (Codex convention: walk siblings under parent)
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
    // Verify the socket file exists
    await stat(content);
    return content;
  } catch {
    return undefined;
  }
}
