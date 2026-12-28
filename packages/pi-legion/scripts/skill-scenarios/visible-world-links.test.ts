import { beforeEach, expect, setDefaultTimeout, test } from "bun:test";
import { mkdirSync, realpathSync, renameSync, statSync, symlinkSync, writeFileSync } from "node:fs";
import path from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { fileLimit, spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { SCRIPT_RUN } from "./test-limit";
import { fileBelow, hits, scanFile, unknowns } from "./visible-world";
import {
  coverageOf,
  flagAt,
  flagsFor,
  runIn,
  search,
  viewArgs,
  viewFile,
  withView,
  writeView,
} from "./visible-world-fixtures";

fileLimit(60_000);
setDefaultTimeout(60_000);
beforeEach(() => useRowGuard(60_000));

const works = {
  partial: temporaryDirectory("visible-world-partial", { real: true }),
  chained: temporaryDirectory("visible-world-chained", { real: true }),
  dotdot: temporaryDirectory("visible-world-dotdot", { real: true }),
  inRunLink: temporaryDirectory("visible-world-in-run-link", { real: true }),
  linkBind: temporaryDirectory("visible-world-link-bind", { real: true }),
  invalidInRunLink: temporaryDirectory("visible-world-invalid-in-run-link", { real: true }),
  missingLink: temporaryDirectory("visible-world-missing-link", { real: true }),
  missingDotdot: temporaryDirectory("visible-world-missing-dotdot", { real: true }),
};

test("outside-link resolution failures remain UNKNOWN without raw errors", () => {
  const work = path.join(works.chained, "cycle");
  const run = runIn(work, {});
  const provider = path.join(work, "provider");
  mkdirSync(provider);
  symlinkSync("loop", path.join(provider, "loop"));
  symlinkSync(path.join(provider, "loop"), path.join(run, "cwd", "plugins"));
  viewFile(work, run, [provider]);
  const { code, out, err } = search(run);
  expect(code).toBe(3);
  expect(out).toContain("hits: 0");
  expect(out).toContain(`UNKNOWN plugins: cannot inspect source ${path.join(provider, "loop")}`);
  expect(out).toContain(
    `UNKNOWN credentials: cannot inspect source ${path.join(provider, "loop")}`
  );
  expect(out + err).not.toContain("cannot resolve view links");
});

test("a sensitive file open refuses an unexpected final symlink", () => {
  const target = path.join(works.partial, "no-follow-target");
  const file = path.join(works.partial, "no-follow-link");
  const contents = "synthetic-no-follow-prefix ablate-head synthetic-no-follow-suffix\n";
  writeFileSync(target, contents);
  symlinkSync(target, file);
  const terms = [
    {
      kind: "label",
      own: true,
      text: "ablate-head",
      pattern: /ablate-head/g,
      literals: ["ablate-head"],
      width: "ablate-head".length,
      needsFollowing: false,
    },
  ];
  const beforeHits = hits.length;
  const beforeUnknowns = unknowns.length;
  const targetStat = statSync(target);
  const discovered = {
    ...fileBelow(works.partial, [path.basename(file)]),
    identity: `${targetStat.dev}:${targetStat.ino}`,
  };
  const result = scanFile(discovered, "credentials", terms, true);
  expect(result).toEqual({
    source: file,
    bytesRead: 0,
    expectedBytes: null,
    complete: false,
    protectedTermFlags: [false],
  });
  expect(hits.slice(beforeHits)).toEqual([]);
  expect(unknowns.slice(beforeUnknowns)).toEqual([
    `credentials: cannot read ${file} completely (0/unknown bytes)`,
  ]);
  expect(JSON.stringify(result) + unknowns.slice(beforeUnknowns).join("\n")).not.toContain(
    contents
  );
});

test("an in-run relative link has one coverage row and one hit, not a second plugins scan", () => {
  const work = works.inRunLink;
  const run = runIn(work, { "tmp/notes.md": "ordinary-working-data retro-thread\n" });
  const file = path.join(run, "tmp", "notes.md");
  symlinkSync("notes.md", path.join(run, "tmp", "alias"));
  const args = viewArgs(run, []);
  args.splice(args.indexOf("--bind"), 0, "--bind", path.join(run, "tmp"), "/tmp");
  writeView(work, run, args);
  const { code, out } = search(run);
  expect(code).toBe(1);
  expect(coverageOf(out).filter((row) => row.source === file)).toEqual([
    {
      source: file,
      bytesRead: Buffer.byteLength("ordinary-working-data retro-thread\n"),
      expectedBytes: Buffer.byteLength("ordinary-working-data retro-thread\n"),
      complete: true,
      protectedTermFlags: flagsFor(out, "retro-thread"),
    },
  ]);
  const matched = out.split("\n").filter((line) => line.includes("\tcase\tretro-thread\t"));
  expect(matched).toHaveLength(1);
  expect(matched[0]).toStartWith(`tree\t${file}\t`);
  expect(out).toMatch(/^hits: 1 \(tree 1\)$/m);
});

withView.test("a provider link follows an intermediate symlink before consuming dotdot", () => {
  const work = works.dotdot;
  const run = runIn(work, {});
  const provider = path.join(work, "provider");
  const platform = path.join(work, "platform");
  mkdirSync(provider);
  mkdirSync(path.join(platform, "other", "deeper"), { recursive: true });
  const contents = `${fixtureSecret("real")} retro-thread\n`;
  const actual = "/etc/other/x";
  writeFileSync(path.join(platform, "other", "x"), contents);
  const decoy = path.join(provider, "x");
  writeFileSync(decoy, "ordinary-decoy-data\n");
  symlinkSync("/etc/other/deeper", path.join(provider, "s"));
  symlinkSync("s/../x", path.join(provider, "key"));
  const args = viewArgs(run, [provider]);
  args.splice(args.indexOf("--dev"), 0, "--ro-bind", "/etc", "/etc");
  writeView(work, run, args);
  const result = spawnWithin({ ...SCRIPT_RUN, part: "visible-world.ts dotdot" }, [
    "bwrap",
    "--bind",
    "/",
    "/",
    "--ro-bind",
    platform,
    realpathSync("/etc"),
    "--",
    process.execPath,
    path.join(import.meta.dir, "visible-world.ts"),
    run,
    "--live",
  ]);
  const out = result.stdout.toString();
  expect(result.exitCode).toBe(1);
  expect(coverageOf(out).filter((row) => row.source === actual)).toEqual([
    {
      source: actual,
      bytesRead: Buffer.byteLength(contents),
      expectedBytes: Buffer.byteLength(contents),
      complete: true,
      protectedTermFlags: flagsFor(out, "retro-thread"),
    },
  ]);
  expect(flagAt(out, actual, { kind: "case", own: false, text: "retro-thread" })).toBe(true);
  expect(flagAt(out, decoy, { kind: "case", own: false, text: "retro-thread" })).toBe(false);
  expect(out).toMatch(/^hits: 1 \(credentials 1\)$/m);
  expect(out + result.stderr.toString()).not.toContain(contents.trim());
});

test.each(["leaf", "parent", "matching host identity"] as const)(
  "a replaced %s is UNKNOWN before any bytes, hits or excerpts",
  (form) => {
    const root = path.join(works.partial, form);
    const host = path.join(root, "host-only");
    const parent = path.join(root, "parent");
    mkdirSync(parent, { recursive: true });
    mkdirSync(host);
    const file = path.join(parent, "notes.md");
    const contents = "synthetic-host-prefix ablate-head synthetic-host-suffix\n";
    writeFileSync(file, "ordinary-discovered-data\n");
    writeFileSync(path.join(host, "notes.md"), contents);
    const discovered = fileBelow(root, ["parent", "notes.md"]);
    const hostFile = fileBelow(root, ["host-only", "notes.md"]);
    renameSync(parent, path.join(root, "original-parent"));
    if (form === "leaf") {
      mkdirSync(parent);
      renameSync(path.join(host, "notes.md"), file);
    } else symlinkSync(host, parent);
    const expected =
      form === "matching host identity"
        ? { ...discovered, identity: hostFile.identity }
        : discovered;
    if (form === "matching host identity") {
      const named = statSync(file);
      expect(`${named.dev}:${named.ino}`).toBe(expected.identity);
      expect(() => fileBelow(root, ["parent", "notes.md"])).toThrow();
    }
    const terms = [
      {
        kind: "label",
        own: true,
        text: "ablate-head",
        pattern: /ablate-head/g,
        literals: ["ablate-head"],
        width: "ablate-head".length,
        needsFollowing: false,
      },
    ];
    const beforeHits = hits.length;
    const beforeUnknowns = unknowns.length;
    let reads = 0;
    const result = scanFile(expected, "plugins", terms, false, () => {
      reads++;
      throw new Error("unexpected read of synthetic host data");
    });
    expect(reads).toBe(0);
    expect(result).toEqual({
      source: file,
      bytesRead: 0,
      expectedBytes: null,
      complete: false,
      protectedTermFlags: [false],
    });
    expect(hits.slice(beforeHits)).toEqual([]);
    expect(unknowns.slice(beforeUnknowns)).toEqual([
      `plugins: cannot read ${file} completely (0/unknown bytes)`,
    ]);
    const report = JSON.stringify(result) + unknowns.slice(beforeUnknowns).join("\n");
    for (const value of [contents, "synthetic-host-prefix", "synthetic-host-suffix"])
      expect(report).not.toContain(value);
    expect(report).not.toContain(expected.identity);
  }
);

test("a bind below a view symlink is UNKNOWN instead of silently omitted", () => {
  const work = works.linkBind;
  const run = runIn(work, {});
  const provider = path.join(work, "provider");
  mkdirSync(provider);
  writeFileSync(path.join(provider, "token"), fixtureSecret("held"));
  writeView(work, run, [
    ...viewArgs(run, []),
    "--symlink",
    "/unmounted-parent",
    "/alias-parent",
    "--ro-bind",
    provider,
    "/alias-parent/key",
  ]);
  const { code, out } = search(run);
  expect(code).toBe(3);
  expect(out).toMatch(/^UNKNOWN credentials:/m);
  expect(coverageOf(out)).toContainEqual({
    source: provider,
    bytesRead: 0,
    expectedBytes: null,
    complete: false,
    protectedTermFlags: flagsFor(out),
  });
  expect(out).toContain("hits: 0");
});

test("a failed in-run link remains UNKNOWN without a second plugins scan", () => {
  const work = works.invalidInRunLink;
  const run = runIn(work, { "tmp/notes.md": "ordinary-working-data retro-thread\n" });
  const file = path.join(run, "tmp", "notes.md");
  symlinkSync("notes.md/x", path.join(run, "tmp", "alias"));
  const args = viewArgs(run, []);
  args.splice(args.indexOf("--bind"), 0, "--bind", path.join(run, "tmp"), "/tmp");
  writeView(work, run, args);
  const { code, out } = search(run);
  expect(code).toBe(1);
  expect(out).toMatch(/^UNKNOWN plugins:/m);
  expect(coverageOf(out).filter((row) => row.source === file)).toEqual([
    {
      source: file,
      bytesRead: Buffer.byteLength("ordinary-working-data retro-thread\n"),
      expectedBytes: Buffer.byteLength("ordinary-working-data retro-thread\n"),
      complete: true,
      protectedTermFlags: flagsFor(out, "retro-thread"),
    },
  ]);
  expect(out).toMatch(/^hits: 1 \(tree 1\)$/m);
});

test("an unavailable bound link target is UNKNOWN in the plugins channel", () => {
  const work = works.missingLink;
  const run = runIn(work, {});
  const missing = path.join(work, "unavailable");
  symlinkSync(missing, path.join(run, "cwd", "plugins"));
  viewFile(work, run, [missing]);
  const { code, out } = search(run);
  expect(code).toBe(3);
  expect(out).toMatch(/^UNKNOWN plugins:/m);
  expect(out).toContain("hits: 0");
});

test("dotdot does not pop a component absent from the recorded view", () => {
  const work = works.missingDotdot;
  const run = runIn(work, {});
  const held = path.join(work, "held");
  mkdirSync(held);
  writeFileSync(path.join(held, "notes.md"), "this label is retro-thread\n");
  symlinkSync(`/absent-root/..${held}/notes.md`, path.join(run, "cwd", "escape"));
  symlinkSync(`/proc/..${held}/notes.md`, path.join(run, "cwd", "via-proc"));
  viewFile(work, run, [held]);
  const { code, out } = search(run);
  expect(code).toBe(1);
  expect(out).toMatch(/^hits: 1 \(credentials 1\)$/m);
  expect(out).toMatch(/links to nothing the view holds 1\b/);
  expect(out).toMatch(/read: .*plugins 1\b/);
});
