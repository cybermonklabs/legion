import { expect, test } from "bun:test";
import { chmodSync, mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import {
  answerOf,
  checkJudge,
  isolationFault,
  JUDGE_PROFILE,
  JUDGE_SETTINGS,
  JudgeBinaryError,
  judgeCommand,
  judgeIsolation,
  prepareJudgeHome,
  readJudgeStream,
  resolveJudgeOmp,
  runJudge,
} from "../graph/judge.ts";

const dir = temporaryDirectory("graph-judge");
const NO_TOOLS = readFileSync(join(import.meta.dir, "fixtures", "omp-json-no-tools.jsonl"), "utf8");
const READ_CALL = readFileSync(join(import.meta.dir, "fixtures", "omp-json-read.jsonl"), "utf8");

function executable(path: string, text: string | Buffer): string {
  writeFileSync(path, text);
  chmodSync(path, 0o755);
  return path;
}

test("the judge runs with no tools, in its own home, profile and settings, and no other service's credential", () => {
  const saved = { DISPATCH_TOKEN: process.env.DISPATCH_TOKEN, GH_TOKEN: process.env.GH_TOKEN };
  process.env.DISPATCH_TOKEN = "dispatch-secret";
  process.env.GH_TOKEN = "gh-secret";
  try {
    const c = judgeCommand({
      omp: "/bin/omp",
      dir: "/packet",
      home: "/judge-home",
      settings: "/judge-home/judge-settings.yml",
      model: "acme/model",
    });
    const flags = c.cmd.join(" ");
    expect(c.cmd[0]).toBe("/bin/omp");
    expect(flags).toContain(`--profile ${JUDGE_PROFILE} --config /judge-home/judge-settings.yml`);
    expect(flags).toContain("--no-tools");
    expect(flags).not.toContain("--tools ");
    for (const flag of [
      "--no-extensions",
      "--no-skills",
      "--no-rules",
      "--no-context-files",
      "--no-session",
      "--mode json",
      "-p",
    ]) {
      expect(flags).toContain(flag);
    }
    expect(c.env.HOME).toBe("/judge-home");
    expect(
      Object.keys(c.env).every((k) =>
        ["HOME", "PATH", "TMPDIR", "ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY"].includes(k)
      )
    ).toBe(true);
    expect(Object.values(c.env)).not.toContain("dispatch-secret");
    expect(Object.values(c.env)).not.toContain("gh-secret");
  } finally {
    for (const [k, v] of Object.entries(saved)) {
      if (v === undefined) delete process.env[k];
      else process.env[k] = v;
    }
  }
});

test("the judge's home holds the models file, the no-shared-setup marker and settings with the advisor and memory off", async () => {
  const models = join(dir, "models.yml");
  writeFileSync(models, "providers: {}\n");
  const home = join(dir, "home");
  const settings = await prepareJudgeHome(home, models);
  const profile = join(home, ".omp", "profiles", JUDGE_PROFILE);
  expect(readFileSync(join(profile, "agent", "models.yml"), "utf8")).toBe("providers: {}\n");
  expect(readFileSync(join(profile, ".no-shared-setup"), "utf8")).toBe("");
  expect(readFileSync(settings, "utf8")).toBe(JUDGE_SETTINGS);
  expect(Bun.YAML.parse(JUDGE_SETTINGS)).toEqual({
    advisor: { enabled: false },
    memory: { backend: "off" },
  });
});

test("the stream of a judge with no tools gives its session, empty tool list, model, answer and cost", () => {
  const s = readJudgeStream(NO_TOOLS);
  expect(s).toMatchObject({
    session: "01930000-0000-7000-8000-0000000000bb",
    tools: [],
    declared: [],
    advisor: 0,
    models: ["acme-model-1"],
    cost: 0.5,
    unpriced: 0,
  });
  expect(isolationFault(s)).toBeNull();
  expect(answerOf(s.text)).toMatchObject({ verdict: "close" });
});

test("a judge that asked to read a file is refused; the same answer with no call is the control", () => {
  const s = readJudgeStream(READ_CALL);
  expect(s.tools).toEqual(["read"]);
  expect(isolationFault(s)).toMatch(/\bread\b/);
  expect(isolationFault(readJudgeStream(NO_TOOLS))).toBeNull();
});

test("an offered tool, an unknown tool list, an advisor event and an unpriced call are each refused", () => {
  const offered = NO_TOOLS.replace('"declared":[]', '"declared":["read","fetch"]');
  const offeredFault = isolationFault(readJudgeStream(offered));
  expect(offeredFault).toMatch(/\bread\b/);
  expect(offeredFault).toMatch(/\bfetch\b/);
  const unknown = NO_TOOLS.replace(/,"requestControls":\{[^}]*\{[^}]*\}\}/, "");
  expect(readJudgeStream(unknown).declared).toBeNull();
  expect(isolationFault(readJudgeStream(unknown))).toMatch(/tool list/);
  const advised = `${NO_TOOLS}{"type":"advisor_yielded"}\n`;
  expect(isolationFault(readJudgeStream(advised))).toMatch(/advisor/);
  const unpriced = NO_TOOLS.replace('"usage":{"cost":{"total":0.5}},', "");
  expect(readJudgeStream(unpriced).unpriced).toBe(1);
  expect(isolationFault(readJudgeStream(unpriced))).toMatch(/^1 .*price/);
});

