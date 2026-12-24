import { test as register } from "bun:test";

export async function test(name: string, fn: () => Promise<void> | void): Promise<void> {
  let failure: unknown;
  let failed = false;
  try {
    await fn();
  } catch (error) {
    failure = error;
    failed = true;
  }
  register(name, () => {
    if (failed) throw failure;
  });
}
