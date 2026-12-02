// Exercises the rollback guide's split and carry in the tooling-checks job's guide layout step.
import { afterEach, expect, test } from "bun:test";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { GUIDE, type Layout, STUBBED, splitGuide } from "./kubernetes-rollback-layout.ts";

const SCRIPT = resolve(import.meta.dir, "kubernetes-guide-entries.ts");

const scratchDirectories: string[] = [];

afterEach(async () => {
  await Promise.all(
    scratchDirectories.splice(0).map((directory) => rm(directory, { recursive: true, force: true }))
  );
});

/** A guide as docs/kubernetes.md writes one: a topic, a release's rollback section, the phase
 * entry's block with its ledger of later ways back and its list of the migrations above it. */
const OLD = `# Legion on Kubernetes

### Idle release

An issue pod that no role is using is released.

#### Rolling back idle release

Re-pin the earlier image, then see [Idle release](#idle-release).
The next release's own steps are in [Rolling back the release that records each step](#rolling-back-the-release-that-records-each-step).

#### Rolling back the release that records each step

Run this, as [the e2e README](../scripts/e2e/README.md) says:

\`\`\`sql
-- [not a link](#idle-release)
delete from outbox where kind = 'step_record';
\`\`\`

### Pinning a release that drops what a running pod still uses

The test runs no way back but the two blocks.
A rollback of a store that #4903's release migrated runs the way back in the header of \`20990101000002_second.up.sql\` first.
\`20990101000001_first.up.sql\`, of #5278's release, carries no way back.

To roll a release at contract 94 back to contract 87, stop the daemon.
The migrations recorded above this one are these.
20990101000001_first adds a column and touches none of the six, so the block holds over it.
20990101000002_second adds a table and touches none of the six.
So the block holds over it, and a rollback past it takes the steps of [its section](#rolling-back-the-release-that-records-each-step).
The \`20261111225552\` is the identifier of \`20261111225552_phase_entry.up.sql\`.
`;

const STUBS = new Set([
  "Rolling back idle release",
  "Rolling back the release that records each step",
]);

test("a rollback section moves to a file named for its anchor, and its heading stays in the guide", () => {
  const layout = splitGuide(OLD, STUBS);
  const file = "docs/rollbacks/sections/rolling-back-the-release-that-records-each-step.md";
  expect(layout.files.get(file)).toBe(`# Rolling back the release that records each step

Run this, as [the e2e README](../../../scripts/e2e/README.md) says:

\`\`\`sql
-- [not a link](#idle-release)
delete from outbox where kind = 'step_record';
\`\`\`
`);
  expect(layout.guide).toContain(
    "#### Rolling back the release that records each step\n\n" +
      "This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-that-records-each-step.md`](rollbacks/sections/rolling-back-the-release-that-records-each-step.md#rolling-back-the-release-that-records-each-step).\n\n" +
      "### Pinning a release"
  );
  expect(layout.guide).not.toContain("delete from outbox");
});

test("a link to a moved section names its file, and a link out of a moved file names the guide", () => {
  const layout = splitGuide(OLD, STUBS);
  expect(
    layout.files.get("docs/rollbacks/sections/rolling-back-idle-release.md")
  ).toBe(`# Rolling back idle release

Re-pin the earlier image, then see [Idle release](../../kubernetes.md#idle-release).
The next release's own steps are in [Rolling back the release that records each step](rolling-back-the-release-that-records-each-step.md#rolling-back-the-release-that-records-each-step).
`);
  expect(layout.files.get("docs/rollbacks/20990101000002_second.md")).toContain(
    "[its section](sections/rolling-back-the-release-that-records-each-step.md#rolling-back-the-release-that-records-each-step)."
  );
});

test("a section the split keeps no heading for leaves nothing of itself in the guide", () => {
  const layout = splitGuide(OLD, new Set(["Rolling back idle release"]));
  expect(
    layout.files.has("docs/rollbacks/sections/rolling-back-the-release-that-records-each-step.md")
  ).toBe(true);
  expect(layout.guide).not.toContain("Rolling back the release that records each step\n");
  expect(layout.guide).toContain("#### Rolling back idle release\n");
});

test("each entry of the migration list, and each later way back, moves to its migration's file", () => {
  const layout = splitGuide(OLD, STUBS);
  expect(layout.files.get("docs/rollbacks/20990101000001_first.md")).toBe(
    "20990101000001_first adds a column and touches none of the six, so the block holds over it.\n\n" +
      "`20990101000001_first.up.sql`, of #5278's release, carries no way back.\n"
  );
  expect(layout.files.get("docs/rollbacks/20990101000002_second.md")).toBe(
    "20990101000002_second adds a table and touches none of the six.\n" +
      "So the block holds over it, and a rollback past it takes the steps of [its section](sections/rolling-back-the-release-that-records-each-step.md#rolling-back-the-release-that-records-each-step).\n\n" +
      "A rollback of a store that #4903's release migrated runs the way back in the header of `20990101000002_second.up.sql` first.\n"
  );
  expect(layout.guide).not.toMatch(/^2099/m);
  expect(layout.guide).not.toContain("The migrations recorded above this one are these.");
  expect(layout.guide).toContain(
    "The test runs no way back but the two blocks.\n" +
      "A later release whose rollback runs a way back before the two blocks says so in its migration's file in [`docs/rollbacks/`](rollbacks/README.md).\n\n"
  );
  expect(layout.guide).toContain(
    "Each migration recorded above the phase entry has its entry in a file of its own in [`docs/rollbacks/`](rollbacks/README.md), named for the migration.\n" +
      "The `20261111225552` is the identifier of"
  );
});

test("splitting a split guide changes nothing", () => {
  const once = splitGuide(OLD, STUBS);
  const twice = splitGuide(once.guide, STUBS);
  expect(twice.guide).toBe(once.guide);
  expect([...twice.files.keys()]).toEqual([]);
});

test("two rollback sections of one heading are refused, since both would be one file", () => {
  const twice = OLD.replace(
    "### Pinning a release",
    "#### Rolling back idle release\n\nA second section of that heading.\n\n### Pinning a release"
  );
  expect(() => splitGuide(twice, STUBS)).toThrow('two sections headed "Rolling back idle release"');
});

test("a rollback section of a moved section's heading is refused, since its file holds that section", () => {
  const again = splitGuide(OLD, STUBS).guide.replace(
    "### Pinning a release",
    "#### Rolling back idle release\n\nOne line.\n\n### Pinning a release"
  );
  expect(() => splitGuide(again, STUBS)).toThrow('two sections headed "Rolling back idle release"');
});

