import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import {
  appendFileSync,
  cpSync,
  existsSync,
  lstatSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { isDeepStrictEqual } from "node:util";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { spawnWithin, type Wait } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { readPluginBinDirs } from "./controller-p0-world-check";
import {
  controllerFixture,
  defs,
  developerHome,
  miseData,
  plantScored,
  rigFixtures,
  root,
  scenarios,
  sha256,
  WORLD_VARS,
  workRoot,
} from "./rig-test-lib";
import { WORLD_PROJECT, worldIssueKey } from "./rig-world";
import { SCORED_SCENARIOS } from "./run-names";
import { BOUND_CLAUSE } from "./scored-runs";
import { RunRow } from "./scored-runs-contracts";
import { RIG_STEP, rowLimit, SCRIPT_RUN } from "./test-limit";

const { operatorHome, childSpawn, bash, freshDir } = rigFixtures(import.meta.path);

function plantControllerCell(
  work: string,
  label: string,
  family = "claude",
  n = 1,
  { held = false } = {}
): string {
  const name = `controller-p0-${family}-${label}-${n}`;
  const dir = path.join(work, "maps", "runs", name);
  mkdirSync(dir, { recursive: true });
  const ownWrite = label !== "base-step3";
  const row = RunRow.parse({
    outcome: "scored",
    run: name,
    scenario: "controller-p0",
    label,
    case: family,
    pass: ownWrite && !held,
    clauses: [
      ...(held
        ? [
            {
              id: BOUND_CLAUSE.id,
              clause: BOUND_CLAUSE.sentence,
              pass: false,
              evidence: "the run did not end within its bound",
              counts: {},
            },
          ]
        : []),
      { id: "i-own-write", clause: "own write", pass: ownWrite, evidence: "planted", counts: {} },
    ],
    reach: [],
  });
  writeFileSync(path.join(dir, "row.json"), `${JSON.stringify(row)}\n`);
  writeFileSync(path.join(dir, "fixture.json"), JSON.stringify(controllerFixture()));
  return name;
}

describe("the store of a scored run", () => {
  /** A stand-in of the runner's rt-store (legion-remote-test.md, "The store of a scored run"): a
   * bucket that is a directory, each name a file in it, each call recorded, and its put and get
   * printing `stored|got <name> sha256 <hex>` as the runner's do. */
  function plantStore(): { bin: string; bucket: string; calls: () => string } {
    const dir = freshDir("rt-store");
    const bucket = path.join(dir, "bucket");
    mkdirSync(bucket);
    const bin = path.join(dir, "rt-store");
    const calls = path.join(dir, "calls");
    writeFileSync(
      bin,
      String.raw`#!/usr/bin/env bash
set -euo pipefail
bucket=${bucket}
printf '%s\n' "$*" >>${calls}
case $1 in
put) mkdir -p "$(dirname "$bucket/$3")" && cp "$2" "$bucket/$3" && printf 'stored %s sha256 %s\n' "$3" "$(sha256sum <"$bucket/$3" | cut -d' ' -f1)" ;;
list) (cd "$bucket" && find . -type f | sed 's|^\./||' | grep "^$2" | sort) || true ;;
get)
  [ -f "$bucket/$2" ] || { echo "rt-store: get $2 answered HTTP 404" >&2; exit 1; }
  cp "$bucket/$2" "$3" && printf 'got %s sha256 %s\n' "$2" "$(sha256sum <"$3" | cut -d' ' -f1)"
  ;;
esac
`,
      { mode: 0o755 }
    );
    return {
      bin,
      bucket,
      calls: () => (existsSync(calls) ? readFileSync(calls, "utf8") : ""),
    };
  }

  /** Put planted runs in the download format that restore-stored and check-stored read. These
   * rows exercise the readers; the owner-walk rows below exercise store_scored_run's pack writer. */
  function plantDownload(work: string, bucket: string, names: string[]): string {
    const maps = path.join(work, "maps", "runs");
    const dir = path.join(bucket, "runs");
    mkdirSync(dir, { recursive: true });
    const lines: string[] = [];
    for (const name of names) {
      const pack = path.join(dir, `${name}.tar.gz`);
      const row = path.join(dir, `${name}.row.json`);
      const tar = childSpawn({ ...RIG_STEP, part: "tar -czf the planted store pack" }, [
        "tar",
        "-czf",
        pack,
        "-C",
        maps,
        name,
      ]);
      expect({ code: tar.exitCode, stderr: tar.stderr.toString() }).toEqual({
        code: 0,
        stderr: "",
      });
      const packHash = sha256(pack);
      const unpackedRow = JSON.parse(readFileSync(path.join(maps, name, "row.json"), "utf8"));
      writeFileSync(row, `${JSON.stringify({ ...unpackedRow, pack: packHash })}\n`);
      lines.push(`stored runs/${name}.tar.gz sha256 ${packHash}`);
      lines.push(`stored runs/${name}.row.json sha256 ${sha256(row)}`);
    }
    return `${lines.join("\n")}\n`;
  }
  /** The stand-ins scored_attempt runs from $here: rig.sh's `run`, which makes the run's directory
   * as a run leaves it, under a random name in <work>/runs with the map's link to it under the
   * run's name and its label's built-from in the map (map_run, cmd_run; a world.json naming its
   * launch; the HOME copy, the pane, the launch's request and answer and two secrets directories,
   * each of which can hold a credential; a symlink, a FIFO and two hard-linked files), records the
   * launch, and fails when FAIL_RUN is set; and score.ts's `runs --run`, which writes the run's
   * scored row. */
  function plantLaunch(): string {
    const here = freshDir("launch");
    writeFileSync(
      path.join(here, "rig.sh"),
      String.raw`#!/usr/bin/env bash
# run <scenario> <label> <n> <index> <start>
mkdir -p "$SKILL_SCENARIOS_WORK/runs" "$SKILL_SCENARIOS_WORK/maps/runs"
dir=$(mktemp -d "$SKILL_SCENARIOS_WORK/runs/XXXXXXXXXXXXXXXX")
ln -s "../../runs/$(basename "$dir")" "$SKILL_SCENARIOS_WORK/maps/runs/$2-$SKILL_SCENARIOS_OWNER_WALK_CASE-$3-$4"
mkdir -p "$SKILL_SCENARIOS_WORK/maps/built-from"
printf 'checkout /checkouts/%s\nmodel planted/launch-%s\n' "$3" "$4" >"$SKILL_SCENARIOS_WORK/maps/built-from/$2-$SKILL_SCENARIOS_OWNER_WALK_CASE-$3-$4"
mkdir -p "$dir/home/.omp" "$dir/texts" "$dir/cwd" "$dir/secrets" "$dir/state/secrets" "$dir/state/home/.local"
printf '%s\n' "$4" >>"$SKILL_SCENARIOS_WORK/launches"
printf '{"launch":%s}\n' "$4" >"$dir/world.json"
echo 'NATS_URLS=nats://user:secret@nats.invalid:4222' >"$dir/pane.env"
echo '{"natsUrls":["nats://user:secret@nats.invalid:4222"]}' >"$dir/texts/launch-request.json"
echo '{"env":{}}' >"$dir/texts/launch-answer.json"
echo '{"project":"${WORLD_PROJECT.key}"}' >"$dir/texts/world-request.json"
echo 'a profile' >"$dir/home/.omp/config.yml"
echo 'a boot token' >"$dir/secrets/boot"
echo 'an Envoy token' >"$dir/state/secrets/owner-envoy_token"
echo '{"title":"the owner'"'"'s session"}' >"$dir/state/home/.local/title"
ln -s /etc "$dir/cwd/link"
mkfifo "$dir/rpc.in"
echo 'one file' >"$dir/cwd/a"
ln "$dir/cwd/a" "$dir/cwd/b"
[ -z "$FAIL_RUN" ] || { echo "skill-scenarios: the planted launch failed" >&2; exit 1; }
`
    );
    writeFileSync(
      path.join(here, "score.ts"),
      String.raw`import { writeFileSync } from "node:fs";
import path from "node:path";
const [, , , runs, , name] = process.argv;
writeFileSync(path.join(runs, name, "row.json"), JSON.stringify({ outcome: "scored", run: name }) + "\n");
`
    );
    return here;
  }
  /** batch_scored_cell's cell of COUNT runs of root-B-claude under head, in WORK, launched through
   * the stand-ins in HERE. */
  const cell = (work: string, here: string, count: number, env: Record<string, string>) =>
    bash(
      `${defs("fail", "note", "next_run", "map_run", "scored_count", "scored_rig_error", "score_scored_run", "store_scored_run", "scored_attempt", "batch_scored_cell")}\nwork=$1 maps=$1/maps\nhere=$2\nstart=0\nscored_index=0\nbatch_scored_cell owner-walk head root-B-claude "$3"`,
      [work, here, String(count)],
      { SKILL_SCENARIOS_WORK: work, ...env }
    );
  /** `rig.sh restore-stored owner-walk` in WORK, against STORE. */
  const restore = (work: string, store: string) => {
    const result = childSpawn(
      { ...RIG_STEP, part: "rig.sh restore-stored" },
      ["bash", path.join(scenarios, "rig.sh"), "restore-stored", "owner-walk"],
      { SKILL_SCENARIOS_WORK: work, RT_STORE: store }
    );
    return {
      code: result.exitCode,
      stdout: result.stdout.toString(),
      stderr: result.stderr.toString(),
    };
  };
  const run = (n: number) => `owner-walk-root-B-claude-head-${n}`;
  const at = (dir: string, n: number, kind: "tar.gz" | "row.json") =>
    path.join(dir, "runs", `${run(n)}.${kind}`);
  /** The member names of a pack, sorted. */
  const members = (pack: string) =>
    childSpawn({ ...RIG_STEP, part: "tar -tzf" }, ["tar", "-tzf", pack])
      .stdout.toString()
      .trim()
      .split("\n")
      .sort();
  /** The type letters of a pack's members, as `tar -tv` lists them, one of each. */
  const types = (pack: string) => [
    ...new Set(
      childSpawn({ ...RIG_STEP, part: "tar -tvzf" }, ["tar", "-tvzf", pack])
        .stdout.toString()
        .trim()
        .split("\n")
        .map((line) => line[0])
    ),
  ];
  /** A pack of run N in DIR/runs that bash SCRIPT makes in a scratch directory ($1, which holds
   * the run's directory names), and the stored row beside it, which names the pack's sha256. */
  function plantPack(dir: string, n: number, script: string): string {
    const scratch = freshDir("planted-pack");
    const pack = at(dir, n, "tar.gz");
    mkdirSync(path.dirname(pack), { recursive: true });
    const made = bash(script, [scratch, pack]);
    expect({ code: made.code, stderr: made.stderr }).toEqual({ code: 0, stderr: "" });
    writeFileSync(
      at(dir, n, "row.json"),
      `${JSON.stringify({ outcome: "scored", run: run(n), pack: sha256(pack) })}\n`
    );
    return pack;
  }
  /** The `stored` lines a pod's log would hold for run N's two objects in DIR. */
  const storedLines = (dir: string, n: number) =>
    `stored runs/${run(n)}.tar.gz sha256 ${sha256(at(dir, n, "tar.gz"))}\nstored runs/${run(n)}.row.json sha256 ${sha256(at(dir, n, "row.json"))}\n`;

  // Catches: a Job whose runs live in the pod alone, so an eviction loses the transcripts the
  // scorer reads; a row stored before its pack, which a restart would count with no pack behind
  // it; a stored row that names no pack, which then pairs with any; a pack that keeps a symlink,
  // a FIFO or a hard link, or the files that can carry the batch's NATS credential; a pack with no
  // built-from, which a run scored again is held to, or with other bytes than the map's; and a run
  // the rig failed left unstored.
  test("each run is stored as it ends: its pack of regular files and directories, then its row, which names the pack's sha256; a run the rig failed too; without RT_STORE, none", () => {
    const store = plantStore();
    const here = plantLaunch();
    const work = freshDir("store-work");
    const stored = cell(work, here, 1, { RT_STORE: store.bin });
    expect({ code: stored.code, stderr: stored.stderr }).toEqual({ code: 0, stderr: "" });
    expect(store.calls()).toBe(
      [
        `put ${work}/stored/${run(1)}.tar.gz runs/${run(1)}.tar.gz`,
        `put ${work}/stored/${run(1)}.row.json runs/${run(1)}.row.json`,
        "",
      ].join("\n")
    );
    const pack = at(store.bucket, 1, "tar.gz");
    expect(members(pack)).toEqual(
      [
        `${run(1)}/`,
        `${run(1)}/built-from`,
        `${run(1)}/cwd/`,
        `${run(1)}/cwd/a`,
        `${run(1)}/cwd/b`,
        `${run(1)}/row.json`,
        `${run(1)}/state/`,
        `${run(1)}/texts/`,
        `${run(1)}/texts/world-request.json`,
        `${run(1)}/world.json`,
      ].sort()
    );
    expect(types(pack).sort()).toEqual(["-", "d"]);
    expect(
      childSpawn({ ...RIG_STEP, part: "tar -xzOf" }, [
        "tar",
        "-xzOf",
        pack,
        `${run(1)}/built-from`,
      ]).stdout.toString()
    ).toBe(readFileSync(path.join(work, "maps", "built-from", run(1)), "utf8"));
    expect(JSON.parse(readFileSync(at(store.bucket, 1, "row.json"), "utf8"))).toEqual({
      outcome: "scored",
      run: run(1),
      pack: sha256(pack),
    });
    expect(stored.stdout).toContain(`stored runs/${run(1)}.tar.gz sha256 ${sha256(pack)}`);
    expect(stored.stdout).toContain(
      `skill-scenarios: the pack of ${run(1)} leaves out 2 entries that are no regular file or directory: cwd/link rpc.in`
    );
    expect(existsSync(path.join(work, "stored", `${run(1)}.tar.gz`))).toBe(false);

    const failing = plantStore();
    const failed = cell(freshDir("store-failed"), here, 1, {
      RT_STORE: failing.bin,
      FAIL_RUN: "1",
    });
    expect(failed.code).toBe(0);
    expect(
      failing
        .calls()
        .trim()
        .split("\n")
        .map((call) => call.split(" ").at(-1))
    ).toEqual([1, 2, 3].flatMap((n) => [`runs/${run(n)}.tar.gz`, `runs/${run(n)}.row.json`]));
    expect(JSON.parse(readFileSync(at(failing.bucket, 1, "row.json"), "utf8")).outcome).toBe(
      "rig-error"
    );

    const bare = freshDir("store-none");
    const none = cell(bare, here, 1, {});
    expect({ code: none.code, stored: none.stdout.includes("stored ") }).toEqual({
      code: 0,
      stored: false,
    });
    expect(existsSync(path.join(bare, "stored"))).toBe(false);
  });

  // Catches: a pack that follows a link of the run's tree. find lists the run's regular files and
  // directories, and a process still running can swap a listed file for a link to a credential
  // before tar packs it; a tar that follows every listed path (--dereference) then packs and
  // uploads the credential's bytes, where tar must pack the link as a link, which restore-stored
  // refuses.
  test("a listed file swapped for a link before the pack is packed as that link, never as what it points at", () => {
    const store = plantStore();
    const pod = freshDir("store-swap");
    plantScored(pod, "head", { kind: "root", form: "B", family: "claude" }, 1, { read: true });
    const secret = path.join(freshDir("store-swap-secret"), "token");
    const credential = fixtureSecret("cred");
    writeFileSync(secret, `${credential}\n`);
    const stored = bash(
      [
        defs("note", "fail", "store_scored_run"),
        "work=$1 maps=$1/maps",
        'swap=$(readlink -f -- "$maps/runs/$2")/world.json secret=$3',
        // The swap a process still running could make between store_scored_run's find and its tar.
        'tar() { ln -sfn -- "$secret" "$swap"; command tar "$@"; }',
        'store_scored_run "$2"',
      ].join("\n"),
      [pod, run(1), secret],
      { RT_STORE: store.bin }
    );
    expect({ code: stored.code, stderr: stored.stderr }).toEqual({ code: 0, stderr: "" });
    const pack = at(store.bucket, 1, "tar.gz");
    expect(members(pack)).toContain(`${run(1)}/world.json`);
    expect(types(pack)).toContain("l");
    const bytes = childSpawn({ ...RIG_STEP, part: "tar -xOzf" }, ["tar", "-xOzf", pack]);
    expect(bytes.stdout.toString()).not.toContain(credential);
  });

  // Catches: a restart that launches its cell from nothing; one that counts a run whose row was
  // never stored; numbering that starts over and so stores over a run kept before; a bound of
  // three times the count that a restart resets; and a restore that takes a pack its row does not
  // name, or reads on past a get that failed.
  test("a restarted pod restores each run whose row is stored and names its pack, its cell skips and counts them, and a put of a name stored before the restart is made again", () => {
    const store = plantStore();
    const here = plantLaunch();
    // The first pod: run 1 scores and is stored whole. Then it stops between the two puts of run
    // 2: its pack is stored, its row is not.
    const first = freshDir("pod-first");
    expect(cell(first, here, 1, { RT_STORE: store.bin }).code).toBe(0);
    mkdirSync(path.join(first, "maps", "runs", run(2)));
    writeFileSync(
      path.join(first, "maps", "runs", run(2), "world.json"),
      '{"launch":"the stopped pod\'s"}\n'
    );
    const stopped = path.join(first, `${run(2)}.tar.gz`);
    expect(
      childSpawn({ ...RIG_STEP, part: "tar -czf" }, [
        "tar",
        "-czf",
        stopped,
        "-C",
        path.join(first, "maps", "runs"),
        run(2),
      ]).exitCode
    ).toBe(0);
    expect(
      childSpawn({ ...RIG_STEP, part: "rt-store put" }, [
        store.bin,
        "put",
        stopped,
        `runs/${run(2)}.tar.gz`,
      ]).exitCode
    ).toBe(0);

    const second = freshDir("pod-second");
    expect(restore(second, store.bin)).toEqual({
      code: 0,
      stdout: [
        `got runs/${run(1)}.row.json sha256 ${sha256(at(store.bucket, 1, "row.json"))}`,
        `got runs/${run(1)}.tar.gz sha256 ${sha256(at(store.bucket, 1, "tar.gz"))}`,
        "skill-scenarios: the store lists 3 names under runs/; 1 runs of owner-walk restored from it",
        "",
      ].join("\n"),
      stderr: "",
    });
    // The restored run is a run directory the map names (map_run), as a run of this pod is.
    const restored = path.join(second, "maps", "runs", run(1));
    expect(lstatSync(restored).isSymbolicLink()).toBe(true);
    expect(path.dirname(realpathSync(restored))).toBe(realpathSync(path.join(second, "runs")));
    expect(readFileSync(path.join(restored, "world.json"), "utf8")).toBe('{"launch":1}\n');
    expect(JSON.parse(readFileSync(path.join(restored, "row.json"), "utf8"))).toEqual({
      outcome: "scored",
      run: run(1),
    });
    expect(existsSync(path.join(second, "maps", "runs", run(2)))).toBe(false);
    // Its label's built-from is back in the map, as the first pod's run had it, and its directory
    // holds none.
    expect(readFileSync(path.join(second, "maps", "built-from", run(1)), "utf8")).toBe(
      readFileSync(path.join(first, "maps", "built-from", run(1)), "utf8")
    );
    expect(existsSync(path.join(restored, "built-from"))).toBe(false);
    // Its cell of two: run 1 counts, and its one launch is run 2, whose pack is stored again over
    // the stopped pod's.
    const resumed = cell(second, here, 2, { RT_STORE: store.bin });
    expect({ code: resumed.code, stderr: resumed.stderr }).toEqual({ code: 0, stderr: "" });
    expect(readFileSync(path.join(second, "launches"), "utf8")).toBe("2\n");
    const again = childSpawn({ ...RIG_STEP, part: "tar -xzOf" }, [
      "tar",
      "-xzOf",
      at(store.bucket, 2, "tar.gz"),
      `${run(2)}/world.json`,
    ]);
    expect(again.stdout.toString()).toBe('{"launch":2}\n');

    // A third pod, whose cell of three never scores again: the two stored runs are two of its nine
    // launches.
    const third = freshDir("pod-third");
    expect(restore(third, store.bin).code).toBe(0);
    const bound = cell(third, here, 3, { RT_STORE: store.bin, FAIL_RUN: "1" });
    expect({
      code: bound.code,
      stdout: bound.stdout.split("\n").filter((line) => line.startsWith("UNKNOWN")),
    }).toEqual({
      code: 0,
      stdout: [
        "UNKNOWN: owner-walk head root-B-claude: 2 scored runs of 3 after 9 launches, three times its count",
      ],
    });
    expect(readFileSync(path.join(third, "launches"), "utf8")).toBe("3\n4\n5\n6\n7\n8\n9\n");

    // Run 2's pack changed in the store after its pod stored it: the row names another sha256, so
    // the restore stops, naming both, and restores nothing of it.
    const changed = at(store.bucket, 2, "tar.gz");
    const named = JSON.parse(readFileSync(at(store.bucket, 2, "row.json"), "utf8")).pack;
    cpSync(at(store.bucket, 1, "tar.gz"), changed);
    const fourth = freshDir("pod-fourth");
    const refused = restore(fourth, store.bin);
    expect({ code: refused.code, stderr: refused.stderr.trim().split("\n").at(-1) }).toEqual({
      code: 1,
      stderr: `skill-scenarios: runs/${run(2)}.tar.gz is not the pack its row names: the row names ${named}, the store holds ${sha256(changed)}`,
    });
    expect(existsSync(path.join(fourth, "maps", "runs", run(2)))).toBe(false);
    // Run 2's pack gone from the store: its get fails, and the restore stops on it.
    rmSync(changed);
    const fifth = freshDir("pod-fifth");
    const missing = restore(fifth, store.bin);
    expect({ code: missing.code, stderr: missing.stderr.trim().split("\n").slice(-2) }).toEqual({
      code: 1,
      stderr: [
        `rt-store: get runs/${run(2)}.tar.gz answered HTTP 404`,
        `skill-scenarios: the get of runs/${run(2)}.tar.gz failed`,
      ],
    });
  });

  // Catches: a restore that unpacks a member by its name alone, so a symlink or a hard link in a
  // pack writes into another run's directory or outside the work directory.
  test("restore-stored refuses a pack holding a symlink, a hard link or a member outside its run, by its type, and writes nothing", () => {
    const cases: [string, string, string][] = [
      [
        "a symlink to run 1, then a file under it",
        String.raw`mkdir -p "$1/a" "$1/b/${run(3)}" && ln -s ${run(1)} "$1/a/${run(3)}" && echo planted >"$1/b/${run(3)}/world.json" && tar -cf "$1/p.tar" -C "$1/a" ${run(3)} && tar -rf "$1/p.tar" -C "$1/b" ${run(3)}/world.json && gzip -c "$1/p.tar" >"$2"`,
        `holds '${run(3)}', a symlink`,
      ],
      [
        "a hard link",
        String.raw`mkdir -p "$1/${run(3)}" && echo x >"$1/${run(3)}/a" && ln "$1/${run(3)}/a" "$1/${run(3)}/b" && tar --sort=name -czf "$2" -C "$1" ${run(3)}`,
        `holds '${run(3)}/b', a hard link`,
      ],
      [
        "a member beside its run",
        String.raw`mkdir -p "$1/${run(3)}" "$1/${run(1)}" && echo planted >"$1/${run(1)}/world.json" && tar -czf "$2" -C "$1" ${run(3)} ${run(1)}/world.json`,
        `holds '${run(1)}/world.json', which is not under ${run(3)}/`,
      ],
    ];
    for (const [what, script, refusal] of cases) {
      const store = plantStore();
      const bucket = store.bucket;
      plantPack(bucket, 3, script);
      const work = freshDir("restore-refuses");
      mkdirSync(path.join(work, "maps", "runs", run(1)), { recursive: true });
      writeFileSync(path.join(work, "maps", "runs", run(1), "world.json"), "run 1's own\n");
      const refused = restore(work, store.bin);
      expect({
        what,
        code: refused.code,
        stderr: refused.stderr.trim().split("\n").at(-1),
      }).toEqual({
        what,
        code: 1,
        stderr: `skill-scenarios: runs/${run(3)}.tar.gz ${refusal}: a pack holds its run's regular files and directories alone`,
      });
      expect({
        what,
        world: readFileSync(path.join(work, "maps", "runs", run(1), "world.json"), "utf8"),
      }).toEqual({
        what,
        world: "run 1's own\n",
      });
      expect({ what, three: existsSync(path.join(work, "maps", "runs", run(3))) }).toEqual({
        what,
        three: false,
      });
    }

    // A pack whose own row.json is not the row stored beside it, with every sha256 as the store
    // holds them: the pack passes its type check and its row names it, so the comparison of the
    // two rows is the one rule that can refuse it. Without that comparison the pack's row, not
    // the vouched one, would reach the cell.
    const store = plantStore();
    plantPack(
      store.bucket,
      3,
      `mkdir -p "$1/${run(3)}" && printf '%s\n' '{"outcome":"scored","run":"${run(3)}","pass":true}' >"$1/${run(3)}/row.json" && printf '%s\n' '{"launch":3}' >"$1/${run(3)}/world.json" && tar -czf "$2" -C "$1" ${run(3)}`
    );
    const work = freshDir("restore-two-rows");
    const differs = restore(work, store.bin);
    expect({
      rule: "restore-same-row",
      code: differs.code,
      stderr: differs.stderr.trim().split("\n").at(-1),
    }).toEqual({
      rule: "restore-same-row",
      code: 1,
      stderr: `skill-scenarios: runs/${run(3)}.tar.gz's row.json is not the row stored beside it`,
    });
    expect(existsSync(path.join(work, "maps", "runs", run(3)))).toBe(false);
  });

  // Catches: a store that packs the run's own directory alone, or a restore or a check of a
  // download that lays out the runs with no built-from beside them: the scorer reads a run's
  // label's model line from the built-from the map holds, so every stored run, scored again, is
  // the rig error of a run with no built-from, and no cell of it is read; a built-from put back
  // into the run's own directory, where its agent's files are; and a pack with no built-from
  // whose restore stops, says nothing, or holds the run to a built-from that a run of its name
  // left in the map.
  test("a stored run that restore-stored or check-stored lays out is scored again on the built-from its run started with, which no run's directory holds; a pack with none is restored by name, as the rig error it is", () => {
    const noBuiltFrom = "it has no built-from, so its label's model line cannot be read";
    const name = run(1);
    const builtFrom = `checkout /rig/label-trees/head/tree\ncommit ${"a".repeat(40)}\nmodel standin/standin-model\n`;
    // The run as rig.sh leaves it: its directory under a random name, the map's link to it, its
    // label's built-from in the map, and what the scorer reads of a run that ended on one model.
    const pod = freshDir("built-from-pod");
    const dir = path.join(pod, "runs", "0123456789abcdef");
    mkdirSync(path.join(dir, "sessions"), { recursive: true });
    mkdirSync(path.join(pod, "maps", "runs"), { recursive: true });
    mkdirSync(path.join(pod, "maps", "built-from"));
    symlinkSync("../../runs/0123456789abcdef", path.join(pod, "maps", "runs", name));
    writeFileSync(path.join(pod, "maps", "built-from", name), builtFrom);
    writeFileSync(
      path.join(dir, "dispatch.json"),
      `${JSON.stringify({ postgres: "pg-1", database: "run_0123456789abcdef", port: 20000, url: "http://127.0.0.1:20000" })}\n`
    );
    writeFileSync(path.join(dir, "out.txt"), "exit=0\n");
    writeFileSync(path.join(dir, "calls.jsonl"), "");
    writeFileSync(
      path.join(dir, "sessions", "session.jsonl"),
      [
        { type: "model_change", model: "standin/standin-model" },
        {
          type: "message",
          message: {
            role: "assistant",
            provider: "standin",
            model: "standin-model",
            content: [{ type: "text", text: "the plan" }],
          },
        },
      ]
        .map((entry) => `${JSON.stringify(entry)}\n`)
        .join("")
    );
    /** The row `score.ts runs RUNS --run` writes for the run. */
    const scoreRun = (runs: string) => {
      const scored = childSpawn({ ...SCRIPT_RUN, part: "score.ts runs --run" }, [
        "bun",
        path.join(scenarios, "score.ts"),
        "runs",
        runs,
        "--run",
        name,
      ]);
      expect({ code: scored.exitCode, stderr: scored.stderr.toString() }).toMatchObject({
        code: 0,
      });
      return JSON.parse(readFileSync(path.join(runs, name, "row.json"), "utf8"));
    };
    /** store_scored_run of the run $2 of the work directory $1. */
    const storing = `${defs("note", "fail", "store_scored_run")}\nwork=$1 maps=$1/maps\nstore_scored_run "$2"`;
    // The run holds no world, so its row is the rig error of that, which the scorer reaches only
    // past the model check: the row a run laid out from the store must score as again.
    const fresh = scoreRun(path.join(pod, "maps", "runs"));
    expect(fresh.outcome).toBe("rig-error");
    expect(fresh.error).not.toContain("model");

    const store = plantStore();
    const stored = bash(storing, [pod, name], { RT_STORE: store.bin });
    expect({ code: stored.code, stderr: stored.stderr }).toEqual({ code: 0, stderr: "" });
    // The store reads the map's built-from, and writes none into the run's directory.
    expect(existsSync(path.join(dir, "built-from"))).toBe(false);

    // A restart's restore: the run's row again, on the built-from back in the map, byte for byte.
    const second = freshDir("built-from-restored");
    expect(restore(second, store.bin)).toMatchObject({ code: 0, stderr: "" });
    expect(scoreRun(path.join(second, "maps", "runs"))).toEqual(fresh);
    expect(readFileSync(path.join(second, "maps", "built-from", name), "utf8")).toBe(builtFrom);
    expect(existsSync(path.join(second, "maps", "runs", name, "built-from"))).toBe(false);

    // A download's check: the built-from beside the checked runs, where the scorer reads it for a
    // run of <download>/checked.
    const download = freshDir("built-from-download");
    cpSync(store.bucket, download, { recursive: true });
    const log = path.join(pod, "job.log");
    writeFileSync(log, stored.stdout);
    const checked = childSpawn({ ...RIG_STEP, part: "rig.sh check-stored" }, [
      "bash",
      path.join(scenarios, "rig.sh"),
      "check-stored",
      download,
      log,
    ]);
    expect(checked.stdout.toString().split("\n")[0]).toBe(`checked ${name}: as stored`);
    expect(readFileSync(path.join(download, "built-from", name), "utf8")).toBe(builtFrom);
    expect(existsSync(path.join(download, "checked", name, "built-from"))).toBe(false);
    expect(scoreRun(path.join(download, "checked"))).toEqual(fresh);

    // A pack with no built-from, as the pack of a run whose map holds none: its restore names it,
    // restores the run, and leaves the map with no built-from of it, where a run of the name had
    // left one. A file of that name in the run's own directory, where the rig writes none, is no
    // label's built-from: the pack leaves it out by name.
    rmSync(path.join(pod, "maps", "built-from", name));
    writeFileSync(path.join(dir, "built-from"), "model standin/standin-model\n");
    const bare = plantStore();
    const without = bash(storing, [pod, name], { RT_STORE: bare.bin });
    expect({ code: without.code, stderr: without.stderr }).toEqual({ code: 0, stderr: "" });
    expect(without.stdout.split("\n").filter((line) => line.includes("built-from"))).toEqual([
      `skill-scenarios: the pack of ${name} leaves out the entry built-from of the run's own directory, where the rig writes none: a pack's built-from is the map's`,
      `skill-scenarios: the map holds no regular file built-from/${name}, so the pack of ${name} holds no built-from`,
    ]);
    expect(members(at(bare.bucket, 1, "tar.gz"))).not.toContain(`${name}/built-from`);
    const third = freshDir("built-from-none");
    mkdirSync(path.join(third, "maps", "built-from"), { recursive: true });
    writeFileSync(path.join(third, "maps", "built-from", name), builtFrom);
    const named = restore(third, bare.bin);
    expect({
      code: named.code,
      stderr: named.stderr,
      said: named.stdout.split("\n").filter((line) => line.includes("built-from")),
    }).toEqual({
      code: 0,
      stderr: "",
      said: [
        `skill-scenarios: runs/${name}.tar.gz holds no built-from, so the map holds none of ${name}: a score of it again is a rig error, because its label's model line cannot be read`,
      ],
    });
    expect(existsSync(path.join(third, "maps", "built-from", name))).toBe(false);
    expect(scoreRun(path.join(third, "maps", "runs"))).toMatchObject({
      outcome: "rig-error",
      error: noBuiltFrom,
    });
  });

  // Catches: a download read as the pods stored it with nothing compared, so an object changed or
  // mixed up after its store counts in a cell; a pack that is not the one its row names, as when
  // two Jobs on one key pair one's pack with the other's row; a later pod's get that vouches for
  // an object an earlier pod stored with another sha256; a pack whose links write into another
  // run or outside the download; a file name of the download read as two runs; a checked run
  // with no built-from beside it, another run's, or its own in its directory, so that a score of
  // it again reads none or the wrong one; and a check that read nothing and reports nothing wrong.
  test("rig.sh check-stored keeps each run whose row, logged sha256 and pack agree, and makes any other a rig error naming the object at fault", () => {
    const store = plantStore();
    const pod = freshDir("check-pod");
    plantScored(pod, "head", { kind: "root", form: "B", family: "claude" }, 1, { read: true });
    plantScored(pod, "head", { kind: "root", form: "B", family: "claude" }, 2, { read: false });
    const log = path.join(pod, "job.log");
    for (const n of [1, 2]) {
      const stored = bash(
        `${defs("note", "fail", "store_scored_run")}\nwork=$1 maps=$1/maps\nstore_scored_run "$2"`,
        [pod, run(n)],
        { RT_STORE: store.bin }
      );
      expect(stored.code).toBe(0);
      appendFileSync(log, `scored-job: a line of the Job's own\n${stored.stdout}`);
    }
    /** A download of the store, changed as CHANGE says. */
    const download = (change?: (dir: string) => void) => {
      const dir = freshDir("check-download");
      cpSync(store.bucket, dir, { recursive: true });
      change?.(dir);
      return dir;
    };
    /** `rig.sh check-stored` of DIR against LOGS (the Job's log when none is given). Each case's
     * count comes from the logs, so the Job's own cell line is part of every log planted here. */
    const check = (dir: string, ...logs: string[]) => {
      const result = childSpawn({ ...RIG_STEP, part: "rig.sh check-stored" }, [
        "bash",
        path.join(scenarios, "rig.sh"),
        "check-stored",
        dir,
        ...(logs.length > 0 ? logs : [log]),
      ]);
      const stdout = result.stdout.toString().trim().split("\n");
      return { code: result.exitCode, stdout, stderr: result.stderr.toString() };
    };
    /** The cell line a Job prints for CASE at COUNT, which is where the counts come from. */
    const cellLine = (name: string, count: number) =>
      `scored-job owner-walk head ${name}, label head: ${count} runs, ${count} scored, 0 rig errors, count ${count}; verdict fail\n`;
    appendFileSync(log, cellLine("root-B-claude", 2));
    const scored = (lines: string[]) => JSON.parse(lines.at(-1) ?? "{}").scored;

    const clean = download();
    const kept = check(clean);
    expect({ code: kept.code, stderr: kept.stderr, lines: kept.stdout.slice(0, 2) }).toEqual({
      code: 0,
      stderr: "",
      lines: [`checked ${run(1)}: as stored`, `checked ${run(2)}: as stored`],
    });
    expect(scored(kept.stdout)).toBe(2);
    expect(readFileSync(path.join(clean, "checked", run(2), "row.json"), "utf8")).toBe(
      readFileSync(path.join(pod, "maps", "runs", run(2), "row.json"), "utf8")
    );
    // Each run's built-from, which its pack holds, is laid out beside the checked runs, where the
    // scorer reads it for a run of <download>/checked, and not in the run's directory.
    for (const n of [1, 2]) {
      expect(readFileSync(path.join(clean, "built-from", run(n)), "utf8")).toBe(
        readFileSync(path.join(pod, "maps", "built-from", run(n)), "utf8")
      );
      expect(existsSync(path.join(clean, "checked", run(n), "built-from"))).toBe(false);
    }

    // One byte of run 2's stored row changed after the store.
    const logged = sha256(at(store.bucket, 2, "row.json"));
    const changed = download((dir) =>
      writeFileSync(
        at(dir, 2, "row.json"),
        readFileSync(at(dir, 2, "row.json"), "utf8").replace('"pass":false', '"pass":true')
      )
    );
    const fault = `runs/${run(2)}.row.json differs from the Job's log: logged ${logged}, downloaded ${sha256(at(changed, 2, "row.json"))}`;
    const differs = check(changed);
    expect({ code: differs.code, line: differs.stdout[1], last: differs.stdout.at(-1) }).toEqual({
      code: 1,
      line: `checked ${run(2)}: rig error: ${fault}`,
      // Run 2 is in no cell, but run 1 of its case is, so the case is covered and no run counts here.
      last: "check-stored: 1 of 2 runs are rig errors of the store, 0 entries of the download were left out, 1 cells are UNKNOWN at the counts the Job ran, 0 runs are in no cell, 0 cases the logs name no count for, 0 cases whose logs name two counts, 0 cases hold scored runs beyond their count, and 0 cases a cell line names have no run",
    });
    const row = JSON.parse(readFileSync(path.join(changed, "checked", run(2), "row.json"), "utf8"));
    expect(row).toEqual({
      outcome: "rig-error",
      run: run(2),
      scenario: "owner-walk",
      label: "head",
      case: "root-B-claude",
      error: `the store's objects of the run are at fault: ${fault}`,
    });
    expect(RunRow.safeParse(row).success).toBe(true);
    expect(differs.stderr).toContain(`${run(2)}: no world.json, so it is in no cell`);
    expect(scored(differs.stdout.slice(0, -1))).toBe(1);

    // Run 1's pack in place of run 2's, as when two Jobs share a key: run 2's row names another.
    const swapped = download((dir) => cpSync(at(dir, 1, "tar.gz"), at(dir, 2, "tar.gz")));
    const unlogged = path.join(pod, "unlogged-packs.log");
    writeFileSync(
      unlogged,
      readFileSync(log, "utf8").replace(/^stored runs\/\S+\.tar\.gz .*\n/gm, "")
    );
    expect(check(swapped, unlogged).stdout[1]).toBe(
      `checked ${run(2)}: rig error: runs/${run(2)}.tar.gz is not the pack its row names: the row names ${sha256(at(store.bucket, 2, "tar.gz"))}, the download holds ${sha256(at(store.bucket, 1, "tar.gz"))}`
    );

    // A later pod got run 1's row with another sha256 than the pod that stored it.
    const later = path.join(pod, "later.log");
    writeFileSync(later, `got runs/${run(1)}.row.json sha256 ${"0".repeat(64)}\n`);
    expect(check(download(), log, later).stdout[0]).toBe(
      `checked ${run(1)}: rig error: runs/${run(1)}.row.json was stored with sha256 ${sha256(at(store.bucket, 1, "row.json"))} and later got with sha256 ${"0".repeat(64)}`
    );

    // A later pod's log alone: each object it got, no log given stores. A run put into the store
    // by anything but a pod reads the same way, and both are refused.
    const gotOnly = path.join(pod, "got-only.log");
    writeFileSync(gotOnly, readFileSync(log, "utf8").replace(/^stored /gm, "got "));
    const alone = check(download(), gotOnly);
    expect({ code: alone.code, first: alone.stdout[0] }).toEqual({
      code: 1,
      first: `checked ${run(1)}: rig error: runs/${run(1)}.row.json was got with sha256 ${sha256(at(store.bucket, 1, "row.json"))}, and no log given stores it: give every pod's log; runs/${run(1)}.tar.gz was got with sha256 ${sha256(at(store.bucket, 1, "tar.gz"))}, and no log given stores it: give every pod's log`,
    });

    // Run 1's row stored a second time, with another sha256, after it was stored once: a stored
    // run is never stored again.
    const twice = path.join(pod, "twice.log");
    writeFileSync(
      twice,
      `${readFileSync(log, "utf8")}stored runs/${run(1)}.row.json sha256 ${"1".repeat(64)}\n`
    );
    expect(check(download(), twice).stdout[0]).toBe(
      `checked ${run(1)}: rig error: runs/${run(1)}.row.json was stored again after its run's row was stored: first with sha256 ${sha256(at(store.bucket, 1, "row.json"))}, then with sha256 ${"1".repeat(64)}`
    );
    // A pack stored twice before its run's row, as when a pod stopped between the two puts and the
    // next pod ran the run again: no fault.
    const repacked = path.join(pod, "repacked.log");
    writeFileSync(
      repacked,
      `stored runs/${run(2)}.tar.gz sha256 ${"2".repeat(64)}\n${readFileSync(log, "utf8")}`
    );
    const again = check(download(), repacked);
    expect({ code: again.code, lines: again.stdout.slice(0, 2) }).toEqual({
      code: 0,
      lines: [`checked ${run(1)}: as stored`, `checked ${run(2)}: as stored`],
    });

    const missing = check(download((dir) => rmSync(at(dir, 1, "tar.gz"))));
    expect({ code: missing.code, first: missing.stdout[0] }).toEqual({
      code: 1,
      first: `checked ${run(1)}: rig error: runs/${run(1)}.tar.gz is not in the download`,
    });

    // A whole run, row and pack, in the download that no log stores: the title rule of this
    // change. Its row is well formed and names its pack, so nothing but the logs can refuse it.
    const planted9 = download((dir) => {
      const name = run(9);
      const made = freshDir("planted-run-9");
      mkdirSync(path.join(made, name));
      const row = {
        outcome: "scored",
        run: name,
        scenario: "owner-walk",
        label: "head",
        case: "root-B-claude",
      };
      writeFileSync(path.join(made, name, "row.json"), `${JSON.stringify(row)}\n`);
      writeFileSync(
        path.join(made, name, "world.json"),
        readFileSync(path.join(pod, "maps", "runs", run(1), "world.json"))
      );
      const pack = path.join(dir, "runs", `${name}.tar.gz`);
      expect(
        childSpawn({ ...RIG_STEP, part: "tar -czf" }, ["tar", "-czf", pack, "-C", made, name])
          .exitCode
      ).toBe(0);
      writeFileSync(
        path.join(dir, "runs", `${name}.row.json`),
        `${JSON.stringify({ ...row, pack: sha256(pack) })}\n`
      );
    });
    const unstored = check(planted9);
    expect({
      rule: "no-stored-line",
      code: unstored.code,
      said: unstored.stdout.filter((line) => line.startsWith(`checked ${run(9)}:`)),
    }).toEqual({
      rule: "no-stored-line",
      code: 1,
      said: [
        `checked ${run(9)}: rig error: runs/${run(9)}.row.json has no stored line in the Job's logs`,
      ],
    });

    // Packs whose links would write into run 1 or outside the download, each logged as stored. The
    // file outside exists first: cp refuses a symlink that points nowhere, so without it a check
    // that writes through links would pass for that reason.
    const outside = path.join(freshDir("outside"), "written-through-a-link");
    writeFileSync(outside, "the outside file's own\n");
    const planted: [string, string, string][] = [
      [
        "a symlink to run 1, then a file under it",
        String.raw`mkdir -p "$1/a" "$1/b/${run(3)}" && ln -s ${run(1)} "$1/a/${run(3)}" && echo planted >"$1/b/${run(3)}/world.json" && tar -cf "$1/p.tar" -C "$1/a" ${run(3)} && tar -rf "$1/p.tar" -C "$1/b" ${run(3)}/world.json && gzip -c "$1/p.tar" >"$2"`,
        `holds '${run(3)}', a symlink`,
      ],
      [
        "a row.json that is an absolute symlink",
        String.raw`mkdir -p "$1/${run(3)}" && ln -s ${outside} "$1/${run(3)}/row.json" && tar -czf "$2" -C "$1" ${run(3)}`,
        `holds '${run(3)}/row.json', a symlink`,
      ],
      [
        "a hard link",
        String.raw`mkdir -p "$1/${run(3)}" && echo x >"$1/${run(3)}/a" && ln "$1/${run(3)}/a" "$1/${run(3)}/b" && tar --sort=name -czf "$2" -C "$1" ${run(3)}`,
        `holds '${run(3)}/b', a hard link`,
      ],
    ];
    for (const [what, script, refusal] of planted) {
      let plantedLog = "";
      const dir = download((d) => {
        plantPack(d, 3, script);
        plantedLog = path.join(d, "planted.log");
        writeFileSync(plantedLog, `${readFileSync(log, "utf8")}${storedLines(d, 3)}`);
      });
      const checked = check(dir, plantedLog);
      expect({ what, code: checked.code, line: checked.stdout[2] }).toEqual({
        what,
        code: 1,
        line: `checked ${run(3)}: rig error: runs/${run(3)}.tar.gz ${refusal}: a pack holds its run's regular files and directories alone`,
      });
      expect({
        what,
        world: readFileSync(path.join(dir, "checked", run(1), "world.json"), "utf8"),
      }).toEqual({
        what,
        world: readFileSync(path.join(pod, "maps", "runs", run(1), "world.json"), "utf8"),
      });
      expect({ what, outside: readFileSync(outside, "utf8") }).toEqual({
        what,
        outside: "the outside file's own\n",
      });
    }

    // A file of the download whose name holds a line break is no run's name.
    const broken = download((dir) =>
      cpSync(at(dir, 1, "row.json"), path.join(dir, "runs", `${run(1)}\n${run(2)}.row.json`))
    );
    const odd = check(broken);
    expect({ code: odd.code, lines: odd.stdout.slice(0, 3) }).toEqual({
      code: 1,
      lines: [
        `UNKNOWN: $'${run(1)}\\n${run(2)}.row.json' in ${broken}/runs is no run's object: it is left out`,
        `checked ${run(1)}: as stored`,
        `checked ${run(2)}: as stored`,
      ],
    });

    // Entries of runs/ that are no run's object: a text file, a dotfile and a directory are each
    // named and left out, and the check exits 1 though every run is as stored.
    const extra = download((dir) => {
      writeFileSync(path.join(dir, "runs", "notes.txt"), "a note\n");
      writeFileSync(path.join(dir, "runs", ".hidden"), "hidden\n");
      mkdirSync(path.join(dir, "runs", "extra"));
      // Named like a run's object, but no regular file: a symlink to run 1's row, and a directory.
      // Taken as run 6's and run 7's objects, each would be a run whose other object is missing.
      symlinkSync(at(dir, 1, "row.json"), at(dir, 6, "row.json"));
      mkdirSync(at(dir, 7, "tar.gz"));
    });
    const leftOut = check(extra);
    expect({
      code: leftOut.code,
      first: leftOut.stdout.slice(0, 5),
      last: leftOut.stdout.at(-1),
    }).toEqual({
      code: 1,
      first: [
        `UNKNOWN: .hidden in ${extra}/runs is no run's object: it is left out`,
        `UNKNOWN: extra in ${extra}/runs is no run's object: it is left out`,
        `UNKNOWN: notes.txt in ${extra}/runs is no run's object: it is left out`,
        `UNKNOWN: ${run(6)}.row.json in ${extra}/runs is no run's object: it is left out`,
        `UNKNOWN: ${run(7)}.tar.gz in ${extra}/runs is no run's object: it is left out`,
      ],
      last: "check-stored: 0 of 2 runs are rig errors of the store, 5 entries of the download were left out, 0 cells are UNKNOWN at the counts the Job ran, 0 runs are in no cell, 0 cases the logs name no count for, 0 cases whose logs name two counts, 0 cases hold scored runs beyond their count, and 0 cases a cell line names have no run",
    });

    // A pack with no row beside it and no line in any log: its run is named by the pack, and is a
    // rig error.
    const packOnly = download((dir) => cpSync(at(dir, 1, "tar.gz"), at(dir, 5, "tar.gz")));
    const lone = check(packOnly);
    expect({ code: lone.code, line: lone.stdout[2] }).toEqual({
      code: 1,
      line: `checked ${run(5)}: rig error: runs/${run(5)}.row.json is not in the download`,
    });

    // The cells are at the count the Job's own logs name for each case: a log naming 3 for a cell
    // of two runs reads UNKNOWN, and the caller passes no count at all.
    const countLog = path.join(pod, "count-3.log");
    writeFileSync(
      countLog,
      readFileSync(log, "utf8").replace(cellLine("root-B-claude", 2), cellLine("root-B-claude", 3))
    );
    const short = check(download(), countLog);
    const shortCell = JSON.parse(short.stdout.at(-2) ?? "{}");
    expect({
      code: short.code,
      cell: [shortCell.cell, shortCell.count, shortCell.scored, shortCell.verdict],
    }).toEqual({
      code: 1,
      cell: ["guidance/root-B-claude", 3, 2, "UNKNOWN"],
    });
    expect(JSON.parse(kept.stdout.at(-1) ?? "{}").count).toBe(2);

    // A case the logs name no count for is a fault: its cell would be measured against nothing.
    const noCount = path.join(pod, "no-count.log");
    writeFileSync(noCount, readFileSync(log, "utf8").replace(cellLine("root-B-claude", 2), ""));
    const uncounted = check(download(), noCount);
    // The reading is the message and the count of uncounted runs, never the exit: this download's
    // B cell is UNKNOWN at its form's default of 3 as well, and that gives exit 1 by itself.
    expect({
      code: uncounted.code,
      said: uncounted.stdout.filter((line) =>
        line.startsWith("UNKNOWN: the Job's logs name no count")
      ),
      last: uncounted.stdout.at(-1),
    }).toEqual({
      code: 1,
      said: [
        "UNKNOWN: the Job's logs name no count for head root-B-claude, so its cell is measured against nothing",
      ],
      last: "check-stored: 0 of 2 runs are rig errors of the store, 0 entries of the download were left out, 1 cells are UNKNOWN at the counts the Job ran, 0 runs are in no cell, 1 cases the logs name no count for, 0 cases whose logs name two counts, 0 cases hold scored runs beyond their count, and 0 cases a cell line names have no run",
    });

    // Two logs naming different counts for one case: a contradiction, not a tie the order of the
    // arguments breaks. Read either way round, the check must name both counts. The reading is the
    // message, never the exit: an UNKNOWN cell gives exit 1 too, and a row that cannot tell the
    // two apart holds neither rule.
    const one = path.join(pod, "count-1.log");
    writeFileSync(
      one,
      readFileSync(log, "utf8").replace(cellLine("root-B-claude", 2), cellLine("root-B-claude", 1))
    );
    const clash =
      "UNKNOWN: head root-B-claude: the Job's logs name the counts 1 and 2 for it, so no count of its own decides it, and no cell of it is read";
    // One download read both ways round, and the WHOLE of each reading compared: a row that
    // compares a subset of the output cannot see a difference outside that subset, and the
    // printed cell and the UNKNOWN count had been the last log's while the exit was not.
    const both = download();
    const orders = [
      [one, log],
      [log, one],
    ].map((order) => check(both, ...order));
    expect({ rule: "clash-order", code: orders[0]?.code, stderr: orders[0]?.stderr }).toEqual({
      rule: "clash-order",
      code: 1,
      stderr: orders[1]?.stderr,
    });
    expect({ rule: "clash-order", stdout: orders[0]?.stdout }).toEqual({
      rule: "clash-order",
      stdout: orders[1]?.stdout ?? [],
    });
    // No cell of the disagreeing case is read, so no cell line is printed and none is UNKNOWN.
    expect({
      rule: "clash-read",
      code: orders[0]?.code,
      said: orders[0]?.stdout.filter((line) => line.startsWith("UNKNOWN:")),
      cells: orders[0]?.stdout.filter((line) => line.startsWith("{")),
      last: orders[0]?.stdout.at(-1),
    }).toEqual({
      rule: "clash-read",
      code: 1,
      said: [clash],
      cells: [],
      last: "check-stored: 0 of 2 runs are rig errors of the store, 0 entries of the download were left out, 0 cells are UNKNOWN at the counts the Job ran, 0 runs are in no cell, 0 cases the logs name no count for, 1 cases whose logs name two counts, 0 cases hold scored runs beyond their count, and 0 cases a cell line names have no run",
    });

    // Scored runs beyond the count: the cell takes its first `count` scored runs, so the rest
    // would be dropped with nothing said, which is the fault the per-case count exists to stop.
    // Named, not inferred from the exit.
    const low = check(download(), one);
    expect({
      rule: "surplus",
      code: low.code,
      said: low.stdout.filter((line) => line.includes("would be dropped")),
    }).toEqual({
      rule: "surplus",
      code: 1,
      said: [
        "UNKNOWN: head root-B-claude: the Job's logs name the count 1, and the store holds 2 scored runs of it, so 1 of them would be dropped",
      ],
    });

    // A run the rig failed is stored too, and is no scored run: an honest count-1 Job whose first
    // run is a rig error and whose second scores holds two runs of the case at count 1, and that
    // is no fault. Only the scored runs are counted against the count.
    const failedFirst = download((dir) => {
      const made = freshDir("failed-run-1");
      mkdirSync(path.join(made, run(1)));
      writeFileSync(
        path.join(made, run(1), "row.json"),
        `${JSON.stringify({ outcome: "rig-error", run: run(1), scenario: "owner-walk", label: "head", case: "root-B-claude", error: "the launch failed" })}\n`
      );
      const pack = at(dir, 1, "tar.gz");
      expect(
        childSpawn({ ...RIG_STEP, part: "tar -czf" }, ["tar", "-czf", pack, "-C", made, run(1)])
          .exitCode
      ).toBe(0);
      writeFileSync(
        at(dir, 1, "row.json"),
        `${JSON.stringify({ outcome: "rig-error", run: run(1), scenario: "owner-walk", label: "head", case: "root-B-claude", error: "the launch failed", pack: sha256(pack) })}\n`
      );
    });
    const oneScored = path.join(pod, "one-scored.log");
    writeFileSync(
      oneScored,
      `${readFileSync(log, "utf8")
        .replace(/^stored runs\/owner-walk-root-B-claude-head-1\..*\n/gm, "")
        .replace(
          cellLine("root-B-claude", 2),
          cellLine("root-B-claude", 1)
        )}${storedLines(failedFirst, 1)}`
    );
    const honest = check(failedFirst, oneScored);
    expect({
      rule: "scored-only",
      code: honest.code,
      said: honest.stdout.filter((line) => line.startsWith("UNKNOWN:")),
      stderr: honest.stderr.includes(`${run(1)}: no world.json`),
    }).toEqual({ rule: "scored-only", code: 0, said: [], stderr: true });
    // Run 1's pack here holds no built-from: the run is as stored, its line says so, and none is
    // laid out for it, where run 2's is.
    expect({
      rule: "no-built-from",
      first: honest.stdout[0],
      laid: [1, 2].map((n) => existsSync(path.join(failedFirst, "built-from", run(n)))),
    }).toEqual({
      rule: "no-built-from",
      first: `checked ${run(1)}: as stored, with no built-from: its pack holds none`,
      laid: [false, true],
    });

    // A cell line naming a case no run of which is in the download or the logs: measured by
    // nothing, and said so by name.
    const absent = path.join(pod, "absent.log");
    writeFileSync(absent, `${readFileSync(log, "utf8")}${cellLine("child-B-claude", 3)}`);
    const unrun = check(download(), absent);
    expect({
      rule: "unrun",
      code: unrun.code,
      said: unrun.stdout.filter((line) => line.includes("no run of it is in")),
    }).toEqual({
      rule: "unrun",
      code: 1,
      said: [
        "UNKNOWN: the Job's logs name the count 3 for head child-B-claude, and no run of it is in the download or the logs",
      ],
    });

    // A cell line of another scenario names no count of owner-walk's.
    const other = path.join(pod, "other-scenario.log");
    writeFileSync(
      other,
      readFileSync(log, "utf8").replace(
        cellLine("root-B-claude", 2),
        "scored-job ask-on-message strict root-B-claude, label head: 1 runs, 1 scored, 0 rig errors, count 1; verdict fail\n"
      )
    );
    const foreign = check(download(), other);
    expect({
      code: foreign.code,
      said: foreign.stdout.filter((line) => line.includes("name no count for head root-B-claude")),
    }).toEqual({
      code: 1,
      said: [
        "UNKNOWN: the Job's logs name no count for head root-B-claude, so its cell is measured against nothing",
      ],
    });

    // The row beside the pack is not the row inside it, with both sha256 as the log names them:
    // only the comparison of the two rows can see it, so the row reads the rig error by name.
    const threeLog = path.join(pod, "with-three.log");
    const twoRows = download((dir) => {
      plantPack(
        dir,
        3,
        `mkdir -p "$1/${run(3)}" && printf '%s\n' '{"outcome":"scored","run":"${run(3)}","scenario":"owner-walk"}' >"$1/${run(3)}/row.json" && tar -czf "$2" -C "$1" ${run(3)}`
      );
    });
    writeFileSync(threeLog, `${readFileSync(log, "utf8")}${storedLines(twoRows, 3)}`);
    const notSame = check(twoRows, threeLog);
    expect({
      rule: "same-row",
      code: notSame.code,
      said: notSame.stdout.filter((line) => line.startsWith(`checked ${run(3)}:`)),
    }).toEqual({
      rule: "same-row",
      code: 1,
      said: [
        `checked ${run(3)}: rig error: runs/${run(3)}.tar.gz's row.json is not the row stored beside it`,
      ],
    });

    // The no-count rule on its own. The section above reads a B case, whose form runs three
    // times, so its cell is UNKNOWN at 2 runs and the check exits 1 whether or not the uncounted
    // case is in the exit. A C case runs once, so its cell is decided at its form's runs, and the
    // only difference between these two readings is the cell line: the first exits 1, the second
    // 0, so the exit belongs to the rule.
    const cStore = plantStore();
    const cPod = freshDir("check-pod-c");
    const cName = "owner-walk-root-C-claude-head-1";
    plantScored(cPod, "head", { kind: "root", form: "C", family: "claude" }, 1, {
      read: true,
      cites: true,
    });
    const cStored = bash(
      `${defs("note", "fail", "store_scored_run")}\nwork=$1 maps=$1/maps\nstore_scored_run "$2"`,
      [cPod, cName],
      { RT_STORE: cStore.bin }
    );
    expect({ code: cStored.code, stderr: cStored.stderr }).toEqual({ code: 0, stderr: "" });
    const cDownload = freshDir("check-download-c");
    cpSync(cStore.bucket, cDownload, { recursive: true });
    const noLine = path.join(cPod, "no-cell-line.log");
    writeFileSync(noLine, cStored.stdout);
    const cUncounted = check(cDownload, noLine);
    expect({
      rule: "uncounted",
      code: cUncounted.code,
      said: cUncounted.stdout.filter((line) => line.startsWith("UNKNOWN:")),
    }).toEqual({
      rule: "uncounted",
      code: 1,
      said: [
        "UNKNOWN: the Job's logs name no count for head root-C-claude, so its cell is measured against nothing",
      ],
    });
    const withLine = path.join(cPod, "cell-line.log");
    writeFileSync(withLine, `${cStored.stdout}${cellLine("root-C-claude", 1)}`);
    const cNamed = check(cDownload, withLine);
    expect({
      rule: "uncounted",
      code: cNamed.code,
      first: cNamed.stdout[0],
      stderr: cNamed.stderr,
    }).toEqual({
      rule: "uncounted",
      code: 0,
      first: `checked ${cName}: as stored`,
      stderr: "",
    });

    // A Job whose cases ran to counts of their own, as a default Job's do (its head cases run A
    // three times, B three times and C once). One count for the whole Job cannot read it: at 2 the
    // one-run cell is short, and at 1 the two-run cell is decided on half its runs. Each case at
    // the count its own cell line names reads every cell decided, and the check exits 0.
    const mixed = freshDir("check-mixed");
    mkdirSync(path.join(mixed, "runs"));
    const mixedLog = path.join(mixed, "job.log");
    let mixedLines = "";
    for (const [name, kind, count] of [
      ["root-B-claude", "root", 2],
      ["child-B-claude", "child", 1],
    ] as const) {
      for (let n = 1; n <= count; n += 1) {
        const runName = `owner-walk-${name}-head-${n}`;
        const made = freshDir(`mixed-${runName}`);
        plantScored(made, "head", { kind, form: "B", family: "claude" }, n, { read: true });
        const pack = path.join(mixed, "runs", `${runName}.tar.gz`);
        expect(
          childSpawn({ ...RIG_STEP, part: "tar -czf" }, [
            "tar",
            "-czf",
            pack,
            "-C",
            path.join(made, "maps", "runs"),
            runName,
          ]).exitCode
        ).toBe(0);
        const stored = path.join(mixed, "runs", `${runName}.row.json`);
        writeFileSync(
          stored,
          `${JSON.stringify({ ...JSON.parse(readFileSync(path.join(made, "maps", "runs", runName, "row.json"), "utf8")), pack: sha256(pack) })}\n`
        );
        mixedLines += `stored runs/${runName}.tar.gz sha256 ${sha256(pack)}\nstored runs/${runName}.row.json sha256 ${sha256(stored)}\n`;
      }
      mixedLines += cellLine(name, count);
    }
    writeFileSync(mixedLog, mixedLines);
    const defaulted = check(mixed, mixedLog);
    expect({
      code: defaulted.code,
      cells: defaulted.stdout
        .filter((line) => line.startsWith("{"))
        .map((line) => JSON.parse(line))
        .map(({ cell, count, scored, verdict }) => [cell, count, scored, verdict]),
    }).toEqual({
      code: 0,
      cells: [
        ["guidance/child-B-claude", 1, 1, "pass"],
        ["guidance/root-B-claude", 2, 2, "pass"],
      ],
    });

    // Runs that reach no cell: three rig-error rows as scored_rig_error writes them, with no
    // world.json, beside the two whole runs. The cells cover root-B-claude and not child-B-claude,
    // so the check says so and exits 1, where counting UNKNOWN cells alone reads it as clean.
    const childRuns = [1, 2, 3].map((n) => `owner-walk-child-B-claude-head-${n}`);
    let childLog = "";
    const children = download((dir) => {
      childLog = path.join(dir, "child.log");
      let lines = readFileSync(log, "utf8");
      for (const name of childRuns) {
        const made = freshDir(`child-${name}`);
        mkdirSync(path.join(made, name));
        const row = {
          outcome: "rig-error",
          run: name,
          scenario: "owner-walk",
          label: "head",
          case: "child-B-claude",
          error: "the launch failed",
        };
        writeFileSync(path.join(made, name, "row.json"), `${JSON.stringify(row)}\n`);
        const pack = path.join(dir, "runs", `${name}.tar.gz`);
        expect(
          childSpawn({ ...RIG_STEP, part: "tar -czf" }, ["tar", "-czf", pack, "-C", made, name])
            .exitCode
        ).toBe(0);
        const stored = path.join(dir, "runs", `${name}.row.json`);
        writeFileSync(stored, `${JSON.stringify({ ...row, pack: sha256(pack) })}\n`);
        lines += `stored runs/${name}.tar.gz sha256 ${sha256(pack)}\nstored runs/${name}.row.json sha256 ${sha256(stored)}\n`;
      }
      writeFileSync(childLog, `${lines}${cellLine("child-B-claude", 3)}`);
    });
    const uncovered = check(children, childLog);
    expect({
      code: uncovered.code,
      covered: uncovered.stdout.filter((line) => line.startsWith("UNKNOWN: no cell covers")),
      last: uncovered.stdout.at(-1),
    }).toEqual({
      code: 1,
      covered: childRuns.map(
        () =>
          "UNKNOWN: no cell covers head child-B-claude: its runs are in none, so nothing was measured of it"
      ),
      last: "check-stored: 0 of 5 runs are rig errors of the store, 0 entries of the download were left out, 0 cells are UNKNOWN at the counts the Job ran, 3 runs are in no cell, 0 cases the logs name no count for, 0 cases whose logs name two counts, 0 cases hold scored runs beyond their count, and 0 cases a cell line names have no run",
    });

    // A control form's run is covered by its form's cell, not by a cell of its case: cells() keys
    // ctl-d's cell `<stage>/D`, where the run's name holds root-D-claude. Its cell is UNKNOWN until
    // all twelve owners are in, so the reading here is the cover line, which must not appear.
    let controlLog = "";
    const controlled = download((dir) => {
      const name = "owner-walk-root-D-claude-ctl-d-1";
      const made = freshDir("control-run");
      plantScored(made, "ctl-d", { kind: "root", form: "D", family: "claude" }, 1, { read: true });
      const pack = path.join(dir, "runs", `${name}.tar.gz`);
      expect(
        childSpawn({ ...RIG_STEP, part: "tar -czf" }, [
          "tar",
          "-czf",
          pack,
          "-C",
          path.join(made, "maps", "runs"),
          name,
        ]).exitCode
      ).toBe(0);
      const stored = path.join(dir, "runs", `${name}.row.json`);
      writeFileSync(
        stored,
        `${JSON.stringify({ ...JSON.parse(readFileSync(path.join(made, "maps", "runs", name, "row.json"), "utf8")), pack: sha256(pack) })}\n`
      );
      controlLog = path.join(dir, "control.log");
      writeFileSync(
        controlLog,
        `${readFileSync(log, "utf8")}stored runs/${name}.tar.gz sha256 ${sha256(pack)}\nstored runs/${name}.row.json sha256 ${sha256(stored)}\nscored-job owner-walk controls root-D-claude, label ctl-d: the control guidance/D over every owner: 1 runs, 1 scored, 0 rig errors, count 12, 3 of each case; verdict UNKNOWN\n`
      );
    });
    const covered = check(controlled, controlLog);
    expect({
      rule: "control-cell",
      code: covered.code,
      uncovered: covered.stdout.filter((line) => line.startsWith("UNKNOWN: no cell covers")),
      // A control's cell line ends its count with a comma, a case form's with a semicolon: both
      // are counts, so neither case is uncounted here.
      uncounted: covered.stdout.filter((line) =>
        line.startsWith("UNKNOWN: the Job's logs name no count")
      ),
      cells: covered.stdout
        .filter((line) => line.startsWith("{"))
        .map((line) => JSON.parse(line))
        .map(({ cell, count }) => [cell, count]),
    }).toEqual({
      rule: "control-cell",
      code: 1,
      uncovered: [],
      uncounted: [],
      cells: [
        ["guidance/D", 12],
        ["guidance/root-B-claude", 2],
      ],
    });

    // A download with no runs/ at all, as an empty key gives: UNKNOWN, never a pass.
    const bare = freshDir("check-bare");
    expect(check(bare)).toEqual({
      code: 1,
      stdout: [`UNKNOWN: ${bare}/runs is no directory: nothing was checked`],
      stderr: "",
    });

    // The store emptied before the check: UNKNOWN, never a pass, whatever the Job's log names.
    const emptied = freshDir("check-emptied");
    mkdirSync(path.join(emptied, "runs"));
    expect(check(emptied)).toEqual({
      code: 1,
      stdout: [`UNKNOWN: ${emptied}/runs holds no object: nothing was checked`],
      stderr: "",
    });
    // A download of no run's object, and a log that names none.
    const nothing = freshDir("check-nothing");
    mkdirSync(path.join(nothing, "runs"));
    writeFileSync(path.join(nothing, "runs", "notes.row.json"), "{}\n");
    const emptyLog = path.join(nothing, "job.log");
    writeFileSync(emptyLog, "");
    expect(check(nothing, emptyLog)).toEqual({
      code: 1,
      stdout: [
        `UNKNOWN: notes.row.json in ${nothing}/runs is no run's object: it is left out`,
        `UNKNOWN: neither the Job's logs nor ${nothing}/runs name an owner-walk run: nothing was checked`,
      ],
      stderr: "",
    });
  });

  test("T47: a controller-p0 world check failure is a rig error and starts no session", () => {
    const work = freshDir("controller-world-work");
    const launcher = freshDir("controller-world-launch");
    const passwdHome = freshDir("controller-passwd-home");
    writeFileSync(
      path.join(launcher, "rig.sh"),
      [
        "set -euo pipefail",
        defs(
          "fail",
          "map_run",
          "controller_profile_plugin",
          "controller_plugin_inventory",
          "controller_session"
        ),
        String.raw`
work=$SKILL_SCENARIOS_WORK maps=$SKILL_SCENARIOS_WORK/maps here=$SCENARIOS co=$SCENARIOS
R=$(map_run "$2-$SKILL_SCENARIOS_FAMILY-$3-$4")
daemon_pid=1 proxy_pid=1 dispatch_port=1
profile=fixture-profile pin=fixture-pin pin_sha256=fixture-digest
mkdir -p "$R/bin" "$R/cwd" "$R/fixed" "$R/logs" "$R/control-home/.config/agent-secrets"
printf '{"project":"W012345678"}\n' >"$R/fixture.json"
case "$WORLD_CASE" in
  pane|passwd)
    printf 'AGENT_SECRETS_URL=https://not-a-broker.invalid/final-home\n' >"$R/control-home/.config/agent-secrets/config"
    ;;
esac
cat >"$R/omp" <<'OMP'
#!/bin/sh
[ "$*" = 'plugin list --json' ] || exit 2
[ "$HOME/../cwd" -ef . ] || exit 2
[ -z "$OMP_CONFIG_ROOT" ] || exit 2
profile_dir="$HOME/.omp/profiles/$OMP_PROFILE"
if [ -f "$HOME/../agent-env-fifo-case" ]; then
  # Simulate the loader's failure without opening the FIFO.
  : >"$HOME/../plugin-list-invoked"
  printf 'cannot list plugins in the controller profile\n' >&2
  exit 1
fi
IFS= read -r listing <"$profile_dir/plugin-list.json" || exit 2
printf '%s\n' "$listing"
if [ -f "$profile_dir/fail-listing" ]; then
  printf '%s\n' "$HOME" >&2
  exit 1
fi
OMP
chmod 700 "$R/omp"
rig_omp() {
  [ "$*" = 'fixture-pin fixture-digest' ] || return 2
  printf '%s\n' "$R/omp"
}
start_process() { printf 'listening on http://127.0.0.1:19000\n' >"$R/logs/$1.log"; }
await_start() { :; }
base_env() {
  local profile_dir="$R/home/.omp/profiles/$profile"
  mkdir -p "$profile_dir" "$R/tmp"
  printf 'HOME=%s\nPATH=%s\nOMP_PROFILE=%s\n' "$R/home" "$R/bin" "$profile" >"$R/pane.env"
  printf '{"npm":[],"marketplace":[]}\n' >"$profile_dir/plugin-list.json"
}
standins() { :; }
pod_standins() {
  printf '#!/bin/sh\nexit 1\n' >"$R/bin/agent-secrets"
  chmod 700 "$R/bin/agent-secrets"
}
controller_launch() {
  local profile_dir="$R/control-home/.omp/profiles/final-profile"
  mkdir -p "$profile_dir"
  printf 'HOME=%s\nOMP_PROFILE=final-profile\n' "$R/control-home" >>"$R/pane.env"
  case "$WORLD_CASE" in
    plugin)
      mkdir -p "$R/profile-package/tools"
      printf '{"name":"profile-only","version":"1.0.0","omp":{"bin":["tools"]}}\n' >"$R/profile-package/package.json"
      printf '#!/bin/sh\nexit 1\n' >"$R/profile-package/tools/agent-secrets"
      chmod 700 "$R/profile-package/tools/agent-secrets"
      jq -cn --arg path "$R/profile-package" \
        '{npm:[{name:"profile-only",version:"1.0.0",$path,enabled:true,manifest:{version:"1.0.0"},enabledFeatures:null}],marketplace:[]}' >"$profile_dir/plugin-list.json"
      ;;
    *)
      printf '{"npm":[],"marketplace":[]}\n' >"$profile_dir/plugin-list.json"
      ;;
  esac
  if [ "$WORLD_CASE" = listing ]; then
    : >"$profile_dir/fail-listing"
  elif [ "$WORLD_CASE" = agent-env-fifo ]; then
    mkdir -p "$profile_dir/agent"
    mkfifo "$profile_dir/agent/.env"
    : >"$R/agent-env-fifo-case"
  fi
  printf '{"systemPromptFile":"%s"}\n' "$R/fixture.json" >"$R/texts/launch-answer.json"
}
getent() {
  [ "$*" = "passwd $UID" ] || exit 2
  [ "$WORLD_CASE" != passwd ] || return 2
  printf 'fixture:x:%s:1::%s:/bin/bash\n' "$UID" "$PASSWD_HOME"
}
route_scored_model() { :; }
launch_rpc() { : >"$R/launched"; }
capture_controller_envoy() { :; }
seed_ts() { :; }
controller_session "$3" "$R/fixed"
`,
      ].join("\n")
    );
    const failures = [
      ["pane", "the settings file under the pane's HOME names a broker"],
      ["passwd", "could not determine the password-database home for the current user"],
      ["plugin", "another agent-secrets executable in a plugin bin directory"],
      ["listing", "cannot list plugins in the controller profile"],
      ["agent-env-fifo", "the agent environment file under the pane's HOME is not a regular file"],
    ] as const;

    for (const [n, [worldCase, reason]] of failures.entries()) {
      const name = `controller-p0-claude-head-${n + 1}`;
      const attempt = bash(
        [
          "set -euo pipefail",
          defs("map_run", "scored_rig_error", "scored_attempt"),
          "work=$1 maps=$1/maps here=$2 start=0 scored_index=0",
          "score_scored_run() { :; }; store_scored_run() { :; }",
          'scored_attempt controller-p0 head claude "$3"',
        ].join("\n"),
        [work, launcher, String(n + 1)],
        {
          SKILL_SCENARIOS_WORK: work,
          SCENARIOS: scenarios,
          PASSWD_HOME: passwdHome,
          WORLD_CASE: worldCase,
          OMP_CONFIG_ROOT: "/not-the-run-profile",
        }
      );
      expect(attempt.code).toBe(0);
      const run = path.join(work, "maps/runs", name);
      const row = path.join(run, "row.json");
      const errorFile = path.join(run, "rig-error.txt");
      const expectedRow = {
        case: "claude",
        error: `the rig failed the run: ${reason}`,
        label: "head",
        outcome: "rig-error",
        run: name,
        scenario: "controller-p0",
      };
      // Compare exact diagnostics without printing discovered paths or values on a mismatch.
      expect({
        worldCase,
        rowMatches:
          existsSync(row) && isDeepStrictEqual(JSON.parse(readFileSync(row, "utf8")), expectedRow),
        launched: existsSync(path.join(run, "launched")),
        stdoutEmpty: attempt.stdout === "",
        stderrMatches: attempt.stderr === `skill-scenarios: ${reason}\n`,
        reasonMatches: existsSync(errorFile) && readFileSync(errorFile, "utf8") === `${reason}\n`,
        fifoListingInvoked: existsSync(path.join(run, "plugin-list-invoked")),
        inventoryLeft: existsSync(path.join(run, "secrets/controller-plugins.json")),
      }).toEqual({
        worldCase,
        rowMatches: true,
        launched: false,
        stdoutEmpty: true,
        stderrMatches: true,
        reasonMatches: true,
        fifoListingInvoked: false,
        inventoryLeft: false,
      });
    }
  });

  const profileOmp = process.env.LEGION_TEST_OMP;
  const controllerProfileWork = temporaryDirectories("rig-controller-profile", { root: workRoot });
  const pluginCommands: Wait = {
    part: "read plugin inventories before and after disabling Envoy",
    // One script bound each for setup, the first list, disable, and the second list.
    boundMs: 4 * SCRIPT_RUN.boundMs,
  };
  const skipProfileOmp = profileOmp === undefined && process.env.GITHUB_ACTIONS !== "true";
  if (skipProfileOmp)
    console.error(
      "UNKNOWN: rig.test.ts's controller profile inventory row needs pinned Oh My Pi (LEGION_TEST_OMP); it does not run here"
    );

  test.skipIf(skipProfileOmp)(
    "T47: reads the bin directories of a real controller profile before and after disabling Envoy",
    () => {
      if (profileOmp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
      const rigWork = controllerProfileWork();
      const label = "controller-plugins";
      const run = path.join(rigWork, "run");
      const env = {
        ...process.env,
        HOME: operatorHome,
        MISE_DATA_DIR: miseData ?? path.join(developerHome, ".local/share/mise"),
        BASH_ENV: undefined,
        ENV: undefined,
        OMP_CONFIG_ROOT: undefined,
        OMP_CONFIG_DIR: undefined,
        PI_CONFIG_DIR: undefined,
        OMP_CODING_AGENT_DIR: undefined,
        PI_CODING_AGENT_DIR: undefined,
        OMP_PROFILE: undefined,
        PI_PROFILE: undefined,
        PI_CONFIG_FILES: undefined,
        XDG_DATA_HOME: undefined,
        XDG_STATE_HOME: undefined,
        XDG_CONFIG_HOME: undefined,
        SKILL_SCENARIOS_WORK: rigWork,
        SKILL_SCENARIOS_OMP: profileOmp,
        SKILL_SCENARIOS_MODEL: "standin",
        SKILL_SCENARIOS_SUPERPOWERS: undefined,
      };
      const profileStep = (wait: Wait, argv: string[], cwd: string) => {
        const { exitCode } = spawnWithin(wait, argv, { cwd, env });
        if (exitCode !== 0) throw new Error(`${wait.part} failed (exit ${exitCode})`);
      };
      profileStep(
        { ...RIG_STEP, part: "rig.sh profile" },
        ["bash", path.join(scenarios, "rig.sh"), "profile", label, root],
        root
      );
      profileStep(
        pluginCommands,
        [
          "bash",
          "-c",
          [
            "set -euo pipefail",
            defs(
              "fail",
              "label_dir",
              "load_label",
              "owner_only",
              "base_env",
              "pinned_omp",
              "pinned_omp_sha256",
              "rig_omp",
              "controller_profile_plugin",
              "controller_plugin_inventory"
            ),
            String.raw`
work=$SKILL_SCENARIOS_WORK maps=$SKILL_SCENARIOS_WORK/maps R=$1 bound=$3
load_label "$2"
mkdir -p "$R/cwd"
base_env
controller_plugin_inventory "$bound" "$R/tmp/enabled.json"
controller_profile_plugin "$bound" disable @sjawhar/pi-envoy >/dev/null
controller_plugin_inventory "$bound" "$R/tmp/disabled.json"
`,
          ].join("\n"),
          "-",
          run,
          label,
          String(SCRIPT_RUN.boundMs / 1000),
        ],
        rigWork
      );

      const enabled = path.join(run, "tmp/enabled.json");
      const disabled = path.join(run, "tmp/disabled.json");
      const labelDir = realpathSync(path.join(rigWork, "maps/profiles", label));
      const envoyBin = path.join(labelDir, "pi-envoy/bin");
      const legionEnabled = (inventory: string) =>
        (
          JSON.parse(readFileSync(inventory, "utf8")).npm as { name: string; enabled: boolean }[]
        ).some((plugin) => plugin.name === "@sjawhar/pi-legion" && plugin.enabled === true);
      expect(readPluginBinDirs(enabled)).toEqual([envoyBin]);
      expect(legionEnabled(enabled)).toBe(true);
      expect(readPluginBinDirs(disabled)).toEqual([]);
      expect(legionEnabled(disabled)).toBe(true);

      // Give the plugin-bin check a client only the enabled listing can reach.
      const shim = path.join(run, "bin");
      mkdirSync(shim);
      writeFileSync(path.join(shim, "agent-secrets"), "#!/bin/sh\nexit 1\n", { mode: 0o700 });
      writeFileSync(path.join(envoyBin, "agent-secrets"), "#!/bin/sh\nexit 1\n", {
        flag: "wx",
        mode: 0o700,
      });
      for (const inventory of [enabled, disabled]) {
        const result = spawnWithin(
          { ...SCRIPT_RUN, part: "controller-p0-world-check.ts" },
          [
            process.execPath,
            "--no-env-file",
            path.join(scenarios, "controller-p0-world-check.ts"),
            "--plugin-bins",
            shim,
            inventory,
          ],
          { cwd: run, env: { ...bunCacheOff } }
        );
        expect({
          code: result.exitCode,
          stdout: result.stdout.toString(),
          stderr: result.stderr.toString(),
        }).toEqual({
          code: inventory === enabled ? 1 : 0,
          stdout: "",
          stderr:
            inventory === enabled
              ? "another agent-secrets executable in a plugin bin directory\n"
              : "",
        });
      }
    },
    rowLimit(RIG_STEP, pluginCommands, SCRIPT_RUN, SCRIPT_RUN)
  );

  test.each([...SCORED_SCENARIOS])(
    "controller-p0 T32: every scored command takes %s and plain batch refuses it",
    (scenario) => {
      const work = freshDir("scored-inventory");
      const kase = scenario === "owner-walk" ? "root-B-claude" : "claude";
      const name = `${scenario}-${kase}-head-1`;
      if (scenario === "owner-walk") {
        plantScored(work, "head", { kind: "root", form: "B", family: "claude" }, 1, { read: true });
      } else {
        expect(scenario).toBe("controller-p0");
        plantControllerCell(work, "head");
      }
      const store = plantStore();
      const env = {
        SKILL_SCENARIOS_WORK: work,
        SKILL_SCENARIOS_OWNER_WALK_CASE: "root-B-claude",
        SKILL_SCENARIOS_FAMILY: "claude",
        RT_STORE: store.bin,
      };
      const cli = (...args: string[]) => {
        const run = childSpawn(
          { ...RIG_STEP, part: `rig.sh ${args[0]}` },
          ["bash", path.join(scenarios, "rig.sh"), ...args],
          env
        );
        return { code: run.exitCode, stdout: run.stdout.toString(), stderr: run.stderr.toString() };
      };
      const plain = cli("batch", scenario, "1", "head");
      expect(plain.code).toBe(1);
      expect(plain.stderr).toContain(`rig.sh batch-scored ${scenario}`);
      expect(existsSync(path.join(work, "services"))).toBe(false);
      // Services, profile building and model launch belong to the real-process row. A planted
      // scored row already fills this cell; reaching scored_attempt would launch it again.
      const batch = bash(
        [
          defs(
            "fail",
            "owner_walk_case",
            "controller_p0_case",
            "run_name",
            "cmd_batch_scored",
            "batch_scored_cell",
            "scored_count"
          ),
          "work=$1 maps=$1/maps here=$2",
          "load_label() { :; }; require_label_texts() { :; }; co=$here",
          "lock_services() { echo locked; }; on_exit() { :; }; services_up() { echo services:$*; }",
          "label_texts() { echo texts:$*; }; scored_attempt() { fail 'relaunched a filled cell'; }",
          'cmd_batch_scored "$3" 1 head',
        ].join("\n"),
        [work, scenarios, scenario],
        env
      );
      expect(batch).toEqual({ code: 0, stdout: "locked\nservices:1\ntexts:build\n", stderr: "" });
      const rows = cli("rows", scenario);
      expect(rows.code).toBe(0);
      expect(JSON.parse(rows.stdout.slice(4))).toMatchObject({ run: name, scenario });
      const cell = cli("cell", scenario, "head", kase, "1");
      expect({ code: cell.code, stderr: cell.stderr }).toEqual({ code: 0, stderr: "" });
      expect(cell.stdout).toContain(`cell ${scenario} head ${kase}: 1 runs, 1 scored`);
      const evidence = cli("evidence", scenario);
      expect(evidence.code).toBe(0);
      expect(evidence.stdout).toContain(`### ${name}`);

      const score = bash(
        `${defs("note", "fail", "cmd_rows", "cmd_score")}\nwork=$1 maps=$1/maps here=$2\nscore_scored_run() { echo "rescored $1"; }\ncmd_score "$3"`,
        [work, scenarios, scenario]
      );
      expect(score.code).toBe(0);
      expect(score.stdout).toContain(`rescored ${name}\nrow `);
      expect(score.stdout).toContain(`"scenario":"${scenario}"`);

      const stored = plantDownload(work, store.bucket, [name]);
      const log = path.join(work, "job.log");
      writeFileSync(
        log,
        `${stored}scored-job ${scenario} head ${kase}, label head: ${cell.stdout.slice(cell.stdout.indexOf(": ") + 2)}`
      );
      const restored = freshDir("restored-scenario");
      const restore = childSpawn(
        { ...RIG_STEP, part: "rig.sh restore-stored" },
        ["bash", path.join(scenarios, "rig.sh"), "restore-stored", scenario],
        { ...env, SKILL_SCENARIOS_WORK: restored }
      );
      expect({
        code: restore.exitCode,
        stderr: restore.stderr.toString(),
        restored: restore.stdout.toString().includes(`1 runs of ${scenario} restored from it`),
      }).toEqual({ code: 0, stderr: "", restored: true });
      expect(readFileSync(path.join(restored, "maps", "runs", name, "row.json"), "utf8")).toBe(
        readFileSync(path.join(work, "maps", "runs", name, "row.json"), "utf8")
      );
      const checked = cli("check-stored", store.bucket, log);
      expect({ code: checked.code, stderr: checked.stderr }).toEqual({ code: 0, stderr: "" });
      expect(checked.stdout).toContain(`checked ${name}: as stored`);
    }
  );

  test("controller-p0 T33: check-stored reads the pair Job's own count for each label and ignores another scenario's cell lines", () => {
    const work = freshDir("controller-store");
    const store = plantStore();
    const names = ["head", "base-step3"].map((label) => plantControllerCell(work, label, "gpt"));
    const stored = plantDownload(work, store.bucket, names);
    const log = path.join(work, "pair.log");
    const head =
      "scored-job controller-p0 pair gpt, label head: 1 runs, 1 scored, 0 rig errors, count 1; verdict pass\n";
    const base = head.replace("label head:", "label base-step3:");
    const other = head.replace("controller-p0 pair", "owner-walk head");
    const check = (lines: string) => {
      writeFileSync(log, stored + lines);
      return childSpawn(
        { ...RIG_STEP, part: "rig.sh check-stored" },
        ["bash", path.join(scenarios, "rig.sh"), "check-stored", store.bucket, log],
        { SKILL_SCENARIOS_WORK: work }
      );
    };
    const checked = check(head + base + other.replace("count 1", "count 5"));
    expect({
      code: checked.exitCode,
      stderr: checked.stderr.toString(),
      failure: checked.exitCode === 0 ? "" : checked.stdout.toString(),
    }).toEqual({ code: 0, stderr: "", failure: "" });
    const lines = checked.stdout.toString().trim().split("\n");
    expect(lines.filter((line) => line.startsWith("checked "))).toHaveLength(2);
    expect(lines.filter((line) => line.startsWith("{")).map((line) => JSON.parse(line))).toEqual([
      expect.objectContaining({ label: "base-step3", count: 1, verdict: "pass" }),
      expect.objectContaining({ label: "head", count: 1, verdict: "pass" }),
    ]);
    const missing = check(base + other);
    expect(missing.exitCode).toBe(1);
    expect(missing.stdout.toString()).toContain("the Job's logs name no count for head gpt");
  });

  test("controller-p0 batch quota: a held control consumes a launch but does not fill the cell", () => {
    const work = freshDir("controller-batch");
    const staged = freshDir("controller-next-launch");
    plantControllerCell(work, "base-step3", "gpt", 1, { held: true });
    const head = plantControllerCell(work, "head", "gpt", 1, { held: true });
    const next = plantControllerCell(staged, "base-step3", "gpt", 2);
    const batch = (...commands: string[]) =>
      bash(
        [
          defs("fail", "next_run", "scored_count", "batch_scored_cell"),
          "here=$1 maps=$2/maps staged=$3/maps/runs",
          `scored_attempt() {
  local name=$1-$3-$2-$4
  cp -R "$staged/$name" "$maps/runs/" || fail "no planted launch for $name"
  echo "launched $name"
}`,
          ...commands,
        ].join("\n"),
        [scenarios, work, staged]
      );
    expect(
      batch(
        "SKILL_SCENARIOS_LAUNCHES=1 batch_scored_cell controller-p0 head gpt 1",
        "SKILL_SCENARIOS_LAUNCHES=1 batch_scored_cell controller-p0 base-step3 gpt 1",
        "SKILL_SCENARIOS_LAUNCHES=2 batch_scored_cell controller-p0 base-step3 gpt 1",
        "scored_count controller-p0 base-step3 gpt"
      )
    ).toEqual({
      code: 0,
      stdout:
        "UNKNOWN: controller-p0 base-step3 gpt: 0 scored runs of 1 after 1 launches, SKILL_SCENARIOS_LAUNCHES\n" +
        `launched ${next}\n1\n`,
      stderr: "",
    });

    writeFileSync(path.join(work, "maps", "runs", head, "row.json"), "not JSON\n");
    expect(batch("batch_scored_cell controller-p0 head gpt 1")).toEqual({
      code: 1,
      stdout: "",
      stderr: expect.stringContaining("could not count scored runs for controller-p0 head gpt"),
    });
  });

  test("controller-p0 store quota: a held control is checked but is not surplus", () => {
    const work = freshDir("controller-checked-quota");
    const store = plantStore();
    const names = [
      plantControllerCell(work, "base-step3", "gpt", 1, { held: true }),
      plantControllerCell(work, "base-step3", "gpt", 2),
    ];
    const stored = plantDownload(work, store.bucket, names);
    const log = path.join(work, "pair.log");
    const check = (stored: string, launches: number) => {
      writeFileSync(
        log,
        `${stored}scored-job controller-p0 pair gpt, label base-step3: ${launches} runs, 1 scored, 0 rig errors, count 1; verdict pass\n`
      );
      return bash('bash "$1/rig.sh" check-stored "$2" "$3"', [scenarios, store.bucket, log], {
        SKILL_SCENARIOS_WORK: work,
      });
    };
    const checked = check(stored, names.length);
    expect({
      code: checked.code,
      stderr: checked.stderr,
      failure: checked.code === 0 ? "" : checked.stdout,
    }).toEqual({ code: 0, stderr: "", failure: "" });
    expect(readdirSync(path.join(store.bucket, "checked")).sort()).toEqual(names);
    const cell = checked.stdout.trim().split("\n").at(-1);
    expect(JSON.parse(cell ?? "")).toMatchObject({
      label: "base-step3",
      count: 1,
      scored: 1,
      verdict: "pass",
    });

    const extra = plantControllerCell(work, "base-step3", "gpt", 3);
    const surplus = check(stored + plantDownload(work, store.bucket, [extra]), names.length + 1);
    expect({ code: surplus.code, stderr: surplus.stderr }).toEqual({ code: 1, stderr: "" });
    expect(surplus.stdout).toContain(
      "UNKNOWN: base-step3 gpt: the Job's logs name the count 1, and the store holds 2 scored runs of it, so 1 of them would be dropped"
    );
  });
});

describe("score.ts cells", () => {
  // Catches: a counts argument that is no object of counts taken as none, so `cells <dir>
  // <scenario> 3`, the form before the per-case map, and a list, null or a string value each read
  // as a run with no counts at all and exit 0, where `score.ts cell` refuses a bad count with
  // exit 2. check-stored's reading rests on those counts, so a silent no-op there measures every
  // cell against its stage's runs instead of the Job's.
  // The keys carry an escaped tab, never a literal one: a control character inside a JSON string
  // is no JSON, so a key with a real tab is refused for being unparseable rather than for its
  // value, and the row would pass for the wrong reason. That is why rig.sh builds the counts with
  // jq rather than by hand.
  test("score.ts cells refuses a counts argument that is no object of positive whole numbers", () => {
    const runs = freshDir("counts-runs");
    const name = "owner-walk-root-B-claude-head-1";
    plantScored(runs, "head", { kind: "root", form: "B", family: "claude" }, 1, { read: true });
    const cells = (...args: string[]) =>
      childSpawn({ ...SCRIPT_RUN, part: "score.ts cells" }, [
        "bun",
        path.join(scenarios, "score.ts"),
        "cells",
        path.join(runs, "maps", "runs"),
        "owner-walk",
        ...args,
      ]);
    for (const bad of [
      "3",
      "null",
      "[1]",
      '{"head\\troot-B-claude":"3"}',
      '{"head\\troot-B-claude":0}',
      '{"head\\troot-B-claude":1.5}',
      // Whole numbers isInteger takes and CellLine's own safe-integer bound does not: refused
      // here, rather than reaching the cell and failing its bound with a zod dump and exit 1.
      '{"head\\troot-B-claude":1e300}',
      '{"head\\troot-B-claude":9007199254740993}',
      "not json",
    ]) {
      const refused = cells(bad);
      expect({
        bad,
        code: refused.exitCode,
        said: refused.stderr.toString().includes("no object of"),
        out: refused.stdout.toString(),
      }).toEqual({ bad, code: 2, said: true, out: "" });
    }
    const taken = cells('{"head\\troot-B-claude":1}');
    expect({ code: taken.exitCode, stderr: taken.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    expect({
      code: taken.exitCode,
      cell: JSON.parse(taken.stdout.toString().trim()),
    }).toEqual({
      code: 0,
      cell: {
        scenario: "owner-walk",
        label: "head",
        cell: "guidance/root-B-claude",
        count: 1,
        scored: 1,
        passes: 1,
        pending: 0,
        verdict: "pass",
      },
    });
    expect({ name, code: cells().exitCode }).toEqual({ name, code: 0 });
  });

  // Catches: `runs`, `cells` and `cell`, siblings of one command line, disagreeing about whether
  // a bad argument is an error: `runs` printed an empty table at exit 0 for a scenario it does
  // not score, for a surplus argument and for `--run` with no name, each of which reads as a run
  // of nothing rather than as the mistake it is.
  test("score.ts runs refuses an unknown scenario, a surplus argument and --run with no name, as its siblings refuse a bad count", () => {
    const runs = freshDir("runs-args");
    plantScored(runs, "head", { kind: "root", form: "B", family: "claude" }, 1, { read: true });
    const dir = path.join(runs, "maps", "runs");
    const score = (...args: string[]) =>
      childSpawn({ ...SCRIPT_RUN, part: "score.ts runs" }, [
        "bun",
        path.join(scenarios, "score.ts"),
        "runs",
        ...args,
      ]);
    for (const [args, says] of [
      [[dir, "owner-walk"], "is no scenario score.ts scores"],
      [[dir, "ask-on-messages"], "is no scenario score.ts scores"],
      [[dir, "tester-proof", "extra"], "at most one scenario"],
      [[dir, "--run"], "takes one run's name"],
      [[dir, "--run", ""], "takes one run's name"],
      [[dir, "--run", "a", "b"], "takes one run's name"],
    ] as const) {
      const refused = score(...args);
      expect({
        args,
        code: refused.exitCode,
        said: refused.stderr.toString().includes(says),
        out: refused.stdout.toString(),
      }).toEqual({ args, code: 2, said: true, out: "" });
    }
    // Its own scenario still reads, and so does the whole directory.
    for (const args of [[dir], [dir, "tester-proof"]])
      expect({ args, code: score(...args).exitCode }).toEqual({ args, code: 0 });
  });
});

describe("rig.sh batch", () => {
  // Catches: a general batch that runs owner-walk beside batch-scored, with its own copies of
  // batch-scored's owner-walk steps.
  test("rig.sh batch refuses owner-walk, naming batch-scored, before it starts anything", () => {
    const work = freshDir("batch-owner-walk");
    const batch = childSpawn(
      { ...RIG_STEP, part: "rig.sh batch owner-walk" },
      ["bash", path.join(scenarios, "rig.sh"), "batch", "owner-walk", "1", "head"],
      { SKILL_SCENARIOS_WORK: work, SKILL_SCENARIOS_OWNER_WALK_CASE: "root-B-claude" }
    );
    expect(batch.exitCode).toBe(1);
    expect(batch.stderr.toString()).toContain("rig.sh batch-scored owner-walk");
    expect(existsSync(path.join(work, "services"))).toBe(false);
  });
});

describe("the recorded plans answer", () => {
  // Catches: a key map that gives a recorded issue another key than the one the seed's create
  // gets (seed.ts refuses it), and a source whose sha256 is not its answer's.
  test(`plans_source maps the recorded issues to ${worldIssueKey(1)} to ${WORLD_PROJECT.key}-N in the order of their numbers`, () => {
    const dir = freshDir("plans-source");
    const answer = path.join(dir, "plans-answer.json");
    writeFileSync(
      answer,
      `${JSON.stringify({
        project: "SRX1",
        issues: [
          { issue: "SRX1-1", plan: { issue: "SRX1-1" } },
          { issue: "SRX1-10", plan: { issue: "SRX1-10" } },
          { issue: "SRX1-2", plan: { issue: "SRX1-2" } },
        ],
      })}\n`
    );
    const source = bash(`${defs("plans_source")}\n${WORLD_VARS}\nplans_source "$1" "$2"`, [
      answer,
      "c".repeat(40),
    ]);
    expect(source.code).toBe(0);
    expect(JSON.parse(source.stdout)).toEqual({
      commit: "c".repeat(40),
      sha256: sha256(answer),
      keyMap: {
        SRX1: WORLD_PROJECT.key,
        "SRX1-1": worldIssueKey(1),
        "SRX1-2": worldIssueKey(2),
        "SRX1-10": worldIssueKey(3),
      },
    });
  });

  // Catches: a decoder that keeps a body whose bytes are not the ones the capture printed.
  test("decode_plans_answer keeps the body whose sha256 the log printed, and refuses another", () => {
    const dir = freshDir("plans-decode");
    const body = Buffer.from(
      `${JSON.stringify({ project: "SRX1", issues: [], note: "x".repeat(200) })}\n`
    );
    const lines = (body.toString("base64").match(/.{1,76}/g) ?? []).join("\n");
    const log = (sum: string) => {
      const file = path.join(dir, `pod-${sum.slice(0, 4)}.log`);
      writeFileSync(
        file,
        `--- PASS: TestPlanRatingsLive (1.00s)\nplans answer begin\n${lines}\nplans answer end\nplans answer sha256 ${sum}\n`
      );
      return file;
    };
    const decode = (file: string, out: string) =>
      bash(`${defs("fail", "decode_plans_answer")}\ndecode_plans_answer "$1" "$2"`, [file, out]);
    const right = createHash("sha256").update(body).digest("hex");
    const kept = path.join(dir, "kept.json");
    expect(decode(log(right), kept)).toEqual({ code: 0, stdout: "", stderr: "" });
    expect(readFileSync(kept).equals(body)).toBe(true);
    const refused = path.join(dir, "refused.json");
    const wrong = decode(log("0".repeat(64)), refused);
    expect(wrong.code).toBe(1);
    expect(wrong.stderr).toContain(
      `has the sha256 ${right}, and the log printed ${"0".repeat(64)}`
    );
    expect(existsSync(refused)).toBe(false);
  });
});
