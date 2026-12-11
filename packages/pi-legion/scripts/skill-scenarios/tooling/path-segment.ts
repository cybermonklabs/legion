/** The one rule for a name from outside that the tooling makes a path of under a directory of its
 * own: a batch file's store key (store/<key>, which collect-final.ts deletes and fills) and Job
 * name (jobs/<job>.json), and a pod name from Cloud Logging (<pod>.log, which collect-final.ts and
 * forward-logs.ts write). Such a name is exactly one path segment of [A-Za-z0-9_.-], other than `.`
 * and `..`, so its path stays a child of that directory. lib.sh's need_segment is this rule, in
 * these words, for the shell scripts. */

/** Null when `name` keeps the rule; else the refusal: `what` (who names it, and as what), then the
 * name and the rule. */
export function segmentRefusal(what: string, name: string): string | null {
  if (/^[A-Za-z0-9_.-]+$/.test(name) && name !== "." && name !== "..") return null;
  return `${what} '${name}', which is not one path segment of [A-Za-z0-9_.-] other than . and ..`;
}
