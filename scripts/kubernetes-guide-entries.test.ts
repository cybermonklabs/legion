// Exercises the Kubernetes guide command's split and carry behavior in the tooling-checks job.
import { afterEach, expect, test } from "bun:test";
import { mkdir, mkdtemp, readdir, readFile, rm, stat, symlink } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { GIT_DEADLINE, git, OLD } from "./kubernetes-guide-test-fixtures.ts";
import { GUIDE, STUBBED, splitGuide } from "./kubernetes-rollback-layout.ts";

const SCRIPT = resolve(import.meta.dir, "kubernetes-guide-entries.ts");

const scratchDirectories: string[] = [];

afterEach(async () => {
  await Promise.all(
    scratchDirectories.splice(0).map((directory) => rm(directory, { recursive: true, force: true }))
  );
});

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
  "the command accepts a link to the selected checkout root",
  async () => {
    const directory = await mkdtemp(join(tmpdir(), "kubernetes-guide-entries-root-"));
    scratchDirectories.push(directory);
    const checkout = join(directory, "checkout");
    const alias = join(directory, "selected");
    await Bun.write(join(checkout, GUIDE), OLD);
    await symlink(checkout, alias, "dir");

    const run = Bun.spawnSync(["bun", SCRIPT, "--root", alias]);

    expect(run.stderr.toString()).toBe("");
    expect(run.exitCode).toBe(0);
    const path = "docs/rollbacks/sections/rolling-back-idle-release.md";
    expect(await readFile(join(checkout, path), "utf8")).toContain("# Rolling back idle release");
  },
  GIT_DEADLINE
);

