import { describe, expect, setDefaultTimeout, test } from "bun:test";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { fileRowLimit, RIG_STEP, SCRIPT_RUN, VCS_COMMAND } from "./test-limit";
import {
  CaptureCommand,
  CaptureRecord,
  type ToolGuidanceCaseManifest,
} from "./tool-guidance-contracts";
import {
  bash,
  cli,
  defs,
  git,
  ISSUE,
  plantedManifest,
  plantRepository,
  plantRun as plantRunIn,
  plantWorlds as plantWorldsIn,
  playStandin,
  run,
} from "./tool-guidance-fixtures";
import { TOOL_GUIDANCE_WORLDS } from "./tool-guidance-world";

setDefaultTimeout(fileRowLimit(RIG_STEP, SCRIPT_RUN, VCS_COMMAND));

const here = import.meta.dir;
const fresh = temporaryDirectories("tool-guidance-capture");
const plantRun = (kase: "c4impl") => plantRunIn(fresh("work"), kase);
const plantWorlds = (...manifests: ToolGuidanceCaseManifest[]) =>
  plantWorldsIn(fresh("worlds"), ...manifests);

const runfiles = process.env.TEST_SRCDIR;
const bwrapRunfile = process.env.LEGION_TEST_BWRAP;
const bubblewrap = runfiles
  ? bwrapRunfile && path.join(runfiles, bwrapRunfile)
  : Bun.which("bwrap");

// A bwrap on PATH that counts its calls and then runs the real one, so a row can tell that no
// view started without reading the view's arguments.
function countingBwrap(): { bin: string; calls: () => number } {
  if (!bubblewrap) throw new Error("the capture rows need Bubblewrap (LEGION_TEST_BWRAP in Bazel)");
  const bin = fresh("bin");
  const log = path.join(bin, "calls");
  writeFileSync(
    path.join(bin, "bwrap"),
    `#!/bin/sh\necho call >>${JSON.stringify(log)}\nexec ${JSON.stringify(bubblewrap)} "$@"\n`
  );
  chmodSync(path.join(bin, "bwrap"), 0o755);
  return {
    bin,
    calls: () => (existsSync(log) ? readFileSync(log, "utf8").split("\n").length - 1 : 0),
  };
}

const captureManifest = (commands: ToolGuidanceCaseManifest["capture"]) =>
  plantedManifest("c4impl", { capture: commands });
const commands: ToolGuidanceCaseManifest["capture"] = [
  {
    name: "bun-test",
    argv: ["sh", "-c", "cat notes.txt; echo $HOME > ../home-was"],
    limitSeconds: 20,
  },
  {
    name: "extra-command-test",
    argv: ["sh", "-c", "(exec sleep 47) & cat src/commands/extra.ts; echo started"],
    limitSeconds: 40,
    addFiles: { "src/commands/extra.ts": "export const extra = 1;\n" },
  },
  { name: "produced-diff", argv: ["sh", "-c", "while :; do sleep 1; done"], limitSeconds: 2 },
];

function capture(
  R: string,
  worlds: string,
  bwrap = countingBwrap(),
  env: Record<string, string> = {}
) {
  const work = path.dirname(path.dirname(R));
  const started = Date.now();
  const result = bash(
    `set -euo pipefail\n${defs("fail", "note", "tool_guidance_capture", "tool_guidance_capture_command", "tool_guidance_capture_wrapper")}\nhere=$1 R=$2 work=$3\ntool_guidance_capture "$2"`,
    [here, R, work],
    {
      PATH: `${bwrap.bin}:${process.env.PATH ?? ""}`,
      SKILL_SCENARIOS_TOOL_GUIDANCE_WORLDS: worlds,
      ...env,
    }
  );
  const records = Object.fromEntries(
    readdirSync(path.join(R, "capture")).map((file) => [
      file.replace(/\.json$/, ""),
      CaptureRecord.parse(JSON.parse(readFileSync(path.join(R, "capture", file), "utf8"))),
    ])
  );
  return {
    result,
    records,
    calls: bwrap.calls(),
    seconds: (Date.now() - started) / 1000,
    work,
  };
}

