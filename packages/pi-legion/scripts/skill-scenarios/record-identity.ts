import { z } from "zod";

/** A whole git commit id, as `git rev-parse` prints it. */
export const commitId = z.string().regex(/^[0-9a-f]{40}$/);
/** A Dispatch issue key, `<PROJECT>-<n>`. */
export const issueKey = z.string().regex(/^[A-Z][A-Z0-9]*-[1-9]\d*$/);