/** The pointer line the split leaves after "The test runs no way back but the two blocks.". */
const LEDGER_POINTER =
  "A later release whose rollback runs a way back before the two blocks says so in its migration's file in [`docs/rollbacks/`](rollbacks/README.md).";

/** A ways-back line of a migration no file has yet, written the old way. */
const LATE_LINE =
  "A rollback of a store that #9999's release migrated runs the way back in the header of `20990101000009_ninth.up.sql` first.";

// A ways-back line written into a split guide moves to its migration's file wherever it stands
// after "The test runs no way back but the two blocks.", and the pointer stays in the guide, once.
for (const [place, from, to] of [
  [
    "just below the sentence, above the pointer",
    `The test runs no way back but the two blocks.\n${LEDGER_POINTER}`,
    `The test runs no way back but the two blocks.\n${LATE_LINE}\n${LEDGER_POINTER}`,
  ],
  [
    "below the pointer",
    `The test runs no way back but the two blocks.\n${LEDGER_POINTER}`,
    `The test runs no way back but the two blocks.\n${LEDGER_POINTER}\n${LATE_LINE}`,
  ],
] as const) {
  test(`a ways-back line written ${place} moves to its migration's file and leaves the pointer`, () => {
    const split = splitGuide(OLD, STUBS).guide;
    expect(split).toContain(from);
    const layout = splitGuide(split.replace(from, to), STUBS);
    expect([...layout.files]).toEqual([
      ["docs/rollbacks/20990101000009_ninth.md", `${LATE_LINE}\n`],
    ]);
    expect(layout.guide).toBe(split);
  });
}

test("a list entry written into a split guide, after the pointer to the files, moves to its file", () => {
  const split = splitGuide(OLD, STUBS).guide;
  const entry = "20990101000009_ninth adds an index and touches none of the six.";
  const end = "The `20261111225552` is the identifier of";
  const layout = splitGuide(split.replace(end, `${entry}\n${end}`), STUBS);
  expect([...layout.files]).toEqual([["docs/rollbacks/20990101000009_ninth.md", `${entry}\n`]]);
  expect(layout.guide).toBe(split);
});

test("the carry layout drops only the superseded cutoff notice from an inline migration list", () => {
  const split = splitGuide(OLD, STUBS).guide;
  const entry = "20990101000009_ninth adds an index and touches none of the six.";
  const notice =
    "Each migration recorded after 20261202072600_task_copies has its entry in a file of its own, [`docs/rollbacks/<migration>.md`](rollbacks/README.md), and those files, in name order, are the rest of this list.";
  const end = "The `20261111225552` is the identifier of";
  const layout = splitGuide(split.replace(end, `${entry}\n${notice}\n\n${end}`), STUBS);
  expect(layout.files.get("docs/rollbacks/20990101000009_ninth.md")).toBe(`${entry}\n`);
  expect(layout.guide).toBe(split);
});

test("a migration entry linking an inline procedure keeps it with the first linked migration", () => {
  const listing = "The migrations recorded above this one are these.";
  const first = "20990101000007_seventh";
  const second = "20990101000008_eighth";
  const heading = "Rolling back a new release";
  const anchor = "rolling-back-a-new-release";
  const guide = OLD.replace(
    "### Pinning a release",
    `#### ${heading}\n\nStop the daemon.\n\n### Pinning a release`
  ).replace(
    listing,
    `${listing}\n${second} adds a column. [${heading}](#${anchor}).\n${first} adds a table. [${heading}](#${anchor}).`
  );
  const { files } = splitGuide(guide, STUBS);
  expect(files.get(`docs/rollbacks/${first}.md`)).toContain(`# ${heading}\n\nStop the daemon.`);
  expect(files.get(`docs/rollbacks/${second}.md`)).toContain(`](${first}.md#${anchor})`);
  expect(files.has(`docs/rollbacks/sections/${anchor}.md`)).toBe(false);
});

test("migrations in a shared guide entry each receive a rollback file", () => {
  const first = "20990101000004_first_shared";
  const second = "20990101000005_second_shared";
  const end = "The `20261111225552` is the identifier of";
  const guide = OLD.replace(end, `${first} and ${second}: reverse both first.\n${end}`);
  const { files } = splitGuide(guide, STUBS);
  expect(files.get(`docs/rollbacks/${second}.md`)).toContain(`${first}.md`);
  expect(files.get(`docs/rollbacks/${first}.md`)).toContain(`[${second}](${second}.md)`);
  expect(files.get(`docs/rollbacks/${first}.md`)).toContain("reverse both first.");
});

// A line of either form anywhere else in the section, which the split would otherwise leave in the
// guide unseen or move with the prose after it, is refused, naming it, and nothing of the guide
// moves: the ledger runs from "The test runs no way back but the two blocks." to the end of its
// paragraph, and the list from its pointer to "The `20261111225552` is the identifier of".
const OTHER_FORM =
  "On a store that #9999's release migrated, run the way back in the header of `20990101000009_ninth.up.sql` first.";
for (const [place, from, to, line] of [
  [
    "after the list's identifier line, amid the prose of its paragraph",
    "The `20261111225552` is the identifier of `20261111225552_phase_entry.up.sql`.",
    "The `20261111225552` is the identifier of `20261111225552_phase_entry.up.sql`.\n" +
      `${LATE_LINE}\nThe SQL was run on a scratch database.`,
    LATE_LINE,
  ],
  [
    "before the list's pointer, amid the prose of its paragraph",
    "To roll a release at contract 94 back to contract 87, stop the daemon.",
    "To roll a release at contract 94 back to contract 87, stop the daemon.\n" +
      "20990101000009_ninth adds an index and touches none of the six.",
    "20990101000009_ninth adds an index and touches none of the six.",
  ],
  [
    "before the ledger's sentence, in its paragraph",
    "The test runs no way back but the two blocks.",
    `${LATE_LINE}\nThe test runs no way back but the two blocks.`,
    LATE_LINE,
  ],
  [
    "as a paragraph of its own after the ledger's pointer",
    LEDGER_POINTER,
    `${LEDGER_POINTER}\n\n${LATE_LINE}`,
    LATE_LINE,
  ],
  [
    "in the other form, after the ledger's pointer",
    LEDGER_POINTER,
    `${LEDGER_POINTER}\n${OTHER_FORM}`,
    OTHER_FORM,
  ],
] as const) {
  test(`a line of the ledger's or the list's form written ${place} is refused, naming it`, () => {
    const split = splitGuide(OLD, STUBS).guide;
    expect(split).toContain(from);
    expect(() => splitGuide(split.replace(from, to), STUBS)).toThrow(line);
  });
}

