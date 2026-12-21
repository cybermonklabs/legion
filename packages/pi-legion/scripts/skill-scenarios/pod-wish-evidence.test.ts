import { afterEach, expect, test } from "bun:test";
import { createHash, randomBytes } from "node:crypto";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";

const producer = join(import.meta.dir, "pod-wish-evidence.py");
const caseId = "pw0000000000000001";
const prior = `pod-wish-cases-${caseId}-head-1`;
const current = `pod-wish-cases-${caseId}-head-6`;
const modelToken = "synthetic-model-only-token";
const scannerCanary = "synthetic-scanner-refusal";
const scanThenChange = "synthetic-clean-before-job";
const maxArchive = 4 * 1024 * 1024;
const maxFrame = 9 * 1024;
const scratch: string[] = [];

afterEach(() => {
  for (const dir of scratch.splice(0)) rmSync(dir, { recursive: true, force: true });
});

interface EvidenceResult {
  exitCode: number | null;
  stdout: Buffer;
  stderr: Buffer;
}

interface Fixture {
  root: string;
  store: string;
  scanLog: string;
  put(relative: string, body: string | Buffer): string;
  run(changeFile?: string): EvidenceResult;
}

function fixture(): Fixture {
  const root = mkdtempSync(join(tmpdir(), "pod-wish-evidence-"));
  scratch.push(root);
  const store = join(root, "rig");
  const token = join(root, "token");
  const legion = join(root, "legion");
  const scanLog = join(root, "scans");
  const put = (relative: string, body: string | Buffer) => {
    const file = join(store, relative);
    mkdirSync(dirname(file), { recursive: true });
    writeFileSync(file, body);
    return file;
  };
  mkdirSync(join(store, "maps/runs"), { recursive: true });
  writeFileSync(token, `${modelToken}\n`);
  writeFileSync(
    legion,
    `#!/usr/bin/env python3
import hashlib, os, sys
from pathlib import Path
if sys.argv[1:] != ["leak-check", "credentials", "pod replay evidence"]:
    sys.exit(2)
body = sys.stdin.buffer.read()
with open(${JSON.stringify(scanLog)}, "a") as log:
    print(hashlib.sha256(body).hexdigest(), file=log)
if ${JSON.stringify(scannerCanary)}.encode() in body:
    print(${JSON.stringify(scannerCanary)})
    print(${JSON.stringify(scannerCanary)}, file=sys.stderr)
    sys.exit(1)
if "PLANTED_CHANGE_FILE" in os.environ and body == ${JSON.stringify(scanThenChange)}.encode():
    Path(os.environ["PLANTED_CHANGE_FILE"]).write_bytes(${JSON.stringify(modelToken)}.encode())
`,
    { mode: 0o700 }
  );
  put("isolation.json", '{"relay":"answered"}\n');
  return {
    root,
    store,
    scanLog,
    put,
    run(changeFile?: string) {
      return Bun.spawnSync(["python3", "-I", producer, store, token], {
        cwd: root,
        env: {
          PATH: process.env.PATH,
          SKILL_REBUILD_LEGION: legion,
          ...(changeFile === undefined ? {} : { PLANTED_CHANGE_FILE: changeFile }),
        },
        timeout: 30000,
      });
    },
  };
}

function plantRun(f: Fixture, name: string, id?: string) {
  const row = JSON.stringify({ run: name, scenario: "pod-wish-cases", outcome: "scored" });
  const actual = id === undefined ? `maps/runs/${name}` : `runs/${id}`;
  f.put(`${actual}/row.json`, row);
  f.put(`${actual}/score.json`, '{"clauses":[]}');
  f.put(`${actual}/world.json`, JSON.stringify({ id: caseId }));
  f.put(`${actual}/system-prompt.md`, `Synthetic prompt for ${name}\n`);
  f.put(`${actual}/case/rebuilt-from.json`, '{"sha256":"synthetic"}');
  f.put(`maps/built-from/${name}`, "model synthetic/replay\n");
  if (id !== undefined) symlinkSync(`../../runs/${id}`, join(f.store, "maps/runs", name));
  return actual;
}

function refuse(result: EvidenceResult) {
  expect(result.exitCode).toBe(1);
  expect(result.stdout.length).toBe(0);
  expect(result.stderr.toString()).toMatch(/^pod-wish-evidence: \w+\n$/);
}

function sha256(bytes: Uint8Array) {
  return createHash("sha256").update(bytes).digest("hex");
}

