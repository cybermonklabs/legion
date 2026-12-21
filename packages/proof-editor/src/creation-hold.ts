/**
 * The page's creation state for one document connection and its editor: whether the page may give
 * the document its first widened content - a typed block's content outside its own rule, which a
 * `content_versions` entry declares - and, while it may not, what holds it. A process of this
 * release sends the state as a Stateless word right after Authenticated, in one write with it
 * (`DOCUMENT_CREATION_MESSAGE_PREFIX`); a process of the previous release sends no such word, so
 * any other frame right after Authenticated means creation is held by the roll, and a later word is
 * another peer's broadcast, which decides nothing. The state is each connection's own, since two
 * documents on one page can be admitted by processes of different builds, and it stays while the
 * socket is closed or waits for admission. `./creation-hold-editor.ts` holds the editor's declines
 * while the state is not `allowed`. It loads no editor library, so the transport entry reads it.
 */

import type { CreationHoldDaemon, CreationHoldShown } from "@legion/contracts/dispatch-api-limits";

/** The page's creation state: `none` before any admission, then the last admission's word. */
export type CreationState = { readonly state: "none" } | CreationHoldShown;

const NONE: CreationState = Object.freeze({ state: "none" });

/** What an admission with no word holds: a process of the previous release, which reads no
 *  widened content, admitted the page. */
export const HELD_BY_THE_ROLL: CreationHoldShown = Object.freeze({
  state: "held",
  roll: true,
  daemons: Object.freeze([]),
  hidden: false,
});

const CAUSES: readonly string[] = ["none", "below", "lapsed"];

function daemonOf(value: unknown): CreationHoldDaemon | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const { project, cause, declared } = value as Record<string, unknown>;
  if (typeof project !== "string" || typeof cause !== "string" || !CAUSES.includes(cause)) {
    return undefined;
  }
  if (declared !== undefined && !Number.isSafeInteger(declared)) return undefined;
  return {
    cause: cause as CreationHoldDaemon["cause"],
    project,
    ...(declared === undefined ? {} : { declared: declared as number }),
  };
}

/** `value` read as the creation hold's tagged form, or undefined where it is not one. */
export function creationHoldOf(value: unknown): CreationHoldShown | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const { state, roll, daemons, hidden } = value as Record<string, unknown>;
  if (state === "allowed" || state === "unread") return { state };
  if (state !== "held" || typeof roll !== "boolean" || typeof hidden !== "boolean") {
    return undefined;
  }
  if (!Array.isArray(daemons)) return undefined;
  const read = daemons.map(daemonOf);
  if (read.some((daemon) => daemon === undefined)) return undefined;
  return { daemons: read as CreationHoldDaemon[], hidden, roll, state };
}

/** The word a creation message's payload (after its prefix) carries. A payload that is no tagged
 *  form reads as `unread`: the admission said something of creation that the page cannot read, so
 *  it may not create. */
export function creationWordOf(payload: string): CreationHoldShown {
  try {
    return creationHoldOf(JSON.parse(payload)) ?? { state: "unread" };
  } catch {
    return { state: "unread" };
  }
}

export interface CreationHold {
  /** The state now. */
  current(): CreationState;
  /** Calls `listener` with each state the page learns; answers the call that stops it. */
  subscribe(listener: (state: CreationState) => void): () => void;
}

/** A connection's creation state, with what changes it. */
export interface CreationHoldSource extends CreationHold {
  /** Takes what the page learned of creation: the word that followed a socket's Authenticated, the
   *  hold a hold refusal names, or undefined where another frame followed Authenticated, which
   *  holds creation by the roll. */
  learn(word: CreationHoldShown | undefined): void;
}

/** A creation state at `none`, which only what the page learns changes. */
export function createCreationHold(): CreationHoldSource {
  let state: CreationState = NONE;
  const listeners = new Set<(state: CreationState) => void>();
  return {
    current: () => state,
    subscribe(listener) {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    learn(word) {
      state = word ?? HELD_BY_THE_ROLL;
      for (const listener of [...listeners]) listener(state);
    },
  };
}