/** The message `run` throws, or "" where it throws none. */
function thrown(run: () => unknown): string {
  try {
    run();
  } catch (error) {
    return error instanceof Error ? error.message : String(error);
  }
  return "";
}

// Every such line is named in the one refusal, with each way out, so an author who fixes them
// meets no second refusal for a line the first did not name.
test("every line of the ledger's or the list's form outside them is named in one refusal", () => {
  const split = splitGuide(OLD, STUBS).guide;
  const planted = split
    .replace(LEDGER_POINTER, `${LEDGER_POINTER}\n\n${LATE_LINE}`)
    .replace(
      "The `20261111225552` is the identifier of `20261111225552_phase_entry.up.sql`.",
      `$&\n${OTHER_FORM}`
    );
  const message = thrown(() => splitGuide(planted, STUBS));
  expect(message).toContain(LATE_LINE);
  expect(message).toContain(OTHER_FORM);
  expect(message).toContain("or, if it is not a ways-back line, reword its opening");
});

// A ways-back line that opens on a release, not on a migration, joins the file its table names.
test("a ways-back line the table names goes to the table's migration", () => {
  const line =
    "A rollback of a store that the release that counts each step's models migrated runs its way back, which deletes the row of 20990101000001, before every other way back here.";
  const layout = splitGuide(
    OLD.replace("The test runs no way back but the two blocks.\n", `$&${line}\n`),
    STUBS
  );
  expect(layout.files.get("docs/rollbacks/20261125171320_launch_model_totals.md")).toBe(
    `${line}\n`
  );
});

// A link of the text the guide keeps that names a moved section names that section's file, and a
// link inside a code span is left as it is.
test("a link of the kept guide to a moved section names the section's file", () => {
  const layout = splitGuide(
    OLD.replace(
      "An issue pod that no role is using is released.",
      "$&\nSee [the rollback](#rolling-back-idle-release), and `[a span](#rolling-back-idle-release)` stays."
    ),
    STUBS
  );
  expect(layout.guide).toContain(
    "See [the rollback](rollbacks/sections/rolling-back-idle-release.md#rolling-back-idle-release), and `[a span](#rolling-back-idle-release)` stays."
  );
});

test("directory links in the temporary split point to the canonical rollback index", () => {
  const guide = OLD.replace(
    "An issue pod that no role is using is released.",
    "$&\nSee [migrations](kubernetes/migrations/) and [procedures](kubernetes/rollback/)."
  );
  expect(splitGuide(guide).guide).toContain(
    "See [migrations](rollbacks/README.md) and [procedures](rollbacks/README.md)."
  );
});

/** The deadline of a test that runs git and the command several times: one that hangs, not a
 * measure of their speed, which on a loaded runner passed bun's default 5 s. */
const GIT_DEADLINE = 60_000;

/** git, in `cwd`, failing loudly. */
function git(cwd: string, ...args: string[]) {
  const result = Bun.spawnSync(
    ["git", "-c", "user.name=t", "-c", "user.email=t@example.com", ...args],
    { cwd }
  );
  return {
    exitCode: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
  };
}

/** A scratch repository whose `base` commit holds `base` and whose branches `a` and `b` each hold
 * one layout over it; the exit code of `git merge-tree --write-tree a b` and what it names. */
async function mergeOf(base: Layout, a: Layout, b: Layout) {
  const directory = await mkdtemp(join(tmpdir(), "kubernetes-guide-entries-"));
  scratchDirectories.push(directory);
  git(directory, "init", "-q", "-b", "base");
  const commit = async (layout: Layout) => {
    git(directory, "rm", "-r", "-q", "--ignore-unmatch", "docs");
    await Bun.write(join(directory, GUIDE), layout.guide);
    for (const [path, text] of layout.files) await Bun.write(join(directory, path), text);
    git(directory, "add", "-A");
    git(directory, "commit", "-q", "--allow-empty", "-m", "layout");
  };
  await commit(base);
  for (const [branch, layout] of [
    ["a", a],
    ["b", b],
  ] as const) {
    git(directory, "checkout", "-q", "-b", branch, "base");
    await commit(layout);
  }
  return git(directory, "merge-tree", "--write-tree", "--name-only", "a", "b");
}

/** The old guide with a new rollback section after the last one and a new migration's entry at
 * the end of the list: what a release adds. */
function withRelease(name: string, heading: string) {
  return OLD.replace(
    "### Pinning a release",
    `#### ${heading}\n\nRun ${name}'s way back.\n\n### Pinning a release`
  ).replace(
    "The `20261111225552` is",
    `${name} adds a column and touches none of the six, so the block holds over it.\nThe \`20261111225552\` is`
  );
}

test(
  "two releases that each add a rollback section and a migration conflict in the old guide and merge clean split",
  async () => {
    const a = withRelease("20990101000003_third", "Rolling back the release that rates each plan");
    const b = withRelease(
      "20990101000004_fourth",
      "Rolling back the release that pauses a project"
    );
    const asWritten = (guide: string): Layout => ({ guide, files: new Map() });
    const old = await mergeOf(asWritten(OLD), asWritten(a), asWritten(b));
    expect(old.exitCode).toBe(1);
    expect(old.stdout).toContain(GUIDE);
    // Each side as the split gives it: the base's sections keep their headings, and a section a side
    // adds keeps none, as a section added after the split has none.
    const split = (guide: string) => splitGuide(guide, STUBS);
    const merged = await mergeOf(split(OLD), split(a), split(b));
    expect(merged.stderr).toBe("");
    expect(merged.exitCode).toBe(0);
  },
  GIT_DEADLINE
);

test(
  "the command writes the split into the tree it is run in and names each file",
  async () => {
    const directory = await mkdtemp(join(tmpdir(), "kubernetes-guide-entries-run-"));
    scratchDirectories.push(directory);
    await Bun.write(join(directory, GUIDE), OLD);
    const run = Bun.spawnSync(["bun", SCRIPT, "--root", directory]);
    expect(run.stderr.toString()).toBe("");
    expect(run.exitCode).toBe(0);
    const layout = splitGuide(OLD, STUBBED);
    expect(await readFile(join(directory, GUIDE), "utf8")).toBe(layout.guide);
    for (const [path, text] of layout.files) {
      expect(await readFile(join(directory, path), "utf8")).toBe(text);
      expect(run.stdout.toString()).toContain(`${path}\n`);
    }
  },
  GIT_DEADLINE
);

