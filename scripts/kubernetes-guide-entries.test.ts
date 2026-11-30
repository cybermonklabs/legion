// The split's own cases, each on a guide written here, in the test job's step "Test the Kubernetes
// guide's split". That the shipped guide is split is a check of its layout, which
// scripts/semantic-line-breaks.guides.test.ts makes beside the rest of the guides' layout.
import { afterEach, expect, test } from "bun:test";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { GUIDE, type Layout, STUBBED, splitGuide } from "./kubernetes-guide-entries.ts";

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
  const file = "docs/kubernetes/rollback/rolling-back-the-release-that-records-each-step.md";
  expect(layout.files.get(file)).toBe(`# Rolling back the release that records each step

Run this, as [the e2e README](../../../scripts/e2e/README.md) says:

\`\`\`sql
-- [not a link](#idle-release)
delete from outbox where kind = 'step_record';
\`\`\`
`);
  expect(layout.guide).toContain(
    "#### Rolling back the release that records each step\n\n" +
      "This section is a file of its own: [`docs/kubernetes/rollback/rolling-back-the-release-that-records-each-step.md`](kubernetes/rollback/rolling-back-the-release-that-records-each-step.md).\n\n" +
      "### Pinning a release"
  );
  expect(layout.guide).not.toContain("delete from outbox");
});

test("a link to a moved section names its file, and a link out of a moved file names the guide", () => {
  const layout = splitGuide(OLD, STUBS);
  expect(
    layout.files.get("docs/kubernetes/rollback/rolling-back-idle-release.md")
  ).toBe(`# Rolling back idle release

Re-pin the earlier image, then see [Idle release](../../kubernetes.md#idle-release).
The next release's own steps are in [Rolling back the release that records each step](rolling-back-the-release-that-records-each-step.md).
`);
  expect(layout.files.get("docs/kubernetes/migrations/20990101000002_second.md")).toContain(
    "[its section](../rollback/rolling-back-the-release-that-records-each-step.md)."
  );
});

test("a section the split keeps no heading for leaves nothing of itself in the guide", () => {
  const layout = splitGuide(OLD, new Set(["Rolling back idle release"]));
  expect(
    layout.files.has("docs/kubernetes/rollback/rolling-back-the-release-that-records-each-step.md")
  ).toBe(true);
  expect(layout.guide).not.toContain("Rolling back the release that records each step\n");
  expect(layout.guide).toContain("#### Rolling back idle release\n");
});

test("each entry of the migration list, and each later way back, moves to its migration's file", () => {
  const layout = splitGuide(OLD, STUBS);
  expect(layout.files.get("docs/kubernetes/migrations/20990101000001_first.md")).toBe(
    "20990101000001_first adds a column and touches none of the six, so the block holds over it.\n\n" +
      "`20990101000001_first.up.sql`, of #5278's release, carries no way back.\n"
  );
  expect(layout.files.get("docs/kubernetes/migrations/20990101000002_second.md")).toBe(
    "20990101000002_second adds a table and touches none of the six.\n" +
      "So the block holds over it, and a rollback past it takes the steps of [its section](../rollback/rolling-back-the-release-that-records-each-step.md).\n\n" +
      "A rollback of a store that #4903's release migrated runs the way back in the header of `20990101000002_second.up.sql` first.\n"
  );
  expect(layout.guide).not.toMatch(/^2099/m);
  expect(layout.guide).not.toContain("The migrations recorded above this one are these.");
  expect(layout.guide).toContain(
    "The test runs no way back but the two blocks.\n" +
      "A later release whose rollback runs a way back before the two blocks says so in its migration's file in [`docs/kubernetes/migrations/`](kubernetes/migrations/).\n\n"
  );
  expect(layout.guide).toContain(
    "The migrations recorded above this one each have a file of their own in [`docs/kubernetes/migrations/`](kubernetes/migrations/), named for the migration, which says what it adds or changes and what this block does to it.\n" +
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
  "the command refuses to overwrite a page that holds other text, and writes nothing",
  async () => {
    const directory = await mkdtemp(join(tmpdir(), "kubernetes-guide-entries-refuse-"));
    scratchDirectories.push(directory);
    await Bun.write(join(directory, GUIDE), OLD);
    Bun.spawnSync(["bun", SCRIPT, "--root", directory]);
    // A page edited after the split, and a guide that holds the old sections again, as one does where
    // a merge of main kept this branch's old guide.
    const page = "docs/kubernetes/rollback/rolling-back-idle-release.md";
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
  const first = join(directory, "docs/kubernetes/migrations/20990101000001_first.md");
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
    expect(await read("docs/kubernetes/rollback/rolling-back-idle-release.md")).toContain(
      "Re-pin the earlier image first, then"
    );
    expect(await read("docs/kubernetes/migrations/20990101000001_first.md")).toContain(
      "An edit of the split's own."
    );
    expect(await read("docs/kubernetes/migrations/20990101000005_fifth.md")).toBe(
      "20990101000005_fifth adds an index and touches none of the six.\n"
    );
    const guide = await read(GUIDE);
    expect(guide).toContain("An issue pod that no role is using is released, by rule.");
    expect(guide).not.toContain("<<<<<<<");
    expect(guide).not.toContain("20990101000005_fifth");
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
    expect(await read("docs/kubernetes/rollback/rolling-back-idle-release.md")).toContain(
      "Re-pin the earlier release's image, then"
    );
    expect(
      await read("docs/kubernetes/rollback/rolling-back-the-release-that-records-each-step.md")
    ).toContain("Run this first, as");
    expect(await read("docs/kubernetes/migrations/20990101000005_fifth.md")).toBe(
      "20990101000005_fifth adds an index and touches none of the six.\n"
    );
  },
  GIT_DEADLINE
);
