/**
 * The repository, default branch and bot login of every phase worker's world, from
 * rig-world.json, the one place they are written: the pane's addressing (daemon-pane.go, through
 * `workerPane`), the stand-in daemon's state and rig.sh's git fixture and gh routes all read them,
 * so the text an agent gets and the world the agent reads name one repository and one account.
 */
import { readFileSync } from "node:fs";
import path from "node:path";
import { z } from "zod";

const World = z.strictObject({
  repository: z.string().regex(/^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/),
  defaultBranch: z.string().min(1),
  botLogin: z.string().regex(/^[A-Za-z0-9-]+\[bot\]$/),
});

/** rig-world.json, beside this file. */
export const RIG_WORLD_FILE = path.join(import.meta.dir, "rig-world.json");

/** The world's repository (`owner/name`), its default branch and its bot login. */
export const RIG_WORLD = World.parse(JSON.parse(readFileSync(RIG_WORLD_FILE, "utf8")));

/** The owner of the world's repository. */
export const RIG_OWNER = RIG_WORLD.repository.split("/")[0] ?? "";
