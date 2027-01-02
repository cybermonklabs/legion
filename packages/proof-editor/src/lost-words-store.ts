export interface WordPlace {
  own?: string;
  after?: string;
  before?: string;
}

export interface WordContext extends WordPlace {
  block: string;
  text: string;
  left: string;
  right: string;
}

export interface LetterRange {
  client: number;
  clock: number;
  len: number;
}

export interface LostWords {
  key: string;
  letters: readonly LetterRange[];
  text: string;
  place: WordPlace;
}

export interface PutBack {
  block: string;
  after: string | undefined;
}

interface KeptWords extends LostWords {
  order: number;
  login?: string;
  answered?: true;
}

export const LOST_WORDS_PREFIX = "dispatch.lost-words.v1:";

const NONE: readonly LostWords[] = Object.freeze([]);
const kept = new Map<string, KeptWords[]>();
const onlyHere = new Map<string, KeptWords>();
const shown = new Map<string, { login: string | undefined; words: readonly LostWords[] }>();
const listeners = new Set<() => void>();
let hearsOtherTabs = false;

function storageKey(artifactId: string, key: string): string {
  return `${LOST_WORDS_PREFIX}${artifactId}:${key}`;
}

function isPlace(value: unknown): value is WordPlace {
  return (
    typeof value === "object" &&
    value !== null &&
    ["own", "after", "before"].every((name) => {
      const id = (value as Record<string, unknown>)[name];
      return id === undefined || typeof id === "string";
    })
  );
}

function isLetterRange(value: unknown): value is LetterRange {
  return (
    typeof value === "object" &&
    value !== null &&
    ["client", "clock", "len"].every(
      (name) => typeof (value as Record<string, unknown>)[name] === "number"
    )
  );
}

function wordsOf(value: string | null): KeptWords | undefined {
  try {
    const words = JSON.parse(value ?? "") as Record<string, unknown> | null;
    return typeof words?.key === "string" &&
      typeof words.text === "string" &&
      typeof words.order === "number" &&
      (words.login === undefined || typeof words.login === "string") &&
      Array.isArray(words.letters) &&
      words.letters.every(isLetterRange) &&
      isPlace(words.place)
      ? (words as unknown as KeptWords)
      : undefined;
  } catch {
    return undefined;
  }
}

function changed(artifactId: string | undefined): void {
  if (artifactId === undefined) {
    kept.clear();
    shown.clear();
  } else {
    kept.delete(artifactId);
    shown.delete(artifactId);
  }
  for (const listener of listeners) listener();
}

function hearOtherTabs(): void {
  if (hearsOtherTabs || typeof globalThis.addEventListener !== "function") return;
  hearsOtherTabs = true;
  globalThis.addEventListener("storage", (event) => {
    const { key } = event as StorageEvent;
    if (key === null) changed(undefined);
    else if (key.startsWith(LOST_WORDS_PREFIX)) {
      changed(key.slice(LOST_WORDS_PREFIX.length).split(":")[0]);
    }
  });
}

function keptOf(artifactId: string): KeptWords[] {
  hearOtherTabs();
  const held = kept.get(artifactId);
  if (held !== undefined) return held;
  const prefix = storageKey(artifactId, "");
  const found = new Map<string, KeptWords>();
  try {
    const storage = globalThis.localStorage;
    for (let index = 0; index < (storage?.length ?? 0); index += 1) {
      const key = storage.key(index);
      const words = key?.startsWith(prefix) ? wordsOf(storage.getItem(key)) : undefined;
      if (key !== null && words !== undefined) found.set(key, words);
    }
  } catch (error) {
    console.error("Could not read the removed words that this browser keeps", error);
  }
  for (const [key, words] of onlyHere) {
    if (key.startsWith(prefix)) found.set(key, words);
  }
  const words = [...found.values()].sort((left, right) => left.order - right.order);
  kept.set(artifactId, words);
  return words;
}

function write(artifactId: string, words: KeptWords): void {
  const key = storageKey(artifactId, words.key);
  try {
    globalThis.localStorage.setItem(key, JSON.stringify(words));
    onlyHere.delete(key);
  } catch (error) {
    onlyHere.set(key, words);
    console.error("Removed words are kept in this tab only: localStorage refused them", error);
  }
}

export function keepLostWords(
  artifactId: string,
  login: string | undefined,
  lost: readonly LostWords[]
): void {
  let order = keptOf(artifactId).at(-1)?.order ?? 0;
  for (const words of lost) {
    order += 1;
    write(artifactId, { ...words, order, ...(login === undefined ? {} : { login }) });
  }
  changed(artifactId);
}

export function keepsLetter(artifactId: string, client: number, clock: number): boolean {
  return keptOf(artifactId).some(({ letters }) =>
    letters.some(
      (range) => range.client === client && range.clock <= clock && clock < range.clock + range.len
    )
  );
}

export function lostWordsOf(artifactId: string, login: string | undefined): readonly LostWords[] {
  const held = shown.get(artifactId);
  if (held !== undefined && held.login === login) return held.words;
  const words = keptOf(artifactId).filter(
    (entry) => entry.answered !== true && (entry.login === undefined || entry.login === login)
  );
  const list = words.length === 0 ? NONE : words;
  shown.set(artifactId, { login, words: list });
  return list;
}

export function answerLostWords(artifactId: string, key: string, putBack?: PutBack): void {
  const held = keptOf(artifactId);
  const answered = held.find((entry) => entry.key === key);
  if (answered === undefined) return;
  write(artifactId, { ...answered, answered: true, place: {}, text: "" });
  if (putBack?.after !== undefined) {
    for (const entry of held) {
      const { own, after } = entry.place;
      if (entry.answered === true || entry.order <= answered.order) continue;
      if (own !== putBack.after && after !== putBack.after) continue;
      write(artifactId, {
        ...entry,
        place: { ...entry.place, after: putBack.block, own: putBack.block },
      });
    }
  }
  changed(artifactId);
}

export function forgetAnsweredWords(artifactId: string): void {
  const answered = keptOf(artifactId).filter((entry) => entry.answered === true);
  if (answered.length === 0) return;
  for (const { key } of answered) {
    onlyHere.delete(storageKey(artifactId, key));
    try {
      globalThis.localStorage.removeItem(storageKey(artifactId, key));
    } catch (error) {
      console.error("Could not forget removed words that a person answered", error);
    }
  }
  changed(artifactId);
}

export function onLostWords(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}
