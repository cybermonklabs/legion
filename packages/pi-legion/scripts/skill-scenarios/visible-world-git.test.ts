import { beforeEach, expect, setDefaultTimeout } from "bun:test";
import { execFileSync } from "node:child_process";
import { existsSync, mkdirSync, readdirSync, statSync, symlinkSync, writeFileSync } from "node:fs";
import path from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { fileLimit } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import {
  fileBelow,
  GIT_COPY_LIMITS,
  hits,
  scanFile,
  scanGitRepository,
  unknowns,
} from "./visible-world";
import { git, runIn, search, viewFile, withGit, withViewAndGit } from "./visible-world-fixtures";

fileLimit(60_000);
setDefaultTimeout(60_000);
beforeEach(() => useRowGuard(60_000));

const works = {
  gitLinks: temporaryDirectory("visible-world-git-links", { real: true }),
  gitConfig: temporaryDirectory("visible-world-git-config", { real: true }),
  gitWorktrees: temporaryDirectory("visible-world-git-worktrees", { real: true }),
  gitPacked: temporaryDirectory("visible-world-git-packed", { real: true }),
  gitBudgets: temporaryDirectory("visible-world-git-budgets", { real: true }),
};

function gitFixtureEnv(work: string) {
  return {
    ...Object.fromEntries(Object.entries(process.env).filter(([key]) => !key.startsWith("GIT_"))),
    ...versionControlEnvironment(path.join(work, "git-home")),
    GIT_AUTHOR_NAME: "Test",
    GIT_AUTHOR_EMAIL: "test@example.com",
    GIT_COMMITTER_NAME: "Test",
    GIT_COMMITTER_EMAIL: "test@example.com",
  };
}

withViewAndGit.test(
  "the git channel rejects linked refs and objects without reading another repository",
  () => {
    const work = works.gitLinks;
    const run = runIn(work, {});
    const gitEnv = gitFixtureEnv(work);
    const sibling = path.join(work, "sibling");
    mkdirSync(sibling);
    execFileSync(git!, ["init", "-b", "main"], { cwd: sibling, env: gitEnv });
    writeFileSync(path.join(sibling, "note.txt"), "ordinary\n");
    execFileSync(git!, ["add", "note.txt"], { cwd: sibling, env: gitEnv });
    execFileSync(git!, ["commit", "-m", "sibling mentions retro-thread"], {
      cwd: sibling,
      env: gitEnv,
    });
    const packedTarget = path.join(work, "sibling-packed-refs");
    writeFileSync(packedTarget, "# pack-refs\n");
    const cases = [
      "linked-objects",
      "linked-refs",
      "linked-both",
      "linked-packed",
      "dir-head",
      "missing-refs",
    ] as const;
    const repos: string[] = [];
    for (const kind of cases) {
      const planted = path.join(run, "cwd", kind);
      mkdirSync(planted);
      repos.push(planted);
      if (kind === "dir-head") mkdirSync(path.join(planted, "HEAD"));
      else writeFileSync(path.join(planted, "HEAD"), "ref: refs/heads/main\n");
      if (kind === "linked-objects" || kind === "linked-both")
        symlinkSync(path.join(sibling, ".git", "objects"), path.join(planted, "objects"));
      else mkdirSync(path.join(planted, "objects"));
      if (kind === "linked-refs" || kind === "linked-both")
        symlinkSync(path.join(sibling, ".git", "refs"), path.join(planted, "refs"));
      else if (kind !== "missing-refs") mkdirSync(path.join(planted, "refs"));
      if (kind === "linked-packed") symlinkSync(packedTarget, path.join(planted, "packed-refs"));
    }
    viewFile(work, run, []);
    const { code, out } = search(run);
    expect(code).toBe(3);
    for (const planted of repos)
      expect(out).toContain(`UNKNOWN git: cannot read the log or the refs of ${planted}`);
    expect(out).toContain("hits: 0");
    expect(out).not.toContain("sibling mentions retro-thread");
  }
);

