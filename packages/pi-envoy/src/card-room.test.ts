import { afterEach, describe, expect, test } from "bun:test";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  symlinkSync,
  truncateSync,
  utimesSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { basename, dirname, join } from "node:path";
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity";
import type { ContentBlock } from "@legion/pi-shared/pi-types";
import {
  CARD_MAX_BYTES,
  type CardContent,
  cardBytes,
  cardForm,
  eventCardForm,
  fitCard,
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
});
