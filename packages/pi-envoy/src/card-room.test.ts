import { afterEach, describe, expect, test } from "bun:test";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
  symlinkSync,
  truncateSync,
  utimesSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { basename, dirname, join } from "node:path";
import { type HandledIdentity, MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity";
import type { ContentBlock } from "@legion/pi-shared/pi-types";
import { decode } from "@toon-format/toon";
import {
  CARD_MAX_BYTES,
  type CardContent,
  cardBytes,
  cardForm,
  cardStoreRoot,
  dispatchByPerson,
  eventCardForm,
  fitCard,
  isEventCardIdentity,
  isPersonCardIdentity,
  KEPT_CARDS_PER_SESSION,
  STUB_BYTES,
  saveWholeCard,
} from "./card-room";
import { withRepeatNote } from "./missed-messages";

const rows = (count: number): string =>
  Array.from({ length: count }, (_, row) => `    row ${row}: ${"x".repeat(40)}\n`).join("");

const keptAt = (path: string) => () => path;

const textOf = (content: CardContent): string => {
  if (typeof content !== "string") throw new Error("the card became blocks");
  return content;
};

const blocksOf = (content: CardContent): readonly ContentBlock[] => {
  if (typeof content === "string") throw new Error("the blocks became text");
  return content;
};

const identityFrom = (source: string, more: Partial<HandledIdentity> = {}): HandledIdentity => ({
  sessionId: "s1",
  source,
  eventId: "e1",
  ...more,
});

describe("whose card it is", () => {
  test("a Dispatch card is a person's card only when the caller says a person wrote it", () => {
    const dispatch = identityFrom("dispatch");
    expect(isPersonCardIdentity(dispatch, true)).toBe(true);
    expect(isEventCardIdentity(dispatch, true)).toBe(false);
    expect(isPersonCardIdentity(dispatch)).toBe(false);
    expect(isEventCardIdentity(dispatch)).toBe(true);
    expect(isEventCardIdentity(dispatch, false)).toBe(true);
  });

  test.each(["human", "slack", "whatsapp", "ghostwispr"])(
    "a card from %s is a person's card and never an event card",
    (source) => {
      expect(isPersonCardIdentity(identityFrom(source))).toBe(true);
      expect(isEventCardIdentity(identityFrom(source))).toBe(false);
    }
  );

  const person = {
    resource: "comment",
    id: "c1",
    target: "session:s1",
    mode: "aside",
    attempt: 1,
  } as const;

  test("a card that names a person is a person's card from any source but Dispatch", () => {
    for (const source of ["github", "program", "dispatch-repair"]) {
      expect(isPersonCardIdentity(identityFrom(source, { person }))).toBe(true);
      expect(isEventCardIdentity(identityFrom(source, { person }))).toBe(false);
    }
  });

  test("a targeted Dispatch card that names a delivery is an event card unless the caller says a person wrote it", () => {
    const targeted = identityFrom("dispatch", { person });
    expect(isPersonCardIdentity(targeted)).toBe(false);
    expect(isEventCardIdentity(targeted)).toBe(true);
    expect(isPersonCardIdentity(targeted, false)).toBe(false);
    expect(isEventCardIdentity(targeted, false)).toBe(true);
    expect(isPersonCardIdentity(targeted, true)).toBe(true);
    expect(isEventCardIdentity(targeted, true)).toBe(false);
  });

  test("a card from github, a program or a Dispatch repair is an event card, whatever the caller says of its writer", () => {
    for (const source of ["github", "program", "dispatch-repair"]) {
      expect(isPersonCardIdentity(identityFrom(source))).toBe(false);
      expect(isEventCardIdentity(identityFrom(source))).toBe(true);
      expect(isPersonCardIdentity(identityFrom(source), true)).toBe(false);
      expect(isEventCardIdentity(identityFrom(source), true)).toBe(true);
    }
  });

  test("a Dispatch card whose actor cannot be read is a person's card, as is one a user wrote", () => {
    expect(dispatchByPerson({})).toBe(true);
    expect(dispatchByPerson({ dispatchActor: undefined })).toBe(true);
    expect(dispatchByPerson({ dispatchActor: { kind: "user" } })).toBe(true);
    expect(dispatchByPerson({ dispatchActor: { kind: "session" } })).toBe(false);
    expect(dispatchByPerson({ dispatchActor: { kind: "service" } })).toBe(false);
    expect(isPersonCardIdentity(identityFrom("dispatch"), dispatchByPerson({}))).toBe(true);
    expect(isEventCardIdentity(identityFrom("github"), dispatchByPerson({}))).toBe(true);
  });

  test("session mail is never an event card", () => {
    for (const source of ["github", "program", "dispatch-repair", "dispatch"]) {
      expect(isEventCardIdentity(identityFrom(source, { sessionMail: true }))).toBe(false);
    }
  });
});

describe("the card store", () => {
  test("each Unix user has a directory of its own under the temporary directory", () => {
    expect(dirname(cardStoreRoot())).toBe(tmpdir());
    expect(basename(cardStoreRoot())).toBe(`envoy-cards-${process.getuid?.() ?? "nouid"}`);
  });
});

describe("the form a card takes", () => {
  test("a card of at most 65,536 bytes stays whole, and a larger one becomes a stub", () => {
    expect(cardForm(65_536)).toEqual({ kind: "whole" });
    expect(cardForm(65_537).kind).toBe("stub");
  });

  test("an event card is whole while the unwritten cards stay within 65,536 bytes, a stub up to 131,072 bytes, and waits past that", () => {
    expect(eventCardForm(65_536, 0)).toEqual({ kind: "whole" });
    expect(eventCardForm(1_000, 64_536)).toEqual({ kind: "whole" });
    expect(eventCardForm(1_001, 64_536)?.kind).toBe("stub");
    expect(eventCardForm(50_000, 129_024)?.kind).toBe("stub");
    expect(eventCardForm(50_000, 129_025)).toBeUndefined();
    expect(eventCardForm(100, 130_972)?.kind).toBe("stub");
    expect(eventCardForm(101, 130_972)).toBeUndefined();
  });

  test("an event card larger than 65,536 bytes goes as a stub even when nothing is unwritten", () => {
    expect(eventCardForm(10 * CARD_MAX_BYTES, 0)?.kind).toBe("stub");
  });
});

describe("a stub of a card", () => {
  const stub = cardForm(CARD_MAX_BYTES + 1);

  test("a whole card is handed unchanged and is not kept", () => {
    const card = `envoy:\n${rows(5_000)}`;
    const kept: string[] = [];
    expect(
      fitCard(card, { kind: "whole" }, (text) => {
        kept.push(text);
        return "/unused";
      })
    ).toBe(card);
    expect(kept).toEqual([]);
  });

  test("a stub ends at a line within 2,048 bytes and names its size and the file", () => {
    const card = `envoy:\n  id: e-1\n${rows(5_000)}`;
    const shown = textOf(fitCard(card, stub, keptAt("/cards/e-1.txt")));
    expect(Buffer.byteLength(shown)).toBeLessThanOrEqual(STUB_BYTES);
    const footerAt = shown.lastIndexOf("\n") + 1;
    expect(card.startsWith(shown.slice(0, footerAt))).toBe(true);
    expect(shown.slice(footerAt)).toBe(
      `[envoy: card cut to ${Buffer.byteLength(shown.slice(0, footerAt))} of ${Buffer.byteLength(card)} bytes because one card shows at most 65536 bytes; the whole card is in /cards/e-1.txt]`
    );
  });

  test("a card of one long line is cut inside the line at a whole character", () => {
    const card = "é".repeat(50_000);
    const shown = textOf(fitCard(card, stub, keptAt("/cards/ee-1.txt")));
    expect(Buffer.byteLength(shown)).toBeLessThanOrEqual(STUB_BYTES);
    const head = shown.slice(0, shown.indexOf("\n"));
    expect(head).toMatch(/^é+$/);
    expect(head.length).toBeGreaterThan(500);
  });

  test("a stub with a long storage path still shares the byte budget with its footer", () => {
    const card = "😀".repeat(25_000);
    const shown = textOf(fitCard(card, stub, keptAt(`/${"a/".repeat(1_100)}card.txt`)));
    expect(Buffer.byteLength(shown)).toBeLessThanOrEqual(STUB_BYTES);
    expect(shown.slice(0, shown.indexOf("\n"))).toMatch(/^😀+$/u);
    expect(shown).toContain("the whole card was saved");
  });

  test("the encoded header and path cannot overrun the text bound after escaping", () => {
    const card = rows(5_000);
    const shown = fitCard(card, stub, keptAt(`/${"\\".repeat(960)}card.txt`), {
      eventId: "id-".repeat(100),
      topic: "topic.".repeat(100),
    });
    expect(Buffer.byteLength(shown)).toBeLessThanOrEqual(2_048);
    expect(shown).toContain("the whole card was saved");
  });

  test("a stub keeps a long event id and topic whole while the record fits 2,048 bytes", () => {
    const eventId = "gh-delivery-".padEnd(209, "0123456789");
    const topic = "notifications.session.".padEnd(216, "abc.");
    const shown = fitCard(rows(5_000), stub, keptAt("/cards/e-1.txt"), { eventId, topic });
    expect(Buffer.byteLength(shown)).toBeLessThanOrEqual(STUB_BYTES);
    expect(shown).toContain(`\n  id: ${eventId}\n`);
    expect(shown).toContain(`\n  topic: ${topic}\n`);
    expect(shown).toContain("row 0:");
    expect(shown).toContain("the whole card is in /cards/e-1.txt]");
    expect(shown).not.toContain("from:");
  });

  test("a stub shortens the event id and topic only when they alone would not fit, and keeps the note whole", () => {
    const path = `/${"a/".repeat(500)}card.txt`;
    const shown = fitCard(rows(5_000), stub, keptAt(path), {
      eventId: "i".repeat(600),
      topic: "t".repeat(600),
    });
    expect(Buffer.byteLength(shown)).toBeLessThanOrEqual(STUB_BYTES);
    expect(shown).toMatch(/\n {2}id: i+…\n/);
    expect(shown).toMatch(/\n {2}topic: t+…\n/);
    expect(shown).toContain(`the whole card is in ${path}]`);
    const huge = fitCard(rows(5_000), stub, keptAt("/cards/e-1.txt"), {
      eventId: "i".repeat(3_000),
      topic: "short.topic",
    });
    expect(Buffer.byteLength(huge)).toBeLessThanOrEqual(STUB_BYTES);
    expect(huge).toMatch(/\n {2}id: i{1000,}…\n/);
    expect(huge).toContain("\n  topic: short.topic\n");
    expect(huge).toContain("the whole card is in /cards/e-1.txt]");
  });

  test("a stub names its sender in a from field after the topic and still fits 2,048 bytes", () => {
    const shown = fitCard(rows(5_000), stub, keptAt("/cards/e-1.txt"), {
      eventId: "e-1",
      topic: "github.pr",
      sender: "session-abc",
    });
    expect(Buffer.byteLength(shown)).toBeLessThanOrEqual(STUB_BYTES);
    expect(shown).toContain("\n  id: e-1\n  topic: github.pr\n  from: session-abc\n  preview:");
    expect(shown).toContain("card cut to");
    expect(shown).toContain("the whole card is in /cards/e-1.txt]");
    const long = fitCard(rows(5_000), stub, keptAt("/cards/e-1.txt"), {
      eventId: "i".repeat(1_000),
      topic: "t".repeat(1_000),
      sender: "s".repeat(1_000),
    });
    expect(Buffer.byteLength(long)).toBeLessThanOrEqual(STUB_BYTES);
    expect(long).toMatch(/\n {2}from: s*…\n {2}preview:/);
  });

  test("a stub gives the event id, topic and note their room before the sender, and the sender before the preview", () => {
    const eventId = `id-${"i".repeat(517)}`;
    const topic = `notifications.${"t".repeat(506)}`;
    const sender = `sender-${"s".repeat(1_793)}`;
    const path = `/cards/${"d".repeat(784)}/event.txt`;
    const shown = fitCard(rows(5_000), stub, keptAt(path), { eventId, topic, sender });
    expect(Buffer.byteLength(shown)).toBeLessThanOrEqual(STUB_BYTES);
    const { envoy } = decode(shown) as { envoy: Record<string, string> };
    expect(envoy.id).toBe(eventId);
    expect(envoy.topic).toBe(topic);
    expect(envoy.from).toMatch(/^sender-s+…$/);
    expect(envoy.note).toContain(`the whole card is in ${path}]`);
    const short = decode(
      fitCard(rows(5_000), stub, keptAt(path), { eventId, topic, sender: "ses_writer" })
    ) as { envoy: Record<string, string> };
    expect(short.envoy.from).toBe("ses_writer");
    expect(short.envoy.preview).toContain("row 0:");
  });

  test("a block after truncated text cannot displace the card's opening text", () => {
    const picture: ContentBlock = { type: "image", data: "AAAA", mimeType: "image/png" };
    const card: ContentBlock[] = [
      { type: "text", text: `${"a".repeat(1_200)}\n${"b".repeat(70_000)}` },
      picture,
      { type: "text", text: "text after the cut" },
    ];
    const shown = blocksOf(fitCard(card, stub, keptAt("/kept.txt")));
    expect(shown.filter((block) => block.type === "text")).toHaveLength(2);
    expect(shown).toContainEqual(picture);
  });

  test("a card of blocks keeps its pictures, cuts its text and ends with the footer", () => {
    const picture: ContentBlock = { type: "image", data: "AAAA", mimeType: "image/png" };
    const card: ContentBlock[] = [
      { type: "text", text: rows(3_000) },
      picture,
      { type: "text", text: rows(3_000) },
    ];
    const kept: string[] = [];
    const shown = blocksOf(
      fitCard(card, stub, (text) => {
        kept.push(text);
        return "/cards/e-1.txt";
      })
    );
    expect(cardBytes(shown)).toBeLessThanOrEqual(STUB_BYTES);
    expect(shown).toContainEqual(picture);
    expect(shown.at(-1)).toEqual({
      type: "text",
      text: expect.stringContaining("the whole card is in /cards/e-1.txt"),
    });
    expect(kept).toEqual([`${rows(3_000)}\n${rows(3_000)}`]);
  });

  test("a stub whose card could not be kept says so", () => {
    const shown = textOf(fitCard(rows(5_000), stub, () => undefined));
    expect(shown).toEndWith("the whole card could not be saved]");
  });

  test("a stub of a card that may be a repeat still ends with that line", () => {
    const shown = textOf(fitCard(withRepeatNote(rows(5_000)), stub, keptAt("/cards/e-1.txt")));
    expect(Buffer.byteLength(shown)).toBeLessThanOrEqual(STUB_BYTES);
    expect(shown).toEndWith(`the whole card is in /cards/e-1.txt]\n${MAY_BE_A_REPEAT}`);
  });

  test("a stub of blocks that may be a repeat keeps that block after the footer", () => {
    const card = withRepeatNote([{ type: "text", text: rows(5_000) }]);
    const shown = blocksOf(fitCard(card, stub, keptAt("/cards/e-1.txt")));
    expect(cardBytes(shown)).toBeLessThanOrEqual(STUB_BYTES);
    expect(shown.at(-1)).toEqual({ type: "text", text: MAY_BE_A_REPEAT });
    expect(shown.at(-2)).toEqual({
      type: "text",
      text: expect.stringContaining("the whole card is in /cards/e-1.txt"),
    });
  });

  test("a card of at most 2,048 bytes stays whole even as a stub", () => {
    const whole = "x".repeat(2_048);
    expect(fitCard(whole, stub, keptAt("/unused"))).toBe(whole);
  });
});

describe("the file that keeps a whole card", () => {
  const roots: string[] = [];
  afterEach(() => {
    for (const root of roots.splice(0)) rmSync(root, { recursive: true, force: true });
  });
  const newRoot = (): string => {
    const root = mkdtempSync(join(tmpdir(), "card-room-test-"));
    roots.push(root);
    return root;
  };

  test("holds the card under the session and the event, with names that stay in the directory", () => {
    const root = newRoot();
    const file = saveWholeCard(root, "../s/1", "../../e:1", "whole");
    expect(dirname(file)).not.toBe(root);
    expect(readFileSync(file, "utf8")).toBe("whole");
    expect(dirname(dirname(file))).toBe(root);
  });

  test("different session and event IDs that sanitize alike keep separate cards", () => {
    const root = newRoot();
    const first = saveWholeCard(root, "s/1", "e/1", "first");
    const along = saveWholeCard(root, "s/1", "e_1", "also first session");
    const other = saveWholeCard(root, "s_1", "e_1", "second session");
    expect(new Set([first, along, other]).size).toBe(3);
    expect(dirname(along)).not.toBe(dirname(other));
    expect([first, along, other].map((file) => readFileSync(file, "utf8"))).toEqual([
      "first",
      "also first session",
      "second session",
    ]);
  });

  test("refuses a storage directory redirected by a symlink", () => {
    const root = newRoot();
    const outside = newRoot();
    symlinkSync(outside, join(root, "link"));
    symlinkSync(outside, join(root, "s1"));
    expect(() => saveWholeCard(join(root, "link"), "s1", "e1", "private")).toThrow();
    expect(() => saveWholeCard(root, "s1", "e1", "private")).toThrow();
    expect(readdirSync(outside)).toEqual([]);
  });

  test("an older card link cannot redirect a new card write", () => {
    const root = newRoot();
    const outside = join(newRoot(), "elsewhere");
    writeFileSync(outside, "original");
    mkdirSync(join(root, "s1"), { mode: 0o700 });
    symlinkSync(outside, join(root, "s1", "e1.txt"));
    const file = saveWholeCard(root, "s1", "e1", "private");
    expect(readFileSync(outside, "utf8")).toBe("original");
    expect(readFileSync(file, "utf8")).toBe("private");
  });

  test("prunes past a foreign entry without losing the card just saved", () => {
    const root = newRoot();
    const session = join(root, "s1");
    mkdirSync(session, { mode: 0o700 });
    const foreign = join(session, "foreign.txt");
    mkdirSync(foreign);
    const older = new Date(Date.now() - 48 * 60 * 60_000);
    for (let n = 0; n < 65; n += 1) {
      const file = join(session, `old-${n}.txt`);
      writeFileSync(file, "old");
      utimesSync(file, older, older);
    }
    const file = saveWholeCard(root, "s1", "e1", "new", 1);
    expect(readFileSync(file, "utf8")).toBe("new");
    expect(readdirSync(session).sort()).toEqual([basename(file), "foreign.txt"]);
  });

  test("keeps only the newest files of a session", () => {
    const root = newRoot();
    const anotherSession = saveWholeCard(root, "s2", "other", "other");
    for (let n = 0; n < 75; n += 1) {
      const file = saveWholeCard(root, "s1", `e-${String(n).padStart(3, "0")}`, "whole", 10);
      utimesSync(file, n, n);
    }
    const left = readdirSync(join(root, "s1"))
      .sort()
      .map((name) => name.split("~")[0]);
    expect(left).toEqual([
      "e-065",
      "e-066",
      "e-067",
      "e-068",
      "e-069",
      "e-070",
      "e-071",
      "e-072",
      "e-073",
      "e-074",
    ]);
    expect(readFileSync(anotherSession, "utf8")).toBe("other");
  });

  test("a burst cannot prune a card linked from a recent stub", () => {
    const root = newRoot();
    const first = saveWholeCard(root, "s1", "oldest-in-burst", "read this", 1);
    const hourAgo = new Date(Date.now() - 60 * 60_000);
    utimesSync(first, hourAgo, hourAgo);
    for (let n = 0; n < 65; n += 1) saveWholeCard(root, "s1", `e-${n}`, "later", 1);
    expect(readFileSync(first, "utf8")).toBe("read this");
  });

  test("the size cap prunes the oldest eligible card even below the count limit", () => {
    const root = newRoot();
    const oldest = saveWholeCard(root, "s1", "older", "old");
    const old = saveWholeCard(root, "s1", "old", "old");
    const twoDaysAgo = new Date(Date.now() - 2 * 24 * 60 * 60_000);
    const threeDaysAgo = new Date(Date.now() - 3 * 24 * 60 * 60_000);
    truncateSync(oldest, 40 * 1024 * 1024);
    truncateSync(old, 40 * 1024 * 1024);
    utimesSync(oldest, threeDaysAgo, threeDaysAgo);
    utimesSync(old, twoDaysAgo, twoDaysAgo);
    saveWholeCard(root, "s1", "recent", "recent");
    expect(existsSync(oldest)).toBe(false);
    expect(existsSync(old)).toBe(true);
  });

  test("saving a card removes an expired session and keeps one with a recent card", () => {
    const root = newRoot();
    const oldest = new Date(Date.now() - 8 * 24 * 60 * 60_000);
    for (const session of ["abandoned", "active"]) {
      const directory = join(root, session);
      mkdirSync(directory, { mode: 0o700 });
      const file = join(directory, "older.txt");
      writeFileSync(file, "older");
      utimesSync(file, oldest, oldest);
      if (session === "active") writeFileSync(join(directory, "newer.txt"), "newer");
    }
    saveWholeCard(root, "current", "first", "recent");
    expect(existsSync(join(root, "abandoned"))).toBe(false);
    expect(existsSync(join(root, "active", "newer.txt"))).toBe(true);
  });

  const freshSession = (root: string, sizes: readonly number[]): string => {
    const directory = join(root, "s1");
    mkdirSync(directory, { mode: 0o700 });
    sizes.forEach((size, n) => {
      const file = join(directory, `fresh-${n}.txt`);
      writeFileSync(file, "", { mode: 0o600 });
      truncateSync(file, size);
    });
    return directory;
  };

  test("a session holds at most 2,048 fresh cards and writes nothing past them", () => {
    const root = newRoot();
    const directory = freshSession(root, Array(2_047).fill(1));
    const last = saveWholeCard(root, "s1", "e-last", "whole");
    expect(readFileSync(last, "utf8")).toBe("whole");
    expect(() => saveWholeCard(root, "s1", "e-over", "over")).toThrow(
      "the Envoy card store of this session is full, so the whole card of event e-over was not saved"
    );
    expect(readdirSync(directory)).toHaveLength(2_048);
  });

  test("a session holds at most 256 MiB of fresh cards and writes nothing past them", () => {
    const root = newRoot();
    const mebibytes64 = 64 * 1024 * 1024;
    const directory = freshSession(root, [mebibytes64, mebibytes64, mebibytes64, mebibytes64 - 5]);
    const last = saveWholeCard(root, "s1", "e-last", "whole");
    expect(readFileSync(last, "utf8")).toBe("whole");
    expect(() => saveWholeCard(root, "s1", "e-over", "x")).toThrow(
      /card store of this session is full/
    );
    expect(readdirSync(directory)).toHaveLength(5);
  });

  test("the same event saved again with the same words reuses its saved copy, also in a full store", () => {
    const root = newRoot();
    const directory = freshSession(root, Array(2_047).fill(1));
    const first = saveWholeCard(root, "s1", "e1", "same words");
    const hourAgo = new Date(Date.now() - 60 * 60_000);
    utimesSync(first, hourAgo, hourAgo);
    expect(saveWholeCard(root, "s1", "e1", "same words")).toBe(first);
    expect(readdirSync(directory)).toHaveLength(2_048);
    expect(statSync(first).mtimeMs).toBeGreaterThan(hourAgo.getTime() + 30 * 60_000);
    expect(() => saveWholeCard(root, "s1", "e1", "other words")).toThrow(/full/);
  });

  test("the same words of another event, or other words of the same event, get a file of their own", () => {
    const root = newRoot();
    const first = saveWholeCard(root, "s1", "e1", "same words");
    const otherWords = saveWholeCard(root, "s1", "e1", "other words");
    const otherEvent = saveWholeCard(root, "s1", "e2", "same words");
    expect(new Set([first, otherWords, otherEvent]).size).toBe(3);
    expect(readFileSync(otherWords, "utf8")).toBe("other words");
  });

  test("a stub whose session store is full says so and names the event", () => {
    const root = newRoot();
    freshSession(root, Array(2_048).fill(1));
    const saves = (text: string) => saveWholeCard(root, "s1", "gh-7", text);
    const referenced = fitCard(rows(5_000), cardForm(CARD_MAX_BYTES + 1), saves, {
      eventId: "gh-7",
      topic: "github.pr",
    });
    expect(Buffer.byteLength(referenced)).toBeLessThanOrEqual(STUB_BYTES);
    expect(referenced).toContain(
      "the whole card of event gh-7 was not saved because the Envoy card store of this session is full"
    );
    const plain = textOf(fitCard(rows(5_000), cardForm(CARD_MAX_BYTES + 1), saves));
    expect(plain).toEndWith(
      "the whole card of event gh-7 was not saved because the Envoy card store of this session is full]"
    );
  });

  test("the newest-512 rule prunes event cards and never an agent message's card", () => {
    const root = newRoot();
    const words = `the agent's message\n${rows(2_000)}`;
    const message = saveWholeCard(root, "s1", "m1", words, undefined, "message");
    const threeDaysAgo = new Date(Date.now() - 3 * 24 * 60 * 60_000);
    const twoDaysAgo = new Date(Date.now() - 2 * 24 * 60 * 60_000);
    utimesSync(message, threeDaysAgo, threeDaysAgo);
    for (let n = 0; n < 520; n += 1) {
      const file = saveWholeCard(root, "s1", `e-${n}`, "event");
      utimesSync(file, twoDaysAgo, twoDaysAgo);
    }
    expect(readFileSync(message, "utf8")).toBe(words);
    expect(readdirSync(join(root, "s1"))).toHaveLength(512);
  });

  test("the 64 MiB trim prunes event cards and never an agent message's card", () => {
    const root = newRoot();
    const message = saveWholeCard(root, "s1", "m1", "the agent's message", undefined, "message");
    const first = saveWholeCard(root, "s1", "e-1", "event");
    const second = saveWholeCard(root, "s1", "e-2", "event");
    truncateSync(first, 40 * 1024 * 1024);
    truncateSync(second, 40 * 1024 * 1024);
    const fiveDaysAgo = new Date(Date.now() - 5 * 24 * 60 * 60_000);
    const threeDaysAgo = new Date(Date.now() - 3 * 24 * 60 * 60_000);
    utimesSync(message, fiveDaysAgo, fiveDaysAgo);
    utimesSync(first, threeDaysAgo, threeDaysAgo);
    utimesSync(second, threeDaysAgo, threeDaysAgo);
    saveWholeCard(root, "s1", "e-3", "event");
    expect(readFileSync(message, "utf8")).toBe("the agent's message");
    expect([first, second].filter((file) => existsSync(file))).toHaveLength(1);
  });

  test("a store full of agent messages refuses a save rather than delete one", () => {
    const root = newRoot();
    const message = saveWholeCard(root, "s1", "m-0", "words", undefined, "message");
    const twoDaysAgo = new Date(Date.now() - 2 * 24 * 60 * 60_000);
    const copies = Array.from({ length: 2_047 }, (_, n) =>
      join(dirname(message), basename(message).replace("m-0", `m-${n + 1}`))
    );
    for (const file of [message, ...copies]) {
      if (file !== message) writeFileSync(file, "words", { mode: 0o600 });
      utimesSync(file, twoDaysAgo, twoDaysAgo);
    }
    expect(() => saveWholeCard(root, "s1", "e-new", "event")).toThrow(
      /card store of this session is full/
    );
    expect(readdirSync(dirname(message))).toHaveLength(2_048);
    expect(saveWholeCard(root, "s1", "m-0", "words", undefined, "message")).toBe(message);
    expect(() => saveWholeCard(root, "s1", "m-new", "more words", undefined, "message")).toThrow(
      /card store of this session is full/
    );
    expect(readdirSync(dirname(message))).toHaveLength(2_048);
  });

  test("an agent message takes the room of the oldest event cards of any age in a full store", () => {
    const root = newRoot();
    const directory = freshSession(root, Array(2_048).fill(1));
    const words = `the agent's message\n${rows(2_000)}`;
    expect(Buffer.byteLength(words)).toBeGreaterThan(CARD_MAX_BYTES);
    const message = saveWholeCard(root, "s1", "m1", words, undefined, "message");
    expect(readFileSync(message, "utf8")).toBe(words);
    expect(readdirSync(directory)).toHaveLength(2_048);
    expect(existsSync(join(directory, "fresh-0.txt"))).toBe(false);
  });

  test("an agent message takes the room of fresh event cards in a store full by size", () => {
    const root = newRoot();
    const mebibytes64 = 64 * 1024 * 1024;
    const directory = freshSession(root, [mebibytes64, mebibytes64, mebibytes64, mebibytes64]);
    const words = `the agent's message\n${rows(2_000)}`;
    const message = saveWholeCard(root, "s1", "m1", words, undefined, "message");
    expect(readFileSync(message, "utf8")).toBe(words);
    expect(readdirSync(directory)).toHaveLength(4);
  });

  test("a message that event cards cannot make room for removes no event card and is refused", () => {
    const root = newRoot();
    const mebibytes64 = 64 * 1024 * 1024;
    const messages = [1, 2, 3, 4].map((n) =>
      saveWholeCard(root, "s1", `m-${n}`, `words ${n}`, undefined, "message")
    );
    messages.forEach((file, n) => {
      truncateSync(file, n === 3 ? mebibytes64 - 33 * 1024 : mebibytes64);
    });
    const event = saveWholeCard(root, "s1", "e-1", "e".repeat(1_024));
    expect(() =>
      saveWholeCard(root, "s1", "m-new", "m".repeat(70_000), undefined, "message")
    ).toThrow(/card store of this session is full/);
    expect(readFileSync(event, "utf8")).toBe("e".repeat(1_024));
    expect(readdirSync(join(root, "s1"))).toHaveLength(5);
  });

  test("an agent message older than 7 days goes on its own, so a store of aged messages takes new cards", () => {
    const root = newRoot();
    const recent = saveWholeCard(root, "s1", "m-0", "recent words", undefined, "message");
    const eightDaysAgo = new Date(Date.now() - 8 * 24 * 60 * 60_000);
    for (let n = 1; n <= 2_047; n += 1) {
      const file = join(dirname(recent), basename(recent).replace("m-0", `m-${n}`));
      writeFileSync(file, "aged words", { mode: 0o600 });
      utimesSync(file, eightDaysAgo, eightDaysAgo);
    }
    const event = saveWholeCard(root, "s1", "e-new", "event");
    expect(readFileSync(event, "utf8")).toBe("event");
    expect(readFileSync(recent, "utf8")).toBe("recent words");
    expect(readdirSync(dirname(recent)).length).toBeLessThanOrEqual(KEPT_CARDS_PER_SESSION);
  });

  test("an aged agent message goes only after the event cards past 24 hours", () => {
    const root = newRoot();
    const message = saveWholeCard(root, "s1", "m-1", "aged words", undefined, "message");
    const event = saveWholeCard(root, "s1", "e-1", "event");
    const eightDaysAgo = new Date(Date.now() - 8 * 24 * 60 * 60_000);
    const twoDaysAgo = new Date(Date.now() - 2 * 24 * 60 * 60_000);
    utimesSync(message, eightDaysAgo, eightDaysAgo);
    utimesSync(event, twoDaysAgo, twoDaysAgo);
    saveWholeCard(root, "s1", "e-2", "event", 2);
    expect(existsSync(event)).toBe(false);
    expect(readFileSync(message, "utf8")).toBe("aged words");
  });

  test("an agent message and an event card with the same id and words keep separate files", () => {
    const root = newRoot();
    const event = saveWholeCard(root, "s1", "x1", "same words");
    const message = saveWholeCard(root, "s1", "x1", "same words", undefined, "message");
    expect(message).not.toBe(event);
    expect(saveWholeCard(root, "s1", "x1", "same words")).toBe(event);
    expect(saveWholeCard(root, "s1", "x1", "same words", undefined, "message")).toBe(message);
  });
});