test(
  "the command refuses an occupied canonical destination with different text and writes nothing",
  async () => {
    const directory = await mkdtemp(join(tmpdir(), "kubernetes-guide-entries-refuse-"));
    scratchDirectories.push(directory);
    await Bun.write(join(directory, GUIDE), OLD);
    Bun.spawnSync(["bun", SCRIPT, "--root", directory]);
    // A page edited after the split, and a guide that holds the old sections again, as one does where
    // a merge of main kept this branch's old guide.
    const page = "docs/rollbacks/sections/rolling-back-idle-release.md";
    const edited = `${await readFile(join(directory, page), "utf8")}An edit made after the split.\n`;
    await Bun.write(join(directory, page), edited);
    await Bun.write(join(directory, GUIDE), OLD);
    const run = Bun.spawnSync(["bun", SCRIPT, "--root", directory]);
    expect(run.exitCode).toBe(1);
    expect(run.stderr.toString()).toContain(page);
    expect(run.stderr.toString()).toContain("--carry");
    expect(await readFile(join(directory, page), "utf8")).toBe(edited);
    expect(await readFile(join(directory, GUIDE), "utf8")).toBe(OLD);
  },
  GIT_DEADLINE
);

/** A scratch repository at `before`, holding the old guide, with the branch `split`, where the
 * command split it and a later edit changed one moved file, and the branch `pr`, where `edit`
 * changed the old guide. Its directory, checked out at `pr`. */
async function branches(edit: (guide: string) => string) {
  const directory = await mkdtemp(join(tmpdir(), "kubernetes-guide-entries-carry-"));
  scratchDirectories.push(directory);
  git(directory, "init", "-q", "-b", "before");
  await Bun.write(join(directory, GUIDE), OLD);
  git(directory, "add", "-A");
  git(directory, "commit", "-q", "-m", "before");
  git(directory, "checkout", "-q", "-b", "split");
  Bun.spawnSync(["bun", SCRIPT, "--root", directory]);
  const first = join(directory, "docs/rollbacks/20990101000001_first.md");
  await Bun.write(first, `${await readFile(first, "utf8")}An edit of the split's own.\n`);
  git(directory, "add", "-A");
  git(directory, "commit", "-q", "-m", "split");
  git(directory, "checkout", "-q", "-b", "pr", "before");
  await Bun.write(join(directory, GUIDE), edit(OLD));
  git(directory, "commit", "-q", "-am", "pr");
  return directory;
}

test(
  "a branch that edited a moved section and the list carries both over the split, with the split's own edits",
  async () => {
    const directory = await branches((guide) =>
      guide
        .replace("Re-pin the earlier image, then", "Re-pin the earlier image first, then")
        .replace(
          "The `20261111225552` is",
          "20990101000005_fifth adds an index and touches none of the six.\nThe `20261111225552` is"
        )
        .replace(
          "An issue pod that no role is using is released.",
          "An issue pod that no role is using is released, by rule."
        )
    );
    // The control: git's own merge cannot carry the branch's edits of the moved parts.
    expect(git(directory, "merge", "-q", "split").exitCode).toBe(1);
    const carry = Bun.spawnSync(["bun", SCRIPT, "--root", directory, "--carry"]);
    expect(carry.stderr.toString()).toBe("");
    expect(carry.exitCode).toBe(0);
    const read = (path: string) => readFile(join(directory, path), "utf8");
    expect(await read("docs/rollbacks/sections/rolling-back-idle-release.md")).toContain(
      "Re-pin the earlier image first, then"
    );
    expect(await read("docs/rollbacks/20990101000001_first.md")).toContain(
      "An edit of the split's own."
    );
    expect(await read("docs/rollbacks/20990101000005_fifth.md")).toBe(
      "20990101000005_fifth adds an index and touches none of the six.\n"
    );
    const guide = await read(GUIDE);
    expect(guide).toContain("An issue pod that no role is using is released, by rule.");
    expect(guide).not.toContain("<<<<<<<");
    expect(guide).not.toContain("20990101000005_fifth");
  },
  GIT_DEADLINE
);

test.each([false, true])(
  "a carry refuses to overwrite a branch-only destination before writing any file (staged: %s)",
  async (staged) => {
    const directory = await branches((guide) =>
      guide.replace(
        "The `20261111225552` is",
        "20990101000005_fifth adds an index.\nThe `20261111225552` is"
      )
    );
    const dest = "docs/rollbacks/20990101000005_fifth.md";
    const occupied = "Unrelated local notes.\n";
    await Bun.write(join(directory, dest), occupied);
    expect(git(directory, "merge", "-q", "--no-commit", "split").exitCode).toBe(1);
    if (staged) expect(git(directory, "add", "--", dest).exitCode).toBe(0);
    const guide = await readFile(join(directory, GUIDE), "utf8");
    const result = Bun.spawnSync(["bun", SCRIPT, "--root", directory, "--carry"]);
    expect(result.exitCode).toBe(1);
    expect(result.stderr.toString()).toContain(dest);
    expect(await readFile(join(directory, dest), "utf8")).toBe(occupied);
    expect(await readFile(join(directory, GUIDE), "utf8")).toBe(guide);
  },
  GIT_DEADLINE
);

test(
  "a branch that changed only text the split leaves merges the split with no carry",
  async () => {
    const directory = await branches((guide) =>
      guide.replace(
        "An issue pod that no role is using is released.",
        "An issue pod that no role is using is released, by rule."
      )
    );
    expect(git(directory, "merge", "-q", "split").exitCode).toBe(0);
    expect(git(directory, "diff", "--stat", "split", "--", "docs/kubernetes").stdout).toBe("");
    expect(await readFile(join(directory, GUIDE), "utf8")).toContain("released, by rule.");
  },
  GIT_DEADLINE
);

