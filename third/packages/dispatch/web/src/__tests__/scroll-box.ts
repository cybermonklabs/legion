import { spyOn } from "bun:test";
import { act } from "@testing-library/react";

export interface WatchedScroll {
  readonly element: Element | null;
  readonly how: "scrollBy" | "scrollIntoView" | "scrollLeft" | "scrollTo" | "scrollTop";
  readonly with: readonly unknown[];
}

export function watchScrolls(note: (scroll: WatchedScroll) => void): () => void {
  const onElement = (how: WatchedScroll["how"]) =>
    function (this: Element, ...args: unknown[]): void {
      note({ element: this, how, with: args });
    };
  const spies = [
    spyOn(Element.prototype, "scrollBy").mockImplementation(onElement("scrollBy")),
    spyOn(Element.prototype, "scrollIntoView").mockImplementation(onElement("scrollIntoView")),
    spyOn(Element.prototype, "scrollTo").mockImplementation(onElement("scrollTo")),
    spyOn(window, "scrollBy").mockImplementation((...args: unknown[]) =>
      note({ element: null, how: "scrollBy", with: args })
    ),
    spyOn(window, "scrollTo").mockImplementation((...args: unknown[]) =>
      note({ element: null, how: "scrollTo", with: args })
    ),
  ];
  const written = (["scrollLeft", "scrollTop"] as const).map((how) => {
    const real = Object.getOwnPropertyDescriptor(Element.prototype, how);
    Object.defineProperty(Element.prototype, how, {
      configurable: true,
      get(this: Element) {
        return real?.get?.call(this);
      },
      set(this: Element, value: number) {
        note({ element: this, how, with: [value] });
        real?.set?.call(this, value);
      },
    });
    return [how, real] as const;
  });
  const root = document.documentElement;
  const port = Object.getOwnPropertyDescriptor(root, "clientHeight");
  Object.defineProperty(root, "clientHeight", {
    configurable: true,
    get: () => window.innerHeight,
  });
  return () => {
    for (const spy of spies) spy.mockRestore();
    for (const [how, real] of written) {
      if (real !== undefined) Object.defineProperty(Element.prototype, how, real);
    }
    if (port === undefined) Reflect.deleteProperty(root, "clientHeight");
    else Object.defineProperty(root, "clientHeight", port);
  };
}

export interface ScrollBox {
  client: number;
  scroll: number;
}

export function layOutScrollBox(element: HTMLElement, box: ScrollBox): void {
  let left = 0;
  Object.defineProperties(element, {
    clientWidth: { configurable: true, get: () => box.client },
    scrollLeft: {
      configurable: true,
      get: () => left,
      set: (value: number) => {
        left = Math.min(Math.max(value, 0), Math.max(box.scroll - box.client, 0));
      },
    },
    scrollWidth: { configurable: true, get: () => box.scroll },
  });
}

const WINDOW_SCROLL_END_MS = 150;

export async function endWindowScroll(): Promise<void> {
  await act(() => {
    const { promise, resolve } = Promise.withResolvers<void>();
    setTimeout(resolve, WINDOW_SCROLL_END_MS + 50);
    return promise;
  });
}

type Placed = [element: Element, top: number, height: number];

export function layOutPanel(panel: HTMLElement, holds: number, placed: Placed[], at = 100): void {
  const shown = 198;
  let scrolled = 0;
  Object.defineProperties(panel, {
    clientHeight: { configurable: true, get: () => shown },
    clientTop: { configurable: true, get: () => 1 },
    scrollTop: {
      configurable: true,
      get: () => scrolled,
      set: (value: number) => {
        scrolled = Math.min(Math.max(value, 0), holds - shown);
      },
    },
  });
  panel.getBoundingClientRect = () => new DOMRect(0, at, 256, 200);
  for (const [element, top, height] of placed) {
    element.getBoundingClientRect = () => new DOMRect(9, at + 1 + top - scrolled, 238, height);
  }
}

export function stacked(controls: Element[]): Placed[] {
  return controls.map((control, index) => [control, 8 + 52 * index, 44]);
}

export interface ResizeControl {
  readonly observed: () => readonly Element[];
  readonly live: () => number;
  readonly resize: (target?: Element) => void;
  readonly restore: () => void;
}

export function installResizeObserver(): ResizeControl {
  const original = globalThis.ResizeObserver;
  const live = new Set<ObserverStub>();

  class ObserverStub implements ResizeObserver {
    readonly targets: Element[] = [];
    readonly callback: ResizeObserverCallback;

    constructor(callback: ResizeObserverCallback) {
      this.callback = callback;
      live.add(this);
    }

    disconnect(): void {
      this.targets.length = 0;
      live.delete(this);
    }

    observe(target: Element): void {
      if (!this.targets.includes(target)) this.targets.push(target);
      live.add(this);
    }

    unobserve(target: Element): void {
      const at = this.targets.indexOf(target);
      if (at !== -1) this.targets.splice(at, 1);
    }
  }

  globalThis.ResizeObserver = ObserverStub;
  return {
    live: () => live.size,
    observed: () => [...live].flatMap((observer) => observer.targets),
    resize: (target?: Element) => {
      act(() => {
        for (const observer of [...live]) {
          if (target === undefined || observer.targets.includes(target)) {
            observer.callback([], observer);
          }
        }
      });
    },
    restore: () => {
      globalThis.ResizeObserver = original;
    },
  };
}
