import type { SessionAnswer } from "@legion/contracts/dispatch-api";
import {
  decodeSessionAnswerWord,
  renderSessionAnswers,
  SESSION_ANSWERS_MARKER,
  type SessionAnswersSnapshot,
  sessionAnswersChanged,
  sessionAnswersWords,
} from "@legion/envoy-client/session-answers";
import type { AnswersSent, CarriedAnswers } from "./session-answers-context";

const UPDATE =
  "These items add to or update earlier lists. For each item, its latest version is current; other earlier items remain current unless withdrawn.";

export function wasReadCut(snapshot: SessionAnswersSnapshot): boolean {
  return (snapshot.options.total ?? snapshot.items.length) > snapshot.items.length;
}

export function emptyAnswersUpdate(previousText: string | undefined): string {
  const header = previousText?.split("\n\n", 1)[0] ?? SESSION_ANSWERS_MARKER;
  return `${header}\n\nNo new or changed items were shown.`;
}

/** Render unseen versions and identify earlier versions the reader must stop using. */
export function answersDelta(
  present: readonly AnswersSent[],
  current: CarriedAnswers,
  replaces: string,
  coverage: {
    readonly cutoff: number | null | undefined;
    readonly rawItems: readonly SessionAnswer[];
    readonly removalsOnly: boolean;
  }
):
  | {
      readonly blocks: AnswersSent["blocks"];
      readonly snapshot: SessionAnswersSnapshot;
      readonly invalidated: readonly string[];
    }
  | null
  | undefined {
  const snapshot = current.snapshot;
  if (snapshot === undefined || current.omittedAtCut === true || current.words === undefined) {
    return undefined;
  }
  const known = new Map<
    string,
    { readonly word: string; readonly at: number; readonly label: string }
  >();
  let foundList = false;
  for (const sent of present) {
    if (!sent.blocks[0].startsWith(SESSION_ANSWERS_MARKER)) continue;
    foundList = true;
    if (sent.blocks[1] === replaces) known.clear();
    if (sent.snapshot !== undefined) {
      const shown = new Set(sent.snapshot.shown.map(identity));
      for (const item of sent.snapshot.items) {
        const id = identity(item);
        if (!shown.has(id)) continue;
        const word = sessionAnswersWords([item])[0];
        if (word !== undefined) {
          known.set(id, {
            word,
            at: Date.parse(item.at),
            label:
              item.command_outcome === undefined
                ? (item.ref ?? `Direct message ${item.id}`)
                : `Command history ${item.id}`,
          });
        }
      }
    } else if (sent.words !== undefined) {
      for (const word of sent.words) {
        const item = decodeSessionAnswerWord(word);
        if (item?.kind !== undefined && item.id !== undefined) {
          const label = `${item.kind} ${item.id}`;
          known.set(identity({ kind: item.kind, id: item.id }), { word, at: item.at, label });
        }
      }
    } else {
      return undefined;
    }
    if (sent.invalidated !== undefined) {
      for (const id of sent.invalidated) known.delete(id);
    } else if (sent.words !== undefined) {
      const currentIds = identitiesFromWords(sent.words);
      for (const id of known.keys()) if (!currentIds.has(id)) known.delete(id);
    }
  }
  if (!foundList) return undefined;

  const items: SessionAnswer[] = [];
  if (!coverage.removalsOnly) {
    for (const item of snapshot.items) {
      const word = sessionAnswersWords([item])[0];
      if (word === undefined || known.get(identity(item))?.word !== word) items.push(item);
    }
  }
  const options = {
    ...snapshot.options,
    total: coverage.removalsOnly
      ? 0
      : Math.max(
          0,
          (snapshot.options.total ?? snapshot.items.length) - snapshot.items.length + items.length
        ),
  };
  const rendered = renderSessionAnswers(items, options);
  const currentIds = identitiesFromWords(current.words);
  const returnedIds =
    coverage.rawItems === snapshot.items ? currentIds : new Set(coverage.rawItems.map(identity));
  const { cutoff } = coverage;
  const since = current.since === undefined ? Number.NaN : Date.parse(current.since);
  const invalidated: string[] = [];
  const removed: string[] = [];
  for (const [id, item] of known) {
    if (
      !returnedIds.has(id) &&
      // Dispatch can cut between items sharing the boundary timestamp.
      (cutoff === undefined || (cutoff !== null && item.at > cutoff)) &&
      (Number.isNaN(since) || Number.isNaN(item.at) || item.at >= since)
    ) {
      removed.push(item.label);
      invalidated.push(id);
    }
  }
  if (coverage.removalsOnly && removed.length === 0) return null;
  const shown = new Set(rendered.shown.map(identity));
  const changed: string[] = [];
  for (const item of items) {
    const id = identity(item);
    const before = known.get(id);
    if (before !== undefined && currentIds.has(id) && !shown.has(id)) {
      changed.push(before.label);
      invalidated.push(id);
    }
  }
  const newest = present.at(-1);
  if (
    invalidated.length === 0 &&
    newest?.blocks[0].startsWith(SESSION_ANSWERS_MARKER) === true &&
    (rendered.text === undefined ||
      (rendered.shown.length === 0 &&
        newest.words !== undefined &&
        !sessionAnswersChanged(newest.words, current.words, current.since)))
  ) {
    return null;
  }
  const text = rendered.text ?? emptyAnswersUpdate(current.text);
  const status =
    current.reason === undefined
      ? "This read succeeded; it replaces earlier read-failure lines."
      : "This read failed; the cached-read line above replaces earlier read-failure lines.";
  const notice = [
    UPDATE,
    status,
    ...(removed.length === 0 ? [] : [`Items no longer in the latest read: ${removed.join(", ")}.`]),
    ...(changed.length === 0
      ? []
      : [
          `Items changed but not shown here: ${changed.join(", ")}. Do not use their earlier versions.`,
        ]),
  ].join("\n");
  return {
    blocks: [text, notice],
    snapshot: { items, options, shown: rendered.shown },
    invalidated,
  };
}

function identity(item: { readonly kind: string; readonly id: string }): string {
  return JSON.stringify([item.kind, item.id]);
}

function identitiesFromWords(words: readonly string[]): Set<string> {
  const ids = new Set<string>();
  for (const word of words) {
    const item = decodeSessionAnswerWord(word);
    if (item?.kind !== undefined && item.id !== undefined) {
      ids.add(identity({ kind: item.kind, id: item.id }));
    }
  }
  return ids;
}
