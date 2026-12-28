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
    expect(isDescendantOf(process.pid, ppid!)).toBe(true);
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
  // These tests exercise the actual parseLinuxUcred and parseDarwinXucred
  // functions from peercred.ts with hand-crafted buffers containing known
  // field values, verifying the production decoder reads the correct offsets.

  test("parseLinuxUcred reads pid, uid, gid from a 12-byte ucred buffer", () => {
    // struct ucred { pid_t pid; uid_t uid; gid_t gid; } -- all int32, packed
    const buf = new ArrayBuffer(12);
    const view = new DataView(buf);
    view.setInt32(0, 42, true);    // pid = 42
    view.setUint32(4, 1000, true); // uid = 1000
    view.setUint32(8, 100, true);  // gid = 100

    const creds = parseLinuxUcred(buf);
    expect(creds).toBeDefined();
    expect(creds!.pid).toBe(42);
    expect(creds!.uid).toBe(1000);
    expect(creds!.gid).toBe(100);
  });

  test("parseLinuxUcred rejects pid <= 0", () => {
    const buf = new ArrayBuffer(12);
    const view = new DataView(buf);
    view.setInt32(0, 0, true); // pid = 0
    expect(parseLinuxUcred(buf)).toBeUndefined();

    view.setInt32(0, -1, true); // pid = -1
    expect(parseLinuxUcred(buf)).toBeUndefined();
  });

  test("parseLinuxUcred rejects undersized buffer", () => {
    expect(parseLinuxUcred(new ArrayBuffer(8))).toBeUndefined();
    expect(parseLinuxUcred(new ArrayBuffer(0))).toBeUndefined();
  });

  test("parseDarwinXucred reads uid and gid from a 76-byte xucred buffer", () => {
    // struct xucred layout (XNU bsd/sys/ucred.h, Rust libc #[repr(C)]):
    //   offset  0: u_int    cr_version   (4 bytes)
    //   offset  4: uid_t    cr_uid       (4 bytes)
    //   offset  8: short    cr_ngroups   (2 bytes)
    //   offset 10: (2 bytes padding)
    //   offset 12: gid_t    cr_groups[16] (64 bytes)
    const buf = new ArrayBuffer(76);
    const view = new DataView(buf);
    view.setUint32(0, 0, true);    // cr_version = 0
    view.setUint32(4, 501, true);  // cr_uid = 501
    view.setInt16(8, 3, true);     // cr_ngroups = 3
    // 2 bytes padding at offset 10-11
    view.setUint32(12, 20, true);  // cr_groups[0] = 20 (primary GID)
    view.setUint32(16, 12, true);  // cr_groups[1] = 12
    view.setUint32(20, 80, true);  // cr_groups[2] = 80

    const creds = parseDarwinXucred(buf, 999);
    expect(creds).toBeDefined();
    expect(creds!.pid).toBe(999);
    expect(creds!.uid).toBe(501);
    expect(creds!.gid).toBe(20);
  });

  test("parseDarwinXucred returns gid=0 when ngroups is 0", () => {
    const buf = new ArrayBuffer(76);
    const view = new DataView(buf);
    view.setUint32(4, 501, true); // cr_uid = 501
    view.setInt16(8, 0, true);    // cr_ngroups = 0
    // cr_groups[0] has garbage -- should not be read
    view.setUint32(12, 0xDEAD, true);

    const creds = parseDarwinXucred(buf, 42);
    expect(creds).toBeDefined();
    expect(creds!.gid).toBe(0);
  });

  test("parseDarwinXucred rejects undersized buffer", () => {
    expect(parseDarwinXucred(new ArrayBuffer(72), 1)).toBeUndefined();
    expect(parseDarwinXucred(new ArrayBuffer(0), 1)).toBeUndefined();
  });

  test("parseDarwinXucred reads gid at offset 12, not offset 10", () => {
    // This test verifies the alignment-padding fix: gid_t at offset 12,
    // not offset 10. Place distinct values to prove the parser reads 12.
    const buf = new ArrayBuffer(76);
    const view = new DataView(buf);
    view.setUint32(4, 501, true);  // cr_uid
    view.setInt16(8, 1, true);     // cr_ngroups = 1
    // Write 0xFF at offset 10-11 (the padding bytes)
    view.setUint8(10, 0xFF);
    view.setUint8(11, 0xFF);
    // Write the real GID at offset 12
    view.setUint32(12, 42, true);

    const creds = parseDarwinXucred(buf, 1);
    expect(creds).toBeDefined();
    // The parser must read 42 from offset 12, not garbage from offset 10
    expect(creds!.gid).toBe(42);
  });
});
