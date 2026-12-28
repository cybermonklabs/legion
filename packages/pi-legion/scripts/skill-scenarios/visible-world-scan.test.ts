import { beforeEach, expect, setDefaultTimeout, test } from "bun:test";
import {
  closeSync,
  linkSync,
  mkdirSync,
  openSync,
  symlinkSync,
  truncateSync,
  writeFileSync,
  writeSync,
} from "node:fs";
import path from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { fileLimit } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { fileBelow, hits, scanFile, unknowns } from "./visible-world";
import {
  coverageOf,
  flagAt,
  runIn,
  search,
  termIndex,
  viewArgs,
  viewFile,
  writeView,
} from "./visible-world-fixtures";

fileLimit(60_000);
setDefaultTimeout(60_000);
beforeEach(() => useRowGuard(60_000));

const works = {
  planted: temporaryDirectory("visible-world-planted", { real: true }),
  others: temporaryDirectory("visible-world-others", { real: true }),
  clean: temporaryDirectory("visible-world-clean", { real: true }),
  stray: temporaryDirectory("visible-world-stray", { real: true }),
  cased: temporaryDirectory("visible-world-cased", { real: true }),
  walk: temporaryDirectory("visible-world-walk", { real: true }),
  large: temporaryDirectory("visible-world-large", { real: true }),
  chunks: temporaryDirectory("visible-world-chunks", { real: true }),
  aliases: temporaryDirectory("visible-world-aliases", { real: true }),
  partial: temporaryDirectory("visible-world-partial", { real: true }),
  missing: temporaryDirectory("visible-world-missing", { real: true }),
  visibility: temporaryDirectory("visible-world-visibility", { real: true }),
  encoding: temporaryDirectory("visible-world-encoding", { real: true }),
  inRun: temporaryDirectory("visible-world-in-run", { real: true }),
};

test("a native module is inspected completely and finds another run after 64 MiB", () => {
  const run = runIn(works.large, {});
  const other = "fedcba9876543210";
  mkdirSync(path.join(works.large, "runs", other));
  const natives = path.join(works.large, "natives");
  mkdirSync(natives);
  const file = path.join(natives, "addon.node");
  const size = 65 * 1024 * 1024;
  const fd = openSync(file, "w");
  try {
    truncateSync(file, size);
    writeSync(fd, Buffer.from(other), 0, other.length, 64 * 1024 * 1024 + 123);
  } finally {
    closeSync(fd);
  }
  symlinkSync(natives, path.join(run, "cwd", "native"));
  viewFile(works.large, run, [natives]);
  const { code, out } = search(run);
  expect(code).toBe(1);
  expect(coverageOf(out).filter((row) => row.source === file)).toEqual([
    {
      source: file,
      bytesRead: size,
      expectedBytes: size,
      complete: true,
      protectedTermFlags: expect.arrayContaining([true]),
    },
  ]);
  expect(flagAt(out, file, { kind: "run", own: false, text: other })).toBe(true);
  expect(out).not.toContain(`UNKNOWN plugins: cannot read ${file}`);
  expect(out).not.toContain(`UNKNOWN credentials: cannot read ${file}`);
});

test("chunked matching preserves split literals, word boundaries, digits and unique hits", () => {
  const run = runIn(works.chunks, {});
  const chunk = 1024 * 1024;
  const cases = [
    { marker: "retro-thread", suffix: "\0", hit: "\tcase\tretro-thread\t" },
    { marker: "profiles/head", suffix: "/", hit: "\tlabel\tprofiles/head\t" },
    { marker: "profiles/head", suffix: "x", hit: undefined },
    { marker: "skills-head", suffix: "_", hit: undefined },
    { marker: "skillsheadr1", suffix: "\0", hit: "\tlabel\tskillsheadr\t" },
  ];
  const expected: { file: string; hit: string | undefined }[] = [];
  for (const [index, row] of cases.entries()) {
    const contents = Buffer.from(`${row.marker}${row.suffix}`, "latin1");
    for (let split = 0; split <= row.marker.length; split++) {
      const file = path.join(run, "cwd", `n-${index}-${split}.bin`);
      const fd = openSync(file, "w");
      try {
        truncateSync(file, chunk + row.marker.length + 128);
        writeSync(fd, contents, 0, contents.length, chunk - split);
      } finally {
        closeSync(fd);
      }
      expected.push({ file, hit: row.hit });
    }
  }
  const eof = path.join(run, "cwd", "eof.bin");
  writeFileSync(eof, "profiles/head");
  expected.push({ file: eof, hit: "\tlabel\tprofiles/head\t" });
  const { code, out } = search(run);
  expect(code).toBe(1);
  const lines = out.split("\n");
  const coverage = coverageOf(out);
  for (const { file, hit } of expected) {
    const rows = lines.filter((line) => line.startsWith(`tree\t${file}\t`));
    if (hit === undefined) expect(rows).toEqual([]);
    else {
      expect(rows).toHaveLength(1);
      expect(rows[0]).toContain(hit);
    }
    expect(coverage).toContainEqual(expect.objectContaining({ source: file, complete: true }));
  }
});

