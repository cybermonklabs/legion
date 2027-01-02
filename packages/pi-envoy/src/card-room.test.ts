import { afterEach, describe, expect, test } from "bun:test";
import { existsSync, mkdtempSync, readdirSync, readFileSync, rmSync, utimesSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import type { ContentBlock } from "@legion/pi-shared/pi-types";
import {
  CARD_MAX_BYTES,
  cardBytes,
  cardForm,
  eventCardForm,
  fitCard,
  STUB_BYTES,
  saveWholeCard,
  UNWRITTEN_CARDS_MAX_BYTES,
  WHOLE_CARDS_BYTES,
} from "./card-room";

const rows = (count: number): string =>
  Array.from({ length: count }, (_, row) => `    row ${row}: ${"x".repeat(40)}\n`).join("");

const keptAt = (path: string) => () => path;

describe("the form a card takes", () => {
  test("a card of at most 65,536 bytes stays whole, and a larger one becomes a stub", () => {
    expect(cardForm(CARD_MAX_BYTES)).toEqual({ kind: "whole" });
    expect(cardForm(CARD_MAX_BYTES + 1).kind).toBe("stub");
  });

  test("an event card is whole while the unwritten cards stay within 65,536 bytes, a stub up to 131,072 bytes, and waits past that", () => {
    expect(eventCardForm(CARD_MAX_BYTES, 0)).toEqual({ kind: "whole" });
    expect(eventCardForm(1_000, WHOLE_CARDS_BYTES - 1_000)).toEqual({ kind: "whole" });
    expect(eventCardForm(1_001, WHOLE_CARDS_BYTES - 1_000)?.kind).toBe("stub");
    expect(eventCardForm(50_000, UNWRITTEN_CARDS_MAX_BYTES - STUB_BYTES)?.kind).toBe("stub");
    expect(eventCardForm(50_000, UNWRITTEN_CARDS_MAX_BYTES - STUB_BYTES + 1)).toBeUndefined();
    expect(eventCardForm(100, UNWRITTEN_CARDS_MAX_BYTES - 100)?.kind).toBe("stub");
    expect(eventCardForm(101, UNWRITTEN_CARDS_MAX_BYTES - 100)).toBeUndefined();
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
    const shown = fitCard(card, stub, keptAt("/cards/e-1.txt")) as string;
    expect(Buffer.byteLength(shown)).toBeLessThanOrEqual(STUB_BYTES);
    const footerAt = shown.lastIndexOf("\n") + 1;
    expect(card.startsWith(shown.slice(0, footerAt))).toBe(true);
    expect(shown.slice(footerAt)).toBe(
      `[envoy: card cut to ${Buffer.byteLength(shown.slice(0, footerAt))} of ${Buffer.byteLength(card)} bytes because one card shows at most 65536 bytes; the whole card is in /cards/e-1.txt]`
    );
  });

  test("a card of one long line is cut inside the line at a whole character", () => {
    const card = "é".repeat(50_000);
    const shown = fitCard(card, stub, keptAt("/cards/e-1.txt")) as string;
    expect(Buffer.byteLength(shown)).toBeLessThanOrEqual(STUB_BYTES);
    const head = shown.slice(0, shown.indexOf("\n"));
    expect(head).toMatch(/^é+$/);
    expect(head.length).toBeGreaterThan(500);
  });

  test("a card of blocks keeps its pictures, cuts its text and ends with the footer", () => {
    const picture: ContentBlock = { type: "image", data: "AAAA", mimeType: "image/png" };
    const card: ContentBlock[] = [
      { type: "text", text: rows(3_000) },
      picture,
      { type: "text", text: rows(3_000) },
    ];
    const kept: string[] = [];
    const shown = fitCard(card, stub, (text) => {
      kept.push(text);
      return "/cards/e-1.txt";
    }) as readonly ContentBlock[];
    expect(cardBytes(shown)).toBeLessThanOrEqual(STUB_BYTES);
    expect(shown).toContainEqual(picture);
    expect(shown.at(-1)).toEqual({
      type: "text",
      text: expect.stringContaining("the whole card is in /cards/e-1.txt"),
    });
    expect(kept).toEqual([`${rows(3_000)}\n${rows(3_000)}`]);
  });

  test("a stub whose card could not be kept says so", () => {
    const shown = fitCard(rows(5_000), stub, () => undefined) as string;
    expect(shown).toEndWith("the whole card could not be saved]");
  });

  test("a card of at most 2,048 bytes stays whole even as a stub", () => {
    expect(fitCard("short", stub, keptAt("/unused"))).toBe("short");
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
    expect(file).toBe(join(root, "__s_1", "__.._e_1.txt"));
    expect(readFileSync(file, "utf8")).toBe("whole");
    expect(dirname(dirname(file))).toBe(root);
  });

  test("keeps only the newest files of a session", () => {
    const root = newRoot();
    for (let n = 0; n < 75; n += 1) {
      const file = saveWholeCard(root, "s1", `e-${String(n).padStart(3, "0")}`, "whole", 10);
      utimesSync(file, n, n);
    }
    const left = readdirSync(join(root, "s1")).sort();
    expect(left.length).toBeLessThanOrEqual(10 + 64);
    expect(left.length).toBeGreaterThanOrEqual(10);
    expect(left.at(-1)).toBe("e-074.txt");
    expect(existsSync(join(root, "s1", "e-000.txt"))).toBe(false);
  });
});