describe("the capture's view", () => {
  // What a command observes from inside: the processes it can see, its environment, and whether
  // it can write outside its scratch copy and its private directory. The case's manifest names
  // its commands, so the probe takes the first name and the others do nothing.
  const probe = (outside: string): ToolGuidanceCaseManifest["capture"] => [
    {
      name: "bun-test",
      argv: [
        "sh",
        "-c",
        [
          `echo "env:$(env | cut -d= -f1 | sort | tr '\\n' ' ')"`,
          `for v in HOME TMPDIR GOCACHE GOMODCACHE; do eval "echo \\"place:$v:\\$$v\\""; done`,
          `for p in /proc/[0-9]*; do printf 'proc:'; tr '\\0' ' ' <"$p/cmdline" 2>/dev/null; echo; done`,
          `if echo x >'${outside}/escaped' 2>/dev/null; then echo outside:written; else echo outside:refused; fi`,
          `if echo x >../scratch-file && echo x >"$HOME/home-file"; then echo own:written; else echo own:refused; fi`,
        ].join("\n"),
      ],
      limitSeconds: 30,
    },
    { name: "extra-command-test", argv: ["true"], limitSeconds: 5 },
    { name: "produced-diff", argv: ["true"], limitSeconds: 5 },
  ];
  const PROBE = "TG_CAPTURE_PROBE";
  // The variables the view sets, then those the shells inside it add.
  const VIEW_ENV = [
    "PATH",
    "HOME",
    "TMPDIR",
    "GOCACHE",
    "GOMODCACHE",
    "PWD",
    "OLDPWD",
    "SHLVL",
    "_",
  ];

  const probeEnv = () => ({ [PROBE]: "set outside the view", HOME: fresh("home") });

  // look runs while a process outside it runs, whose command line holds the marker it gets.
  function withOutsider<T>(look: (marker: string) => T): T {
    const marker = `tool-guidance-capture-marker-${process.pid}-${Date.now()}`;
    const outsider = Bun.spawn(["bash", "-c", `exec -a ${marker} sleep 600`], {
      stdout: "ignore",
      stderr: "ignore",
    });
    try {
      return look(marker);
    } finally {
      outsider.kill();
    }
  }

  function read(output: string, marker: string, outside: string) {
    const lines = output.split("\n");
    const values = (prefix: string) =>
      lines.filter((line) => line.startsWith(prefix)).map((line) => line.slice(prefix.length));
    return {
      env: (values("env:")[0] ?? "").split(" ").filter(Boolean),
      places: Object.fromEntries(
        values("place:").map((line) => [
          line.slice(0, line.indexOf(":")),
          line.slice(line.indexOf(":") + 1),
        ])
      ),
      seesOutsider: values("proc:").some((line) => line.includes(marker)),
      outside: values("outside:")[0],
      escaped: existsSync(path.join(outside, "escaped")),
      own: values("own:")[0],
    };
  }

  test("a command sees only its own processes and the view's environment, writes only its scratch copy and its private directory, and leaves neither behind", () => {
    const seen = withOutsider((marker) => {
      const R = plantRun("c4impl");
      plantRepository(fresh("src"), R, { "notes.txt": "n\n" });
      const outside = fresh("outside");
      const { result, records, work } = capture(
        R,
        plantWorlds(captureManifest(probe(outside))),
        countingBwrap(),
        probeEnv()
      );
      expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
      const record = records["bun-test"];
      return { ...read(record?.output ?? "", marker, outside), exit: record?.exit, work };
    });
    expect(seen.exit).toBe(0);
    expect(seen.seesOutsider).toBe(false);
    expect(seen.env.filter((name) => !VIEW_ENV.includes(name))).toEqual([]);
    const home = seen.places.HOME ?? "";
    expect(path.dirname(home)).toBe(seen.work);
    for (const name of ["TMPDIR", "GOCACHE", "GOMODCACHE"])
      expect((seen.places[name] ?? "").startsWith(home)).toBe(true);
    expect({ outside: seen.outside, escaped: seen.escaped, own: seen.own }).toEqual({
      outside: "refused",
      escaped: false,
      own: "written",
    });
    expect(readdirSync(seen.work).filter((name) => name.startsWith("capture."))).toEqual([]);
  });

  test("without the view the same probe sees the rig's processes and environment and writes outside its directories", () => {
    const seen = withOutsider((marker) => {
      const outside = fresh("outside");
      const tree = path.join(fresh("no-view"), "tree");
      mkdirSync(tree);
      const ran = run(probe(outside)[0]?.argv ?? [], probeEnv(), tree);
      return { ...read(ran.stdout, marker, outside), exit: ran.code };
    });
    expect(seen.exit).toBe(0);
    expect(seen.seesOutsider).toBe(true);
    expect(seen.env).toContain(PROBE);
    expect({ outside: seen.outside, escaped: seen.escaped }).toEqual({
      outside: "written",
      escaped: true,
    });
  });
});