// A branch that merges main in one step, past main's own edits made before the split: the carry
// takes the base of its three-way merges from the commit git merges over, so main's edits are no
// edits the branch undid.
test(
  "a branch that merges main in one step keeps main's edits made before the split",
  async () => {
    const directory = await mkdtemp(join(tmpdir(), "kubernetes-guide-entries-one-step-"));
    scratchDirectories.push(directory);
    const commit = async (guide: string, message: string) => {
      await Bun.write(join(directory, GUIDE), guide);
      git(directory, "add", "-A");
      git(directory, "commit", "-q", "-m", message);
    };
    git(directory, "init", "-q", "-b", "before");
    await commit(OLD, "before");
    git(directory, "checkout", "-q", "-b", "main");
    const onMain = OLD.replace(
      "An issue pod that no role is using is released.",
      "An issue pod that no role is using is released once its idle period ends."
    ).replace("Re-pin the earlier image, then", "Re-pin the earlier release's image, then");
    await commit(onMain, "main");
    git(directory, "checkout", "-q", "-b", "split");
    Bun.spawnSync(["bun", SCRIPT, "--root", directory]);
    git(directory, "add", "-A");
    git(directory, "commit", "-q", "-m", "split");
    git(directory, "checkout", "-q", "-b", "pr", "before");
    await commit(
      OLD.replace("Run this, as [the e2e README]", "Run this first, as [the e2e README]").replace(
        "The `20261111225552` is",
        "20990101000005_fifth adds an index and touches none of the six.\nThe `20261111225552` is"
      ),
      "pr"
    );
    expect(git(directory, "merge", "-q", "split").exitCode).toBe(1);
    const carry = Bun.spawnSync(["bun", SCRIPT, "--root", directory, "--carry"]);
    expect(carry.stderr.toString()).toBe("");
    expect(carry.exitCode).toBe(0);
    const read = (path: string) => readFile(join(directory, path), "utf8");
    const guide = await read(GUIDE);
    expect(guide).toContain("released once its idle period ends.");
    expect(guide).not.toContain("<<<<<<<");
    expect(await read("docs/rollbacks/sections/rolling-back-idle-release.md")).toContain(
      "Re-pin the earlier release's image, then"
    );
    expect(
      await read("docs/rollbacks/sections/rolling-back-the-release-that-records-each-step.md")
    ).toContain("Run this first, as");
    expect(await read("docs/rollbacks/20990101000005_fifth.md")).toBe(
      "20990101000005_fifth adds an index and touches none of the six.\n"
    );
  },
  GIT_DEADLINE
);

/** A scratch repository at the branch `before`, holding the old guide, with helpers to commit a
 * guide, to split the tree as the command does, and to run the carry. */
async function scratchRepo(prefix: string) {
  const directory = await mkdtemp(join(tmpdir(), `kubernetes-guide-entries-${prefix}-`));
  scratchDirectories.push(directory);
  const commit = async (guide: string, message: string) => {
    await Bun.write(join(directory, GUIDE), guide);
    git(directory, "add", "-A");
    git(directory, "commit", "-q", "-m", message);
  };
  const split = (message: string) => {
    Bun.spawnSync(["bun", SCRIPT, "--root", directory]);
    git(directory, "add", "-A");
    git(directory, "commit", "-q", "-m", message);
  };
  const carry = () => {
    const run = Bun.spawnSync(["bun", SCRIPT, "--root", directory, "--carry"]);
    return { exitCode: run.exitCode, stderr: run.stderr.toString() };
  };
  const read = (path: string) => readFile(join(directory, path), "utf8");
  git(directory, "init", "-q", "-b", "before");
  await commit(OLD, "before");
  return { directory, commit, split, carry, read };
}

test(
  "the carry moves a ledger line into an existing canonical migration entry",
  async () => {
    const repo = await scratchRepo("mixed");
    git(repo.directory, "checkout", "-q", "-b", "split");
    repo.split("split");
    git(repo.directory, "checkout", "-q", "-b", "pr", "before");
    const migration = "20990101000007_seventh";
    const page = `docs/rollbacks/${migration}.md`;
    const entry = `${migration} adds a column.\n`;
    const ledger = `A rollback past the release with \`${migration}.up.sql\` runs its way back first.`;
    const order = "A rollback past this release follows the newer rollback procedures in order.";
    const procedure = "## Roll back this release\n\nStop the daemon first.\n";
    await Bun.write(join(repo.directory, page), `${entry}\n${procedure}`);
    await repo.commit(
      OLD.replace("The test runs no way back but the two blocks.\n", `$&${ledger}\n${order}\n`),
      "pr"
    );
    expect(
      git(repo.directory, "merge", "--no-commit", "--no-ff", "split").exitCode
    ).toBeLessThanOrEqual(1);
    const carried = repo.carry();
    expect(carried.exitCode, carried.stderr).toBe(0);
    expect(await repo.read(page)).toBe(`${entry}\n${ledger}\n\n${procedure}`);
    expect(await repo.read(GUIDE)).not.toContain(ledger);
    expect(await repo.read(GUIDE)).toContain(order);
  },
  GIT_DEADLINE
);

// A branch made before the split that adds a paragraph after a blank line at the end of a section
// the split moved: git merges the split with no conflict and commits, and the paragraph stays in the
// guide. The carry then runs at the merge commit, over its two parents and their merge base.
test(
  "the carry runs at a merge commit that did not stop, and moves what the merge left in the guide",
  async () => {
    const repo = await scratchRepo("committed");
    git(repo.directory, "checkout", "-q", "-b", "split");
    repo.split("split");
    git(repo.directory, "checkout", "-q", "-b", "pr", "before");
    await repo.commit(
      OLD.replace(
        "\n#### Rolling back the release that records each step",
        "\nA paragraph the branch adds.\n\n#### Rolling back the release that records each step"
      ),
      "pr"
    );
    expect(git(repo.directory, "merge", "-q", "--no-edit", "split").exitCode).toBe(0);
    expect(await repo.read(GUIDE)).toContain("A paragraph the branch adds.");
    const carry = repo.carry();
    expect(carry.stderr).toBe("");
    expect(carry.exitCode).toBe(0);
    const guide = await repo.read(GUIDE);
    expect(guide).not.toContain("A paragraph the branch adds.");
    expect([...splitGuide(guide).files.keys()]).toEqual([]);
    expect(await repo.read("docs/rollbacks/sections/rolling-back-idle-release.md")).toContain(
      "The next release's own steps are in [Rolling back the release that records each step](rolling-back-the-release-that-records-each-step.md#rolling-back-the-release-that-records-each-step).\n\nA paragraph the branch adds.\n"
    );
  },
  GIT_DEADLINE
);

/** A line of the list's form outside the list, in the paragraph of the list's identifier line, as
 * old guides held one; and the same words with their opening reworded. */
const STRAY = "20990101000009_ninth is named here in passing.";
const REWORDED = "In passing, 20990101000009_ninth is named here.";
const IDENTIFIER = "The `20261111225552` is the identifier of `20261111225552_phase_entry.up.sql`.";

/** A scratch repository whose branch `before` holds the old guide with STRAY after its identifier
 * line; whose branch `split` rewords STRAY, as an author of the split must, and then splits; and
 * whose branch `pr`, from `before`, edits a sentence of a moved section, so its merge of `split`
 * stops on the guide, and holds STRAY as `stray` gives it. */