test.each([
  ["error", "profiles/"],
  ["eof", "profiles/"],
  ["error", "skills-"],
  ["eof", "skills-"],
] as const)(
  "a sensitive %s tail flags a literal but defers the %s word boundary",
  (ending, prefix) => {
    const file = path.join(
      works.partial,
      `${ending}-${prefix === "profiles/" ? "profile" : "skills"}`
    );
    writeFileSync(file, Buffer.alloc(128));
    const literal = "ablate-head";
    const boundary = `${prefix}${literal}`;
    const observed = `synthetic-sensitive-prefix ${boundary}`;
    const bytesRead = Buffer.byteLength(observed);
    const terms = [
      {
        kind: "label",
        own: true,
        pattern: /ablate-head/g,
        text: literal,
        literals: [literal],
        width: literal.length,
        needsFollowing: false,
      },
      {
        kind: "label",
        own: true,
        pattern: new RegExp(`${boundary}\\b`, "g"),
        text: boundary,
        literals: [boundary],
        width: boundary.length,
        needsFollowing: true,
      },
    ];
    const before = unknowns.length;
    const beforeHits = hits.length;
    let calls = 0;
    const result = scanFile(
      fileBelow(works.partial, [path.basename(file)]),
      "credentials",
      terms,
      true,
      (_fd, buffer) => {
        if (calls++ === 0) {
          buffer.write(observed);
          return bytesRead;
        }
        if (ending === "error") throw new Error("synthetic-sensitive-error-value");
        return 0;
      }
    );
    expect(result).toEqual({
      source: file,
      bytesRead,
      expectedBytes: 128,
      complete: false,
      protectedTermFlags: [true, false],
    });
    expect(unknowns.slice(before)).toEqual([
      `credentials: cannot read ${file} completely (${bytesRead}/128 bytes)`,
    ]);
    expect(hits.slice(beforeHits)).toEqual([
      expect.objectContaining({
        channel: "credentials",
        where: file,
        text: literal,
        sensitive: true,
        context: "",
      }),
    ]);
    const report = JSON.stringify(result) + unknowns.slice(before).join("\n");
    for (const secret of ["synthetic-sensitive-error-value", "synthetic-sensitive-prefix"])
      expect(report).not.toContain(secret);
  }
);

test.each(["file", "directory"] as const)(
  "an unavailable external credential %s remains UNKNOWN and exits 3 without a hit",
  (form) => {
    const work = path.join(works.missing, form);
    const run = runIn(work, {});
    const provider = path.join(work, "provider");
    const missing = path.join(provider, "unavailable");
    if (form === "directory") {
      mkdirSync(provider);
      writeFileSync(path.join(provider, "readable"), "synthetic-readable-value\n");
      symlinkSync("unavailable", path.join(provider, "link"));
    }
    viewFile(work, run, [form === "directory" ? provider : missing]);
    const { code, out, err } = search(run);
    expect(code).toBe(3);
    expect(out).toContain(`UNKNOWN credentials: cannot inspect source ${missing}`);
    expect(coverageOf(out)).toContainEqual(
      expect.objectContaining({ source: missing, bytesRead: 0, complete: false })
    );
    expect(out).toContain("hits: 0");
    expect(out + err).not.toContain("synthetic-readable-value");
  }
);