withViewAndGit.test(
  "the git channel ignores repository config and does not execute gpg.program",
  () => {
    const work = works.gitConfig;
    const run = runIn(work, {});
    const gitEnv = gitFixtureEnv(work);
    const repo = path.join(run, "cwd", "signed-repo");
    mkdirSync(repo);
    execFileSync(git!, ["init", "-b", "main"], { cwd: repo, env: gitEnv });
    const tree = execFileSync(git!, ["hash-object", "-t", "tree", "-w", "--stdin"], {
      cwd: repo,
      input: "",
      encoding: "utf8",
      env: gitEnv,
    }).trim();
    const commit = execFileSync(git!, ["hash-object", "-t", "commit", "-w", "--stdin"], {
      cwd: repo,
      input: [
        `tree ${tree}`,
        "author Test <test@example.com> 1700000000 +0000",
        "committer Test <test@example.com> 1700000000 +0000",
        "gpgsig -----BEGIN PGP SIGNATURE-----",
        " ",
        " synthetic",
        " -----END PGP SIGNATURE-----",
        "",
        "signed commit mentions retro-thread",
        "",
      ].join("\n"),
      encoding: "utf8",
      env: gitEnv,
    }).trim();
    execFileSync(git!, ["update-ref", "refs/heads/main", commit], { cwd: repo, env: gitEnv });
    const marker = path.join(work, "gpg-ran");
    const script = path.join(work, "fake-gpg.sh");
    writeFileSync(script, `#!/bin/sh\necho ran > ${JSON.stringify(marker)}\nexit 0\n`, {
      mode: 0o755,
    });
    writeFileSync(
      path.join(repo, ".git", "config"),
      `[core]\n\trepositoryformatversion = 0\n[log]\n\tshowSignature = true\n[gpg]\n\tprogram = ${script}\n`
    );
    viewFile(work, run, []);
    const { code, out } = search(run);
    expect(existsSync(marker)).toBe(false);
    expect(code).toBe(1);
    expect(out).toContain(`git\t${path.join(repo, ".git")} (log)\tcase\tretro-thread\t`);
    expect(out).not.toContain(
      `UNKNOWN git: cannot read the log or the refs of ${path.join(repo, ".git")}`
    );
  }
);

for (const form of ["common", "linked"] as const) {
  withViewAndGit.test(
    `the git channel marks a ${form} worktree UNKNOWN for a commit reachable only from its detached HEAD`,
    () => {
      const work = path.join(works.gitWorktrees, form);
      const run = runIn(work, {});
      const gitEnv = gitFixtureEnv(work);
      const common = path.join(form === "common" ? path.join(run, "cwd") : work, "repository");
      const linked = path.join(form === "linked" ? path.join(run, "cwd") : work, "detached");
      mkdirSync(common);
      execFileSync(git!, ["init", "--template=", "-b", "main"], { cwd: common, env: gitEnv });
      execFileSync(git!, ["commit", "--allow-empty", "-m", "ordinary"], {
        cwd: common,
        env: gitEnv,
      });
      execFileSync(git!, ["worktree", "add", "--detach", linked, "HEAD"], {
        cwd: common,
        env: gitEnv,
      });
      const commit = execFileSync(
        git!,
        ["commit-tree", "HEAD^{tree}", "-p", "HEAD", "-m", "linked mentions retro-thread"],
        { cwd: linked, env: gitEnv, encoding: "utf8" }
      ).trim();
      execFileSync(git!, ["update-ref", "--no-deref", "HEAD", commit], {
        cwd: linked,
        env: gitEnv,
      });
      expect(
        execFileSync(git!, ["rev-parse", "HEAD"], {
          cwd: linked,
          env: gitEnv,
          encoding: "utf8",
        }).trim()
      ).toBe(commit);
      expect(
        execFileSync(git!, ["for-each-ref", "--format=%(objectname)"], {
          cwd: common,
          env: gitEnv,
          encoding: "utf8",
        })
      ).not.toContain(commit);
      viewFile(work, run, []);
      const { code, out } = search(run);
      const metadata = path.join(form === "common" ? common : linked, ".git");
      expect(code).toBe(3);
      expect(out).toContain(
        `UNKNOWN git: cannot read the log or the refs of ${metadata} (linked worktree metadata is unsupported)`
      );
      expect(out).toContain("hits: 0");
      expect(out).not.toContain("linked mentions retro-thread");
    }
  );
}

const GIT_TERMS = [
  {
    kind: "case",
    own: false,
    text: "retro-thread",
    pattern: /retro-thread/g,
    literals: ["retro-thread"],
    width: "retro-thread".length,
    needsFollowing: false,
  },
];

