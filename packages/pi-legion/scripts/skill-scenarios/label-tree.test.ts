import { describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, realpathSync, writeFileSync } from "node:fs";
import path from "node:path";
import { scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import { useRigShell } from "./rig-test-fixtures";
import { sha256 } from "./scored-run-fixtures";
import { VCS_COMMAND } from "./test-limit";

const fn = scriptFunctions(path.join(import.meta.dir, "rig.sh"));
const { bash, childSpawn, freshDir } = useRigShell(import.meta.file);

function git(dir: string, ...args: string[]): string {
  const result = childSpawn(
    { ...VCS_COMMAND, part: `git ${args.join(" ")}` },
    ["git", "-C", dir, "-c", "commit.gpgsign=false", ...args],
    {
      GIT_CONFIG_GLOBAL: "/dev/null",
      GIT_CONFIG_NOSYSTEM: "1",
      GIT_AUTHOR_NAME: "rig",
      GIT_AUTHOR_EMAIL: "rig@example.invalid",
      GIT_COMMITTER_NAME: "rig",
      GIT_COMMITTER_EMAIL: "rig@example.invalid",
    }
  );
  if (result.exitCode !== 0) throw new Error(`git ${args.join(" ")} in ${dir}: ${result.stderr}`);
  return result.stdout.toString();
}

function repository(files: Record<string, string>): { dir: string; commit: string } {
  const dir = freshDir("repo");
  for (const [file, text] of Object.entries(files)) {
    mkdirSync(path.dirname(path.join(dir, file)), { recursive: true });
    writeFileSync(path.join(dir, file), text);
  }
  git(dir, "init", "-q");
  git(dir, "add", "-A");
  git(dir, "commit", "-qm", "the fixture");
  return { dir: realpathSync(dir), commit: git(dir, "rev-parse", "HEAD").trim() };
}

describe("label-tree", () => {
  const labelTree = (repo: string, rigFiles: string, work: string, args: string[]) =>
    bash(
      `${["fail", "label_dir", "cmd_label_tree", "label_tree_apply", "label_tree_text"].map(fn).join("\n")}\nroot=$1 here=$2 rig_files=$3 work=$4 maps=$4/maps\nshift 4\ncmd_label_tree "$@"`,
      [repo, import.meta.dir, rigFiles, work, ...args]
    );
  function labelFiles(name: string, line: string): { files: string; manifest: string } {
    const files = freshDir("label-files");
    mkdirSync(path.join(files, "controls/drops"), { recursive: true });
    writeFileSync(path.join(files, "controls/drops/drop.txt"), "drop me\n");
    const manifest = path.join(files, `controls/${name}`);
    writeFileSync(manifest, line);
    return { files, manifest };
  }

  test("label-tree takes its manifest's files from the directory it is given, and `-` makes the commit's tree as it is", () => {
    const repo = repository({ "b.md": "keep\ndrop me\nkeep too\n", "a.txt": "a\n" });
    const { files, manifest } = labelFiles("ctl-e.txt", "drop b.md controls/drops/drop.txt\n");
    const rigFiles = freshDir("rig-files");

    const work = freshDir("work");
    const made = labelTree(repo.dir, rigFiles, work, ["ctl-e", repo.commit, manifest, files]);
    expect({ code: made.code, stderr: made.stderr }).toEqual({ code: 0, stderr: "" });
    const record = [
      `commit ${repo.commit}`,
      `manifest ${sha256(manifest)}`,
      `manifest-file controls/drops/drop.txt ${sha256(path.join(files, "controls/drops/drop.txt"))}`,
      "",
    ].join("\n");
    expect(made.stdout).toBe(record);
    expect(readFileSync(path.join(work, "label-trees/ctl-e/tree/b.md"), "utf8")).toBe(
      "keep\nkeep too\n"
    );

    const rigOnly = labelTree(repo.dir, rigFiles, freshDir("work"), [
      "ctl-e",
      repo.commit,
      manifest,
    ]);
    expect(rigOnly.code).toBe(1);
    expect(rigOnly.stderr).toContain("does not apply");

    const headWork = freshDir("work");
    const head = labelTree(repo.dir, rigFiles, headWork, ["head", repo.commit, "-"]);
    expect({ code: head.code, stderr: head.stderr, stdout: head.stdout }).toEqual({
      code: 0,
      stderr: "",
      stdout: `commit ${repo.commit}\nmanifest none\n`,
    });
    const dir = path.join(headWork, "label-trees/head");
    expect(readFileSync(path.join(dir, "tree/b.md"), "utf8")).toBe("keep\ndrop me\nkeep too\n");
    expect(readFileSync(path.join(dir, "diff.numstat"), "utf8")).toBe("");
    expect(existsSync(path.join(dir, "manifest"))).toBe(false);
  });

  test("a manifest line whose target file the commit does not hold refuses the tree, naming that file", () => {
    const repo = repository({ "b.md": "keep\ndrop me\n" });
    const { files, manifest } = labelFiles(
      "ctl-gone.txt",
      "drop gone/b.md controls/drops/drop.txt\n"
    );

    const work = freshDir("work");
    const refused = labelTree(repo.dir, files, work, ["ctl-gone", repo.commit, manifest, files]);
    expect(refused.code).toBe(1);
    expect(refused.stderr).toContain(
      `line 1 of ${manifest} (drop gone/b.md controls/drops/drop.txt) does not apply: the label tree holds no file gone/b.md`
    );
    expect(existsSync(path.join(work, "label-trees/ctl-gone"))).toBe(false);

    writeFileSync(manifest, "replace gone/b.md controls/drops/drop.txt controls/drops/drop.txt\n");
    const replaced = labelTree(repo.dir, files, freshDir("work"), [
      "ctl-gone",
      repo.commit,
      manifest,
      files,
    ]);
    expect(replaced.code).toBe(1);
    expect(replaced.stderr).toContain("does not apply: the label tree holds no file gone/b.md");

    writeFileSync(manifest, "drop b.md controls/drops/drop.txt\n");
    const made = labelTree(repo.dir, files, freshDir("work"), [
      "ctl-gone",
      repo.commit,
      manifest,
      files,
    ]);
    expect({ code: made.code, stderr: made.stderr }).toEqual({ code: 0, stderr: "" });
  });
});
