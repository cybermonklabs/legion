import { existsSync, type FSWatcher, watch } from "node:fs";
import { basename, dirname } from "node:path";

function closestExistingAncestor(dir: string): string {
  let current = dir;
  while (!existsSync(current)) {
    const parent = dirname(current);
    if (parent === current) return current;
    current = parent;
  }
  return current;
}

export async function waitForFile(
  filePath: string,
  deadlineMs: number,
  signal?: AbortSignal
): Promise<boolean> {
  if (existsSync(filePath)) return true;
  if (signal?.aborted) return false;

  const dir = dirname(filePath);
  const base = basename(filePath);

  return new Promise<boolean>((resolve) => {
    let resolved = false;
    let watcher: FSWatcher | undefined;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let onAbort: (() => void) | undefined;

    const finish = (found: boolean) => {
      if (resolved) return;
      resolved = true;
      if (watcher) {
        watcher.close();
        watcher = undefined;
      }
      if (timer) {
        clearTimeout(timer);
        timer = undefined;
      }
      if (onAbort && signal) {
        signal.removeEventListener("abort", onAbort);
        onAbort = undefined;
      }
      resolve(found);
    };

    if (signal) {
      onAbort = () => finish(existsSync(filePath));
      signal.addEventListener("abort", onAbort);
      if (signal.aborted) {
        finish(existsSync(filePath));
        return;
      }
    }

    timer = setTimeout(() => finish(existsSync(filePath)), Math.max(0, deadlineMs - Date.now()));

    const watchDir = () => {
      if (resolved) return;
      if (watcher) {
        watcher.close();
        watcher = undefined;
      }
      watcher = watch(dir, (_, filename) => {
        if (filename === base && existsSync(filePath)) finish(true);
      });
      watcher.on("error", () => finish(existsSync(filePath)));
      if (existsSync(filePath)) {
        finish(true);
        return;
      }
    };

    if (existsSync(dir)) {
      watchDir();
    } else {
      const ancestor = closestExistingAncestor(dir);
      watcher = watch(ancestor, { recursive: true }, () => {
        if (existsSync(filePath)) {
          finish(true);
        } else if (existsSync(dir)) {
          watchDir();
        }
      });
      watcher.on("error", () => finish(existsSync(filePath)));
      if (existsSync(filePath)) {
        finish(true);
      } else if (existsSync(dir)) {
        watchDir();
      }
    }
  });
}

export async function waitForFiles(
  paths: string[],
  deadlineMs: number,
  signal?: AbortSignal
): Promise<string[]> {
  const missing: string[] = [];
  for (const p of paths) {
    const found = await waitForFile(p, deadlineMs, signal);
    if (!found) missing.push(p);
  }
  return missing;
}
