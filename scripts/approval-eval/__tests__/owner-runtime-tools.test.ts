import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { chmod, stat } from "node:fs/promises";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

const directory = temporaryDirectory("owner-runtime-tools-", { removeInBackground: true });
const runtimePath = new URL("../owner-runtime.ts", import.meta.url).pathname;

async function executable(path: string, body = "exit 99") {
  await Bun.write(path, `#!/bin/sh\n${body}\n`);
  await chmod(path, 0o700);
  return path;
}

for (const mode of ["explicit", "path", "without-mise", "managed"] as const) {
  test(`runtime tool discovery uses ${mode} executables without changing their cache identity`, async () => {
    const root = join(directory, mode),
      bin = join(root, "bin");
    const pathOmp = await executable(join(bin, "omp"));
    const pathYq = await executable(join(bin, "yq"));
    const selectedOmp =
      mode === "explicit" || mode === "managed"
        ? await executable(join(root, "selected/omp"))
        : pathOmp;
    const selectedYq =
      mode === "explicit" || mode === "managed"
        ? await executable(join(root, "selected/yq"))
        : pathYq;
    const calls = join(root, "mise-calls");
    if (mode !== "without-mise")
      await executable(
        join(bin, "mise"),
        `printf '%s %s\\n' "$1" "$2" >>${JSON.stringify(calls)}\n` +
          (mode === "managed"
            ? `case "$1:$2" in which:omp) printf '%s\\n' ${JSON.stringify(selectedOmp)};; which:yq) printf '%s\\n' ${JSON.stringify(selectedYq)};; *) exit 1;; esac`
            : "echo 'mise ERROR tool is not a mise bin' >&2\nexit 1")
      );
    const options = {
      out: join(root, "out"),
      homesRoot: join(root, "homes"),
      model: "test-model",
      modelsFile: join(root, "no-models"),
      omp: mode === "explicit" ? selectedOmp : pathOmp,
      ...(mode === "explicit" ? { yq: selectedYq } : {}),
    };
    const script = `import {prepareOwnerRun} from ${JSON.stringify(runtimePath)}; const runtime=await prepareOwnerRun(${JSON.stringify(options)}); const prepared=await runtime.prepare('none','tools',0,'Judge',[],[]);console.log(JSON.stringify({identity:prepared.directory.split('/').at(-1),yq:Bun.which('yq',{PATH:prepared.environment.PATH})}));`;
    const child = Bun.spawn({
      cmd: [process.execPath, "--eval", script],
      env: { ...process.env, PATH: bin },
      stdout: "pipe",
      stderr: "pipe",
    });
    const [text, error, code] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    expect(error).toBe("");
    expect(code).toBe(0);
    const hash = (text: string) => createHash("sha256").update(text).digest("hex");
    const info = await stat(selectedOmp);
    const runtimeIdentity = hash(
      JSON.stringify(["test-model", "high", "", [selectedOmp, info.size, info.mtimeMs]])
    );
    const identity = hash(
      JSON.stringify({
        arm: "none",
        caseId: "tools",
        run: 0,
        packet: "Judge",
        principles: [],
        alwaysAsk: [],
        owner: { email: "owner@example.com", github: "owner" },
        skill: "",
        runtimeIdentity,
      })
    );
    expect(JSON.parse(text)).toEqual({ identity, yq: selectedYq });
    if (mode === "explicit") expect(await Bun.file(calls).exists()).toBe(false);
  });
}

test("missing yq is a startup prerequisite failure, not an uncaught mise lookup failure", async () => {
  const root = join(directory, "missing"),
    bin = join(root, "bin");
  const omp = await executable(join(bin, "omp"));
  await executable(join(bin, "mise"), "exit 1");
  const options = {
    out: join(root, "out"),
    omp,
    model: "test-model",
    modelsFile: join(root, "no-models"),
  };
  const script = `import {prepareOwnerRun} from ${JSON.stringify(runtimePath)};try { await prepareOwnerRun(${JSON.stringify(options)}); console.error('Unexpected success');process.exit(2); } catch(error) { console.log(error.message); }`;
  const child = Bun.spawn({
    cmd: [process.execPath, "--eval", script],
    env: { ...process.env, PATH: bin },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [text, error, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  expect(error).toBe("");
  expect(code).toBe(0);
  expect(text.trim()).toBe("yq is required for owner-proxy startup");
});
