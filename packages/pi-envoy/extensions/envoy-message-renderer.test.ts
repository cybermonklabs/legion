import { describe, expect, test } from "bun:test";
import { renderInbound } from "@legion/envoy-client/delivery";
import type { MessageRenderer, MessageRendererTheme } from "@legion/pi-shared/pi-types";
import { registerEnvoyMessageRenderer } from "./envoy-message-renderer";

const SESSION = "01a01111-2222-7333-4444-555555555555";
const PEER = "01a0cccc-dddd-7eee-ffff-0123456789ab";

const GLYPHS = {
  topLeft: "+",
  topRight: "+",
  bottomLeft: "+",
  bottomRight: "+",
  horizontal: "-",
  vertical: "|",
};

/** A theme that adds no colour, so a row reads the card's characters alone. */
const theme: MessageRendererTheme = {
  fg: (_color, text) => text,
  bold: (text) => text,
  boxRound: GLYPHS,
};

function renderer(): MessageRenderer {
  let registered: MessageRenderer | undefined;
  registerEnvoyMessageRenderer({
    registerMessageRenderer: (customType, render) => {
      if (customType === "envoy-message") registered = render;
    },
  });
  if (registered === undefined) throw new Error("envoy-message renderer was not registered");
  return registered;
}

/**
 * The rows of the card's text as a terminal 200 columns wide draws it, collapsed or expanded,
 * each without the box's border and indent: from the card's first line, `envoy:`, to its last
 * row before the box's bottom padding.
 */
function textRows(content: string, expanded: boolean): string[] {
  const component = renderer()({ customType: "envoy-message", content }, { expanded }, theme);
  if (component === undefined) throw new Error("renderer returned no component");
  const rows = component
    .render(200)
    .map((line) => Bun.stripANSI(line).replace(/^\|/, "").replace(/\|$/, "").trim());
  const from = rows.indexOf("envoy:");
  let to = rows.length;
  while (to > from && (rows[to - 1] === "" || rows[to - 1]?.startsWith("+") === true)) to -= 1;
  return rows.slice(from, to);
}

/** `content`'s lines as `textRows` reads them. */
function trimmed(lines: readonly string[]): string[] {
  return lines.map((line) => line.trim());
}

function card(fields: Record<string, unknown>): string {
  return renderInbound(
    JSON.stringify({
      event_id: "event-1",
      source: "agent",
      source_event_id: "agent.event-1",
      topic: `notifications.agent.${SESSION}`,
      dedupe_key: "agent.event-1",
      issued_at: Date.parse("2026-11-22T13:30:50Z"),
      payload_summary: "message",
      trace_id: "trace-1",
      ...fields,
    }),
    SESSION
  ).content;
}

/** A person's message to the session through Dispatch's message route, as its card shows it:
 *  measured on 2026-11-22 in production, the card ended in `…` and its body showed only after
 *  Ctrl+O (dispatch://INFRA-5271, R2). */
function dispatchMessage(body: string): string {
  const actor = { id: "alice", kind: "user" };
  return card({
    source: "dispatch",
    dedupe_key: "send-1",
    payload: JSON.stringify({
      event: {
        actor,
        issue_key: null,
        payload: {
          author: actor,
          body,
          created_at: "2026-11-22T13:30:50Z",
          deliveries: [],
          id: "9d4bfad6-0000-4000-8000-000000000000",
          in_reply_to: null,
          issue_key: null,
          target: `session:${SESSION}`,
        },
        type: "message.created",
      },
      delivery: { attempt: 1, mode: "steer" },
    }),
    payload_summary: body,
  });
}

/** An agent's message whose sender holds a role, so the card carries both reply hints. */
function roleHolderMessage(payload: string): string {
  return card({
    source_session: PEER,
    sender: { session_id: PEER, title: "Reviewer", roles: ["legion-reviewer"] },
    payload,
  });
}