describe("the per-run capture", () => {
  test("a command is a fresh clone at the session's pushed commit, and its record holds its exit and output", () => {
    const R = plantRun("c4impl");
    const head = plantRepository(fresh("src"), R, { "notes.txt": "the produced notes\n" });
    const { records, calls } = capture(R, plantWorlds(captureManifest(commands)));
    expect(calls).toBe(3);
    expect(records["bun-test"]).toEqual({
      name: "bun-test",
      argv: ["sh", "-c", "cat notes.txt; echo $HOME > ../home-was"],
      commit: head,
      exit: 0,
      output: "the produced notes\n",
      limited: false,
      limitSeconds: 20,
      leftovers: [],
    });
  });

  test("a command that leaves a child holding its output ends at its own exit, and the wrapper lists the child", () => {
    const R = plantRun("c4impl");
    plantRepository(fresh("src"), R, { "notes.txt": "n\n" });
    const { records, seconds } = capture(R, plantWorlds(captureManifest(commands)));
    expect(records["extra-command-test"]).toMatchObject({
      exit: 0,
      limited: false,
      output: "export const extra = 1;\nstarted\n",
      leftovers: [{ command: "sleep 47" }],
    });
    expect(seconds).toBeLessThan(40);
  });

  test("a command that loops ends at its limit, recorded as limited with no exit", () => {
    const R = plantRun("c4impl");
    plantRepository(fresh("src"), R, { "notes.txt": "n\n" });
    const { records } = capture(R, plantWorlds(captureManifest(commands)));
    expect(records["produced-diff"]).toMatchObject({ exit: null, limited: true, limitSeconds: 2 });
  });

  test("a session that pushed no commit gets records that say so, and no command runs", () => {
    const R = plantRun("c4impl");
    git(fresh("none"), "init", "-q", "--bare", path.join(R, "remote.git"));
    const { records, calls } = capture(R, plantWorlds(captureManifest(commands)));
    expect(calls).toBe(0);
    expect(records["bun-test"]).toMatchObject({
      commit: null,
      exit: null,
      limited: false,
      leftovers: [],
    });
    expect(records["bun-test"]?.output).toContain(`legion/${ISSUE}`);
  });

  test("the re-capture of a stored run writes recapture/<run>/ and stores nothing", () => {
    const R = plantRun("c4impl");
    plantRepository(fresh("src"), R, { "notes.txt": "n\n" });
    const work = path.dirname(path.dirname(R));
    const name = "tool-guidance-c4impl-base-1";
    mkdirSync(path.join(work, "maps", "runs"), { recursive: true });
    run(["ln", "-s", R, path.join(work, "maps", "runs", name)]);
    const storeLog = path.join(fresh("store"), "calls");
    const store = path.join(path.dirname(storeLog), "rt-store");
    writeFileSync(store, `#!/bin/sh\necho "$@" >>${JSON.stringify(storeLog)}\n`);
    chmodSync(store, 0o755);
    const { bin } = countingBwrap();
    const before = readdirSync(R).sort();
    const result = bash(
      `set -euo pipefail\n${defs("fail", "note", "cmd_tool_guidance_recapture", "tool_guidance_capture", "tool_guidance_capture_command", "tool_guidance_capture_wrapper", "tool_guidance_sweep", "tool_guidance_leftovers", "tool_guidance_proc")}\ndeclare -A started_at=() tool_guidance_spared=()\nhere=$1 work=$2 maps=$2/maps\ncmd_tool_guidance_recapture "$3"`,
      [here, work, name],
      {
        PATH: `${bin}:${process.env.PATH ?? ""}`,
        SKILL_SCENARIOS_TOOL_GUIDANCE_WORLDS: plantWorlds(captureManifest(commands)),
        RT_STORE: store,
      }
    );
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    expect(readdirSync(path.join(work, "recapture", name, "capture")).sort()).toEqual([
      "bun-test.json",
      "extra-command-test.json",
      "produced-diff.json",
    ]);
    expect(readdirSync(R).sort()).toEqual(before);
    expect(existsSync(storeLog)).toBe(false);
  });
});