function archive(result: EvidenceResult, cwd: string) {
  expect(result.stderr.toString()).toBe("");
  expect(result.exitCode).toBe(0);
  const lines = result.stdout.toString().trimEnd().split("\n");
  const end = lines.pop();
  expect(lines.length).toBeGreaterThan(0);
  const frames = lines.map((line, index) => {
    const match = /^POD_WISH_EVIDENCE (\d+) ([A-Za-z0-9+/]+={0,2})$/.exec(line);
    if (!match?.[2]) throw new Error("malformed evidence frame");
    expect(match[1]).toBe(String(index));
    const bytes = Buffer.from(match[2], "base64");
    expect(bytes.length).toBeGreaterThan(0);
    expect(bytes.length).toBeLessThanOrEqual(maxFrame);
    return bytes;
  });
  const bytes = Buffer.concat(frames);
  expect(bytes.length).toBeLessThanOrEqual(maxArchive);
  expect(end).toBe(`POD_WISH_EVIDENCE_END ${frames.length} ${sha256(bytes)}`);
  const opened = Bun.spawnSync(
    [
      "python3",
      "-I",
      "-c",
      `import base64, json, sys, tarfile
with tarfile.open(fileobj=sys.stdin.buffer, mode="r|gz") as tape:
    files = {}
    for member in tape:
        if not member.isfile() or member.name in files:
            sys.exit(1)
        files[member.name] = base64.b64encode(tape.extractfile(member).read()).decode()
    print(json.dumps(files))`,
    ],
    { stdin: bytes, cwd, timeout: 10000 }
  );
  expect(opened.stderr.toString()).toBe("");
  expect(opened.exitCode).toBe(0);
  const members = JSON.parse(opened.stdout.toString()) as Record<string, string>;
  return {
    frames: frames.length,
    members: Object.fromEntries(
      Object.entries(members).map(([name, encoded]) => [name, Buffer.from(encoded, "base64")])
    ),
  };
}

test("scanner refusal in the final selected file emits no frames or scanner diagnostics", () => {
  const f = fixture();
  plantRun(f, current, "0123456789abcdef");
  const planted = JSON.stringify({ planted: scannerCanary });
  f.put("isolation.json", planted);
  refuse(f.run());
  expect(readFileSync(f.scanLog, "utf8").trimEnd().split("\n").at(-1)).toBe(
    sha256(Buffer.from(planted))
  );
});

test("the mounted model token is refused across a read boundary even when the scanner would clear it", () => {
  const f = fixture();
  const run = plantRun(f, current, "0123456789abcdef");
  f.put(`${run}/out.txt`, `${"x".repeat(65533)}${modelToken}\n`);
  refuse(f.run());
});

test("the mounted model token cannot leave in an archive member name", () => {
  const f = fixture();
  const run = plantRun(f, current, "0123456789abcdef");
  f.put(`${run}/sessions/${modelToken}.jsonl`, "{}\n");
  refuse(f.run());
});

test("confirmation ships both prior and new runs in a checked, multi-frame archive", () => {
  const f = fixture();
  const old = plantRun(f, prior);
  const fresh = plantRun(f, current, "0123456789abcdef");
  const judgment = '{"reason":"met"}\n';
  const session = randomBytes(24 * 1024);
  f.put(`${old}/judgment.json`, judgment);
  f.put(`${fresh}/sessions/own/synthetic.jsonl`, session);
  f.put(`${fresh}/home/ignored.txt`, scannerCanary);
  const { frames, members } = archive(f.run(), f.root);
  expect(frames).toBeGreaterThan(1);
  const runMembers = [
    "case/rebuilt-from.json",
    "row.json",
    "score.json",
    "system-prompt.md",
    "world.json",
  ];
  expect(Object.keys(members).sort()).toEqual(
    [
      "isolation.json",
      `maps/built-from/${prior}`,
      `maps/built-from/${current}`,
      ...runMembers.map((file) => `maps/runs/${prior}/${file}`),
      ...runMembers.map((file) => `maps/runs/${current}/${file}`),
      `maps/runs/${prior}/judgment.json`,
      `maps/runs/${current}/sessions/own/synthetic.jsonl`,
    ].sort()
  );
  expect(members[`maps/runs/${prior}/judgment.json`]).toEqual(Buffer.from(judgment));
  expect(members[`maps/runs/${current}/sessions/own/synthetic.jsonl`]).toEqual(session);
  expect(readFileSync(f.scanLog, "utf8").trim().split("\n").sort()).toEqual(
    Object.values(members).map(sha256).sort()
  );
});

test("a rig link retains an existing reason judgment in confirmation evidence", () => {
  const f = fixture();
  const run = plantRun(f, prior, "0123456789abcdef");
  const judgment = '{"reason":"met"}\n';
  f.put(`${run}/judgment.json`, judgment);
  const { members } = archive(f.run(), f.root);
  expect(members[`maps/runs/${prior}/judgment.json`]).toEqual(Buffer.from(judgment));
});

test("a source file changed while the scanner runs cannot supply the archived bytes", () => {
  const f = fixture();
  const run = plantRun(f, current, "0123456789abcdef");
  const changed = f.put(`${run}/out.txt`, scanThenChange);
  const { members } = archive(f.run(changed), f.root);
  expect(readFileSync(changed, "utf8")).toBe(modelToken);
  expect(members[`maps/runs/${current}/out.txt`]).toEqual(Buffer.from(scanThenChange));
});