describe("a collapsed envoy-message card", () => {
  test("shows the text of a message sent through Dispatch's message route", () => {
    const body = "Reply with the single word fromweb and nothing else.";
    const lines = dispatchMessage(body).split("\n");
    const at = lines.indexOf(`      body: ${body}`);
    // The header of such a card is longer than the fold, which is how the body was folded away.
    expect(at).toBeGreaterThan(12);

    expect(textRows(lines.join("\n"), false)).toEqual([
      ...trimmed(lines.slice(0, 12)),
      "…",
      `body: ${body}`,
      ...(at < lines.length - 1 ? ["…"] : []),
    ]);
  });

  test("shows both changes from a controller feed when the card is folded", () => {
    const content = card({
      source: "dispatch",
      payload: JSON.stringify({
        id: 42,
        type: "controller.feed",
        issue_key: null,
        project: "CORE",
        notify: true,
        actor: { kind: "system", id: "controller-feed" },
        payload: {
          project: "CORE",
          write: {
            event_type: "issue.created",
            event_id: 41,
            actor: { kind: "user", id: "alice" },
          },
          changes: [
            { kind: "created", issue: "CORE-1", title: "Release the guide" },
            { kind: "membership", issue: "CORE-1", priority: "documentation" },
          ],
          text: "Created CORE-1: Release the guide\nCORE-1 now serves documentation.",
        },
      }),
    });
    const words = content.split("\n").find((line) => line.startsWith("      text:"));
    expect(words).toContain("Created CORE-1: Release the guide");
    expect(words).toContain("CORE-1 now serves documentation.");
    expect(textRows(content, false)).toContain(words?.trim());
  });

  test("shows the text of an agent's message whose sender holds a role", () => {
    const lines = roleHolderMessage("The review is done: two findings.").split("\n");
    const at = lines.indexOf('  message: "The review is done: two findings."');
    expect(at).toBeGreaterThan(12);

    expect(textRows(lines.join("\n"), false)).toEqual([
      ...trimmed(lines.slice(0, 12)),
      "…",
      'message: "The review is done: two findings."',
      ...(at < lines.length - 1 ? ["…"] : []),
    ]);
  });

  // An agent's message whose summary is not its head writes the message on line 12, right after
  // the twelve lines above the fold: no line is left out before it, so no `…` stands there.
  test("shows the words with no fold before them when they are the line right after the fold", () => {
    const lines = card({ source_session: PEER, payload: "Both findings are fixed." }).split("\n");
    expect(lines.indexOf("  message: Both findings are fixed.")).toBe(12);
    expect(lines).toHaveLength(13);

    expect(textRows(lines.join("\n"), false)).toEqual(trimmed(lines));
  });

  test("folds a long card that carries no words of a sender at the fold alone", () => {
    const lines = roleHolderMessage(JSON.stringify({ step: 3, done: false })).split("\n");
    expect(lines.length).toBeGreaterThan(12);

    expect(textRows(lines.join("\n"), false)).toEqual([...trimmed(lines.slice(0, 12)), "…"]);
  });

  test("shows a short card whole, and an expanded card whole", () => {
    const short = card({ source_session: PEER, payload_summary: "Status only." });
    expect(short.split("\n").length).toBeLessThanOrEqual(12);
    expect(textRows(short, false)).toEqual(trimmed(short.split("\n")));

    const long = dispatchMessage("Ship it?");
    expect(textRows(long, true)).toEqual(trimmed(long.split("\n")));
  });
});

describe("an envoy-message card's rows", () => {
  /** The card's rows for `content`, expanded, at `width`, painted with `host`'s theme. */
  function rows(content: string, width: number, host = theme): readonly string[] {
    const card = renderer()({ customType: "envoy-message", content }, { expanded: true }, host);
    if (card === undefined) throw new Error("renderer returned no card");
    return card.render(width);
  }

  /** One text row of a bordered card whose interior is `inner` columns wide. */
  function boxed(text: string, inner: number): string {
    return `|${` ${text}`.padEnd(inner)}|`;
  }

  test("draw a bordered card with the box glyphs of either host's theme", () => {
    const upstream: MessageRendererTheme = {
      fg: theme.fg,
      bold: theme.bold,
      symbols: { box: GLYPHS },
    };
    const expected = [
      `+${"-".repeat(28)}+`,
      boxed("", 28),
      boxed("envoy-message", 28),
      boxed("", 28),
      boxed("envoy:", 28),
      boxed("  summary: hi", 28),
      boxed("", 28),
      `+${"-".repeat(28)}+`,
    ];
    expect(rows("envoy:\n  summary: hi", 30)).toEqual(expected);
    expect(rows("envoy:\n  summary: hi", 30, upstream)).toEqual(expected);
  });

  test("are each exactly the width, breaking inside a word or wide text only where it is wider than a row", () => {
    const content = `${"a".repeat(50)} 漢字漢字漢字漢字漢字漢字 short words`;
    for (const width of [5, 7, 12, 40, 200]) {
      const drawn = rows(content, width);
      expect(drawn.map((row) => Bun.stringWidth(row))).toEqual(drawn.map(() => width));
      const text = drawn
        .slice(1, -1)
        .map((row) => row.slice(1, -1))
        .join("");
      expect(text.replaceAll(" ", "")).toBe(`envoy-message${content.replaceAll(" ", "")}`);
    }
  });

  test("are each exactly the width on a card too narrow for its border, down to one column", () => {
    for (const width of [1, 2, 3, 4]) {
      const drawn = rows("one two three", width);
      expect(drawn.map((row) => Bun.stringWidth(row))).toEqual(drawn.map(() => width));
      expect(drawn.join("").replaceAll(" ", "")).toBe("envoy-messageonetwothree");
    }
  });

  test("start an indented word that fits no row after its indent on the first row, with no blank row before it", () => {
    // At 14 columns the text is 10 wide: the label takes rows 2 and 3, the blank row 4.
    expect(rows("    abcdefgh", 14).slice(5, 7)).toEqual([boxed("abcdefgh", 12), boxed("", 12)]);
  });

  test("are no card at all on a theme with neither host's box glyphs, so the host draws its own", () => {
    const bare = { fg: theme.fg, bold: theme.bold } as unknown as MessageRendererTheme;
    expect(
      renderer()({ customType: "envoy-message", content: "hi" }, { expanded: true }, bare)
    ).toBe(undefined);
  });

  test("break a line at its spaces", () => {
    expect(rows("one two three", 12).slice(5, 7)).toEqual([
      boxed("one two", 10),
      boxed("three", 10),
    ]);
  });

  test("show terminal escapes and control characters as nothing, and a tab as three spaces", () => {
    expect(rows("envoy:\n  message: \x1b[31mred\x1b[0m\tdone\x07", 30)[5]).toBe(
      boxed("  message: red   done", 28)
    );
  });
});