async function strayRepo(prefix: string, stray: string) {
  const repo = await scratchRepo(prefix);
  const withStray = OLD.replace(IDENTIFIER, `${IDENTIFIER}\n${STRAY}`);
  await repo.commit(withStray, "a line of the list's form outside the list");
  git(repo.directory, "checkout", "-q", "-b", "split");
  await repo.commit(withStray.replace(STRAY, REWORDED), "reword");
  repo.split("split");
  git(repo.directory, "checkout", "-q", "-b", "pr", "before");
  await repo.commit(
    withStray
      .replace(STRAY, stray)
      .replace("Re-pin the earlier image", "Re-pin first the earlier image"),
    "pr"
  );
  expect(git(repo.directory, "merge", "-q", "split").exitCode).toBe(1);
  return repo;
}

// The merge base is a commit of main's the author cannot edit, so a line of either form outside the
// ledger and the list there is no refusal: it stays in that side's guide, and the merge goes on.
test(
  "the carry takes a line of the list's form outside the list on the merge base, which the author cannot edit",
  async () => {
    const repo = await strayRepo("stray-base", REWORDED);
    const carry = repo.carry();
    expect(carry.stderr).toBe("");
    expect(carry.exitCode).toBe(0);
    const guide = await repo.read(GUIDE);
    expect(guide).toContain(REWORDED);
    expect(guide).not.toContain(STRAY);
    expect(await repo.read("docs/rollbacks/sections/rolling-back-idle-release.md")).toContain(
      "Re-pin first the earlier image"
    );
  },
  GIT_DEADLINE
);

// The branch is the side the author edits, so there such a line is refused, naming it and the
// ways out, and nothing is written.
test(
  "the carry refuses a line of the list's form outside the list on the branch, naming it and the ways out",
  async () => {
    const repo = await strayRepo("stray-branch", STRAY);
    const before = await repo.read(GUIDE);
    const carry = repo.carry();
    expect(carry.exitCode).toBe(1);
    expect(carry.stderr).toContain(`HEAD: ${GUIDE}:`);
    expect(carry.stderr).toContain(STRAY);
    expect(carry.stderr).toContain("or, if it is not a ways-back line, reword its opening");
    expect(await repo.read(GUIDE)).toBe(before);
  },
  GIT_DEADLINE
);

// Main's side holds no such line once its layout check refuses one, but where it does, the merge
// leaves the line in the working tree, which the author edits: the carry writes the merge, names
// the line left in the guide, and exits 1.
test(
  "the carry names a line of the list's form that the merge leaves in the working tree, and exits 1",
  async () => {
    const repo = await scratchRepo("stray-tree");
    git(repo.directory, "checkout", "-q", "-b", "split");
    repo.split("split");
    await repo.commit(
      (await repo.read(GUIDE)).replace(IDENTIFIER, `${IDENTIFIER}\n${STRAY}`),
      "a line of the list's form outside the list, on main"
    );
    git(repo.directory, "checkout", "-q", "-b", "pr", "before");
    await repo.commit(
      OLD.replace("Re-pin the earlier image", "Re-pin first the earlier image"),
      "pr"
    );
    expect(git(repo.directory, "merge", "-q", "split").exitCode).toBe(1);
    const carry = repo.carry();
    expect(carry.exitCode).toBe(1);
    expect(carry.stderr).toContain(`${GUIDE}: the merge left`);
    expect(carry.stderr).toContain(STRAY);
    expect(await repo.read(GUIDE)).toContain(STRAY);
    expect(await repo.read("docs/rollbacks/sections/rolling-back-idle-release.md")).toContain(
      "Re-pin first the earlier image"
    );
  },
  GIT_DEADLINE
);

test(
  "the carry refuses a commit that is no merge where no merge is open",
  async () => {
    const repo = await scratchRepo("no-merge");
    const carry = repo.carry();
    expect(carry.exitCode).toBe(1);
    expect(carry.stderr).toContain("no merge is open and HEAD is no merge commit");
  },
  GIT_DEADLINE
);

test(
  "the carry refuses an octopus merge commit",
  async () => {
    const repo = await scratchRepo("octopus");
    for (const [branch, from, to] of [
      ["o1", "is released.", "is released, on o1."],
      ["o2", "Re-pin the earlier image", "Re-pin, on o2, the earlier image"],
    ] as const) {
      git(repo.directory, "checkout", "-q", "-b", branch, "before");
      await repo.commit(OLD.replace(from, to), branch);
    }
    git(repo.directory, "checkout", "-q", "before");
    // --no-ff, since the merge would otherwise fast-forward to o1 first and make two parents.
    expect(git(repo.directory, "merge", "-q", "--no-ff", "--no-edit", "o1", "o2").exitCode).toBe(0);
    expect(git(repo.directory, "rev-parse", "-q", "--verify", "HEAD^3").exitCode).toBe(0);
    const carry = repo.carry();
    expect(carry.exitCode).toBe(1);
    expect(carry.stderr).toContain("no merge commit of two parents");
  },
  GIT_DEADLINE
);

// A merge commit that holds edits of its own, an amended edit or conflicts resolved by hand, differs
// from git's own merge of its two parents; the carry merges those parents again, so it would drop
// those edits, and it refuses instead, naming each file and writing nothing.
test(
  "the carry refuses a merge commit that holds edits of its own, naming the file",
  async () => {
    const repo = await scratchRepo("own-edits");
    git(repo.directory, "checkout", "-q", "-b", "split");
    repo.split("split");
    git(repo.directory, "checkout", "-q", "-b", "pr", "before");
    await repo.commit(
      OLD.replace(
        "\n#### Rolling back the release that records each step",
        "\nA paragraph the branch adds.\n\n#### Rolling back the release that records each step"
      ),
      "pr"
    );
    expect(git(repo.directory, "merge", "-q", "--no-edit", "split").exitCode).toBe(0);
    const amended = (await repo.read(GUIDE)).replace("is released.", "is released, as amended.");
    await Bun.write(join(repo.directory, GUIDE), amended);
    git(repo.directory, "commit", "-q", "--amend", "--no-edit", "-a");
    const carry = repo.carry();
    expect(carry.exitCode).toBe(1);
    expect(carry.stderr).toContain("edits of its own");
    expect(carry.stderr).toContain(GUIDE);
    expect(await repo.read(GUIDE)).toBe(amended);
  },
  GIT_DEADLINE
);

