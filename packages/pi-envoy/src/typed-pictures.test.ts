import { describe, expect, test } from "bun:test";
import { PICTURES_SHOWN_MAX_BYTES } from "@legion/envoy-client/dispatch-pictures";
import type { ImageContent } from "@legion/pi-shared/pi-types";
import { TypedPictures } from "./typed-pictures";

const png = (data: string): ImageContent => ({ data, mimeType: "image/png", type: "image" });

const tagged = (tag: string) => ({ content: "Look", role: "user", tag, timestamp: 10 });

describe("a typed turn's pictures", () => {
  test("are handed to inputs with their text in send order, each turn's once", () => {
    const pictures = new TypedPictures();
    pictures.admit("m-1", {
      addresses: ["a1"],
      body: "Look",
      images: [png("one")],
      sessionID: "s1",
    });
    pictures.admit("m-2", {
      addresses: ["a2"],
      body: "Look",
      images: [png("two")],
      sessionID: "s1",
    });

    expect(pictures.handOver("other text")).toBeUndefined();
    expect(pictures.handOver("Look")).toEqual([png("one")]);
    expect(pictures.handOver("Look")).toEqual([png("two")]);
    expect(pictures.handOver("Look")).toBeUndefined();
  });

  test("count shown once their handed turn's message starts", () => {
    const pictures = new TypedPictures();
    pictures.admit("m-1", {
      addresses: ["a1"],
      body: "Look",
      images: [png("one")],
      sessionID: "s1",
    });
    pictures.handOver("Look");

    expect(pictures.started({ content: "Look", role: "user", timestamp: 10 })).toBeUndefined();
    expect(pictures.started(tagged("m-other"))).toBeUndefined();
    expect(pictures.started(tagged("m-1"))).toEqual(["a1"]);
    expect(pictures.started(tagged("m-1"))).toBeUndefined();
  });

  test("never count shown for a turn whose message started without them", () => {
    const pictures = new TypedPictures();
    pictures.admit("m-1", {
      addresses: ["a1"],
      body: "Look",
      images: [png("one")],
      sessionID: "s1",
    });

    expect(pictures.started(tagged("m-1"))).toBeUndefined();
    expect(pictures.handOver("Look")).toBeUndefined();
  });

  test("withdrawn, are handed to no input and count shown for no message", () => {
    const pictures = new TypedPictures();
    pictures.admit("m-1", {
      addresses: ["a1"],
      body: "Look",
      images: [png("one")],
      sessionID: "s1",
    });
    pictures.admit("m-2", {
      addresses: ["a2"],
      body: "Look",
      images: [png("two")],
      sessionID: "s1",
    });
    pictures.withdraw("m-1");

    expect(pictures.handOver("Look")).toEqual([png("two")]);
    expect(pictures.started(tagged("m-1"))).toBeUndefined();
  });

  test("never handed over are released once the input has passed every handler", () => {
    const pictures = new TypedPictures();
    pictures.admit("m-rewritten", {
      addresses: ["a1"],
      body: "Look",
      images: [png("one")],
      sessionID: "s1",
    });
    pictures.admit("m-handed", {
      addresses: ["a2"],
      body: "Other",
      images: [png("two")],
      sessionID: "s1",
    });
    pictures.handOver("Other");
    pictures.inputPassed("m-rewritten");
    pictures.inputPassed("m-handed");

    expect(pictures.handOver("Look")).toBeUndefined();
    expect(pictures.started(tagged("m-rewritten"))).toBeUndefined();
    expect(pictures.started(tagged("m-handed"))).toEqual(["a2"]);
  });

  test("drop pictures from the previous session even before handoff", () => {
    const pictures = new TypedPictures();
    pictures.admit("m-handed", {
      addresses: ["a1"],
      body: "Old",
      images: [png("one")],
      sessionID: "s1",
    });
    pictures.admit("m-waiting", {
      addresses: ["a2"],
      body: "Waiting",
      images: [png("two")],
      sessionID: "s1",
    });
    pictures.handOver("Old");
    pictures.dropOtherSessions("s2");

    expect(pictures.started(tagged("m-handed"))).toBeUndefined();
    expect(pictures.handOver("Waiting")).toBeUndefined();
    expect(pictures.started(tagged("m-waiting"))).toBeUndefined();
  });

  test("count shown when their handed turn's message starts after its relay or input closed in the same session", () => {
    const pictures = new TypedPictures();
    const closed = new AbortController();
    pictures.admit("m-1", {
      addresses: ["a1"],
      body: "Look",
      closed: closed.signal,
      images: [png("one")],
      sessionID: "s1",
    });
    pictures.handOver("Look");
    closed.abort();
    pictures.dropOtherSessions("s1");

    expect(pictures.started(tagged("m-1"))).toEqual(["a1"]);
  });

  test("keep the addresses of at most 256 handed turns whose messages have not started, dropping the oldest", () => {
    const pictures = new TypedPictures();
    for (let index = 0; index <= 256; index++) {
      pictures.admit(`m-${index}`, {
        addresses: [`a${index}`],
        body: `Look ${index}`,
        images: [png("one")],
        sessionID: "s1",
      });
      expect(pictures.handOver(`Look ${index}`)).toEqual([png("one")]);
    }

    expect(pictures.started(tagged("m-0"))).toBeUndefined();
    expect(pictures.started(tagged("m-1"))).toEqual(["a1"]);
    expect(pictures.started(tagged("m-256"))).toEqual(["a256"]);
  });

  test("release the picture budget as soon as the owning relay or input closes", () => {
    const pictures = new TypedPictures();
    const closed = new AbortController();
    const images = [png("A".repeat(8 * 1024 * 1024))];
    const turn = { addresses: ["a1"], images, sessionID: "s1" };
    pictures.admit("m-1", { ...turn, body: "First", closed: closed.signal });
    closed.abort();

    expect(pictures.handOver("First")?.length).toBeUndefined();
    pictures.admit("m-2", { ...turn, body: "Second" });
    expect(pictures.handOver("Second")).toEqual(images);
  });

  test("admit only as much pending text and image data as fits in 16 MiB", () => {
    const pictures = new TypedPictures();
    const data = png("A".repeat(8 * 1024 * 1024));
    const turn = { addresses: ["a1"], images: [data], sessionID: "s1" };
    try {
      pictures.admit("m-1", { ...turn, body: "First" });
      pictures.admit("m-2", { ...turn, body: "Second" });
      expect(pictures.handOver("Second")?.length).toBeUndefined();
      expect(pictures.handOver("First")).toEqual(turn.images);

      pictures.admit("m-3", { ...turn, body: "Third" });
      expect(pictures.handOver("Third")).toEqual(turn.images);
      expect(pictures.started(tagged("m-1"))).toEqual(turn.addresses);
    } finally {
      pictures.dropOtherSessions("s2");
    }
  });

  test("name why they were refused: a closed input or a full queue", () => {
    const pictures = new TypedPictures();
    const closed = new AbortController();
    closed.abort();
    const turn = { addresses: ["a1"], body: "Look", images: [png("one")], sessionID: "s1" };
    expect(pictures.admit("m-1", { ...turn, closed: closed.signal })).toBe("closed");
    const big = png("A".repeat(17 * 1024 * 1024));
    expect(pictures.admit("m-2", { ...turn, images: [big] })).toBe("full");
    expect(pictures.admit("m-3", turn)).toBe("admitted");
  });

  test("admit one turn that holds the most picture data one read returns", () => {
    const pictures = new TypedPictures();
    const data = png("A".repeat(Math.ceil(PICTURES_SHOWN_MAX_BYTES / 3) * 4));
    const turn = { addresses: ["a1"], body: "Look", images: [data], sessionID: "s1" };
    expect(pictures.admit("m-1", turn)).toBe("admitted");
  });
});
