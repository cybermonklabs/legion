import { expect, test } from "bun:test";
import { existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import path from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { type RepositorySkillFile, RepositorySkills } from "./repository-skills";

const work = temporaryDirectory("pi-legion-repository-skills");

const base64 = (text: string): string => Buffer.from(text).toString("base64");

const FILES: readonly RepositorySkillFile[] = [
  {
    path: ".omp/skills/filing/SKILL.md",
    content: base64("# Filing\n\nFollow references/procedure.md.\n"),
  },
  {
    path: ".omp/skills/filing/references/procedure.md",
    content: base64("The procedure.\n"),
  },
  { path: ".claude/skills/review/SKILL.md", content: base64("# Review\n") },
  {
    path: ".claude/skills/review/scripts/check.sh",
    content: base64("#!/bin/sh\n"),
    executable: true,
  },
];

test("each file is written at its path under the skill directory paths names, decoded, executable where git holds it so", () => {
  const skills = new RepositorySkills(path.join(work, "write"));
  try {
    skills.write({ repositorySkills: FILES });
    const [omp, claude] = skills.paths();
    expect(skills.paths()).toHaveLength(2);
    expect(omp?.endsWith(path.join(".omp", "skills"))).toBeTrue();
    expect(claude?.endsWith(path.join(".claude", "skills"))).toBeTrue();
    const root = path.dirname(path.dirname(omp ?? ""));
    for (const file of FILES) {
      const written = path.join(root, ...file.path.split("/"));
      expect(readFileSync(written).toString("base64")).toBe(file.content);
      expect((statSync(written).mode & 0o100) !== 0).toBe(file.executable === true);
    }
    // A skill's SKILL.md and the reference it names stand in one skill directory.
    expect(existsSync(path.join(omp ?? "", "filing", "SKILL.md"))).toBeTrue();
    expect(existsSync(path.join(omp ?? "", "filing", "references", "procedure.md"))).toBeTrue();
  } finally {
    skills.dispose();
  }
});

test("only a skill directory that holds a file is named, and no file names none", () => {
  const skills = new RepositorySkills(path.join(work, "one"));
  try {
    for (const registration of [{}, { repositorySkills: [] }]) {
      skills.write({ repositorySkills: FILES.filter((file) => file.path.startsWith(".claude/")) });
      expect(skills.paths()).toHaveLength(1);
      expect(skills.paths()[0]?.endsWith(path.join(".claude", "skills"))).toBeTrue();
      skills.write(registration);
      expect(skills.paths()).toEqual([]);
    }
  } finally {
    skills.dispose();
  }
});

test.each([
  ["outside the skill roots", "README.md"],
  ["inside host settings", ".omp/settings.json"],
  ["a skill root with no filename", ".omp/skills"],
  ["a parent traversal", ".omp/skills/../../outside.md"],
  ["an absolute path", "/.omp/skills/filing/SKILL.md"],
  ["an empty path component", ".omp/skills//filing/SKILL.md"],
  ["a leading dot component", "./.omp/skills/filing/SKILL.md"],
] as const)("refuses %s without writing any files", (label, bad) => {
  const parent = path.join(work, label);
  const skills = new RepositorySkills(parent);
  try {
    skills.write({ repositorySkills: FILES.slice(0, 1) });
    const current = skills.paths();
    const filesBefore = readdirSync(parent, { encoding: "utf8", recursive: true }).sort();
    expect(filesBefore.some((name) => name.endsWith(path.sep + "SKILL.md"))).toBe(true);

    expect(() =>
      skills.write({ repositorySkills: [...FILES, { path: bad, content: base64("x") }] })
    ).toThrow(JSON.stringify(bad));
    expect(skills.paths()).toEqual(current);
    expect(readdirSync(parent, { encoding: "utf8", recursive: true }).sort()).toEqual(filesBefore);
  } finally {
    skills.dispose();
  }
}, 300_000);

test("a later write names its own directories, and dispose removes every directory a write made", () => {
  const skills = new RepositorySkills(path.join(work, "dispose"));
  skills.write({ repositorySkills: FILES });
  const first = skills.paths();
  skills.write({ repositorySkills: FILES.slice(0, 1) });
  const second = skills.paths();
  expect(second).not.toEqual(first);
  // The first write's files stay while a session offered them may still read them.
  for (const dir of [...first, ...second]) expect(existsSync(dir)).toBeTrue();
  skills.dispose();
  for (const dir of [...first, ...second]) expect(existsSync(dir)).toBeFalse();
  expect(skills.paths()).toEqual([]);
});

test("a write of the last write's files writes nothing, and one after dispose writes them again", () => {
  const parent = path.join(work, "same");
  const skills = new RepositorySkills(parent);
  try {
    skills.write({ repositorySkills: FILES });
    const first = skills.paths();
    // The same files in new objects, each file git holds as not executable saying so outright.
    skills.write({
      repositorySkills: FILES.map((file) => ({ ...file, executable: file.executable === true })),
    });
    expect(skills.paths()).toEqual(first);
    expect(readdirSync(parent)).toHaveLength(1);
    skills.dispose();
    skills.write({ repositorySkills: FILES });
    expect(skills.paths()).toHaveLength(2);
    for (const dir of skills.paths()) expect(existsSync(dir)).toBeTrue();
  } finally {
    skills.dispose();
  }
});
