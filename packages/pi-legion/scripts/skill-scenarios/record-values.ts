import { COMMIT_ID } from "@legion/contracts/commit-id";
import { STEP_TASK_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import { z } from "zod";

export const nonEmpty = z.string().min(1);
/** An absolute filesystem path or API route. */
export const absolutePath = z.string().startsWith("/");
/** A whole git commit id, as `git rev-parse` prints it. */
export const commitId = z.string().regex(COMMIT_ID);
/** A Dispatch issue key, `<PROJECT>-<n>`. */
export const issueKey = z.string().regex(/^[A-Z][A-Z0-9]*-[1-9]\d*$/);
/** A forward world's issue key; zero is also used for its synthetic parent issues. */
export const forwardIssueKey = z.string().regex(/^[A-Z][A-Z0-9]*-(?:0|[1-9]\d*)$/);
/** A plan task's id: a lower-case letter or digit, then letters, digits or hyphens, at most 64
 * bytes (STEP_TASK_PATTERN). */
export const taskId = z.string().regex(STEP_TASK_PATTERN);
