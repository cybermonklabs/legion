import {
  reachesPrivateStreamSubject,
  STORED_TOPIC_KINDS,
} from "@legion/envoy-client/stream-topics";
import { expandSubscriptionTopics } from "@legion/envoy-client/transport";
import { listenerRoleKey, listenerRoleName } from "./listener-role-name";

/**
 * The variable a deployment names, for each Envoy role, the topics that role's holder follows
 * while it holds the role: a JSON object from role name to a list of topics, such as
 * `{"ops-owner": ["notifications.slack.*.C0ALERTS.message"]}`. A pod's launch sets it, as it sets
 * `ENVOY_SESSION_ROLE`, so a session that takes the role after a relaunch follows them again.
 */
export const ROLE_TOPICS_VAR = "ENVOY_ROLE_TOPICS";

/** The topics `ENVOY_ROLE_TOPICS` names for each role, or why the variable was refused. */
export interface RoleTopics {
  /** The topics the holder of `role` follows: none for a role the variable does not name. */
  readonly topicsFor: (role: string) => readonly string[];
  /** Whether `subject` is one the topics of any role expand to. */
  readonly names: (subject: string) => boolean;
  /** Why the variable was refused, naming it; undefined when it was taken or is unset. */
  readonly error?: string;
}

const NONE: readonly string[] = [];
const NOTHING: RoleTopics = { topicsFor: () => NONE, names: () => false };

/** The longest subject the listener takes, in bytes (`internal/bus/nats.go`, `maxSubjectBytes`,
 *  which `checkSubject` holds every subject to). */
const MAX_SUBJECT_BYTES = 4_032;

/** A topic a role's holder may follow: one the notification stream stores, under one of the kinds
 *  this build knows it to store (`STORED_TOPIC_KINDS`, each a `notifications.<kind>.` prefix the
 *  topic extends by at least one token), and no subject private to a session (an agent subject, a
 *  failed-delivery lane, a controller notice lane), which the listener stores for nobody. Each
 *  token must be a NATS token: none empty, no white space, and the whole subject no longer than
 *  `MAX_SUBJECT_BYTES`, which is what the listener's consumer filter refuses too
 *  (`bus.CheckFilterSubject`). This rule is stricter than that filter on wildcards: it takes `*`
 *  and `>` only as whole tokens and `>` only as the last one, where the filter reads `*x` or `a>`
 *  as a literal token. A deployment that writes either almost surely meant a wildcard, so the
 *  variable is refused rather than left to follow a subject that never carries a post. */
function topicRefusal(topic: string): string | undefined {
  const tokens = topic.split(".");
  const wildcardMisplaced = tokens.some(
    (token, index) =>
      (/[*>]/.test(token) && token.length > 1) || (token === ">" && index < tokens.length - 1)
  );
  if (
    tokens.some((token) => token === "" || /\s/.test(token)) ||
    wildcardMisplaced ||
    new TextEncoder().encode(topic).length > MAX_SUBJECT_BYTES
  ) {
    return `${JSON.stringify(topic)} is not a NATS subject`;
  }
  // A private subject is refused as one first: the stream stores the failed-delivery lanes and the
  // listener's own lanes under no kind `STORED_TOPIC_KINDS` names.
  if (reachesPrivateStreamSubject("", topic)) {
    return `${JSON.stringify(topic)} reaches a subject private to one session, which the listener stores for nobody else`;
  }
  const stored = STORED_TOPIC_KINDS.some((kind) => {
    const prefix = `notifications.${kind}.`;
    return topic.length > prefix.length && topic.startsWith(prefix);
  });
  if (!stored) {
    return `the notification stream stores nothing on ${JSON.stringify(topic)}, so it would deliver nothing`;
  }
  return undefined;
}

/**
 * The keys of the JSON object `text` holds, as written, in order, duplicates kept: `JSON.parse`
 * keeps only the last of two keys of the same spelling, so a duplicate is read here. `text` is
 * already known to parse as an object, so a string token at depth one followed by `:` is a key.
 */
