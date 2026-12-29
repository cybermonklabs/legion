import { describe, expect, test } from "bun:test";
import { isDescendantOf, processExists, readPpid } from "./peer-check";
import { parseDarwinXucred, parseLinuxUcred } from "./peercred";

describe("readPpid", () => {
  test("returns a positive number for the current process", () => {
    const ppid = readPpid(process.pid);
    expect(ppid).toBeGreaterThan(0);
  });

  test("returns undefined for a non-existent process", () => {
    expect(readPpid(999_999_999)).toBeUndefined();
  });

  test("returns undefined for pid 0", () => {
    expect(readPpid(0)).toBeUndefined();
  });

  test("returns undefined for negative pid", () => {
    expect(readPpid(-1)).toBeUndefined();
  });
});

describe("isDescendantOf", () => {
  test("a process is a descendant of itself", () => {
    expect(isDescendantOf(process.pid, process.pid)).toBe(true);
  });

  test("current process is a descendant of its parent", () => {
    const ppid = readPpid(process.pid);
    expect(ppid).toBeDefined();
    expect(isDescendantOf(process.pid, ppid as number)).toBe(true);
  });

  test("non-existent process is not a descendant of anything", () => {
    expect(isDescendantOf(999_999_999, process.pid)).toBe(false);
  });

  test("returns false for invalid pids", () => {
    expect(isDescendantOf(0, 1)).toBe(false);
    expect(isDescendantOf(-1, 1)).toBe(false);
    expect(isDescendantOf(1, 0)).toBe(false);
    expect(isDescendantOf(1, -1)).toBe(false);
  });
});

describe("processExists", () => {
  test("current process exists", () => {
    expect(processExists(process.pid)).toBe(true);
  });

  test("non-existent process does not exist", () => {
    expect(processExists(999_999_999)).toBe(false);
  });
});

describe("peercred buffer parsers (controlled bytes)", () => {
  test("parseLinuxUcred reads pid, uid, gid from a 12-byte ucred buffer", () => {
    const buf = new ArrayBuffer(12);
    const view = new DataView(buf);
    view.setInt32(0, 42, true);
    view.setUint32(4, 1000, true);
    view.setUint32(8, 100, true);

    const creds = parseLinuxUcred(buf);
    expect(creds).toBeDefined();
    expect(creds?.pid).toBe(42);
    expect(creds?.uid).toBe(1000);
    expect(creds?.gid).toBe(100);
  });

  test("parseLinuxUcred rejects pid <= 0", () => {
    const buf = new ArrayBuffer(12);
    const view = new DataView(buf);
    view.setInt32(0, 0, true);
    expect(parseLinuxUcred(buf)).toBeUndefined();

    view.setInt32(0, -1, true);
    expect(parseLinuxUcred(buf)).toBeUndefined();
  });

  test("parseLinuxUcred rejects undersized buffer", () => {
    expect(parseLinuxUcred(new ArrayBuffer(8))).toBeUndefined();
    expect(parseLinuxUcred(new ArrayBuffer(0))).toBeUndefined();
  });

  test("parseDarwinXucred reads uid and gid from a 76-byte xucred buffer", () => {
    const buf = new ArrayBuffer(76);
    const view = new DataView(buf);
    view.setUint32(0, 0, true);
    view.setUint32(4, 501, true);
    view.setInt16(8, 3, true);
    view.setUint32(12, 20, true);
    view.setUint32(16, 12, true);
    view.setUint32(20, 80, true);

    const creds = parseDarwinXucred(buf, 999);
    expect(creds).toBeDefined();
    expect(creds?.pid).toBe(999);
    expect(creds?.uid).toBe(501);
    expect(creds?.gid).toBe(20);
  });

  test("parseDarwinXucred returns gid=0 when ngroups is 0", () => {
    const buf = new ArrayBuffer(76);
    const view = new DataView(buf);
    view.setUint32(4, 501, true);
    view.setInt16(8, 0, true);
    view.setUint32(12, 0xdead, true);

    const creds = parseDarwinXucred(buf, 42);
    expect(creds).toBeDefined();
    expect(creds?.gid).toBe(0);
  });

  test("parseDarwinXucred rejects undersized buffer", () => {
    expect(parseDarwinXucred(new ArrayBuffer(72), 1)).toBeUndefined();
    expect(parseDarwinXucred(new ArrayBuffer(0), 1)).toBeUndefined();
  });

  test("parseDarwinXucred reads gid at offset 12, not offset 10", () => {
    const buf = new ArrayBuffer(76);
    const view = new DataView(buf);
    view.setUint32(4, 501, true);
    view.setInt16(8, 1, true);
    view.setUint8(10, 0xff);
    view.setUint8(11, 0xff);
    view.setUint32(12, 42, true);

    const creds = parseDarwinXucred(buf, 1);
    expect(creds).toBeDefined();
    expect(creds?.gid).toBe(42);
  });
});
