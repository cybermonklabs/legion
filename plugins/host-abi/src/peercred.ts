export interface PeerCredentials {
  readonly pid: number;
  readonly uid: number;
  readonly gid: number;
}

// Platform constants for peer credential retrieval.
//
// Linux: getsockopt(SOL_SOCKET=1, SO_PEERCRED=17)
//        -> struct ucred { pid_t pid, uid_t uid, gid_t gid } (12 bytes)
//
// macOS: getsockopt(SOL_LOCAL=0, LOCAL_PEERPID=2) -> pid_t (4 bytes)
//        getsockopt(SOL_LOCAL=0, LOCAL_PEERCRED=1) -> struct xucred (76 bytes)
//        xucred layout (from XNU bsd/sys/ucred.h, libc #[repr(C)]):
//          offset  0: u_int    cr_version   (4 bytes)
//          offset  4: uid_t    cr_uid       (4 bytes)
//          offset  8: short    cr_ngroups   (2 bytes)
//          offset 10: (2 bytes padding for gid_t alignment)
//          offset 12: gid_t    cr_groups[16] (64 bytes)
//          total: 76 bytes
const LINUX_SOL_SOCKET = 1;
const LINUX_SO_PEERCRED = 17;
const DARWIN_SOL_LOCAL = 0;
const DARWIN_LOCAL_PEERCRED = 1;
const DARWIN_LOCAL_PEERPID = 2;

type GetsockoptFn = (
  fd: number,
  level: number,
  optname: number,
  optval: Uint8Array,
  optlen: Uint8Array,
) => number;

// Lazy-loaded getsockopt binding.
let cachedFn: GetsockoptFn | null | undefined;

function loadGetsockopt(): GetsockoptFn | null {
  if (cachedFn !== undefined) return cachedFn;
  if (process.platform !== "linux" && process.platform !== "darwin") {
    cachedFn = null;
    return null;
  }
  try {
    const { dlopen, FFIType, ptr: ffiPtr } = require("bun:ffi");
    const libName = process.platform === "linux" ? "libc.so.6" : "libSystem.B.dylib";
    const libc = dlopen(libName, {
      getsockopt: {
        args: [FFIType.i32, FFIType.i32, FFIType.i32, FFIType.ptr, FFIType.ptr],
        returns: FFIType.i32,
      },
    });
    cachedFn = (fd, level, optname, optval, optlen) =>
      libc.symbols.getsockopt(fd, level, optname, ffiPtr(optval), ffiPtr(optlen)) as number;
    return cachedFn;
  } catch {
    cachedFn = null;
    return null;
  }
}

/**
 * Parse Linux struct ucred from a 12-byte buffer.
 * Layout: { pid_t pid (4), uid_t uid (4), gid_t gid (4) }
 */
export function parseLinuxUcred(buf: ArrayBuffer): PeerCredentials | undefined {
  if (buf.byteLength < 12) return undefined;
  const arr = new Int32Array(buf, 0, 3);
  const pid = arr[0]!;
  if (pid <= 0) return undefined;
  return { pid, uid: arr[1]!, gid: arr[2]! };
}

/**
 * Parse macOS struct xucred from a 76-byte buffer, combined with a PID.
 * Layout (from XNU bsd/sys/ucred.h, Rust libc #[repr(C)]):
 *   offset  0: u_int    cr_version   (4 bytes)
 *   offset  4: uid_t    cr_uid       (4 bytes)
 *   offset  8: short    cr_ngroups   (2 bytes)
 *   offset 10: (2 bytes padding for gid_t alignment)
 *   offset 12: gid_t    cr_groups[16] (64 bytes)
 *   total: 76 bytes
 */
export function parseDarwinXucred(
  credBuf: ArrayBuffer,
  pid: number,
): PeerCredentials | undefined {
  if (credBuf.byteLength < 76) return undefined;
  const view = new DataView(credBuf);
  const uid = view.getUint32(4, true); // cr_uid at offset 4
  const ngroups = view.getInt16(8, true);
  const gid = ngroups > 0 ? view.getUint32(12, true) : 0; // cr_groups[0] at offset 12
  return { pid, uid, gid };
}

/**
 * Read the peer credentials of a Unix socket connection.
 *
 * Linux: SO_PEERCRED returns PID, UID, GID in one call.
 * macOS: LOCAL_PEERPID returns PID, LOCAL_PEERCRED returns UID/GID (two calls).
 * Other platforms: returns undefined.
 */
export function getPeerCredentials(fd: number): PeerCredentials | undefined {
  const fn = loadGetsockopt();
  if (fn === null) return undefined;

  if (process.platform === "linux") {
    const ucred = new ArrayBuffer(12);
    const len = new Uint32Array([12]);
    const rc = fn(fd, LINUX_SOL_SOCKET, LINUX_SO_PEERCRED, new Uint8Array(ucred), new Uint8Array(len.buffer));
    if (rc !== 0) return undefined;
    return parseLinuxUcred(ucred);
  }

  if (process.platform === "darwin") {
    // Read PID via LOCAL_PEERPID (single pid_t, 4 bytes)
    const pidBuf = new Int32Array(1);
    const pidLen = new Uint32Array([4]);
    const pidRc = fn(fd, DARWIN_SOL_LOCAL, DARWIN_LOCAL_PEERPID, new Uint8Array(pidBuf.buffer), new Uint8Array(pidLen.buffer));
    if (pidRc !== 0) return undefined;
    const pid = pidBuf[0]!;
    if (pid <= 0) return undefined;

    // Read UID/GID via LOCAL_PEERCRED (struct xucred, 76 bytes)
    const credBuf = new ArrayBuffer(76);
    const credLen = new Uint32Array([76]);
    const credRc = fn(fd, DARWIN_SOL_LOCAL, DARWIN_LOCAL_PEERCRED, new Uint8Array(credBuf), new Uint8Array(credLen.buffer));
    if (credRc !== 0) return undefined;
    return parseDarwinXucred(credBuf, pid);
  }

  return undefined;
}
