import { dlopen, FFIType } from "bun:ffi";
import { onTestFinished } from "bun:test";

export type RefusedPort = {
  readonly port: number;
  readonly origin: string;
  release(): void;
};

const AF_INET = 2;
const SOCK_STREAM = 1;
const SOCKADDR_IN_BYTES = 16;
const LOOPBACK = [127, 0, 0, 1];

const SOCKET_SYMBOLS = {
  socket: { args: [FFIType.i32, FFIType.i32, FFIType.i32], returns: FFIType.i32 },
  bind: { args: [FFIType.i32, FFIType.ptr, FFIType.u32], returns: FFIType.i32 },
  getsockname: { args: [FFIType.i32, FFIType.ptr, FFIType.ptr], returns: FFIType.i32 },
  close: { args: [FFIType.i32], returns: FFIType.i32 },
} as const;

interface SocketCalls {
  open(): number;
  loopback(): Uint8Array;
  bind(fd: number, address: Uint8Array, length: number): number;
  getsockname(fd: number, address: Uint8Array, length: Uint32Array): number;
  close(fd: number): number;
}

const LINUX_SOCK_CLOEXEC = 0o2000000;

function linuxCalls(): SocketCalls {
  const { socket, bind, getsockname, close } = dlopen("libc.so.6", SOCKET_SYMBOLS).symbols;
  return {
    open: () => socket(AF_INET, SOCK_STREAM | LINUX_SOCK_CLOEXEC, 0),
    loopback() {
      const address = new Uint8Array(SOCKADDR_IN_BYTES);
      new Uint16Array(address.buffer, 0, 1)[0] = AF_INET;
      address.set(LOOPBACK, 4);
      return address;
    },
    bind,
    getsockname,
    close,
  };
}

const MACOS_FIOCLEX = 0x20006601;

function macCalls(): SocketCalls {
  const { socket, ioctl, bind, getsockname, close } = dlopen("/usr/lib/libSystem.B.dylib", {
    ...SOCKET_SYMBOLS,
    ioctl: { args: [FFIType.i32, FFIType.u64], returns: FFIType.i32 },
  }).symbols;
  return {
    open() {
      const fd = socket(AF_INET, SOCK_STREAM, 0);
      if (fd < 0 || ioctl(fd, MACOS_FIOCLEX) === 0) return fd;
      close(fd);
      return -1;
    },
    loopback() {
      const address = new Uint8Array(SOCKADDR_IN_BYTES);
      address[0] = SOCKADDR_IN_BYTES;
      address[1] = AF_INET;
      address.set(LOOPBACK, 4);
      return address;
    },
    bind,
    getsockname,
    close,
  };
}

let calls: SocketCalls | undefined;

function socketCalls(): SocketCalls {
  try {
    if (process.platform === "linux") return linuxCalls();
    if (process.platform === "darwin") return macCalls();
    throw new Error("only Linux's and macOS's C libraries are known here");
  } catch (error) {
    throw new Error(
      `refused-port: cannot open the C library's socket calls on ${process.platform}/` +
        `${process.arch} (${error instanceof Error ? error.message : String(error)})`
    );
  }
}

export function holdRefusedPort(): RefusedPort {
  calls ??= socketCalls();
  const held = calls;
  const fd = held.open();
  if (fd < 0) throw new Error("refused-port: socket(AF_INET, SOCK_STREAM) failed");
  const address = held.loopback();
  const length = new Uint32Array([SOCKADDR_IN_BYTES]);
  if (
    held.bind(fd, address, SOCKADDR_IN_BYTES) !== 0 ||
    held.getsockname(fd, address, length) !== 0
  ) {
    held.close(fd);
    throw new Error("refused-port: binding 127.0.0.1 on a port the kernel chooses failed");
  }
  const port = new DataView(address.buffer).getUint16(2, false);
  let open = true;
  return {
    port,
    origin: `http://127.0.0.1:${port}`,
    release() {
      if (!open) return;
      open = false;
      held.close(fd);
    },
  };
}

export function refusingOrigin(): string {
  let held: RefusedPort | undefined;
  onTestFinished(() => held?.release());
  held = holdRefusedPort();
  return held.origin;
}
