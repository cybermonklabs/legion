import { z } from "zod";

/** The programs a session can run, `other` for one with no plugin of ours. */
export const PROGRAMS = ["omp", "claude", "codex", "other", "unknown"] as const;
/** The program a session runs, `unknown` where neither a list nor a transcript names it. */
export type Program = (typeof PROGRAMS)[number];

/**
 * Where a session stands: on the list attached before the release, else in the read at the count
 * without or with `comment-once`, else on no list.
 */
export const LISTS = ["attached", "without", "with", "none"] as const;
/** One of the places in `LISTS`. */
export type List = (typeof LISTS)[number];

const Session = z.object({
  session_id: z.string().min(1),
  plugin: z.string().optional(),
  state: z.string().default("live"),
  host_rules: z.array(z.string()).nullish(),
});
const SessionList = z.union([z.array(Session), z.object({ sessions: z.array(Session) })]);

/** One session of a hub's list. */
export type ListedSession = z.infer<typeof Session>;

/** What the lists say of one session. */
export interface SessionStanding {
  readonly list: List;
  readonly program: Program;
  readonly live: boolean;
  /** Whether the session had the rules for the whole count, as far as the lists show. */
  readonly rules: boolean;
  /** Whether a session of the attached list has the rules now. No list says since when. */
  readonly rulesLoadedSince: boolean;
}

/** The two lists of the count. */
export interface SessionLists {
  find(sessionId: string, format: string | undefined): SessionStanding;
}

const PLUGINS: Readonly<Record<string, Program>> = {
  "@sjawhar/pi-envoy": "omp",
  "@sjawhar/claude-envoy": "claude",
  "@sjawhar/codex-envoy": "codex",
};

const hasRules = (session: ListedSession | undefined): boolean =>
  session?.host_rules?.includes("comment-once") === true;

function programOf(plugin: string | undefined, format: string | undefined): Program {
  if (plugin !== undefined && plugin !== "") return PLUGINS[plugin] ?? "other";
  return PROGRAMS.find((program) => program === format) ?? "unknown";
}

/** Reads one hub's `GET /v1/sessions?include=unresponsive`, as its rows alone or as it answers. */
export function parseSessionList(text: string): ListedSession[] {
  const read = SessionList.safeParse(JSON.parse(text));
  if (!read.success) throw new Error("the file holds no session list of a hub");
  return Array.isArray(read.data) ? read.data : read.data.sessions;
}

/** Joins the list attached before the release with the read at the count. */
export function sessionLists(
  attached: readonly ListedSession[],
  now: readonly ListedSession[]
): SessionLists {
  const before = new Map(attached.map((session) => [session.session_id, session]));
  const current = new Map(now.map((session) => [session.session_id, session]));
  return {
    find(sessionId, format) {
      const then = before.get(sessionId);
      const listed = current.get(sessionId);
      const onAttached = then !== undefined && !hasRules(then);
      const rules = hasRules(listed) || (listed === undefined && hasRules(then));
      const list = onAttached ? "attached" : rules ? "with" : listed ? "without" : "none";
      return {
        list,
        program: programOf(listed?.plugin ?? then?.plugin, format),
        live: listed?.state === "live",
        rules: rules && !onAttached,
        rulesLoadedSince: rules && onAttached,
      };
    },
  };
}