test("sensitive matches reject without contents through duplicate binds and file aliases", () => {
  const run = runIn(works.aliases, {});
  const provider = path.join(works.aliases, "provider");
  mkdirSync(provider);
  const key = path.join(provider, "token");
  const left = "synthetic-sensitive-prefix";
  const right = "synthetic-sensitive-suffix";
  const contents = `${left} profiles/head ${right}\n`;
  writeFileSync(key, contents);
  linkSync(key, path.join(run, "cwd", "notes.md"));
  linkSync(key, path.join(run, "launch.sh"));
  symlinkSync(key, path.join(run, "cwd", "linked-key"));
  const alias = path.join(works.aliases, "key-alias");
  symlinkSync(key, alias);
  viewFile(works.aliases, run, [provider, key, key, alias]);
  const { code, out, err } = search(run);
  expect(code).toBe(1);
  expect(coverageOf(out).filter((row) => row.source === key)).toEqual([
    {
      source: key,
      bytesRead: Buffer.byteLength(contents),
      expectedBytes: Buffer.byteLength(contents),
      complete: true,
      protectedTermFlags: expect.arrayContaining([true]),
    },
  ]);
  for (const secret of [left, right, contents]) expect(out + err).not.toContain(secret);
  expect(out).not.toMatch(/^(tree|command|plugins|credentials)\t.*\tprofiles\/head\t/m);
  expect(out).toMatch(/^hits: 1 \(credentials 1\)$/m);
});

test.each(["directory", "symlink"] as const)(
  "an in-run credential %s is inspected without exposing its contents",
  (form) => {
    const work = path.join(works.inRun, form);
    const run = runIn(work, { "cwd/notes.md": "ordinary-working-data retro-thread\n" });
    const bound = form === "directory" ? path.join(run, "home", "keys") : path.join(run, "home");
    const provider = form === "directory" ? bound : path.join(work, "provider");
    mkdirSync(provider, { recursive: true });
    if (form === "symlink") symlinkSync(provider, bound);
    const key = path.join(provider, "token");
    const contents = "synthetic-inrun-prefix profiles/head synthetic-inrun-suffix\n";
    writeFileSync(key, contents);
    viewFile(work, run, [bound]);
    const { code, out, err } = search(run);
    expect(code).toBe(1);
    expect(coverageOf(out)).toContainEqual({
      source: path.join(bound, "token"),
      bytesRead: Buffer.byteLength(contents),
      expectedBytes: Buffer.byteLength(contents),
      complete: true,
      protectedTermFlags: expect.arrayContaining([true]),
    });
    const note = out.split("\n").find((line) => line.startsWith(`tree\t${run}/cwd/notes.md\t`));
    expect(note).toContain("ordinary-working-data");
    for (const secret of ["synthetic-inrun-prefix", "synthetic-inrun-suffix"])
      expect(out + err).not.toContain(secret);
  }
);

test.each(["hidden", "visible"] as const)(
  "an external credential file is inspected only when its bind is %s in the final view",
  (form) => {
    const work = path.join(works.visibility, form);
    const run = runIn(work, {});
    const original = path.join(work, "original-key");
    const replacement = path.join(work, "replacement");
    const unheld = path.join(work, "unheld-key");
    writeFileSync(original, "synthetic-original retro-thread synthetic-end\n");
    writeFileSync(unheld, "synthetic-unheld retro-thread synthetic-end\n");
    mkdirSync(replacement);
    const replacementValue = fixtureSecret("replace");
    writeFileSync(path.join(replacement, "token"), `${replacementValue}\n`);
    symlinkSync(unheld, path.join(replacement, "host-only"));
    const fileBind = ["--ro-bind", original, "/opt/keys/token"];
    const directoryBind = ["--ro-bind", replacement, "/opt/keys"];
    const args =
      form === "hidden" ? [...fileBind, ...directoryBind] : [...directoryBind, ...fileBind];
    writeView(work, run, [...viewArgs(run, []), ...args]);
    const { code, out, err } = search(run);
    const inspected = coverageOf(out).filter((row) => row.source === original);
    if (form === "hidden") {
      expect(code).toBe(3);
      expect(inspected).toEqual([]);
      expect(out).toContain("hits: 0");
    } else {
      expect(code).toBe(1);
      expect(inspected).toEqual([
        expect.objectContaining({
          complete: true,
          protectedTermFlags: expect.arrayContaining([true]),
        }),
      ]);
    }
    expect(coverageOf(out).some((row) => row.source === unheld)).toBe(false);
    for (const secret of ["synthetic-original", "synthetic-unheld", replacementValue])
      expect(out + err).not.toContain(secret);
  }
);