function topLevelKeys(text: string): string[] {
  const keys: string[] = [];
  let depth = 0;
  for (let index = 0; index < text.length; index += 1) {
    const char = text[index];
    if (char === "{" || char === "[") depth += 1;
    else if (char === "}" || char === "]") depth -= 1;
    else if (char === '"') {
      let end = index + 1;
      while (text[end] !== '"') end += text[end] === "\\" ? 2 : 1;
      if (depth === 1 && /^\s*:/.test(text.slice(end + 1))) {
        keys.push(JSON.parse(text.slice(index, end + 1)) as string);
      }
      index = end;
    }
  }
  return keys;
}

/**
 * Reads `ENVOY_ROLE_TOPICS` (`ROLE_TOPICS_VAR`). Unset or blank, no role follows a topic of it.
 * Role names use the listener's claim key, including its whitespace and spelling rules. Both
 * spellings of one role contribute topics to that role. A value that is not a JSON object of role
 * names to lists of topics, a role name that is empty, a repeated name after whitespace is trimmed,
 * or a topic `topicRefusal` refuses, refuses the whole variable: no role follows any topic of it, and
 * `error` says why, so a deployment never runs on part of what it wrote.
 */
export function readRoleTopics(value: string | undefined): RoleTopics {
  if (value === undefined || value.trim() === "") return NOTHING;
  const refused = (why: string): RoleTopics => ({
    ...NOTHING,
    error: `${ROLE_TOPICS_VAR} is refused, so no role follows a topic it names: ${why}`,
  });
  let parsed: unknown;
  try {
    parsed = JSON.parse(value);
  } catch {
    return refused("it is not JSON");
  }
  if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
    return refused("it is not a JSON object of role names to lists of topics");
  }
  const seen = new Set<string>();
  for (const named of topLevelKeys(value)) {
    const role = listenerRoleName(named);
    if (role === "") return refused(`${JSON.stringify(named)} names no role`);
    if (seen.has(role)) return refused(`role ${role} is named twice`);
    seen.add(role);
  }
  const byRole = new Map<string, readonly string[]>();
  for (const [named, topics] of Object.entries(parsed)) {
    const role = listenerRoleName(named);
    if (!Array.isArray(topics) || !topics.every((topic) => typeof topic === "string")) {
      return refused(`role ${role} names no list of topics`);
    }
    for (const topic of topics as readonly string[]) {
      const why = topicRefusal(topic);
      if (why !== undefined) return refused(`role ${role}: ${why}`);
    }
    const key = listenerRoleKey(role);
    byRole.set(key, [...new Set([...(byRole.get(key) ?? []), ...(topics as readonly string[])])]);
  }
  const named = new Set(expandSubscriptionTopics([...byRole.values()].flat()));
  return {
    topicsFor: (role) => byRole.get(listenerRoleKey(role)) ?? NONE,
    names: (subject) => named.has(subject),
  };
}

/**
 * Who wants each subject the session follows for a role, of the topics the deployment names for
 * it. A subject can be wanted twice: by the role, and by the session itself (a topic it followed
 * with `envoy_subscribe`, or one its transcript remembers). It stays followed while either wants
 * it, so the role's end leaves the session's own, and the session's unsubscribe leaves the
 * role's while the role is held.
 *
 * - `open(role, sessionID)` claims every subject the role's topics expand to, following each the
 *   session did not follow yet; one it followed already is its own as well as the role's. Opened
 *   for another role than the one it holds claims for, it answers the subjects only that role
 *   wanted and the new one does not name, which the caller closes as it closes `close()`'s; a
 *   subject both name stays followed and becomes the new role's.
 * - `close()` drops every claim and answers the subjects only the role wanted, for the caller to
 *   stop following, each exactly, and to take out of the listener's registry.
 * - `claimOwn` and `releaseOwn` move a subject between the two when the session subscribes to,
 *   or unsubscribes from, a subject the role wants.
 * - A subject an edge listener refused (`refuse`) leaves the role's claims and is not asked for
 *   again until the role ends.
 */
