import { Window } from "happy-dom";

export async function withDomWindow<T>(run: (window: Window) => Promise<T> | T): Promise<T> {
  const window = new Window();
  const previous = (["document", "window", "KeyboardEvent"] as const).map(
    (key) => [key, Object.getOwnPropertyDescriptor(globalThis, key)] as const
  );
  Object.assign(globalThis, {
    document: window.document,
    window,
    KeyboardEvent: window.KeyboardEvent,
  });
  try {
    return await run(window);
  } finally {
    for (const [key, descriptor] of previous) {
      if (descriptor === undefined) Reflect.deleteProperty(globalThis, key);
      else Object.defineProperty(globalThis, key, descriptor);
    }
    await window.happyDOM.close();
  }
}