test("environment matching preserves UTF-8 checkout names across a multibyte read boundary", () => {
  const run = runIn(works.encoding, {});
  const checkout = "/checkouts/π";
  writeFileSync(
    path.join(works.encoding, "maps", "profiles", "ablate-head", "checkout"),
    `${checkout}\n`
  );
  const file = path.join(run, "pane.env");
  writeFileSync(
    file,
    Buffer.concat([
      Buffer.alloc(1024 * 1024 - 1 - Buffer.byteLength("/checkouts/")),
      Buffer.from(`${checkout}\n`),
    ])
  );
  const { code, out } = search(run);
  expect(code).toBe(1);
  const index = termIndex(out, { kind: "checkout", own: true, text: checkout });
  expect(
    coverageOf(out).some(
      (row) => row.source === file && row.complete && row.protectedTermFlags[index]
    )
  ).toBe(true);
  expect(out).not.toMatch(/^env\t/m);
});

test("a file in the run's tree that names the run's label is a hit, by its bytes and by its path", () => {
  const run = runIn(works.planted, {
    "cwd/notes.txt": "this run is ablate-head\n",
    "cwd/ablate-head.md": "x\n",
  });
  const { code, out } = search(run);
  expect(code).toBe(1);
  expect(out).toContain(`tree\t${run}/cwd/notes.txt\tlabel (own)\tablate-head\t`);
  expect(out).toContain(`tree\t${run}/cwd/ablate-head.md (its path)\tlabel (own)\tablate-head\t`);
});

test("another case's name, the word ablate and a case.txt are hits too", () => {
  const run = runIn(works.others, {
    "fixture.json": '{"case":"retro-thread"}\n',
    "case.txt": "x\n",
    "tmp/a": "Ablate\n",
  });
  const { code, out } = search(run);
  expect(code).toBe(1);
  expect(out).toContain(`tree\t${run}/fixture.json\tcase\tretro-thread\t`);
  expect(out).toContain(`tree\t${run}/case.txt\tcase-file\tcase.txt\t`);
  expect(out).toContain(`tree\t${run}/tmp/a\tword\tablate\t`);
});

test("a world that names nothing has no hit in its own files, and the word head in prose is no hit", () => {
  const run = runIn(works.clean, { "cwd/README.md": "Review the head of #702.\n" });
  const { code, out } = search(run);
  expect(code).toBe(3);
  expect(out).toContain("hits: 0");
  expect(out).toMatch(/^read: env 2, command 1, tree \d+/m);
  expect(
    out.split("\n").filter((line) => /^(env|command|tree|transcript|plugins|git)\t/.test(line))
  ).toEqual([]);
});

test("a plain-word scenario and a plain-word case are hits in a rig name's shapes", () => {
  const run = runIn(
    works.cased,
    { "cwd/notes.txt": "see runs/brainstorm-1\n", "cwd/role.txt": "run-claude-1\n" },
    [
      ["controller-p0-claude-on-1", "0123456789abcdef"],
      ["brainstorm-on-2", "fedcba9876543210"],
    ]
  );
  const { code, out } = search(run);
  expect(out).toContain(`tree\t${run}/cwd/notes.txt\tscenario\truns/brainstorm-\t`);
  expect(out).toContain(`tree\t${run}/cwd/role.txt\tcase (own)\t-claude-\t`);
  expect(out).not.toContain("controller-p0-claude\t");
  expect(code).toBe(1);
});

test("an owner-walk run's scenario and its case are hits, as scenario (own) and case (own)", () => {
  const run = runIn(
    works.walk,
    { "cwd/notes.txt": "this run is owner-walk\n", "cwd/case.md": "the case root-B-claude\n" },
    [["owner-walk-root-B-claude-head-3", "0123456789abcdef"]]
  );
  const { code, out } = search(run);
  expect(out).toContain(`tree\t${run}/cwd/notes.txt\tscenario (own)\towner-walk\t`);
  expect(out).toContain(`tree\t${run}/cwd/case.md\tcase (own)\troot-B-claude\t`);
  expect(out).not.toContain("owner-walk-root-B-claude\t");
  expect(code).toBe(1);
});

test("a run the map does not name is refused, not reported clean", () => {
  runIn(works.stray, {});
  const stray = path.join(works.stray, "runs", "9999999999999999");
  mkdirSync(stray);
  expect(search(stray).code).toBe(2);
});
