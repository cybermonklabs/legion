import { type DispatchGet, getOk, listOk, Unreadable } from "../../lib/commands.ts";
import type { GraphConfig } from "../../lib/graph-config.ts";
import { asObject, field, isStrings, stringField, stringsField } from "../../lib/json.ts";
import { type GraphEntry, latestEntries } from "./entry.ts";

export interface AskState {
  id: string;
  open: boolean;
  state: string;
  selected: string[];
  text: string | null;
}

type GraphAsksRead = { ok: true; asks: Map<string, AskState> } | { ok: false; reason: string };
const ASK_STATES = ["open", "answered", "resolved"];

function askIdOf(row: unknown, path: string): string {
  const id = field(row, "id");
  if (typeof id !== "string" || id === "") throw new Unreadable(`${path} gave an ask with no id`);
  return id;
}

function askStateOf(raw: unknown, id: string, state: string): AskState {
  const answer = field(raw, "answer");
  const text = field(answer, "text");
  if (
    state === "answered" &&
    (asObject(answer) === null ||
      !isStrings(field(answer, "selected")) ||
      (text !== null && typeof text !== "string"))
  ) {
    throw new Unreadable(`ask ${id} gave no readable answer`);
  }
  return {
    id,
    open: state === "open",
    state,
    selected: stringsField(answer, "selected"),
    text: typeof text === "string" ? text : null,
  };
}

export async function readGraphAsks(
  config: GraphConfig,
  entries: readonly GraphEntry[],
  get: DispatchGet
): Promise<GraphAsksRead> {
  try {
    const path = "/api/v1/settings/project-default-assignees";
    const assignees = await getOk(get, path);
    if (!Array.isArray(assignees)) throw new Unreadable(`${path} answered no list`);
    const row = assignees.find((a) => field(a, "project") === config.recordsProject);
    const assignee = stringField(row, "assignee", "nobody");
    if (assignee !== config.ownerEmail) {
      return {
        ok: false,
        reason: `an ask on ${config.recordsProject} reaches ${assignee}, not the owner ${config.ownerEmail}`,
      };
    }

    const kindAsks = new Map<string, string>();
    const finals = latestEntries(entries, (e) => e.state === "final" || e.state === "reversed");
    for (const entry of finals.values()) {
      if (entry.act?.type === "ask" && entry.act.ask_id !== null) {
        kindAsks.set(entry.act.ask_id, entry.act.project);
      }
    }

    const projects = new Set([config.recordsProject, ...kindAsks.values()]);
    const openRows = new Map<string, unknown>();
    for (const project of projects) {
      const path = `/api/v1/asks/open?project=${project}`;
      for (const ask of await listOk(get, path, "asks")) openRows.set(askIdOf(ask, path), ask);
    }

    const asks = new Map<string, AskState>();
    for (const id of kindAsks.keys()) {
      const open = openRows.get(id);
      if (open !== undefined) {
        asks.set(id, askStateOf(open, id, "open"));
        continue;
      }
      const path = `/api/v1/asks/${id}`;
      const ask = field(await getOk(get, path), "ask");
      const state = field(ask, "state");
      if (field(ask, "id") !== id || typeof state !== "string" || !ASK_STATES.includes(state)) {
        throw new Unreadable(`${path} gave no ask ${id} in state open, answered or resolved`);
      }
      asks.set(id, askStateOf(ask, id, state));
    }
    return { ok: true, asks };
  } catch (error) {
    if (error instanceof Unreadable) return { ok: false, reason: error.message };
    throw error;
  }
}