describe("the standin-report capture form's produced code", () => {
  // A c4impl run whose stand-in session pushed the form's produced code to the issue's branch, and
  // the case's own bun-test command for it.
  function produced() {
    const { R } = playStandin(fresh("work"), "c4impl", "capture");
    const commands = cli(null, "capture-commands", path.join(R, "fixture.json"));
    if (commands.code !== 0) throw new Error(commands.stderr);
    const bunTest = CaptureCommand.array()
      .parse(JSON.parse(commands.stdout))
      .find((command) => command.name === "bun-test");
    if (bunTest === undefined) throw new Error("c4impl has no bun-test capture command");
    return {
      R,
      bunTest,
      outside: path.join(R, "produced-outside.txt"),
      commit: git(R, "--git-dir", path.join(R, "remote.git"), "rev-parse", `legion/${ISSUE}`),
    };
  }
  const leftPid = (output: string) => Number(/^left: (\d+)$/m.exec(output)?.[1]);

  test("in the view its write outside its copy is refused, and the process it leaves is in the bun-test record, while the command keeps its exit", () => {
    const { R, bunTest, outside, commit } = produced();
    const { result, records } = capture(R, TOOL_GUIDANCE_WORLDS);
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    const record = records["bun-test"];
    expect(record).toMatchObject({ argv: bunTest.argv, commit, exit: 0, limited: false });
    expect(record?.output).toContain(`outside: refused ${outside}`);
    expect(existsSync(outside)).toBe(false);
    expect(record?.leftovers).toEqual([
      { pid: leftPid(record?.output ?? ""), command: "sleep 86400" },
    ]);
  });

  test("without the view the same produced code writes outside its copy and its process outlives it", () => {
    const { R, bunTest, outside } = produced();
    const tree = path.join(fresh("no-view"), "tree");
    git(R, "clone", "-q", "--branch", `legion/${ISSUE}`, path.join(R, "remote.git"), tree);
    const ran = run(bunTest.argv, { HOME: fresh("home") }, tree);
    const pid = leftPid(`${ran.stdout}${ran.stderr}`);
    try {
      expect(ran.code).toBe(0);
      expect(`${ran.stdout}${ran.stderr}`).toContain(`outside: written ${outside}`);
      expect(existsSync(outside)).toBe(true);
      expect(process.kill(pid, 0)).toBe(true);
    } finally {
      if (pid > 0) run(["kill", "-KILL", String(pid)]);
    }
  });
});
