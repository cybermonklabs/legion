import { afterEach, describe, expect, setSystemTime, test } from "bun:test";
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts";
import { DuplicateWindow } from "./duplicate-window";

const AT = Date.UTC(2026, 11, 30, 12);
const STEP = DELIVERY_DUPLICATE_WINDOW_MS / 1_000;

afterEach(() => {
  setSystemTime();
});

describe("a duplicate window", () => {
  test("knows a key until the duplicate window has passed since it was set", () => {
    setSystemTime(new Date(AT));
    const window = new DuplicateWindow<string>();
    window.set("m-1#1", "handled");

    setSystemTime(new Date(AT + DELIVERY_DUPLICATE_WINDOW_MS - 1));
    expect(window.get("m-1#1")).toBe("handled");
    expect(window.has("m-1#1")).toBe(true);

    setSystemTime(new Date(AT + DELIVERY_DUPLICATE_WINDOW_MS));
    expect(window.get("m-1#1")).toBeUndefined();
    expect(window.has("m-1#1")).toBe(false);
  });

  test("stays bounded while keys come for longer than the window, and still knows each one inside it", () => {
    const window = new DuplicateWindow<true>();
    for (let index = 0; index < 5_000; index += 1) {
      setSystemTime(new Date(AT + index * STEP));
      window.set(`m-${index}#1`, true);
    }

    expect(window.size).toBe(1_000);
    expect(window.has("m-4000#1")).toBe(true);
    expect(window.has("m-3999#1")).toBe(false);
  });

  test("keeps a lasting value however long it waits, and counts the window from the set that ends it", () => {
    setSystemTime(new Date(AT));
    const window = new DuplicateWindow<{ ended: boolean }>((mail) => !mail.ended);
    const mail = { ended: false };
    window.set("waiting", mail);
    for (let index = 0; index < 5_000; index += 1) {
      setSystemTime(new Date(AT + (index + 1) * STEP));
      window.set(`m-${index}#1`, { ended: true });
    }

    expect(window.size).toBe(1_001);
    expect(window.get("waiting")).toBe(mail);

    mail.ended = true;
    window.set("waiting", mail);
    setSystemTime(new Date(AT + 5_000 * STEP + DELIVERY_DUPLICATE_WINDOW_MS - 1));
    expect(window.get("waiting")).toBe(mail);
    setSystemTime(new Date(AT + 5_000 * STEP + DELIVERY_DUPLICATE_WINDOW_MS));
    expect(window.get("waiting")).toBeUndefined();
  });
});