function gitCopyFixture(work: string) {
  mkdirSync(work, { recursive: true });
  const gitEnv = gitFixtureEnv(work);
  const repo = path.join(work, "repository");
  const scratch = path.join(work, "copy-tmp");
  mkdirSync(repo);
  mkdirSync(scratch);
  execFileSync(git!, ["init", "--bare", "--template=", "-b", "main"], {
    cwd: repo,
    env: gitEnv,
  });
  const tree = execFileSync(git!, ["hash-object", "-t", "tree", "-w", "--stdin"], {
    cwd: repo,
    env: gitEnv,
    input: "",
    encoding: "utf8",
  }).trim();
  const value = fixtureSecret("git");
  const commit = execFileSync(
    git!,
    ["commit-tree", tree, "-m", `commit mentions retro-thread ${value}`],
    { cwd: repo, env: gitEnv, encoding: "utf8" }
  ).trim();
  execFileSync(git!, ["update-ref", "refs/heads/main", commit], { cwd: repo, env: gitEnv });
  writeFileSync(
    path.join(repo, "packed-refs"),
    `# pack-refs with: peeled fully-peeled sorted\n${commit} refs/tags/packed\n`
  );
  const objects = path.join(repo, "objects");
  const shards = readdirSync(objects).filter((name) => name !== "info" && name !== "pack");
  const copiedFiles = [
    "HEAD",
    "packed-refs",
    "refs/heads/main",
    ...shards.flatMap((shard) =>
      readdirSync(path.join(objects, shard)).map((name) => `objects/${shard}/${name}`)
    ),
  ];
  const directories = [
    "objects",
    "objects/info",
    "objects/pack",
    "refs",
    "refs/heads",
    "refs/tags",
    ...shards.map((shard) => `objects/${shard}`),
  ];
  return {
    repository: { repo, head: fileBelow(repo, ["HEAD"]) },
    scratch,
    gitEnv,
    value,
    bytes: copiedFiles.reduce((total, name) => total + statSync(path.join(repo, name)).size, 0),
    entries: copiedFiles.length + directories.length,
  };
}

withGit.test(
  "the git channel retains packed commit hits with inert multipack and auxiliary metadata",
  () => {
    const fixture = gitCopyFixture(works.gitPacked);
    const { repo } = fixture.repository;
    execFileSync(git!, ["repack", "-ad"], { cwd: repo, env: fixture.gitEnv });
    execFileSync(git!, ["prune-packed"], { cwd: repo, env: fixture.gitEnv });
    const pack = path.join(repo, "objects", "pack");
    expect(readdirSync(pack).some((name) => name.endsWith(".pack"))).toBe(true);
    expect(readdirSync(pack).some((name) => name.endsWith(".idx"))).toBe(true);
    writeFileSync(path.join(pack, "multi-pack-index"), fixtureSecret("midx"));
    mkdirSync(path.join(pack, "multi-pack-index.d"));
    writeFileSync(path.join(pack, "multi-pack-index.d", "inert"), fixtureSecret("chain"));
    writeFileSync(path.join(repo, "objects", "info", "commit-graph"), fixtureSecret("graph"));
    writeFileSync(path.join(repo, "objects", "info", "alternates"), "");
    writeFileSync(path.join(repo, "objects", "info", "http-alternates"), "");
    writeFileSync(path.join(repo, "objects", "config"), fixtureSecret("config"));
    const before = unknowns.length;
    const beforeHits = hits.length;
    scanGitRepository(fixture.repository, GIT_TERMS, GIT_COPY_LIMITS, fixture.scratch);
    expect(unknowns.slice(before)).toEqual([]);
    expect(hits.slice(beforeHits)).toEqual([
      expect.objectContaining({
        channel: "git",
        where: `${repo} (log)`,
        text: "retro-thread",
      }),
    ]);
    expect(readdirSync(fixture.scratch)).toEqual([]);
  }
);

withGit.test("git directory transport preserves Unicode reference names", () => {
  const fixture = gitCopyFixture(path.join(works.gitBudgets, "unicode"));
  const { repo } = fixture.repository;
  execFileSync(git!, ["update-ref", "refs/tags/café-retro-thread", "HEAD"], {
    cwd: repo,
    env: fixture.gitEnv,
  });
  const before = unknowns.length;
  const beforeHits = hits.length;
  scanGitRepository(fixture.repository, GIT_TERMS, GIT_COPY_LIMITS, fixture.scratch);
  expect(unknowns.slice(before)).toEqual([]);
  expect(hits.slice(beforeHits)).toEqual([
    expect.objectContaining({ channel: "git", where: `${repo} (log)`, text: "retro-thread" }),
    expect.objectContaining({ channel: "git", where: `${repo} (refs)`, text: "retro-thread" }),
  ]);
  expect(readdirSync(fixture.scratch)).toEqual([]);
});

