import { existsSync } from "node:fs";
import { stat, writeFile } from "node:fs/promises";
import * as path from "node:path";

const PARENT_EXE = 'readlink "/proc/$PPID/exe"';

export async function jjBinary(dir: string): Promise<string> {
  const emptyConfig = path.join(dir, "jj-binary-config.toml");
  await writeFile(emptyConfig, "");
  return await runningBinary("jj", ["util", "exec", "--", "sh", "-c", PARENT_EXE], dir, {
    JJ_CONFIG: emptyConfig,
  });
}

export async function gitBinary(dir: string): Promise<string> {
  const declared = process.env["LEGION_TEST_GIT"];
  if (declared) {
    const wrapper = path.resolve(declared);
    await stat(wrapper);
    return wrapper;
  }
  return await runningBinary("git", ["-c", `alias.binary=!${PARENT_EXE}`, "binary"], dir, {
    GIT_CONFIG_GLOBAL: "/dev/null",
    GIT_CONFIG_NOSYSTEM: "1",
  });
}

export async function runTool(
  binary: string,
  cwd: string,
  env: Record<string, string | undefined> | undefined,
  args: readonly string[]
): Promise<string> {
  const child = Bun.spawn([binary, ...args], {
    cwd,
    ...(env === undefined ? {} : { env }),
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  if (code !== 0) {
    const signal = child.signalCode === null ? "" : `, signal ${child.signalCode}`;
    const said = stderr.trim() === "" ? "no stderr" : stderr.trim();
    throw new Error(`${path.basename(binary)} ${args.join(" ")} exited ${code}${signal}: ${said}`);
  }
  return stdout.trim();
}

async function runningBinary(
  name: string,
  args: readonly string[],
  dir: string,
  env: Record<string, string>
): Promise<string> {
  const onPath = Bun.which(name, { PATH: process.env["PATH"] ?? "" });
  if (onPath === null) throw new Error(`${name} is not on PATH`);
  if (!existsSync("/proc/self")) return onPath;
  const child = Bun.spawn([onPath, ...args], {
    cwd: dir,
    env: { ...process.env, ...env },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  const binary = stdout.trim();
  if (code !== 0 || !path.isAbsolute(binary)) {
    throw new Error(
      `could not resolve the ${name} binary that ${onPath} runs: \`${[onPath, ...args].join(" ")}\` exited ${code} printing ${JSON.stringify(binary)}; it reads the executable of the process that runs it from /proc:\n${stderr}`
    );
  }
  await stat(binary);
  return binary;
}
