import type { SessionAnswer } from "@legion/contracts";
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

/** Render only versions not already shown, and identify previously shown items that left the read. */
export function answersDelta(
  present: readonly AnswersSent[],
  current: CarriedAnswers,
  replaces: string
):
  | { readonly blocks: readonly [string, ...string[]]; readonly snapshot: SessionAnswersSnapshot }
  | null
  | undefined {
  const snapshot = current.snapshot;
  if (snapshot === undefined || current.omittedAtCut === true || current.words === undefined) {
    return undefined;
  }
  const known = new Map<string, { readonly word: string; readonly at: number }>();
  let foundList = false;
  for (const sent of present) {
    if (!sent.blocks[0].startsWith(SESSION_ANSWERS_MARKER)) continue;
    foundList = true;
    if (sent.blocks[1] === replaces) known.clear();
    if (sent.snapshot !== undefined) {
      const shown = new Set(sent.snapshot.shown.map(identity));
      for (const item of sent.snapshot.items) {
        if (!shown.has(identity(item))) continue;
        const word = sessionAnswersWords([item])[0];
        if (word !== undefined) known.set(identity(item), { word, at: Date.parse(item.at) });
      }
    } else if (sent.words !== undefined) {
      for (const word of sent.words) {
        const item = decodeSessionAnswerWord(word);
        if (item?.kind !== undefined && item.id !== undefined) {
          known.set(identity(item), { word, at: item.at });
        }
      }
    } else {
      // This old record cannot identify which items it printed.
      return undefined;
    }
    if (sent.words !== undefined) {
      const currentIds = new Set(
        sent.words.flatMap((word) => {
          const item = decodeSessionAnswerWord(word);
          return item?.kind === undefined || item.id === undefined ? [] : [identity(item)];
        })
      );
      for (const id of known.keys()) if (!currentIds.has(id)) known.delete(id);
    }
  }
  if (!foundList) return undefined;

  const items: SessionAnswer[] = [];
  let alreadyShown = 0;
  for (const item of snapshot.items) {
    const word = sessionAnswersWords([item])[0];
    if (word !== undefined && known.get(identity(item))?.word === word) alreadyShown++;
    else items.push(item);
  }
  const options = {
    ...snapshot.options,
    total: Math.max(0, (snapshot.options.total ?? snapshot.items.length) - alreadyShown),
  };
  const rendered = renderSessionAnswers(items, options);
  const currentIds = new Set(
    current.words.flatMap((word) => {
      const item = decodeSessionAnswerWord(word);
      return item?.kind === undefined || item.id === undefined ? [] : [identity(item)];
    })
  );
  const since = current.since === undefined ? Number.NaN : Date.parse(current.since);
  const removed = [...known.entries()]
    .filter(
      ([id, item]) =>
        !currentIds.has(id) && (Number.isNaN(since) || Number.isNaN(item.at) || item.at >= since)
    )
    .map(([id]) => id);
  const newest = present.at(-1);
  if (
    removed.length === 0 &&
    newest?.blocks[0].startsWith(SESSION_ANSWERS_MARKER) === true &&
    (rendered.text === undefined ||
      (rendered.shown.length === 0 &&
        newest.words !== undefined &&
        !sessionAnswersChanged(newest.words, current.words, current.since)))
  ) {
    return null;
  }
  const header = current.text?.split("\n\n", 1)[0] ?? SESSION_ANSWERS_MARKER;
  const text = rendered.text ?? `${header}\n\nNo new or changed items were shown.`;
  const status =
    current.reason === undefined
      ? "This read succeeded; it replaces earlier read-failure lines."
      : "This read failed; the cached-read line above replaces earlier read-failure lines.";
  const notice =
    removed.length === 0
      ? `${UPDATE}\n${status}`
      : `${UPDATE}\n${status}\nItems no longer in the latest read: ${removed.join(", ")}.`;
  return { blocks: [text, notice], snapshot: { items, options, shown: rendered.shown } };
}

function identity(item: { readonly kind: string; readonly id: string }): string {
  return JSON.stringify([item.kind, item.id]);
}
