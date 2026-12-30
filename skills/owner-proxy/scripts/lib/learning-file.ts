import { createHash } from "node:crypto";
import {
  lstat,
  mkdtemp,
  open,
  readdir,
  readFile,
  realpath,
  rename,
  rmdir,
  stat,
  unlink,
} from "node:fs/promises";
import { basename, dirname, join, resolve } from "node:path";
import { replacePrinciple } from "./learning-types.ts";

const stagePrefix = ".owner-proxy-learn-";
const stageSuffix = /^[a-zA-Z0-9]{6}$/;

function fileStagePrefix(path: string): string {
  return `${stagePrefix}${createHash("sha256").update(path).digest("hex")}-`;
}

export function isPrinciplesStage(path: string, name: unknown): name is string {
  if (typeof name !== "string") return false;
  if (/^\.owner-proxy-learn-[a-zA-Z0-9]{6}$/.test(name)) return true;
  const prefix = fileStagePrefix(path);
  return name.startsWith(prefix) && stageSuffix.test(name.slice(prefix.length));
}

async function requireCanonicalPath(path: string): Promise<void> {
  if ((await realpath(path)) !== path) throw new Error("The saved principles file path changed");
}

export async function withPrinciplesFileLock<T>(
  file: string,
  action: (path: string) => Promise<T>
): Promise<T> {
  const path = resolve(file);
  await requireCanonicalPath(path);
  const child = Bun.spawn(
    [
      "flock",
      "--exclusive",
      "--wait",
      "30",
      "--no-fork",
      `${path}.lock`,
      "sh",
      "-c",
      "printf 'locked\\n' && exec cat >/dev/null",
    ],
    { stdin: "pipe", stdout: "pipe", stderr: "pipe" }
  );
  const ready = child.stdout.getReader();
  const error = new Response(child.stderr).text();
  try {
    if ((await ready.read()).done)
      throw new Error((await error).trim() || "Could not lock the principles file");
    await requireCanonicalPath(path);
    return await action(path);
  } finally {
    child.stdin.end();
    ready.releaseLock();
    await child.exited;
  }
}

async function syncDirectory(path: string): Promise<void> {
  const handle = await open(path, "r");
  try {
    await handle.sync();
  } finally {
    await handle.close();
  }
}

function stageDirectory(path: string, name: string): string {
  if (!isPrinciplesStage(path, name)) throw new Error("Invalid principles file staging directory");
  return join(dirname(path), name);
}

async function unlinkIfPresent(path: string): Promise<void> {
  await unlink(path).catch((error: NodeJS.ErrnoException) => {
    if (error.code !== "ENOENT") throw error;
  });
}

export async function discardPrinciplesStage(path: string, name: string): Promise<void> {
  const dir = stageDirectory(path, name);
  const info = await lstat(dir).catch((error: NodeJS.ErrnoException) => {
    if (error.code !== "ENOENT") throw error;
  });
  if (!info) return;
  if (!info.isDirectory()) throw new Error("The principles file staging directory was replaced");
  await unlinkIfPresent(join(dir, "staged"));
  await rmdir(dir);
  await syncDirectory(dirname(path));
}

export async function discardUnreferencedPrinciplesStages(
  path: string,
  referenced: ReadonlySet<string>
): Promise<void> {
  const prefix = fileStagePrefix(path);
  const parent = dirname(path);
  for (const entry of await readdir(parent, { withFileTypes: true })) {
    const name = entry.name;
    if (
      !entry.isDirectory() ||
      !name.startsWith(prefix) ||
      !stageSuffix.test(name.slice(prefix.length)) ||
      referenced.has(name)
    )
      continue;
    const directory = join(parent, name);
    const info = await lstat(directory);
    if (!info.isDirectory() || info.uid !== process.getuid?.() || (info.mode & 0o777) !== 0o700)
      continue;
    const children = await readdir(directory);
    if (children.some((child) => child !== "staged")) continue;
    await discardPrinciplesStage(path, name);
  }
}

export async function principlesRenameCommitted(path: string, name: string): Promise<boolean> {
  const dir = stageDirectory(path, name);
  if (!(await lstat(dir)).isDirectory())
    throw new Error("The principles file staging directory was replaced");
  try {
    await lstat(join(dir, "staged"));
    return false;
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
  }
  await syncDirectory(dir);
  await syncDirectory(dirname(path));
  return true;
}

export async function stagePrinciplesEdit(
  path: string,
  line: string,
  previous?: string,
  remove = false
): Promise<{ name: string; current: string } | undefined> {
  const current = await readFile(path, "utf8");
  let next: string;
  if (remove) {
    const lines = current.split(/\r?\n/);
    const index = lines.indexOf(line);
    if (index < 0) return;
    if (index !== lines.lastIndexOf(line))
      throw new Error("The reviewed line occurs twice in the file");
    lines.splice(index, 1, ...(previous ? [previous] : []));
    next = lines.join(current.includes("\r\n") ? "\r\n" : "\n");
  } else {
    next = replacePrinciple(current, line, previous);
  }
  if (next === current) return;
  const dir = await mkdtemp(join(dirname(path), fileStagePrefix(path)));
  const name = basename(dir);
  try {
    const handle = await open(join(dir, "staged"), "wx", (await stat(path)).mode & 0o777);
    try {
      await handle.writeFile(next);
      await handle.sync();
    } finally {
      await handle.close();
    }
    await syncDirectory(dir);
    await syncDirectory(dirname(path));
    return { name, current };
  } catch (error) {
    await discardPrinciplesStage(path, name);
    throw error;
  }
}

export async function commitPrinciplesEdit(
  path: string,
  stage: { name: string; current: string }
): Promise<void> {
  const dir = stageDirectory(path, stage.name);
  await requireCanonicalPath(path);
  if ((await readFile(path, "utf8")) !== stage.current)
    throw new Error("The principles file changed during the edit");
  await rename(join(dir, "staged"), path);
  await syncDirectory(dir);
  await syncDirectory(dirname(path));
}

export async function updatePrinciplesFile(
  path: string,
  line: string,
  previous?: string,
  remove = false
): Promise<void> {
  await withPrinciplesFileLock(path, async (file) => {
    const stage = await stagePrinciplesEdit(file, line, previous, remove);
    if (!stage) return;
    try {
      await commitPrinciplesEdit(file, stage);
    } finally {
      await discardPrinciplesStage(file, stage.name);
    }
  });
}
