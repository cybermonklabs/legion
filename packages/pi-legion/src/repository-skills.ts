import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import type { LegionControllerRegistration } from "@legion/contracts/legion-api";

export type RepositorySkillFile = NonNullable<
  LegionControllerRegistration["repositorySkills"]
>[number];

const REPOSITORY_SKILL_DIRS = [".omp/skills", ".claude/skills"] as const;

const NO_FILES: readonly RepositorySkillFile[] = [];

function skillDirOf(file: string): string | undefined {
  if (path.posix.normalize(file) !== file || path.posix.isAbsolute(file)) return undefined;
  return REPOSITORY_SKILL_DIRS.find(
    (dir) => file.startsWith(`${dir}/`) && file.length > dir.length + 1
  );
}

function sameFiles(a: readonly RepositorySkillFile[], b: readonly RepositorySkillFile[]): boolean {
  if (a.length !== b.length) return false;
  return a.every((file, i) => {
    const other = b[i];
    return (
      other !== undefined &&
      file.path === other.path &&
      file.content === other.content &&
      (file.executable === true) === (other.executable === true)
    );
  });
}

export class RepositorySkills {
  readonly #parent: string;
  readonly #made: string[] = [];
  #paths: readonly string[] = [];
  #written: readonly RepositorySkillFile[] | undefined;

  constructor(parent: string = tmpdir()) {
    this.#parent = parent;
  }

  write(registration: { readonly repositorySkills?: readonly RepositorySkillFile[] }): void {
    const files = registration.repositorySkills ?? NO_FILES;
    const dirs = new Set<string>();
    for (const file of registration.repositorySkills ?? NO_FILES) {
      const dir = skillDirOf(file.path);
      if (dir === undefined) {
        throw new Error(
          `the daemon answered a repository skill file at ${JSON.stringify(file.path)}, which is no clean path under ${REPOSITORY_SKILL_DIRS.join(" or ")}`
        );
      }
      dirs.add(dir);
    }
    if (this.#written !== undefined && sameFiles(files, this.#written)) return;
    if (files.length === 0) {
      this.#paths = [];
      this.#written = files;
      return;
    }
    mkdirSync(this.#parent, { recursive: true });
    const root = mkdtempSync(path.join(this.#parent, "legion-repository-skills-"));
    this.#made.push(root);
    for (const file of files) {
      const target = path.join(root, ...file.path.split("/"));
      mkdirSync(path.dirname(target), { recursive: true, mode: 0o700 });
      writeFileSync(target, Buffer.from(file.content, "base64"), {
        mode: file.executable === true ? 0o700 : 0o600,
      });
    }
    this.#paths = REPOSITORY_SKILL_DIRS.filter((dir) => dirs.has(dir)).map((dir) =>
      path.join(root, ...dir.split("/"))
    );
    this.#written = files;
  }

  paths(): readonly string[] {
    return this.#paths;
  }

  dispose(): void {
    for (const root of this.#made) rmSync(root, { recursive: true, force: true });
    this.#made.length = 0;
    this.#paths = [];
    this.#written = undefined;
  }
}