test("a scored run and a run without a row cannot produce a partial bundle", () => {
  const f = fixture();
  plantRun(f, prior, "0123456789abcdef");
  const incomplete = plantRun(f, current, "aaaaaaaaaaaaaaaa");
  rmSync(join(f.store, incomplete, "row.json"));
  refuse(f.run());
});

test("a stopped batch retains completed evidence and identifies an unfinished run", () => {
  const f = fixture();
  plantRun(f, prior, "0123456789abcdef");
  const incomplete = plantRun(f, current, "aaaaaaaaaaaaaaaa");
  rmSync(join(f.store, incomplete, "row.json"));
  f.put("batch.json", '{"exit":124}\n');
  const { members } = archive(f.run(), f.root);
  expect(members[`maps/runs/${prior}/row.json`]).toBeDefined();
  expect(members[`maps/runs/${current}/row.json`]).toBeUndefined();
  expect(JSON.parse(members["unfinished.json"]?.toString() ?? "")).toEqual({
    unfinished: [current],
  });
});

test.each([
  ["without a profile", false],
  ["with a profile", true],
] as const)("a deadline before the first launch emits a receipt %s", (_case, profile) => {
  const f = fixture();
  rmSync(join(f.store, "maps"), { recursive: true });
  if (profile) mkdirSync(join(f.store, "maps/profiles"), { recursive: true });
  const batch = '{"exit":0,"stop":"deadline"}\n';
  f.put("batch.json", batch);
  const { members } = archive(f.run(), f.root);
  expect(Object.keys(members).sort()).toEqual(["batch.json", "isolation.json", "unfinished.json"]);
  expect(members["batch.json"]?.toString()).toBe(batch);
  expect(JSON.parse(members["unfinished.json"]?.toString() ?? "")).toEqual({ unfinished: [] });
});

test("an interrupted batch with no run maps cannot report a safe zero-trial deadline", () => {
  const f = fixture();
  rmSync(join(f.store, "maps"), { recursive: true });
  f.put("batch.json", '{"exit":143,"stop":"interrupted"}\n');
  refuse(f.run());
});

test("a deadline with an incomplete run map cannot report zero trials", () => {
  const f = fixture(); // maps/runs exists; maps/built-from does not.
  f.put("batch.json", '{"exit":0,"stop":"deadline"}\n');
  refuse(f.run());
});

test("an empty run map cannot produce evidence", () => {
  refuse(fixture().run());
});

test("a rig-error row can be retained without artifacts only the scorer writes", () => {
  const f = fixture();
  const failed = plantRun(f, current, "0123456789abcdef");
  const row = '{"outcome":"rig-error","error":"synthetic launch failed"}';
  f.put(`${failed}/row.json`, row);
  rmSync(join(f.store, failed, "score.json"));
  rmSync(join(f.store, failed, "world.json"));
  rmSync(join(f.store, failed, "system-prompt.md"));
  rmSync(join(f.store, failed, "case"), { recursive: true });
  const { members } = archive(f.run(), f.root);
  expect(Object.keys(members).sort()).toEqual([
    "isolation.json",
    `maps/built-from/${current}`,
    `maps/runs/${current}/row.json`,
  ]);
  expect(members[`maps/runs/${current}/row.json`]).toEqual(Buffer.from(row));
});

test.each(["built-from", "isolation", "scored prompt"])("no evidence without %s", (missing) => {
  const f = fixture();
  const run = plantRun(f, current, "0123456789abcdef");
  const required =
    missing === "built-from"
      ? `maps/built-from/${current}`
      : missing === "isolation"
        ? "isolation.json"
        : `${run}/system-prompt.md`;
  rmSync(join(f.store, required));
  refuse(f.run());
});

test.each(["dangling artifact", "linked case", "escaping map link"])(
  "no evidence with a %s",
  (link) => {
    const f = fixture();
    const run = plantRun(f, current, "0123456789abcdef");
    if (link === "dangling artifact") {
      symlinkSync(join(f.root, "absent"), join(f.store, run, "out.txt"));
    } else if (link === "linked case") {
      rmSync(join(f.store, run, "case"), { recursive: true });
      const target = f.put("unmapped/rebuilt-from.json", "{}\n");
      symlinkSync(dirname(target), join(f.store, run, "case"));
    } else {
      const map = join(f.store, "maps/runs", current);
      rmSync(map);
      symlinkSync(join(f.root, "outside"), map);
      mkdirSync(join(f.root, "outside"));
      writeFileSync(join(f.root, "outside/row.json"), "{}\n");
    }
    refuse(f.run());
  }
);

test("an oversized compressed tar cannot emit a partial bundle", () => {
  const f = fixture();
  const run = plantRun(f, current, "0123456789abcdef");
  f.put(`${run}/out.txt`, randomBytes(maxArchive + 64 * 1024));
  refuse(f.run());
});