test(
  "the command reuses a canonical page whose heading matches restored inline content",
  async () => {
    const directory = await mkdtemp(join(tmpdir(), "kubernetes-guide-entries-existing-page-"));
    scratchDirectories.push(directory);
    const title = "Rolling back idle release";
    const anchor = "rolling-back-idle-release";
    const destination = "docs/rollbacks/sections/existing-idle-release.md";
    const page = `# ${title}\n\nStop the daemon.\n`;
    await Bun.write(
      join(directory, GUIDE),
      `# Legion on Kubernetes\n\n#### ${title}\n\nStop the daemon.\n`
    );
    await Bun.write(join(directory, destination), page);

    const run = Bun.spawnSync(["bun", SCRIPT, "--root", directory]);

    expect(run.stderr.toString()).toBe("");
    expect(run.exitCode).toBe(0);
    expect(await readFile(join(directory, destination), "utf8")).toBe(page);
    expect(await readFile(join(directory, GUIDE), "utf8")).toContain(
      `#### ${title}\n\nThis section is a file of its own: [\`${destination}\`](rollbacks/sections/existing-idle-release.md#${anchor}).`
    );
    expect(await Bun.file(join(directory, `docs/rollbacks/sections/${anchor}.md`)).exists()).toBe(
      false
    );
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

test(
  "the command leaves a directory at a rollback page path untouched",
  async () => {
    const directory = await mkdtemp(join(tmpdir(), "kubernetes-guide-entries-page-type-"));
    scratchDirectories.push(directory);
    const page = "docs/rollbacks/sections/rolling-back-idle-release.md";
    await Bun.write(join(directory, GUIDE), OLD);
    await mkdir(join(directory, page), { recursive: true });

    const run = Bun.spawnSync(["bun", SCRIPT, "--root", directory]);

    expect(run.exitCode).toBe(1);
    expect(run.stderr.toString()).toMatch(/rolling-back-idle-release\.md.*not a regular file/);
    expect(await readFile(join(directory, GUIDE), "utf8")).toBe(OLD);
    expect((await stat(join(directory, page))).isDirectory()).toBe(true);
  },
  GIT_DEADLINE
);

test(
  "the command writes nothing through a linked rollback directory",
  async () => {
    const directory = await mkdtemp(join(tmpdir(), "kubernetes-guide-entries-linked-dir-"));
    const outside = await mkdtemp(join(tmpdir(), "kubernetes-guide-entries-outside-"));
    scratchDirectories.push(directory, outside);
    await Bun.write(join(directory, GUIDE), OLD);
    await mkdir(join(directory, "docs/rollbacks"), { recursive: true });
    await symlink(outside, join(directory, "docs/rollbacks/sections"), "dir");

    const run = Bun.spawnSync(["bun", SCRIPT, "--root", directory]);

    expect(run.exitCode).toBe(1);
    expect(run.stderr.toString()).toContain("is not a directory");
    expect(await readdir(outside)).toEqual([]);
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
  "a carry refuses a local destination before writing or changing the index (staged: %s)",
  async (staged) => {
    const directory = await branches((guide) =>
      guide.replace(
        "The `20261111225552` is",
        "20990101000005_fifth adds an index.\nThe `20261111225552` is"
      )
    );
    const dest = "docs/rollbacks/20990101000005_fifth.md";
    const occupied = "Unrelated local notes.\n";
    const unrelated = "keep-staged.md";
    await Bun.write(join(directory, dest), occupied);
    expect(git(directory, "merge", "-q", "--no-commit", "split").exitCode).toBe(1);
    await Bun.write(join(directory, unrelated), "Leave this staged.\n");
    expect(git(directory, "add", "--", unrelated).exitCode).toBe(0);
    if (staged) expect(git(directory, "add", "--", dest).exitCode).toBe(0);
    const guide = await readFile(join(directory, GUIDE), "utf8");
    const indexBefore = git(directory, "diff", "--cached", "--name-only", "-z").stdout;
    const result = Bun.spawnSync(["bun", SCRIPT, "--root", directory, "--carry"]);
    expect(result.exitCode).toBe(1);
    expect(result.stderr.toString()).toContain(dest);
    expect(await readFile(join(directory, dest), "utf8")).toBe(occupied);
    expect(await readFile(join(directory, GUIDE), "utf8")).toBe(guide);
    expect(git(directory, "diff", "--cached", "--name-only", "-z").stdout).toBe(indexBefore);
    expect(indexBefore).toContain(`${unrelated}\0`);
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
    expect(
      git(directory, "diff", "--name-only", "-z", "split", "--", GUIDE, "docs/rollbacks/").stdout
    ).toBe(`${GUIDE}\0`);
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
  "carry stages a page whose name holds a glob character and nothing it matches",
  async () => {
    const repo = await scratchRepo("literal-pathspec");
    git(repo.directory, "checkout", "-q", "-b", "target");
    repo.split("split");
    const page = "docs/rollbacks/*.md";
    await Bun.write(join(repo.directory, page), "# A page\n\nSome text.\n");
    git(repo.directory, "add", "--", `:(literal)${page}`);
    git(repo.directory, "commit", "-q", "-m", "a page");
    git(repo.directory, "checkout", "-q", "-b", "pr", "before");
    git(repo.directory, "merge", "-q", "--no-ff", "--no-commit", "target");
    const notes = "docs/rollbacks/zz-notes.md";
    await Bun.write(join(repo.directory, notes), "drafts\n");

    const carried = repo.carry();

    expect(carried.stderr).toBe("");
    expect(carried.exitCode).toBe(0);
    expect(git(repo.directory, "status", "--porcelain", "--", notes).stdout).toBe(`?? ${notes}\n`);
  },
  GIT_DEADLINE
);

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

// A line that the merged guide would refuse is a validation refusal, not a merge conflict: it
// leaves both the guide and carried pages as Git had them.
test(
  "the carry refuses merged stray content before writing a carried page",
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
    const page = "docs/rollbacks/sections/rolling-back-idle-release.md";
    const beforeGuide = await repo.read(GUIDE);
    const beforePage = await repo.read(page);
    const carry = repo.carry();
    expect(carry.exitCode).toBe(1);
    expect(carry.stderr).toContain(`${GUIDE}: the merge would leave lines that it refuses`);
    expect(carry.stderr).toContain(STRAY);
    expect(carry.stderr).toContain("Nothing was written");
    expect(await repo.read(GUIDE)).toBe(beforeGuide);
    expect(await repo.read(page)).toBe(beforePage);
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
  "the carry refuses a normal three-parent merge commit",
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

test(
  "the carry refuses an open multi-head merge",
  async () => {
    const repo = await scratchRepo("open-octopus");
    for (const [branch, from, to] of [
      ["o1", "is released.", "is released, on o1."],
      ["o2", "Re-pin the earlier image", "Re-pin, on o2, the earlier image"],
    ] as const) {
      git(repo.directory, "checkout", "-q", "-b", branch, "before");
      await repo.commit(OLD.replace(from, to), branch);
    }
    git(repo.directory, "checkout", "-q", "before");
    expect(git(repo.directory, "merge", "-q", "--no-commit", "--no-ff", "o1", "o2").exitCode).toBe(
      0
    );
    const mergeHead = git(repo.directory, "rev-parse", "--git-path", "MERGE_HEAD").stdout.trim();
    const heads = (await readFile(join(repo.directory, mergeHead), "utf8"))
      .split("\n")
      .filter(Boolean);
    expect(heads).toHaveLength(2);
    const carry = repo.carry();
    expect(carry.exitCode).toBe(1);
    expect(carry.stderr).toContain("open merge has 2 heads in MERGE_HEAD");
  },
  GIT_DEADLINE
);

test(
  "the carry preserves a Unicode rollback page through NUL-delimited Git reads",
  async () => {
    const title = "Rolling back Café";
    const page = "docs/rollbacks/sections/rolling-back-café.md";
    const base = OLD.replace(
      "### Pinning a release",
      `#### ${title}\n\nBase procedure.\n\n### Pinning a release`
    );
    const repo = await scratchRepo("unicode");
    await repo.commit(base, "base adds Café");
    git(repo.directory, "checkout", "-q", "-b", "split");
    repo.split("split");
    await Bun.write(join(repo.directory, page), `# ${title}\n\nMain procedure.\n`);
    expect(git(repo.directory, "commit", "-q", "-am", "main edits Café").exitCode).toBe(0);
    git(repo.directory, "checkout", "-q", "-b", "pr", "before");
    await repo.commit(base.replace("Base procedure.", "Branch procedure."), "branch edits Café");
    expect(git(repo.directory, "merge", "-q", "split").exitCode).toBe(1);
    const carry = repo.carry();
    expect(carry.exitCode).toBe(1);
    expect(carry.stderr).toContain(`${page}: a conflict is left in it`);
    const text = await repo.read(page);
    expect(text).toContain("Main procedure.");
    expect(text).toContain("Branch procedure.");
    expect(git(repo.directory, "ls-files", "-u", "-z", "--", page).stdout).toContain(`${page}\0`);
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
  "the carry stages clean output beside an unmerged procedure conflict",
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
    const cleanPage = "docs/rollbacks/20990101000005_fifth.md";
    await repo.commit(
      OLD.replace("Re-pin the earlier image", "Re-pin, on the branch, the earlier image").replace(
        "The `20261111225552` is",
        "20990101000005_fifth adds an index and touches none of the six.\nThe `20261111225552` is"
      ),
      "pr"
    );
    expect(git(repo.directory, "merge", "-q", "split").exitCode).toBe(1);
    const unrelated = "keep-staged.md";
    await Bun.write(join(repo.directory, unrelated), "Leave this staged.\n");
    expect(git(repo.directory, "add", "--", unrelated).exitCode).toBe(0);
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
    const staged = git(repo.directory, "diff", "--cached", "--name-only", "-z").stdout;
    expect(staged).toContain(`${cleanPage}\0`);
    expect(staged).toContain(`${unrelated}\0`);
    await Bun.write(
      join(repo.directory, page),
      (await repo.read(page)).replace(
        /<<<<<<<[\s\S]*?>>>>>>> [^\n]+\n/,
        "Re-pin, on main, the earlier image\n"
      )
    );
    expect(git(repo.directory, "add", "--", page).exitCode).toBe(0);
    expect(git(repo.directory, "commit", "-q", "--no-edit").exitCode).toBe(0);
    expect(await repo.read(cleanPage)).toBe(
      "20990101000005_fifth adds an index and touches none of the six.\n"
    );
  },
  GIT_DEADLINE
);

// git merge-file takes a side that holds a NUL byte for a binary file and exits 255, an error, where
// its status otherwise counts the conflicts it left: the carry stops there, before it writes, rather
// than writing git's empty output over the page as a conflict.
test(
  "the carry refuses a page git merge-file cannot merge, before writing anything",
  async () => {
    const repo = await scratchRepo("merge-file-error");
    git(repo.directory, "checkout", "-q", "-b", "split");
    repo.split("split");
    const page = "docs/rollbacks/sections/rolling-back-idle-release.md";
    await Bun.write(
      join(repo.directory, page),
      (await repo.read(page)).replace(
        "Re-pin the earlier image",
        "Re-pin, on main,\0 the earlier image"
      )
    );
    git(repo.directory, "commit", "-q", "-am", "main");
    git(repo.directory, "checkout", "-q", "-b", "pr", "before");
    await repo.commit(
      OLD.replace("Re-pin the earlier image", "Re-pin, on the branch, the earlier image"),
      "pr"
    );
    expect(git(repo.directory, "merge", "-q", "split").exitCode).toBe(1);
    const guideBefore = await repo.read(GUIDE);
    const pageBefore = await repo.read(page);
    expect(pageBefore).toContain("Re-pin, on main,\0 the earlier image");
    const indexBefore = git(repo.directory, "ls-files", "--stage").stdout;

    const carried = repo.carry();

    expect(carried.exitCode).toBe(1);
    expect(carried.stderr).toContain("git merge-file exited 255: error: Cannot merge binary files");
    expect(carried.stderr).not.toContain("a conflict is left in it");
    expect(await repo.read(GUIDE)).toBe(guideBefore);
    expect(await repo.read(page)).toBe(pageBefore);
    expect(git(repo.directory, "ls-files", "--stage").stdout).toBe(indexBefore);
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

test(
  "a carry moves an edited old split that omitted a historical stub",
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
    const canonicalPointer =
      `This section is a file of its own: [\`${canonicalSection}\`]` +
      `(rollbacks/sections/${section}.md#${section}).`;
    const legacyPointer =
      `This section is a file of its own: [\`${legacySection}\`]` +
      `(kubernetes/rollback/${section}.md).`;
    const legacyGuide = guide.replace(canonicalPointer, legacyPointer);
    const missingStub = `#### Rolling back idle release\n\n${legacyPointer}\n\n`;
    expect(legacyGuide).toContain(missingStub);
    await Bun.write(join(directory, GUIDE), legacyGuide.replace(missingStub, ""));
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
    expect(await readFile(join(directory, GUIDE), "utf8")).toContain(
      `#### Rolling back idle release\n\n${canonicalPointer}`
    );
    const staged = git(directory, "diff", "--cached", "--no-renames", "--name-status", "-z").stdout;
    expect(staged).toContain(`A\0${canonicalSection}\0`);
    expect(staged).toContain(`A\0${canonicalMigration}\0`);
    expect(staged).toContain(`D\0${legacySection}\0`);
    expect(staged).toContain(`D\0${legacyMigration}\0`);
    expect(git(directory, "commit", "-q", "--no-edit").exitCode).toBe(0);
    const tree = git(directory, "ls-tree", "-r", "-z", "--name-only", "HEAD", "--").stdout;
    expect(tree).not.toContain(`${legacySection}\0`);
    expect(tree).not.toContain(`${legacyMigration}\0`);
  },
  GIT_DEADLINE
);

test(
  "the carry skips an obsolete legacy deletion that is already absent from the index",
  async () => {
    const directory = await mkdtemp(join(tmpdir(), "kubernetes-guide-entries-stale-delete-"));
    scratchDirectories.push(directory);
    git(directory, "init", "-q", "-b", "before");
    await Bun.write(join(directory, GUIDE), OLD);
    git(directory, "add", "-A");
    git(directory, "commit", "-q", "-m", "before");

    expect(Bun.spawnSync(["bun", SCRIPT, "--root", directory]).exitCode).toBe(0);
    const section = "rolling-back-idle-release";
    const canonicalSection = `docs/rollbacks/sections/${section}.md`;
    const canonicalMigration = "docs/rollbacks/20990101000001_first.md";
    const canonicalGuide = await readFile(join(directory, GUIDE), "utf8");
    const sectionText = await readFile(join(directory, canonicalSection), "utf8");
    const migrationText = await readFile(join(directory, canonicalMigration), "utf8");
    expect(git(directory, "reset", "--hard", "-q", "before").exitCode).toBe(0);
    await rm(join(directory, "docs/rollbacks"), { recursive: true, force: true });

    const legacySection = `docs/kubernetes/rollback/${section}.md`;
    const legacyMigration = "docs/kubernetes/migrations/20990101000001_first.md";
    const canonicalPointer =
      `This section is a file of its own: [\`${canonicalSection}\`]` +
      `(rollbacks/sections/${section}.md#${section}).`;
    const legacyPointer =
      `This section is a file of its own: [\`${legacySection}\`]` +
      `(kubernetes/rollback/${section}.md).`;
    git(directory, "checkout", "-q", "-b", "legacy-base", "before");
    await Bun.write(
      join(directory, GUIDE),
      canonicalGuide.replace(canonicalPointer, legacyPointer)
    );
    await Bun.write(join(directory, legacySection), sectionText);
    await Bun.write(join(directory, legacyMigration), migrationText);
    git(directory, "add", "-A");
    git(directory, "commit", "-q", "-m", "legacy base");

    const endGuide = "# Legion on Kubernetes\n\nThe old procedure was removed.\n";
    git(directory, "checkout", "-q", "-b", "canonical");
    await Bun.write(join(directory, GUIDE), endGuide);
    await Bun.write(join(directory, "target.txt"), "Target change.\n");
    await rm(join(directory, legacySection));
    await rm(join(directory, legacyMigration));
    git(directory, "add", "-A");
    git(directory, "commit", "-q", "-m", "canonical");

    git(directory, "checkout", "-q", "-b", "pr", "legacy-base");
    await Bun.write(join(directory, GUIDE), endGuide);
    await Bun.write(join(directory, "branch.txt"), "Branch change.\n");
    await rm(join(directory, legacySection));
    await rm(join(directory, legacyMigration));
    git(directory, "add", "-A");
    git(directory, "commit", "-q", "-m", "remove legacy files");
    expect(git(directory, "merge", "-q", "--no-commit", "canonical").exitCode).toBe(0);
    const indexed = git(
      directory,
      "ls-files",
      "--cached",
      "-z",
      "--",
      legacySection,
      legacyMigration
    ).stdout;
    expect(indexed).not.toContain(`${legacySection}\0`);
    expect(indexed).not.toContain(`${legacyMigration}\0`);

    const carried = Bun.spawnSync(["bun", SCRIPT, "--root", directory, "--carry"]);
    expect(carried.stderr.toString()).toBe("");
    expect(carried.exitCode).toBe(0);
    expect(await readFile(join(directory, GUIDE), "utf8")).toBe(endGuide);
    expect(await readFile(join(directory, "target.txt"), "utf8")).toBe("Target change.\n");
    expect(await readFile(join(directory, "branch.txt"), "utf8")).toBe("Branch change.\n");
    const staged = git(directory, "diff", "--cached", "--no-renames", "--name-status", "-z").stdout;
    expect(staged).not.toContain(`D\0${legacySection}\0`);
    expect(staged).not.toContain(`D\0${legacyMigration}\0`);
  },
  GIT_DEADLINE
);

test.each(["separate", "shared", "later migration"])(
  "the carry restores an inline edit and its link with %s canonical procedure pages",
  async (layout) => {
    const firstMigration = "20990101000003_third";
    const secondMigration = "20990101000004_fourth";
    const firstTitle = "Rolling back a carried release";
    const secondTitle = "Rolling back a related carried release";
    const firstAnchor = "rolling-back-a-carried-release";
    const secondAnchor = "rolling-back-a-related-carried-release";
    const firstBody = `Undo this release, then see [the other rollback](#${secondAnchor}).`;
    const branchBody = `Undo this release on the branch, then see [the other rollback](#${secondAnchor}).`;
    const secondBody = "Undo the related release.";
    const firstEntry = `${firstMigration} adds a third column.`;
    const laterMigration = layout === "later migration";
    const base = OLD.replace(
      "### Pinning a release that drops what a running pod still uses",
      `#### ${firstTitle}\n\n${firstBody}\n\n#### ${secondTitle}\n\n${secondBody}\n\n### Pinning a release that drops what a running pod still uses`
    ).replace(
      IDENTIFIER,
      `${laterMigration ? "" : `${firstEntry}\n`}${secondMigration} adds a fourth column.\n${IDENTIFIER}`
    );
    const repo = await scratchRepo("canonical-destinations");
    await repo.commit(base, "base has inline carried procedures");

    git(repo.directory, "checkout", "-q", "-b", "canonical");
    if (laterMigration) {
      await Bun.write(
        join(repo.directory, GUIDE),
        base.replace(IDENTIFIER, `${firstEntry}\n${IDENTIFIER}`)
      );
    }
    repo.split("canonical split");
    const firstPage = `docs/rollbacks/${firstMigration}.md`;
    const secondPage = layout === "shared" ? firstPage : `docs/rollbacks/${secondMigration}.md`;
    const firstSection = `docs/rollbacks/sections/${firstAnchor}.md`;
    const secondSection = `docs/rollbacks/sections/${secondAnchor}.md`;
    const link =
      layout === "shared"
        ? `[the other rollback](#${secondAnchor})`
        : `[the other rollback](${secondMigration}.md#${secondAnchor})`;
    const canonicalFirst = `# ${firstTitle}\n\nUndo this release, then see ${link}.\n`;
    await Bun.write(
      join(repo.directory, firstPage),
      `${(await repo.read(firstPage)).trimEnd()}\n\n${canonicalFirst}`
    );
    await Bun.write(
      join(repo.directory, secondPage),
      `${(await repo.read(secondPage)).trimEnd()}\n\n${await repo.read(secondSection)}`
    );
    await rm(join(repo.directory, firstSection));
    await rm(join(repo.directory, secondSection));
    git(repo.directory, "add", "-A");
    git(repo.directory, "commit", "-q", "-m", "canonical migration pages");

    git(repo.directory, "checkout", "-q", "-b", "pr", "before");
    await repo.commit(base.replace(firstBody, branchBody), "branch edits inline procedure");
    expect(git(repo.directory, "merge", "-q", "--no-commit", "canonical").exitCode).toBe(1);

    const carried = repo.carry();

    expect(carried.exitCode).toBe(0);
    const staged = git(repo.directory, "show", `:${firstPage}`).stdout;
    expect(staged.split("\n")[0]).toBe(firstEntry);
    expect(staged).toContain(`Undo this release on the branch, then see ${link}.`);
    const related = git(repo.directory, "show", `:${secondPage}`).stdout;
    expect(related).toContain(`# ${secondTitle}\n\n${secondBody}`);
    expect(git(repo.directory, "ls-files", "-u", "--", GUIDE, "docs/rollbacks").stdout).toBe("");
    expect(await Bun.file(join(repo.directory, firstSection)).exists()).toBe(false);
    expect(await Bun.file(join(repo.directory, secondSection)).exists()).toBe(false);
  },
  GIT_DEADLINE
);

test(
  "carry will not write a clean migration page without its own entry",
  async () => {
    const migration = "20990101000100_fixture";
    const page = `docs/rollbacks/${migration}.md`;
    const procedure = "Restore the previous image.";
    const heading = "Rolling back idle release";
    const base = `# Legion on Kubernetes\n\n#### ${heading}\n\n${procedure}\n`;
    const target = `# Legion on Kubernetes\n\n#### ${heading}\n\nThis section is a file of its own: [\`${page}\`](rollbacks/${migration}.md#rolling-back-idle-release).\n`;
    const repo = await scratchRepo("migration-entry-required");
    await repo.commit(base, "Inline procedure before the migration");
    git(repo.directory, "checkout", "-q", "-b", "target");
    await Bun.write(join(repo.directory, page), `# ${heading}\n\n${procedure}\n`);
    git(repo.directory, "add", "--", page);
    await repo.commit(target, "Move the procedure to its migration page");
    git(repo.directory, "checkout", "-q", "-b", "pr", "before");
    await repo.commit(
      base.replace(procedure, "Restore the recorded previous image."),
      "Edit the procedure"
    );
    expect(git(repo.directory, "merge", "-q", "--no-commit", "target").exitCode).toBe(1);
    const guideBefore = await repo.read(GUIDE);
    const pageBefore = await repo.read(page);
    const indexBefore = git(repo.directory, "ls-files", "--stage").stdout;

    const carried = repo.carry();

    expect(carried.exitCode).toBe(1);
    expect(carried.stderr).toContain(page);
    expect(await repo.read(GUIDE)).toBe(guideBefore);
    expect(await repo.read(page)).toBe(pageBefore);
    expect(git(repo.directory, "ls-files", "--stage").stdout).toBe(indexBefore);
  },
  GIT_DEADLINE
);
