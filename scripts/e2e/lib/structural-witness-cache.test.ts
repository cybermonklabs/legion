import { expect } from "bun:test";
import {
  chmodSync,
  existsSync,
  linkSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";

const programs = ["bash", "git", "tar", "zstd", "timeout", "mkfifo", "sha256sum"];
const { test } = hostGate({ programs });
const lib = join(import.meta.dir, "structural-witness-cache.sh");
const scratch = temporaryDirectories("structural-witness-cache-test");
// Read before a stand-in of the same name goes first on a child's PATH.
const realGit = hostTool("git");
const realMv = hostTool("mv");
const realRm = hostTool("rm");
const realSha256sum = hostTool("sha256sum");

/**
 * The text each run starts with: the library, the settings the in-Job script gives it (each may be
 * set lower by a run's environment, so a fixture of a few files crosses a bound), and the three
 * transfers, stubbed by copies to and from `$W/bucket`, which name every object generation 1.
 */
const prelude = `set -uo pipefail
. "$SWC_LIB"
W=$SWC_W CACHE=$SWC_W/cache OUT=$SWC_W/out SRC=$SWC_W/src
BUN_INSTALL_CACHE_DIR=$SWC_W/bun-cache PLAYWRIGHT_BROWSERS_PATH=$SWC_W/ms-playwright
CACHE_MAX_OBJECT=$((2 * 1024 * 1024 * 1024))
CACHE_MAX_UNPACKED=\${CACHE_MAX_UNPACKED:-$((6 * 1024 * 1024 * 1024))}
CACHE_COMMAND_SECONDS=\${CACHE_COMMAND_SECONDS:-60}
CACHE_MAX_MEMBERS_CHECKOUT=10000 CACHE_MAX_MEMBERS_BUN=\${CACHE_MAX_MEMBERS_BUN:-250000} CACHE_MAX_MEMBERS_BROWSERS=10000
CACHE_UNPINNED_USED=$CACHE/unpinned-used
SWJ_CACHE_BUCKET=bucket SWJ_CACHE_PREFIX=prefix
SWJ_CACHE_PINS=\${SWJ_CACHE_PINS:-} SWJ_CACHE_READ_UNPINNED=\${SWJ_CACHE_READ_UNPINNED:-0}
mkdir -p "$CACHE" "$OUT" "$BUN_INSTALL_CACHE_DIR" "$W/bucket"
structural_witness_cache_get() {
  [ -f "$W/bucket/$1" ] || return 1
  [ -z "\${3:-}" ] || [ "$3" = 1 ] || return 1
  cp "$W/bucket/$1" "$2" && echo 1 > "$2.generation"
}
structural_witness_cache_put() {
  [ ! -f "$W/bucket/$1" ] || return 1
  cp "$2" "$W/bucket/$1" && echo 2 > "$2.generation" && echo "$1" >> "$W/puts"
}
structural_witness_cache_exists() { [ -f "$W/bucket/$1" ]; }
`;

interface Run {
  code: number;
  out: string;
  records: string[];
  seconds: number;
}

/** How long one run may take: a command left running past its bound ends a run here. */
const runMs = 60_000;

/** The library's functions as `body` calls them, in a shell of the Job's options over `work`. */
function run(work: string, body: string, env: Record<string, string> = {}): Run {
  const started = performance.now();
  const result = Bun.spawnSync(["bash", "-c", prelude + body], {
    env: {
      PATH: process.env.PATH ?? "",
      ...versionControlEnvironment(join(work, "home")),
      SWC_LIB: lib,
      SWC_W: work,
      ...env,
    },
    stdout: "pipe",
    stderr: "pipe",
    timeout: runMs,
  });
  const recordFile = join(work, "out", "cache-objects");
  return {
    code: result.exitCode,
    out: result.stdout.toString() + result.stderr.toString(),
    records: existsSync(recordFile) ? readFileSync(recordFile, "utf8").trim().split("\n") : [],
    seconds: (performance.now() - started) / 1000,
  };
}

/** A host program run for a fixture, which throws on failure and answers its stdout. */
function sh(work: string, args: string[], input?: string | Uint8Array): string {
  const result = Bun.spawnSync(args, {
    env: {
      PATH: process.env.PATH ?? "",
      ...versionControlEnvironment(join(work, "home")),
      GIT_AUTHOR_NAME: "Legion Test",
      GIT_AUTHOR_EMAIL: "legion-test@example.invalid",
      GIT_COMMITTER_NAME: "Legion Test",
      GIT_COMMITTER_EMAIL: "legion-test@example.invalid",
    },
    stdin:
      input === undefined
        ? "ignore"
        : typeof input === "string"
          ? new TextEncoder().encode(input)
          : input,
    stdout: "pipe",
    stderr: "pipe",
  });
  if (result.exitCode !== 0) {
    throw new Error(`${args.join(" ")} exited ${result.exitCode}: ${result.stderr.toString()}`);
  }
  return result.stdout.toString().trim();
}

/**
 * A checkout object's repository at `<work>/object/repo`: one commit of a.txt, made with git's
 * plumbing (no `git commit`, which an issue pod's git wrapper hands to Legion), its objects loose
 * and also packed. Answers the commit.
 */
function checkoutRepository(work: string): string {
  const repo = join(work, "object", "repo");
  sh(work, ["git", "init", "--quiet", repo]);
  writeFileSync(join(repo, "a.txt"), "one\n");
  const blob = sh(work, ["git", "-C", repo, "hash-object", "-w", "a.txt"]);
  const tree = sh(work, ["git", "-C", repo, "mktree"], `100644 blob ${blob}\ta.txt\n`);
  const commit = sh(work, ["git", "-C", repo, "commit-tree", "-m", "one", tree]);
  sh(
    work,
    ["git", "-C", repo, "pack-objects", "--quiet", "--revs", join(repo, ".git/objects/pack/pack")],
    `${commit}\n`
  );
  return commit;
}

/** `<work>/object`'s members (or the tar `tarFile`) as the bucket's object `name`. */
function stage(work: string, name: string, members: string, tarFile?: string) {
  const tar = tarFile ?? join(work, "object.tar");
  if (tarFile === undefined) sh(work, ["tar", "-C", join(work, "object"), "-cf", tar, members]);
  mkdirSync(join(work, "bucket"), { recursive: true });
  sh(work, ["zstd", "-q", "-f", tar, "-o", join(work, "bucket", name)]);
}

/** A bun cache of `files` packages at `<work>/object/bun-cache`, and a bun.lock that names it. */
function bunObject(work: string, files: number): { lock: string; name: string } {
  for (let i = 0; i < files; i++) {
    mkdirSync(join(work, "object", "bun-cache", `pkg-${i}@1`), { recursive: true });
    writeFileSync(join(work, "object", "bun-cache", `pkg-${i}@1`, "index.js"), `${i}\n`);
  }
  const lock = join(work, "lock");
  mkdirSync(lock, { recursive: true });
  writeFileSync(join(lock, "bun.lock"), `lock of ${files}\n`);
  const sum = sh(work, ["sha256sum", join(lock, "bun.lock")]).slice(0, 16);
  const name = `bun-cache-${sum}.tar.zst`;
  stage(work, name, "bun-cache");
  return { lock, name };
}

/** A ustar header of a member `path` of `length` bytes and type `type`. */
function ustarHeader(path: string, length: number, type: string): Buffer {
  const h = Buffer.alloc(512);
  const put = (at: number, text: string) => h.write(text, at, "latin1");
  put(0, path);
  put(100, "0000644\0");
  put(108, "0000000\0");
  put(116, "0000000\0");
  put(124, `${length.toString(8).padStart(11, "0")}\0`);
  put(136, "00000000000\0");
  put(148, "        ");
  put(156, type);
  put(257, "ustar\0");
  put(263, "00");
  let sum = 0;
  for (const byte of h) sum += byte;
  put(148, `${sum.toString(8).padStart(6, "0")}\0 `);
  return h;
}

/** `data` padded to whole 512-byte blocks. */
function blocks(data: Buffer): Buffer {
  const padded = Buffer.alloc(Math.ceil(data.length / 512) * 512);
  data.copy(padded);
  return padded;
}

/** A member `name` whose PAX extended header holds `records`, then its ustar header and `data`. */
function paxMember(name: string, records: [string, string][], data: Buffer): Buffer {
  let text = "";
  for (const [key, value] of records) {
    const body = ` ${key}=${value}\n`;
    let length = body.length + 1;
    while (`${length}${body}`.length !== length) length = `${length}${body}`.length;
    text += `${length}${body}`;
  }
  return Buffer.concat([
    ustarHeader(`PaxHeaders/${name.split("/").at(-1)}`, text.length, "x"),
    blocks(Buffer.from(text, "latin1")),
    ustarHeader(name, data.length, "0"),
    blocks(data),
  ]);
}

/** A tar of one GNU sparse 1.0 member (the PAX form `tar --format=pax --sparse` writes) named
 *  `name`, of `size` bytes whose one data region is its last byte: a few KB that tar extracts by
 *  seeking, and lists at its whole size. */
function sparseTar(file: string, name: string, size: number) {
  const map = blocks(Buffer.from(`1\n${size - 1}\n1\n`, "latin1"));
  writeFileSync(
    file,
    Buffer.concat([
      paxMember(
        "GNUSparseFile.0/sparse",
        [
          ["GNU.sparse.major", "1"],
          ["GNU.sparse.minor", "0"],
          ["GNU.sparse.name", name],
          ["GNU.sparse.realsize", String(size)],
        ],
        Buffer.concat([map, Buffer.from("x")])
      ),
      Buffer.alloc(1024),
    ])
  );
}

/** A tar of GNU sparse 0.1 members (PAX keywords GNU.sparse.size, .numblocks and .map, which GNU
 *  tar still reads): each lists the size `claimed` and writes `data` bytes of "x" at `offset`,
 *  after a hole of `offset` bytes, which tar writes as zeros where it extracts to a pipe. */
function oldSparseTar(
  file: string,
  members: { name: string; claimed: string; offset: number; data: number }[]
) {
  writeFileSync(
    file,
    Buffer.concat([
      ...members.map(({ name, claimed, offset, data }) =>
        paxMember(
          name,
          [
            ["GNU.sparse.size", claimed],
            ["GNU.sparse.numblocks", "1"],
            ["GNU.sparse.map", `${offset},${data}`],
          ],
          Buffer.alloc(data, "x")
        )
      ),
      Buffer.alloc(1024),
    ])
  );
}

/** A restore of the checkout object of `commit` into `<work>/dest`. */
const restoreCheckout = (commit: string) =>
  `structural_witness_cache_checkout "$CACHE/m.absent" "$W/dest" ${commit}; echo "marker: $([ -f "$CACHE/m.absent" ] && echo yes || echo no)"`;

/** What a rejected checkout object leaves: no checkout, no whole-restore mark, the marker, and
 *  the rejection on record. */
function expectRejected(work: string, result: Run, commit: string, why: string) {
  expect(result.code).toBe(0);
  expect(result.out).toContain(why);
  expect(result.out).toContain("marker: yes");
  expect(readdirSync(join(work, "dest"))).toEqual([]);
  expect(existsSync(join(work, "dest.restored"))).toBe(false);
  expect(result.records).toHaveLength(1);
  expect(result.records[0]).toStartWith(`rejected prefix/legion-${commit}.tar.zst 1 `);
  expect(existsSync(join(work, "cache", "unpack"))).toBe(false);
}

test("a valid checkout object is content-checked, and the checkout is its commit's", () => {
  const work = scratch("valid");
  const commit = checkoutRepository(work);
  stage(work, `legion-${commit}.tar.zst`, "repo");
  const result = run(work, restoreCheckout(commit));
  expect(result.code).toBe(0);
  expect(result.out).toContain("marker: no");
  expect(readFileSync(join(work, "dest", "a.txt"), "utf8")).toBe("one\n");
  expect(sh(work, ["git", "-C", join(work, "dest"), "rev-parse", "HEAD"])).toBe(commit);
  expect(existsSync(join(work, "dest.restored"))).toBe(true);
  expect(result.records).toHaveLength(1);
  expect(result.records[0]).toMatch(
    new RegExp(`^content-checked prefix/legion-${commit}\\.tar\\.zst 1 [0-9a-f]{64}$`)
  );
});

test("a symbolic link in a checkout object is refused before git reads it", () => {
  const work = scratch("link");
  const commit = checkoutRepository(work);
  mkdirSync(join(work, "victim"));
  symlinkSync(join(work, "victim"), join(work, "object", "repo", ".git", "objects", "ab"));
  stage(work, `legion-${commit}.tar.zst`, "repo");
  const result = run(work, restoreCheckout(commit));
  expectRejected(
    work,
    result,
    commit,
    "an entry that is neither a regular file nor a directory (symbolic link)"
  );
  expect(result.out).not.toContain("git fsck");
});

test("a file of more than one link in a checkout object is refused, so no copy writes it twice", () => {
  const work = scratch("hardlink");
  const commit = checkoutRepository(work);
  const pack = join(work, "object", "repo", ".git", "objects", "pack");
  for (const file of readdirSync(pack))
    linkSync(join(pack, file), join(pack, file.replace(/^pack-/, "pack-0")));
  stage(work, `legion-${commit}.tar.zst`, "repo");
  const result = run(work, restoreCheckout(commit));
  expectRejected(work, result, commit, "a file of more than one link");
});

test("a FIFO named like a loose object is refused by the type stat reads, before git fsck opens it", () => {
  const work = scratch("fifo");
  const commit = checkoutRepository(work);
  const dir = join(work, "object", "repo", ".git", "objects", "12");
  mkdirSync(dir, { recursive: true });
  sh(work, ["mkfifo", join(dir, "f".repeat(38))]);
  stage(work, `legion-${commit}.tar.zst`, "repo");
  const result = run(work, restoreCheckout(commit));
  expectRejected(
    work,
    result,
    commit,
    "an entry that is neither a regular file nor a directory (fifo)"
  );
  expect(result.out).not.toContain("git fsck");
});

test("a sparse member is counted at its whole size and refused before anything is unpacked", () => {
  const work = scratch("sparse");
  const commit = "c".repeat(40);
  const tar = join(work, "sparse.tar");
  sparseTar(tar, "repo/.git/objects/pack/pack-sparse.pack", 64 * 1024 * 1024);
  mkdirSync(join(work, "dest"));
  stage(work, `legion-${commit}.tar.zst`, "", tar);
  const result = run(work, restoreCheckout(commit), {
    CACHE_MAX_UNPACKED: String(16 * 1024 * 1024),
  });
  expectRejected(work, result, commit, `it unpacks to over ${16 * 1024 * 1024} bytes`);
  expect(result.out).not.toContain("unpacked legion-");
});

test("a PAX 0.1 sparse member that lists one byte is refused by the count of the bytes it writes", () => {
  const work = scratch("old-sparse");
  const commit = "c".repeat(40);
  const tar = join(work, "old-sparse.tar");
  oldSparseTar(tar, [
    {
      name: "repo/.git/objects/pack/pack-old.pack",
      claimed: "1",
      offset: 0,
      data: 4 * 1024 * 1024,
    },
  ]);
  mkdirSync(join(work, "dest"));
  stage(work, `legion-${commit}.tar.zst`, "", tar);
  const result = run(work, restoreCheckout(commit), { CACHE_MAX_UNPACKED: String(1024 * 1024) });
  expectRejected(work, result, commit, `its members write over ${1024 * 1024} bytes`);
  expect(result.out).not.toContain("unpacked legion-");
});

test("a PAX 0.1 sparse member whose map puts its data past a hole is refused by the same count", () => {
  const work = scratch("old-sparse-hole");
  const commit = "c".repeat(40);
  const tar = join(work, "old-sparse-hole.tar");
  oldSparseTar(tar, [
    {
      name: "repo/.git/objects/pack/pack-hole.pack",
      claimed: "1",
      offset: 4 * 1024 * 1024,
      data: 512,
    },
  ]);
  mkdirSync(join(work, "dest"));
  stage(work, `legion-${commit}.tar.zst`, "", tar);
  const result = run(work, restoreCheckout(commit), { CACHE_MAX_UNPACKED: String(1024 * 1024) });
  expectRejected(work, result, commit, `its members write over ${1024 * 1024} bytes`);
  expect(result.out).not.toContain("unpacked legion-");
});

/**
 * A bun cache object for a bun.lock of its own, of one PAX 0.1 sparse member that lists one byte
 * and writes more past a hole, and the bytes the host's tar writes for it (`tar -xO | wc -c`).
 * Also a `head` first on PATH that adds its pid to <work>/head.pid and never ends, as the image's
 * head (uutils) at times does not on the count's pipe: the count must not need it.
 */
function sparseBunObject(work: string): {
  lock: string;
  name: string;
  writes: number;
  path: string;
} {
  const tar = join(work, "sparse-bun.tar");
  oldSparseTar(tar, [
    { name: "bun-cache/pkg-sparse@1/blob", claimed: "1", offset: 64 * 1024, data: 512 },
  ]);
  const writes = Number(sh(work, ["bash", "-c", `tar -xOf ${tar} | wc -c`]));
  const lock = join(work, "lock");
  mkdirSync(lock, { recursive: true });
  writeFileSync(join(lock, "bun.lock"), "lock of the sparse object\n");
  const name = `bun-cache-${sh(work, ["sha256sum", join(lock, "bun.lock")]).slice(0, 16)}.tar.zst`;
  stage(work, name, "", tar);
  const stub = join(work, "stub");
  mkdirSync(stub);
  writeFileSync(
    join(stub, "head"),
    `#!/usr/bin/env bash\necho $$ >> ${join(work, "head.pid")}\nexec -a stalled-head sleep 600\n`
  );
  chmodSync(join(stub, "head"), 0o755);
  return { lock, name, writes, path: `${stub}:${process.env.PATH ?? ""}` };
}

test("an object whose members write one byte past the bound is refused by the count", () => {
  const work = scratch("count-over");
  const { lock, name, writes, path } = sparseBunObject(work);
  const result = run(work, `structural_witness_cache_bun "$CACHE/b.absent" ${lock}`, {
    PATH: path,
    SWJ_CACHE_READ_UNPINNED: "1",
    CACHE_MAX_UNPACKED: String(writes - 1),
    CACHE_COMMAND_SECONDS: "10",
  });
  expect(result.code).toBe(0);
  expect(result.out).toContain("read the sha256 of");
  expect(result.out).not.toContain("so it was stopped");
  expect(result.records).toEqual([
    expect.stringMatching(
      new RegExp(
        `^rejected prefix/${name} 1 [0-9a-f]{64} its members write over ${writes - 1} bytes`
      )
    ),
  ]);
  expect(readdirSync(join(work, "bun-cache"))).toEqual([]);
  expect(existsSync(join(work, "head.pid"))).toBe(false);
});

test("the same object with the bound at what its members write is counted, every byte, and restored", () => {
  const work = scratch("count-at");
  const { lock, name, writes, path } = sparseBunObject(work);
  const result = run(work, `structural_witness_cache_bun "$CACHE/b.absent" ${lock}`, {
    PATH: path,
    SWJ_CACHE_READ_UNPINNED: "1",
    CACHE_MAX_UNPACKED: String(writes),
    CACHE_COMMAND_SECONDS: "10",
  });
  expect(result.code).toBe(0);
  expect(result.out).toContain(`counted the ${writes} bytes its members write`);
  expect(result.out).not.toContain("so it was stopped");
  expect(result.records).toEqual([
    expect.stringMatching(new RegExp(`^unpinned prefix/${name} 1 [0-9a-f]{64}$`)),
  ]);
  expect(readdirSync(join(work, "bun-cache"))).toEqual(["pkg-sparse@1"]);
  expect(existsSync(join(work, "head.pid"))).toBe(false);
});

test("two members whose listed sizes add up past bash's integers are refused, not let through", () => {
  const work = scratch("overflow");
  const commit = "c".repeat(40);
  const tar = join(work, "overflow.tar");
  oldSparseTar(tar, [
    {
      name: "repo/.git/objects/pack/pack-a.pack",
      claimed: "9223372036854775807",
      offset: 0,
      data: 512,
    },
    {
      name: "repo/.git/objects/pack/pack-b.pack",
      claimed: "9223372036854775807",
      offset: 0,
      data: 512,
    },
  ]);
  mkdirSync(join(work, "dest"));
  stage(work, `legion-${commit}.tar.zst`, "", tar);
  const result = run(work, restoreCheckout(commit));
  expectRejected(work, result, commit, `it unpacks to over ${6 * 1024 * 1024 * 1024} bytes`);
  expect(result.out).not.toContain("unpacked legion-");
});

test("a pinned object whose sha256 cannot be read is refused", () => {
  if (realSha256sum === null) throw new Error("no sha256sum on this host");
  const work = scratch("unread-sha");
  const { lock, name } = bunObject(work, 2);
  const sha = sh(work, ["sha256sum", join(work, "bucket", name)]).slice(0, 64);
  const stub = join(work, "stub");
  mkdirSync(stub);
  writeFileSync(
    join(stub, "sha256sum"),
    `#!/bin/sh\ncase "$*" in *.tar.zst) exit 0 ;; esac\nexec ${realSha256sum} "$@"\n`
  );
  chmodSync(join(stub, "sha256sum"), 0o755);
  const result = run(work, `structural_witness_cache_bun "$CACHE/b.absent" ${lock}`, {
    PATH: `${stub}:${process.env.PATH ?? ""}`,
    SWJ_CACHE_PINS: `${name}=1:${sha}`,
  });
  expect(result.code).toBe(0);
  expect(result.out).toContain(`its sha256 is not the pinned ${sha}`);
  expect(readdirSync(join(work, "bun-cache"))).toEqual([]);
  expect(result.records).toEqual([
    `rejected prefix/${name} 1 - its sha256 is not the pinned ${sha}`,
  ]);
});

test("a checkout whose move into place failed, and whose removal failed too, gets no whole-restore mark", () => {
  if (realMv === null || realRm === null) throw new Error("no mv or rm on this host");
  const work = scratch("failed-move");
  const commit = checkoutRepository(work);
  stage(work, `legion-${commit}.tar.zst`, "repo");
  const dest = join(work, "dest");
  mkdirSync(dest);
  writeFileSync(join(dest, "left"), "a file the failed removal leaves\n");
  const stub = join(work, "stub");
  mkdirSync(stub);
  writeFileSync(
    join(stub, "mv"),
    `#!/bin/sh\ncase "$*" in *" ${dest}/") exit 1 ;; esac\nexec ${realMv} "$@"\n`
  );
  writeFileSync(
    join(stub, "rm"),
    `#!/bin/sh\ncase "$*" in *" -- ${dest}") exit 1 ;; esac\nexec ${realRm} "$@"\n`
  );
  chmodSync(join(stub, "mv"), 0o755);
  chmodSync(join(stub, "rm"), 0o755);
  const result = run(work, restoreCheckout(commit), { PATH: `${stub}:${process.env.PATH ?? ""}` });
  expect(result.code).toBe(0);
  expect(result.out).toContain(`moving it into ${dest} failed`);
  expect(result.out).toContain("marker: yes");
  expect(readdirSync(dest)).toEqual(["left"]);
  expect(existsSync(`${dest}.restored`)).toBe(false);
  expect(result.records).toHaveLength(1);
  expect(result.records[0]).toStartWith(`rejected prefix/legion-${commit}.tar.zst 1 `);
});

test("objects that inflate past the bound are refused before git fsck inflates them", () => {
  const work = scratch("inflation");
  const commit = checkoutRepository(work);
  const repo = join(work, "object", "repo");
  sh(work, ["git", "-C", repo, "hash-object", "-w", "--stdin"], new Uint8Array(8 * 1024 * 1024));
  stage(work, `legion-${commit}.tar.zst`, "repo");
  const result = run(work, restoreCheckout(commit), { CACHE_MAX_UNPACKED: String(1024 * 1024) });
  expectRejected(work, result, commit, "the object's objects inflate to");
  expect(result.out).not.toContain("git fsck");
});

test("an object of more members than its kind's bound is refused before any is unpacked", () => {
  const work = scratch("members");
  const { lock, name } = bunObject(work, 30);
  const result = run(work, `structural_witness_cache_bun "$CACHE/b.absent" ${lock}`, {
    SWJ_CACHE_READ_UNPINNED: "1",
    CACHE_MAX_MEMBERS_BUN: "20",
  });
  expect(result.code).toBe(0);
  expect(result.out).toContain("it holds 61 members, over 20");
  expect(readdirSync(join(work, "bun-cache"))).toEqual([]);
  expect(result.records).toEqual([
    expect.stringMatching(
      new RegExp(`^rejected prefix/${name} 1 [0-9a-f]{64} it holds 61 members, over 20$`)
    ),
  ]);
});

/** A directory holding a `zstd` that adds its pid to <work>/zstd.pid as its first act, then stalls
 *  as `name`: tar runs it as a process of its own, which the command bound and a step's stop must
 *  end with tar. */
function stallingZstd(work: string, name: string): string {
  const stub = join(work, "stub");
  mkdirSync(stub);
  writeFileSync(
    join(stub, "zstd"),
    `#!/usr/bin/env bash\necho $$ >> ${join(work, "zstd.pid")}\nexec -a ${name} sleep 600\n`
  );
  chmodSync(join(stub, "zstd"), 0o755);
  return stub;
}

/** Whether a process of a pid in `file` is still there as `name`; each such one is killed. */
function leftRunning(file: string, name: string): boolean {
  const pids = existsSync(file) ? readFileSync(file, "utf8").split("\n").filter(Boolean) : [];
  const alive = pids.map(Number).filter((pid) => {
    const cmdline = `/proc/${pid}/cmdline`;
    return existsSync(cmdline) && readFileSync(cmdline, "utf8").split("\0")[0] === name;
  });
  for (const pid of alive) process.kill(pid, "SIGKILL");
  return alive.length > 0;
}

test("a compressor that never ends is stopped at the command bound with tar, and the object refused", () => {
  const work = scratch("stuck");
  const { lock, name } = bunObject(work, 2);
  const zstd = "stalled-zstd-bound";
  const result = run(work, `structural_witness_cache_bun "$CACHE/b.absent" ${lock}`, {
    PATH: `${stallingZstd(work, zstd)}:${process.env.PATH ?? ""}`,
    SWJ_CACHE_READ_UNPINNED: "1",
    CACHE_COMMAND_SECONDS: "2",
  });
  expect(leftRunning(join(work, "zstd.pid"), zstd)).toBe(false);
  expect(result.code).toBe(0);
  expect(result.out).toContain("tar did not end within 2 s, so it was stopped");
  expect(result.seconds).toBeLessThan(30);
  expect(readdirSync(join(work, "bun-cache"))).toEqual([]);
  expect(result.records).toEqual([
    expect.stringMatching(
      new RegExp(`^rejected prefix/${name} 1 [0-9a-f]{64} listing its members failed`)
    ),
  ]);
});

/**
 * `body` run as the driver runs a step, in the background in a process group of its own, its
 * output in $OUT/step.log; then, once `file` holds a line or the step has ended, the stop
 * structural_witness_stop makes: TERM to the step's group, and KILL 5 s later where it still runs.
 */
const stoppedStep = (body: string, file: string) => `
set -m
{ ${body}; } > "$OUT/step.log" 2>&1 &
step=$!
set +m
for _ in $(seq 100); do [ -s ${file} ] || ! kill -0 "$step" 2> /dev/null && break; sleep 0.1; done
kill -TERM -- "-$step" 2> /dev/null
for _ in 1 2 3 4 5; do kill -0 -- "-$step" 2> /dev/null || break; sleep 1; done
kill -KILL -- "-$step" 2> /dev/null
wait "$step"
echo "the step stopped"
`;

test("a cache command the step's stop ends leaves no process of it, nor of what it started", () => {
  const work = scratch("stopped");
  const { lock } = bunObject(work, 2);
  const zstd = "stalled-zstd-stopped";
  const result = run(
    work,
    stoppedStep(`structural_witness_cache_bun "$CACHE/b.absent" ${lock}`, join(work, "zstd.pid")),
    { PATH: `${stallingZstd(work, zstd)}:${process.env.PATH ?? ""}`, SWJ_CACHE_READ_UNPINNED: "1" }
  );
  expect(leftRunning(join(work, "zstd.pid"), zstd)).toBe(false);
  expect(result.out).toContain("the step stopped");
  expect(readFileSync(join(work, "out", "step.log"), "utf8")).not.toContain("so it was stopped");
  expect(result.seconds).toBeLessThan(30);
});

test("a cache step that ends before the step's stop restores its object, and the stop ends nothing", () => {
  const work = scratch("unstopped");
  const { lock, name } = bunObject(work, 2);
  const result = run(
    work,
    stoppedStep(`structural_witness_cache_bun "$CACHE/b.absent" ${lock}`, join(work, "zstd.pid")),
    { SWJ_CACHE_READ_UNPINNED: "1" }
  );
  expect(result.out).toContain("the step stopped");
  expect(readFileSync(join(work, "out", "step.log"), "utf8")).toContain(
    `restored ${name} into ${join(work, "bun-cache")}`
  );
  expect(readdirSync(join(work, "bun-cache")).sort()).toEqual(["pkg-0@1", "pkg-1@1"]);
  expect(result.records).toEqual([
    expect.stringMatching(new RegExp(`^unpinned prefix/${name} 1 [0-9a-f]{64}$`)),
  ]);
});

test("a git cat-file stopped at the command bound refuses the object, never reaching git fsck", () => {
  if (realGit === null) throw new Error("no git on this host");
  const work = scratch("catfile");
  const commit = checkoutRepository(work);
  stage(work, `legion-${commit}.tar.zst`, "repo");
  const stub = join(work, "stub");
  mkdirSync(stub);
  writeFileSync(
    join(stub, "git"),
    `#!/bin/sh\nfor word in "$@"; do [ "$word" != cat-file ] || exec sleep 600; done\nexec ${realGit} "$@"\n`
  );
  chmodSync(join(stub, "git"), 0o755);
  const result = run(work, restoreCheckout(commit), {
    PATH: `${stub}:${process.env.PATH ?? ""}`,
    CACHE_COMMAND_SECONDS: "2",
  });
  expectRejected(work, result, commit, "listing the object's objects failed");
  expect(result.out).toContain("git did not end within 2 s, so it was stopped");
  expect(result.out).not.toContain("git fsck");
});

test("an unpinned object used where a run allows it keeps the Job from writing any object after", () => {
  const work = scratch("unpinned");
  const { lock, name } = bunObject(work, 2);
  const other = join(work, "other-lock");
  mkdirSync(other);
  writeFileSync(join(other, "bun.lock"), "another lock\n");
  const result = run(
    work,
    `structural_witness_cache_bun "$CACHE/b.absent" ${lock}; structural_witness_cache_save_bun ${other}`,
    { SWJ_CACHE_READ_UNPINNED: "1" }
  );
  expect(result.code).toBe(0);
  expect(readdirSync(join(work, "bun-cache")).sort()).toEqual(["pkg-0@1", "pkg-1@1"]);
  expect(result.records).toEqual([
    expect.stringMatching(new RegExp(`^unpinned prefix/${name} 1 [0-9a-f]{64}$`)),
  ]);
  expect(result.out).toContain("is not written: this Job used an unpinned cache object");
  expect(existsSync(join(work, "puts"))).toBe(false);
});

test("an object read at its pin leaves the Job free to write one it lacks", () => {
  const work = scratch("pinned");
  const { lock, name } = bunObject(work, 2);
  const sha = sh(work, ["sha256sum", join(work, "bucket", name)]).slice(0, 64);
  const other = join(work, "other-lock");
  mkdirSync(other);
  writeFileSync(join(other, "bun.lock"), "another lock\n");
  const result = run(
    work,
    `structural_witness_cache_bun "$CACHE/b.absent" ${lock}; structural_witness_cache_save_bun ${other}`,
    { SWJ_CACHE_PINS: `${name}=1:${sha}` }
  );
  expect(result.code).toBe(0);
  expect(result.records[0]).toBe(`pinned prefix/${name} 1 ${sha}`);
  expect(result.records[1]).toMatch(
    /^written prefix\/bun-cache-[0-9a-f]{16}\.tar\.zst 2 [0-9a-f]{64}$/
  );
  expect(readFileSync(join(work, "puts"), "utf8").trim()).toMatch(
    /^bun-cache-[0-9a-f]{16}\.tar\.zst$/
  );
});