test("the judge's omp is the first omp on PATH that is not a launcher script, and a given script is refused", () => {
  const wrapperDir = join(dir, "wrapper");
  const binaryDir = join(dir, "binary");
  mkdirSync(wrapperDir, { recursive: true });
  mkdirSync(binaryDir, { recursive: true });
  const wrapper = executable(join(wrapperDir, "omp"), '#!/bin/sh\nexec omp "$@"\n');
  const binary = executable(join(binaryDir, "omp"), Buffer.from([0x7f, 0x45, 0x4c, 0x46, 0, 0]));
  expect(resolveJudgeOmp(undefined, `${wrapperDir}:${binaryDir}`)).toBe(binary);
  expect(resolveJudgeOmp(binary, "")).toBe(binary);
  expect(() => resolveJudgeOmp(wrapper, "")).toThrow(JudgeBinaryError);
  expect(() => resolveJudgeOmp(undefined, wrapperDir)).toThrow(
    "no omp on PATH is the binary itself"
  );
});

test("a version manager's shim named omp, a link to the manager's own binary, is not the judge's omp", () => {
  const managerDir = join(dir, "manager");
  const shimDir = join(dir, "shims");
  const releaseDir = join(dir, "release");
  for (const d of [managerDir, shimDir, releaseDir]) mkdirSync(d, { recursive: true });
  const manager = executable(join(managerDir, "mise"), Buffer.from([0x7f, 0x45, 0x4c, 0x46, 1, 1]));
  symlinkSync(manager, join(shimDir, "omp"));
  const release = executable(join(releaseDir, "omp"), Buffer.from([0x7f, 0x45, 0x4c, 0x46, 2, 2]));
  expect(resolveJudgeOmp(undefined, `${shimDir}:${releaseDir}`)).toBe(release);
  expect(() => resolveJudgeOmp(join(shimDir, "omp"), "")).toThrow("is a launcher or a shim");
});

function fakeOmp(name: string, advisor: string, declared: string, memory = "off"): string {
  const stream = NO_TOOLS.replace('"declared":[]', `"declared":${declared}`)
    .trim()
    .replaceAll("'", "'\\''");
  return executable(
    join(dir, name),
    `#!/bin/sh
for a in "$@"; do case "$a" in config) mode=config;; esac; done
if [ "$mode" = config ]; then
  for a in "$@"; do case "$a" in advisor.enabled) printf '{"key":"advisor.enabled","value":${advisor}}';; memory.backend) printf '{"key":"memory.backend","value":"${memory}"}';; esac; done
  exit 0
fi
cat >/dev/null
printf '%s\\n' '${stream}'
`
  );
}