// At a merge commit the side whose guide and file disagree is committed, so the carry would refuse
// again: its advice is to move the text in the working tree and commit.
test(
  "the carry's refusal of a clash at a merge commit says to move the text by hand and commit",
  async () => {
    const repo = await scratchRepo("clash-commit");
    repo.split("split");
    git(repo.directory, "checkout", "-q", "-b", "other");
    await repo.commit(
      (await repo.read(GUIDE)).replace("is released.", "is released, on other."),
      "other"
    );
    git(repo.directory, "checkout", "-q", "-b", "pr", "before");
    const split = await repo.read(GUIDE);
    const stub = split.slice(split.indexOf("#### Rolling back idle release"));
    await repo.commit(
      split.replace(
        stub.slice(0, stub.indexOf("\n\n#### ")),
        "#### Rolling back idle release\n\nOther text of the section."
      ),
      "pr"
    );
    expect(git(repo.directory, "merge", "-q", "--no-edit", "other").exitCode).toBe(0);
    const carry = repo.carry();
    expect(carry.exitCode).toBe(1);
    expect(carry.stderr).toContain(
      "HEAD^1's docs/kubernetes.md holds the text of docs/rollbacks/sections/rolling-back-idle-release.md"
    );
    expect(carry.stderr).toContain("in the working tree and commit, without running --carry again");
  },
  GIT_DEADLINE
);

test(
  "the carry refuses a merge with more than one merge base",
  async () => {
    const repo = await scratchRepo("criss-cross");
    git(repo.directory, "checkout", "-q", "-b", "a");
    await repo.commit(OLD.replace("is released.", "is released, on a."), "a1");
    const a1 = git(repo.directory, "rev-parse", "HEAD").stdout.trim();
    git(repo.directory, "checkout", "-q", "-b", "b", "before");
    await repo.commit(
      OLD.replace("Re-pin the earlier image", "Re-pin, on b, the earlier image"),
      "b1"
    );
    git(repo.directory, "merge", "-q", "--no-edit", a1);
    git(repo.directory, "checkout", "-q", "a");
    git(repo.directory, "merge", "-q", "--no-edit", "b~1");
    expect(git(repo.directory, "merge", "--no-commit", "--no-ff", "b").exitCode).toBe(0);
    const carry = repo.carry();
    expect(carry.exitCode).toBe(1);
    expect(carry.stderr).toContain("2 merge bases");
  },
  GIT_DEADLINE
);

// A side whose guide holds a moved section's text while that side's file of it holds other text
// would lose one text or the other, so the carry refuses it, naming the file.
test(
  "the carry refuses a side whose guide holds a section's text and whose file of it holds other text",
  async () => {
    const repo = await scratchRepo("clash");
    repo.split("split");
    git(repo.directory, "checkout", "-q", "-b", "other");
    await repo.commit(
      (await repo.read(GUIDE)).replace("is released.", "is released, on other."),
      "other"
    );
    git(repo.directory, "checkout", "-q", "-b", "pr", "before");
    const split = await repo.read(GUIDE);
    const stub = split.slice(split.indexOf("#### Rolling back idle release"));
    await repo.commit(
      split.replace(
        stub.slice(0, stub.indexOf("\n\n#### ")),
        "#### Rolling back idle release\n\nOther text of the section."
      ),
      "pr"
    );
    expect(git(repo.directory, "merge", "--no-commit", "--no-ff", "other").exitCode).toBe(0);
    const carry = repo.carry();
    expect(carry.exitCode).toBe(1);
    expect(carry.stderr).toContain(
      "HEAD's docs/kubernetes.md holds the text of docs/rollbacks/sections/rolling-back-idle-release.md"
    );
  },
  GIT_DEADLINE
);

test(
  "the carry leaves a conflict where both sides changed one line of a moved section, and exits 1",
  async () => {
    const repo = await scratchRepo("conflict");
    git(repo.directory, "checkout", "-q", "-b", "split");
    repo.split("split");
    const page = "docs/rollbacks/sections/rolling-back-idle-release.md";
    await Bun.write(
      join(repo.directory, page),
      (await repo.read(page)).replace(
        "Re-pin the earlier image",
        "Re-pin, on main, the earlier image"
      )
    );
    git(repo.directory, "commit", "-q", "-am", "main");
    git(repo.directory, "checkout", "-q", "-b", "pr", "before");
    await repo.commit(
      OLD.replace("Re-pin the earlier image", "Re-pin, on the branch, the earlier image"),
      "pr"
    );
    expect(git(repo.directory, "merge", "-q", "split").exitCode).toBe(1);
    const carry = repo.carry();
    expect(carry.exitCode).toBe(1);
    expect(carry.stderr).toContain(`${page}: a conflict is left in it`);
    const text = await repo.read(page);
    expect(text).toContain("<<<<<<< HEAD");
    expect(text).toContain("Re-pin, on main, the earlier image");
    expect(text).toContain("Re-pin, on the branch, the earlier image");
    const stages = git(repo.directory, "ls-files", "-u", "--", page).stdout;
    expect(stages).toMatch(/\s1\t/);
    expect(stages).toMatch(/\s2\t/);
    expect(stages).toMatch(/\s3\t/);
    expect(git(repo.directory, "add", "--", GUIDE).exitCode).toBe(0);
    const commit = git(repo.directory, "commit", "-q", "--no-edit");
    expect(commit.stderr).toContain("unmerged files");
  },
  GIT_DEADLINE
);

// A branch that removed a section the split moved removes its file, which git's own merge leaves
// in the tree as the split's new file.
test(
  "a branch that removed a moved section removes its file over the split",
  async () => {
    const repo = await scratchRepo("removed");
    git(repo.directory, "checkout", "-q", "-b", "split");
    repo.split("split");
    git(repo.directory, "checkout", "-q", "-b", "pr", "before");
    const section = OLD.slice(OLD.indexOf("#### Rolling back idle release"));
    await repo.commit(OLD.replace(section.slice(0, section.indexOf("#### ", 5)), ""), "pr");
    expect(git(repo.directory, "merge", "-q", "split").exitCode).toBe(1);
    const page = "docs/rollbacks/sections/rolling-back-idle-release.md";
    expect(await Bun.file(join(repo.directory, page)).exists()).toBe(true);
    const carry = repo.carry();
    expect(carry.stderr).toBe("");
    expect(carry.exitCode).toBe(0);
    expect(await Bun.file(join(repo.directory, page)).exists()).toBe(false);
    expect(await repo.read(GUIDE)).not.toContain("#### Rolling back idle release");
  },
  GIT_DEADLINE
);