export interface RoleTopicFollows {
  readonly open: (role: string, sessionID: string) => readonly string[];
  readonly close: () => readonly string[];
  readonly refuse: (subjects: readonly string[]) => void;
  /** The session wants every subject of `topic` itself too; answers whether any of them was only
   *  the role's before, which changes what the ledger records. */
  readonly claimOwn: (topic: string) => boolean;
  /** The session no longer wants `subject` itself, though the role still does; answers whether it
   *  was the session's own as well, so what the ledger records changes. */
  readonly releaseOwn: (subject: string) => boolean;
  /** The role `open` last claimed subjects for, until `close`, and the session it was opened
   *  for: a host move to another session leaves the claims of a role that session never held. */
  readonly role: () => { readonly role: string; readonly sessionID: string } | undefined;
  /** Whether the role wants `subject`. */
  readonly has: (subject: string) => boolean;
  /** Whether only the role wants `subject`, so the session follows it for no reason of its own. */
  readonly roleOnly: (subject: string) => boolean;
  /** Every subject the role wants, in the order `open` claimed them. */
  readonly subjects: () => readonly string[];
  /** Whether a subject `open` newly followed is one no registration has carried since. */
  readonly owed: () => boolean;
  /** A registration carrying `topics` went out. */
  readonly registered: (topics: readonly string[]) => void;
}

export interface RoleTopicFollowsDeps {
  readonly roleTopics: RoleTopics;
  /** Follows `topic`, the live subscriptions staying with the extension, and answers each subject
   *  it newly followed. */
  readonly follow: (topic: string) => readonly string[];
}

export function createRoleTopicFollows(deps: RoleTopicFollowsDeps): RoleTopicFollows {
  // Every subject the role wants, and the part of them the session does not want itself.
  const wanted = new Set<string>();
  const onlyRole = new Set<string>();
  const refused = new Set<string>();
  let openedFor: { readonly role: string; readonly sessionID: string } | undefined;
  let owed = false;
  const close = (): readonly string[] => {
    const closed = [...onlyRole];
    wanted.clear();
    onlyRole.clear();
    refused.clear();
    openedFor = undefined;
    owed = false;
    return closed;
  };
  return {
    open: (role, sessionID) => {
      // Another role's claims never outlive the role it holds them for. A subject the new role
      // also names stays followed and becomes its claim: dropping it here would unfollow and
      // unregister a subject the new holder is meant to read, since `follow` answers nothing for
      // a subject the session still follows.
      const dropped = openedFor !== undefined && openedFor.role !== role ? close() : [];
      openedFor = { role, sessionID };
      for (const topic of deps.roleTopics.topicsFor(role)) {
        const subjects = expandSubscriptionTopics([topic]);
        if (subjects.some((subject) => refused.has(subject))) continue;
        const added = new Set(deps.follow(topic));
        for (const subject of subjects) {
          // Newly followed, or kept from the role this open replaced: the role's alone either
          // way, since the session wants no subject it did not follow before this open.
          if (added.has(subject) || dropped.includes(subject)) onlyRole.add(subject);
          if (added.has(subject)) owed = true;
          wanted.add(subject);
        }
      }
      return dropped.filter((subject) => !wanted.has(subject));
    },
    close,
    refuse: (subjects) => {
      for (const subject of subjects) {
        if (!wanted.delete(subject)) continue;
        onlyRole.delete(subject);
        refused.add(subject);
      }
    },
    claimOwn: (topic) => {
      let claimed = false;
      for (const subject of expandSubscriptionTopics([topic])) {
        if (onlyRole.delete(subject)) claimed = true;
      }
      return claimed;
    },
    releaseOwn: (subject) => {
      if (!wanted.has(subject) || onlyRole.has(subject)) return false;
      onlyRole.add(subject);
      return true;
    },
    role: () => openedFor,
    has: (subject) => wanted.has(subject),
    roleOnly: (subject) => onlyRole.has(subject),
    subjects: () => [...wanted],
    owed: () => owed,
    registered: (topics) => {
      if ([...wanted].every((subject) => topics.includes(subject))) owed = false;
    },
  };
}