test("the isolation probe reads the judge's effective settings and offered tools; a wrapped form with the advisor fails it", async () => {
  const home = join(dir, "probe-home");
  const settings = await prepareJudgeHome(home, null);
  const request = { dir, home, settings, model: "acme/model" };
  const clean = await judgeIsolation(
    { ...request, omp: fakeOmp("clean-omp", "false", "[]") },
    5_000
  );
  expect(clean).toMatchObject({ settings: null, run: null, offered: [], advisor: 0 });
  const wrapped = await judgeIsolation(
    { ...request, omp: fakeOmp("wrapped-omp", "true", '["read","write"]') },
    5_000
  );
  expect(wrapped.settings).toBe("the judge's advisor.enabled is true, not false");
  expect(wrapped.run).toBe(
    "the judge was offered read, write; a judge has no tools, so its answer is not used"
  );
  expect(await checkJudge({ ...request, omp: fakeOmp("clean-omp-2", "false", "[]") })).toBeNull();
  // The operator's memory reaching a judge would put recalled facts in its packet's place.
  const remembering = await checkJudge({
    ...request,
    omp: fakeOmp("memory-omp", "false", "[]", "local"),
  });
  expect(remembering).toMatch(/memory\.backend/);
  expect(remembering).toContain("local");
});

test("the settings check runs in the directory it is given, where the judges run", async () => {
  // This omp answers the advisor on only where its working directory holds project settings.
  const omp = executable(
    join(dir, "project-omp"),
    `#!/bin/sh
on=false
[ -f .omp-advisor-on ] && on=true
for a in "$@"; do case "$a" in advisor.enabled) printf '{"value":%s}' "$on";; memory.backend) printf '{"value":"off"}';; esac; done
`
  );
  const home = join(dir, "check-home");
  const settings = await prepareJudgeHome(home, null);
  const plain = join(dir, "plain-packets");
  const configured = join(dir, "configured-packets");
  mkdirSync(plain, { recursive: true });
  mkdirSync(configured, { recursive: true });
  writeFileSync(join(configured, ".omp-advisor-on"), "");
  expect(await checkJudge({ omp, dir: plain, home, settings })).toBeNull();
  expect(await checkJudge({ omp, dir: configured, home, settings })).toMatch(/advisor/);
});

test("a timed-out judge fails promptly even when a descendant keeps its output pipes open", async () => {
  // A real descendant must hold the OS pipe open; a fake clock cannot exercise that condition.
  const bin = executable(join(dir, "hanging-judge"), "#!/bin/sh\nsleep 2 &\nwait\n");
  const started = Date.now();
  const result = await runJudge(
    { omp: bin, dir, home: join(dir, "home"), settings: join(dir, "s.yml"), model: "unused" },
    "Judge the record.",
    50
  );
  expect(result.failure).toContain("ran past");
  expect(Date.now() - started).toBeLessThan(1_000);
});

test("a killed judge is a failure even if it printed a verdict before its process died", async () => {
  const bin = executable(
    join(dir, "killed-judge"),
    `#!/bin/sh\nprintf '%s\\n' '${JSON.stringify({
      type: "message_end",
      message: { role: "assistant", content: [{ type: "text", text: '{"verdict":"close"}' }] },
    })}'\nkill -KILL $$\n`
  );
  const result = await runJudge(
    { omp: bin, dir, home: join(dir, "home"), settings: join(dir, "s.yml"), model: "unused" },
    "Judge the record.",
    1_000
  );
  expect(result.failure).not.toBeNull();
});

test("the answer is the last fenced JSON object of the final text", () => {
  expect(
    answerOf('x\n```json\n{"verdict": null}\n```\nthen\n```json\n{"verdict": "ask"}\n```')
  ).toEqual({ verdict: "ask" });
  expect(answerOf('{"verdict": "link"}')).toEqual({ verdict: "link" });
  expect(answerOf("no JSON here")).toBeNull();
});