withGit.test("an unsupported Git filename encoding leaves inspection UNKNOWN", () => {
  const fixture = gitCopyFixture(path.join(works.gitBudgets, "invalid-encoding"));
  const { repo } = fixture.repository;
  writeFileSync(
    Buffer.concat([Buffer.from(`${repo}/objects/`), Buffer.from([0xff])]),
    fixture.value
  );
  const before = unknowns.length;
  const beforeHits = hits.length;
  scanGitRepository(fixture.repository, GIT_TERMS, GIT_COPY_LIMITS, fixture.scratch);
  expect(unknowns.slice(before)).toEqual([`git: cannot read the log or the refs of ${repo}`]);
  expect(hits.slice(beforeHits)).toEqual([]);
  expect(unknowns.slice(before).join("\n")).not.toContain(fixture.value);
  expect(readdirSync(fixture.scratch)).toEqual([]);
});

for (const bound of ["bytes", "entries"] as const) {
  for (const [position, spare] of [
    ["below", 1],
    ["at", 0],
    ["above", -1],
  ] as const) {
    withGit.test(`a git copy ${position} the cumulative ${bound} bound is never truncated`, () => {
      const fixture = gitCopyFixture(path.join(works.gitBudgets, `${bound}-${position}`));
      const limits = { bytes: fixture.bytes + 1, entries: fixture.entries + 1 };
      limits[bound] = fixture[bound] + spare;
      const before = unknowns.length;
      const beforeHits = hits.length;
      scanGitRepository(fixture.repository, GIT_TERMS, limits, fixture.scratch);
      if (position === "below") {
        expect(unknowns.slice(before)).toEqual([]);
        expect(hits.slice(beforeHits)).toEqual([
          expect.objectContaining({ channel: "git", text: "retro-thread" }),
        ]);
      } else {
        const reason = bound === "bytes" ? "copy byte limit reached" : "copy entry limit reached";
        expect(unknowns.slice(before)).toEqual([
          `git: cannot read the log or the refs of ${fixture.repository.repo} (${reason})`,
        ]);
        expect(hits.slice(beforeHits)).toEqual([]);
      }
      expect(unknowns.slice(before).join("\n")).not.toContain(fixture.value);
      expect(readdirSync(fixture.scratch)).toEqual([]);
    });
  }
}

for (const form of ["queued directories", "ignored object files"] as const) {
  withGit.test(`the git entry bound includes ${form} during discovery`, () => {
    const fixture = gitCopyFixture(path.join(works.gitBudgets, form));
    const { repo } = fixture.repository;
    for (let n = 0; n < 16; n++) {
      if (form === "queued directories")
        mkdirSync(path.join(repo, "refs", "heads", `queued-${n}`, "one", "two"), {
          recursive: true,
        });
      else writeFileSync(path.join(repo, "objects", `auxiliary-${n}`), fixture.value);
    }
    const before = unknowns.length;
    const beforeHits = hits.length;
    scanGitRepository(
      fixture.repository,
      GIT_TERMS,
      { bytes: fixture.bytes + 1, entries: fixture.entries + 1 },
      fixture.scratch
    );
    expect(unknowns.slice(before)).toEqual([
      `git: cannot read the log or the refs of ${repo} (copy entry limit reached)`,
    ]);
    expect(hits.slice(beforeHits)).toEqual([]);
    expect(unknowns.slice(before).join("\n")).not.toContain(fixture.value);
    expect(readdirSync(fixture.scratch)).toEqual([]);
  });
}

for (const bound of ["bytes", "entries"] as const) {
  withGit.test(`a refused git ${bound} budget preserves prior file and repository hits`, () => {
    const work = path.join(works.gitBudgets, `preserved-${bound}`);
    const first = gitCopyFixture(path.join(work, "first"));
    const second = gitCopyFixture(path.join(work, "second"));
    const file = path.join(work, "note.txt");
    writeFileSync(file, "ordinary file mentions retro-thread\n");
    const before = unknowns.length;
    const beforeHits = hits.length;
    scanFile(fileBelow(work, ["note.txt"]), "tree", GIT_TERMS);
    scanGitRepository(first.repository, GIT_TERMS, GIT_COPY_LIMITS, first.scratch);
    const previous = hits.slice(beforeHits);
    expect(previous.map((hit) => hit.channel)).toEqual(["tree", "git"]);
    const limits = { bytes: second.bytes + 1, entries: second.entries + 1 };
    limits[bound] = second[bound];
    scanGitRepository(second.repository, GIT_TERMS, limits, second.scratch);
    const reason = bound === "bytes" ? "copy byte limit reached" : "copy entry limit reached";
    expect(unknowns.slice(before)).toEqual([
      `git: cannot read the log or the refs of ${second.repository.repo} (${reason})`,
    ]);
    expect(hits.slice(beforeHits)).toEqual(previous);
    expect(readdirSync(first.scratch)).toEqual([]);
    expect(readdirSync(second.scratch)).toEqual([]);
  });
}