test("the canonical layout keeps unowned sections separate and puts migration entries in rollback files", () => {
  const layout = splitGuide(OLD, STUBS);
  expect(layout.files.get("docs/rollbacks/sections/rolling-back-idle-release.md")).toBe(
    "# Rolling back idle release\n\n" +
      "Re-pin the earlier image, then see [Idle release](../../kubernetes.md#idle-release).\n" +
      "The next release's own steps are in [Rolling back the release that records each step](rolling-back-the-release-that-records-each-step.md#rolling-back-the-release-that-records-each-step).\n"
  );
  expect(layout.files.get("docs/rollbacks/20990101000001_first.md")).toBe(
    "20990101000001_first adds a column and touches none of the six, so the block holds over it.\n\n" +
      "`20990101000001_first.up.sql`, of #5278's release, carries no way back.\n"
  );
  expect([...layout.files.keys()]).not.toContain(
    "docs/kubernetes/rollback/rolling-back-idle-release.md"
  );
  expect([...layout.files.keys()]).not.toContain(
    "docs/kubernetes/migrations/20990101000001_first.md"
  );
  expect(layout.guide).toContain(
    "This section is a file of its own: [`docs/rollbacks/sections/rolling-back-idle-release.md`](rollbacks/sections/rolling-back-idle-release.md#rolling-back-idle-release)."
  );
});

test(
  "a carry moves edits in temporary split files without changing canonical files",
  async () => {
    const directory = await mkdtemp(join(tmpdir(), "kubernetes-guide-entries-old-split-"));
    scratchDirectories.push(directory);
    git(directory, "init", "-q", "-b", "before");
    await Bun.write(join(directory, GUIDE), OLD);
    git(directory, "add", "-A");
    git(directory, "commit", "-q", "-m", "before");

    git(directory, "checkout", "-q", "-b", "canonical");
    expect(Bun.spawnSync(["bun", SCRIPT, "--root", directory]).exitCode).toBe(0);
    const untouchedPath = "docs/rollbacks/20990101000002_second.md";
    const untouched = await readFile(join(directory, untouchedPath), "utf8");
    git(directory, "add", "-A");
    git(directory, "commit", "-q", "-m", "canonical");

    git(directory, "checkout", "-q", "-b", "legacy", "before");
    expect(Bun.spawnSync(["bun", SCRIPT, "--root", directory]).exitCode).toBe(0);
    const section = "rolling-back-idle-release";
    const canonicalSection = `docs/rollbacks/sections/${section}.md`;
    const legacySection = `docs/kubernetes/rollback/${section}.md`;
    const canonicalMigration = "docs/rollbacks/20990101000001_first.md";
    const legacyMigration = "docs/kubernetes/migrations/20990101000001_first.md";
    const guide = await readFile(join(directory, GUIDE), "utf8");
    await Bun.write(
      join(directory, GUIDE),
      guide.replace(
        `This section is a file of its own: [\`${canonicalSection}\`](rollbacks/sections/${section}.md#${section}).`,
        `This section is a file of its own: [\`${legacySection}\`](kubernetes/rollback/${section}.md).`
      )
    );
    await Bun.write(
      join(directory, legacySection),
      `${await readFile(join(directory, canonicalSection), "utf8")}A branch edit of the old split section.\n`
    );
    await rm(join(directory, canonicalSection));
    await Bun.write(
      join(directory, legacyMigration),
      `${await readFile(join(directory, canonicalMigration), "utf8")}A branch edit of the old split entry.\n`
    );
    await rm(join(directory, canonicalMigration));
    git(directory, "add", "-A");
    git(directory, "commit", "-q", "-m", "legacy");

    expect(git(directory, "merge", "-q", "--no-commit", "canonical").exitCode).toBe(1);
    const carried = Bun.spawnSync(["bun", SCRIPT, "--root", directory, "--carry"]);
    expect(carried.stderr.toString()).toBe("");
    expect(carried.exitCode).toBe(0);
    expect(await Bun.file(join(directory, legacySection)).exists()).toBe(false);
    expect(await Bun.file(join(directory, legacyMigration)).exists()).toBe(false);
    expect(await readFile(join(directory, canonicalSection), "utf8")).toContain(
      "A branch edit of the old split section."
    );
    expect(await readFile(join(directory, canonicalMigration), "utf8")).toContain(
      "A branch edit of the old split entry."
    );
    expect(await readFile(join(directory, untouchedPath), "utf8")).toBe(untouched);
    expect(
      git(directory, "add", "-A", "--", GUIDE, "docs/rollbacks", "docs/kubernetes").exitCode
    ).toBe(0);
    expect(git(directory, "commit", "-q", "--no-edit").exitCode).toBe(0);
    expect(
      git(directory, "ls-tree", "-r", "--name-only", "HEAD", "--", "docs/kubernetes").stdout
    ).toBe("");
  },
  GIT_DEADLINE
);

test("the shipped mapping puts each ambiguous procedure with its release's first migration", async () => {
  const root = resolve(import.meta.dir, "..");
  for (const [heading, migration] of [
    [
      "Rolling back the release whose controller acts on agents and whose daemon tells a held role of a merge hold",
      "20261115060739_claim_suspended_by_controller",
    ],
    [
      "Rolling back the release that records each step",
      "20261117000528_outbox_kinds_with_the_step_record",
    ],
    ["Rolling back the release whose owner's plan picks the steps", "20261117034837_issue_plans"],
    [
      "Rolling back the release that holds a parent's start while a child of it is open",
      "20261114064234_design_gate_basis",
    ],
    ["Rolling back idle release", "20261120210000_issue_release_committed"],
    ["Rolling back the project pause", "20261115194357_project_pause"],
    [
      "Rolling back the release that keeps no saved workspace",
      "20261123050533_idle_release_keeps_no_workspace",
    ],
    [
      "Rolling back the release that closes an issue when its checks pass",
      "20261201223437_done_by_checks",
    ],
    [
      "Rolling back the release that adds the request kind, the merge read kind and the never-merged column",
      "20261201223438_merged_new_work",
    ],
  ] as const) {
    const page = await readFile(join(root, "docs/rollbacks", `${migration}.md`), "utf8");
    expect(page).toStartWith(migration);
    expect(page).toContain(`# ${heading}\n`);
  }
});

test("the shipped procedure retains its SQL block byte for byte", async () => {
  const page = await readFile(
    join(
      import.meta.dir,
      "..",
      "docs/rollbacks/20261117000528_outbox_kinds_with_the_step_record.md"
    ),
    "utf8"
  );
  expect(page).toContain(
    "```sql\n" +
      "insert into step_starts_rollback (issue, tree, witness, taken_at)\n" +
      "select key, tree, step_run_witness(key, tree), now() from issues\n" +
      "where key in (select issue from step_starts)\n" +
      "on conflict (issue) do nothing;\n" +
      "delete from schema_version where version = 20261117064152;\n" +
      "```\n"
  );
});
