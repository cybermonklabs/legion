import assert from "node:assert/strict";
import { closeSync, readSync } from "node:fs";
import { dlopen } from "bun:ffi";

export const managedFiles = ["config.toml", "requirements.toml", "managed_config.toml"];
const events = {
  MODIFY: 0x2,
  ATTRIB: 0x4,
  CLOSE_WRITE: 0x8,
  MOVED_FROM: 0x40,
  MOVED_TO: 0x80,
  CREATE: 0x100,
  DELETE: 0x200,
  DELETE_SELF: 0x400,
  MOVE_SELF: 0x800,
  UNMOUNT: 0x2000,
  Q_OVERFLOW: 0x4000,
  IGNORED: 0x8000,
};
const invalidated = events.DELETE_SELF | events.MOVE_SELF | events.UNMOUNT | events.Q_OVERFLOW | events.IGNORED;

export function watchManagedFiles(directory: string) {
  const libc = dlopen("libc.so.6", {
    inotify_init1: { args: ["i32"], returns: "i32" },
    inotify_add_watch: { args: ["i32", "ptr", "u32"], returns: "i32" },
  });
  const nonblock = 0x800;
  const cloexec = 0x80000;
  const armedAt = process.hrtime.bigint();
  const fd = libc.symbols.inotify_init1(nonblock | cloexec);
  try {
    assert(fd >= 0, "inotify_init1 failed");
    const mask = Object.values(events).reduce((combined, event) => combined | event, 0);
    assert(libc.symbols.inotify_add_watch(fd, Buffer.from(`${directory}\0`), mask) >= 0, "inotify_add_watch failed");
  } catch (error) {
    if (fd >= 0) closeSync(fd);
    throw error;
  } finally {
    libc.close();
  }

  let changed = false;
  const buffer = Buffer.alloc(16_384);
  return {
    armedAt: armedAt.toString(),
    check() {
      const observed: { name: string; kinds: string[]; observedAt: string }[] = [];
      for (;;) {
        let bytes: number;
        try {
          bytes = readSync(fd, buffer);
        } catch (error) {
          if ((error as NodeJS.ErrnoException).code === "EAGAIN") break;
          throw error;
        }
        assert(bytes > 0, "inotify returned EOF");
        for (let offset = 0; offset < bytes;) {
          const mask = buffer.readUInt32LE(offset + 4);
          const length = buffer.readUInt32LE(offset + 12);
          const name = buffer.subarray(offset + 16, offset + 16 + length).toString().split("\0", 1)[0];
          offset += 16 + length;
          if (!(mask & invalidated) && !managedFiles.includes(name)) continue;
          observed.push({ name, kinds: Object.keys(events).filter((key) => mask & events[key as keyof typeof events]),
            observedAt: process.hrtime.bigint().toString() });
          changed = true;
        }
      }
      return { allowed: !changed, events: observed };
    },
    close: () => closeSync(fd),
  };
}
