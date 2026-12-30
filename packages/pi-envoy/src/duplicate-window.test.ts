import { afterEach, beforeEach, describe, expect, setSystemTime, spyOn, test } from "bun:test";
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts";
import { DuplicateWindow } from "./duplicate-window";

const AT = Date.UTC(2026, 11, 30, 12);
const STEP = DELIVERY_DUPLICATE_WINDOW_MS / 1_000;

let elapsed = 0;
let restoreClock: () => void;
beforeEach(() => {
  elapsed = 0;
  const monotonic = spyOn(performance, "now").mockImplementation(() => elapsed);
  restoreClock = () => monotonic.mockRestore();
});

afterEach(() => {
  restoreClock();
  setSystemTime();
});

describe("a duplicate window", () => {
  test("knows a key until the duplicate window has passed since it was set", () => {
    const window = new DuplicateWindow<string>();
    window.set("m-1#1", "handled");

    elapsed = DELIVERY_DUPLICATE_WINDOW_MS - 1;
    expect(window.get("m-1#1")).toBe("handled");
    expect(window.has("m-1#1")).toBe(true);

    elapsed = DELIVERY_DUPLICATE_WINDOW_MS;
    expect(window.get("m-1#1")).toBeUndefined();
    expect(window.has("m-1#1")).toBe(false);
  });

  test("wall-clock steps do not evict a recent key or preserve it past the elapsed window", () => {
    setSystemTime(new Date(AT));
    const window = new DuplicateWindow<string>();
    window.set("before-jump", "handled");

    setSystemTime(new Date(AT + 2 * DELIVERY_DUPLICATE_WINDOW_MS));
    elapsed = 1;
    expect(window.get("before-jump")).toBe("handled");
    window.set("after-jump", "handled");

    setSystemTime(new Date(AT - DELIVERY_DUPLICATE_WINDOW_MS));
    elapsed = DELIVERY_DUPLICATE_WINDOW_MS;
    expect(window.get("before-jump")).toBeUndefined();
    expect(window.get("after-jump")).toBe("handled");
    elapsed += 1;
    expect(window.get("after-jump")).toBeUndefined();
  });

  test("stays bounded while keys come for longer than the window, and still knows each one inside it", () => {
    const window = new DuplicateWindow<true>();
    for (let index = 0; index < 5_000; index += 1) {
      elapsed = index * STEP;
      window.set(`m-${index}#1`, true);
    }

    expect(window.size).toBe(1_000);
    expect(window.has("m-4000#1")).toBe(true);
    expect(window.has("m-3999#1")).toBe(false);
  });

  test("keeps every ordinary key in a burst over 1,000 until the entire burst expires", () => {
    const window = new DuplicateWindow<number>();
    const burst = 1_024;
    for (let index = 0; index < burst; index += 1) window.set(`key-${index}`, index);

    elapsed = DELIVERY_DUPLICATE_WINDOW_MS - 1;
    expect(window.size).toBe(burst);
    for (let index = 0; index < burst; index += 1) expect(window.get(`key-${index}`)).toBe(index);
    elapsed += 1;
    expect(window.size).toBe(0);
  });

  test("keeps a lasting value however long it waits, and counts the window from the set that ends it", () => {
    const window = new DuplicateWindow<{ ended: boolean }>((mail) => !mail.ended);
    const mail = { ended: false };
    window.set("waiting", mail);
    for (let index = 0; index < 5_000; index += 1) {
      elapsed = (index + 1) * STEP;
      window.set(`m-${index}#1`, { ended: true });
    }

    expect(window.size).toBe(1_001);
    expect(window.get("waiting")).toBe(mail);

    mail.ended = true;
    window.set("waiting", mail);
    elapsed = 5_000 * STEP + DELIVERY_DUPLICATE_WINDOW_MS - 1;
    expect(window.get("waiting")).toBe(mail);
    elapsed += 1;
    expect(window.get("waiting")).toBeUndefined();
  });
});
