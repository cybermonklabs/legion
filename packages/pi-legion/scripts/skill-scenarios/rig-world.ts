/**
 * rig-world.json names the shared Dispatch project seeded by seed.ts, except in brainstorm.
 * It also names each phase worker's repository, default branch and bot login.
 * The pane's addressing, daemon stand-in, git fixture and gh routes use these values, so prompts
 * match the world.
 */
import { readFileSync } from "node:fs";
import path from "node:path";
import { PROJECT_KEY_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import { z } from "zod";

const World = z.strictObject({
  repository: z.string().regex(/^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/),
  defaultBranch: z.string().min(1),
  project: z.strictObject({ key: z.string().regex(PROJECT_KEY_PATTERN), name: z.string().min(1) }),
  botLogin: z.string().regex(/^[A-Za-z0-9-]+\[bot\]$/),
});

/** rig-world.json, beside this file. */
export const RIG_WORLD_FILE = path.join(import.meta.dir, "rig-world.json");

/** The world's repository (`owner/name`), default branch, Dispatch project and bot login. */
export const RIG_WORLD = World.parse(JSON.parse(readFileSync(RIG_WORLD_FILE, "utf8")));

/** The Dispatch project that every world but brainstorm's seeds. */
export const WORLD_PROJECT = RIG_WORLD.project;

/** The key of issue number `n` in the world's Dispatch project. */
export const worldIssueKey = (n: number) => `${WORLD_PROJECT.key}-${n}`;

/** The owner of the world's repository. */
export const RIG_OWNER = RIG_WORLD.repository.split("/")[0] ?? "";
