#!/usr/bin/env python3
"""Force the LLVM target registration race of a cold `zig c++` link, and show whether it fails.

Usage: row317-register-hold.py --work DIR [--versions 0.15.2,0.17.1] [--runs 3] [--max-hold 10]
                               [--source bazel/sh/test-path-refuse.c]

For each Zig version it fetches the official x86_64 Linux archive (held to its sha256), finds
LLVM's TargetRegistry::RegisterTarget in the zig binary by the x86-64 target's description text,
and links the source the way hermetic_cc_toolchain's c++ wrapper does, from an empty cache, under
a ptrace hold:

  RegisterTarget writes T.Next, then the list head, then T.Name and the rest, so a target is in the
  list before it is marked registered, and marked registered before its match function is set.
  The recorded failure is the lost update of the list head: the first thread that registers x86
  (32-bit) reads the empty head, another thread registers x86 and x86-64 in full, and the first
  thread then writes the head back to x86 alone, while x86-64 stays marked registered.
  So the hold stops the first thread that registers x86 at its write of the list head, and lets it
  write once another thread has finished registering x86-64, before that thread looks a target
  up. Where no other thread registers within --max-hold seconds, as under a lock, it lets go then.

Each run prints the hold's events, zig's exit, whether zig's output holds the three recorded lines,
and whether the linked binary runs.
"""

import argparse
import ctypes
import hashlib
import os
import re
import shutil
import signal
import struct
import sys
import tarfile
import time
import urllib.request

ARCHIVES = {
    "0.15.2": "02aa270f183da276e5b5920b1dac44a63f1a49e55050ebde3aecc9eb82f93239",
    "0.17.1": "3581863e3cbcfd0fce0efc682ce7e9e93da96668a977791d356a26d2a7e9b17a",
}
MIRRORS = [
    "https://ziglang.org/download/{v}/{f}",
    "https://pkg.hexops.org/zig/{f}",
    "https://zig.bcr.ist/{f}",
]
TARGET = "x86_64-linux-gnu.2.28"
DESCRIPTION = b"64-bit X86: EM64T and AMD64\x00"
RECORDED = [
    "error: sub-compilation of compiler_rt failed",
    "note: LLVM failed to parse 'x86_64-unknown-linux5.10.0-gnu2.28.0': No available targets are compatible with triple",
    "note: failed to link with LLD: UnableToWriteArchive",
]

# TargetRegistry::RegisterTarget as both official binaries hold it; None marks a rip-relative
# displacement byte.
_REGISTER_TARGET = [
    0x55,                                # push rbp
    0x48, 0x89, 0xE5,                    # mov rbp, rsp
    0x48, 0x83, 0x7F, 0x10, 0x00,        # cmp [rdi+0x10], 0       T.Name: registered already?
    0x74, 0x02,                          # je +2
    0x5D, 0xC3,                          # pop rbp; ret
    0x48, 0x8B, 0x05, None, None, None, None,  # mov rax, [FirstTarget]
    0x48, 0x89, 0x07,                    # mov [rdi], rax            T.Next = FirstTarget
    0x48, 0x89, 0x3D, None, None, None, None,  # mov [FirstTarget], rdi  the list head
    0x48, 0x89, 0x77, 0x10,              # mov [rdi+0x10], rsi       T.Name
    0x48, 0x89, 0x57, 0x18,              # mov [rdi+0x18], rdx       T.ShortDesc
    0x48, 0x89, 0x4F, 0x20,              # mov [rdi+0x20], rcx       T.BackendName
    0x4C, 0x89, 0x47, 0x08,              # mov [rdi+0x08], r8        T.ArchMatchFn
    0x44, 0x88, 0x4F, 0x28,              # mov [rdi+0x28], r9b       T.HasJIT
    0x5D, 0xC3,                          # pop rbp; ret
]
_LOAD_HEAD, _STORE_HEAD, _RET = 0x0D, 0x17, 0x33


def fetch_zig(version, work):
    name = f"zig-x86_64-linux-{version}"
    root = os.path.join(work, name)
    if os.path.exists(os.path.join(root, "zig")):
        return root
    archive = os.path.join(work, name + ".tar.xz")
    for mirror in MIRRORS:
        url = mirror.format(v=version, f=name + ".tar.xz")
        try:
            with urllib.request.urlopen(url, timeout=300) as r, open(archive, "wb") as f:
                shutil.copyfileobj(r, f)
        except OSError as e:
            print(f"fetch failed: {url}: {e}")
            continue
        digest = hashlib.sha256(open(archive, "rb").read()).hexdigest()
        if digest == ARCHIVES[version]:
            print(f"zig {version}: {url}, sha256 {digest}")
            break
        print(f"sha256 mismatch from {url}: {digest}")
    else:
        sys.exit(f"no archive of zig {version} matched its sha256")
    with tarfile.open(archive, "r:xz") as t:
        t.extractall(work, filter="data")
    os.remove(archive)
    return root


class Elf:
    def __init__(self, path):
        self.data = open(path, "rb").read()
        phoff, = struct.unpack_from("<Q", self.data, 0x20)
        phentsize, phnum = struct.unpack_from("<HH", self.data, 0x36)
        self.loads = []
        for i in range(phnum):
            p_type, p_flags, p_offset, p_vaddr, _, p_filesz = struct.unpack_from("<IIQQQQ", self.data, phoff + i * phentsize)
            if p_type == 1:
                self.loads.append((p_offset, p_vaddr, p_filesz, p_flags))

    def vaddr(self, offset):
        for off, va, size, _ in self.loads:
            if off <= offset < off + size:
                return va + offset - off
        raise ValueError(hex(offset))

    def offset(self, vaddr):
        for off, va, size, _ in self.loads:
            if va <= vaddr < va + size:
                return off + vaddr - va
        raise ValueError(hex(vaddr))

    def at(self, vaddr, n):
        o = self.offset(vaddr)
        return self.data[o:o + n]

    def cstr(self, vaddr):
        o = self.offset(vaddr)
        return self.data[o:self.data.index(b"\x00", o)].decode()

    def rip_target(self, insn_vaddr, length):
        disp, = struct.unpack("<i", self.at(insn_vaddr + length - 4, 4))
        return insn_vaddr + length + disp


def find_sites(zig):
    elf = Elf(zig)
    hits = [m.start() for m in re.finditer(re.escape(DESCRIPTION), elf.data)]
    if len(hits) != 1:
        sys.exit(f"{zig}: {len(hits)} copies of the x86-64 description text, not one")
    text = elf.vaddr(hits[0])
    lea = re.compile(rb"[\x48\x4c]\x8d[\x05\x0d\x15\x1d\x25\x2d\x35\x3d]", re.S)
    refs = []
    for off, va, size, flags in elf.loads:
        if not flags & 1:
            continue
        seg = elf.data[off:off + size]
        for m in lea.finditer(seg):
            if m.start() + 7 > len(seg):
                continue
            disp, = struct.unpack_from("<i", seg, m.start() + 3)
            if va + m.start() + 7 + disp == text:
                refs.append(va + m.start())
    if len(refs) != 1:
        sys.exit(f"{zig}: {len(refs)} references to the x86-64 description text, not one")
    ref = refs[0]

    pc = ref
    while True:
        b = elf.at(pc, 2)
        if b[0] in (0x48, 0x4C) and b[1] == 0x8D:
            pc += 7
        elif b[0] == 0x41 and b[1] == 0xB9:
            pc += 6
        elif b[0] == 0xB9:
            pc += 5
        elif b[0] == 0x5D:
            pc += 1
        elif b[0] in (0xE8, 0xE9):
            break
        else:
            sys.exit(f"{zig}: instruction {b.hex()} at {pc:#x} after the reference is not one this script reads")
    jump = pc
    rel, = struct.unpack("<i", elf.at(jump + 1, 4))
    register = jump + 5 + rel

    def lea_rdi_before(pc, window):
        for k in range(pc - 7, pc - window, -1):
            if elf.at(k, 3) == b"\x48\x8d\x3d":
                return k
        sys.exit(f"{zig}: no lea rdi within {window} bytes before {pc:#x}")

    t64_lea = lea_rdi_before(ref, 32)
    t64 = elf.rip_target(t64_lea, 7)
    name64 = elf.cstr(elf.rip_target(t64_lea + 7, 7))
    call32 = next((k for k in range(ref - 1, ref - 0x80, -1)
                   if elf.at(k, 1) == b"\xe8" and k + 5 + struct.unpack("<i", elf.at(k + 1, 4))[0] == register), None)
    if call32 is None:
        sys.exit(f"{zig}: no call to RegisterTarget before the x86-64 registration")
    t32_lea = lea_rdi_before(call32, 64)
    t32 = elf.rip_target(t32_lea, 7)
    name32 = elf.cstr(elf.rip_target(t32_lea + 7, 7))
    if (name32, name64) != ("x86", "x86-64"):
        sys.exit(f"{zig}: the two registrations name {name32!r} and {name64!r}, not 'x86' and 'x86-64'")

    body = elf.at(register, len(_REGISTER_TARGET))
    if any(want is not None and got != want for got, want in zip(body, _REGISTER_TARGET)):
        sys.exit(f"{zig}: RegisterTarget at {register:#x} is not laid out as this script reads it: {body.hex()}")
    head = elf.rip_target(register + _LOAD_HEAD, 7)
    if elf.rip_target(register + _STORE_HEAD, 7) != head:
        sys.exit(f"{zig}: RegisterTarget loads and stores two different list heads")
    sites = {
        "reference": ref, "jump": jump, "register_target": register,
        "store_head": register + _STORE_HEAD, "ret": register + _RET,
        "first_target": head, "x86_target": t32, "x86_64_target": t64,
    }
    print(f"{zig}: " + ", ".join(f"{k} {v:#x}" for k, v in sites.items()))
    print("RegisterTarget write order: T.Next, list head, T.Name, T.ShortDesc, T.BackendName, T.ArchMatchFn, T.HasJIT")
    return sites


libc = ctypes.CDLL(None, use_errno=True)
libc.ptrace.restype = ctypes.c_long
libc.ptrace.argtypes = [ctypes.c_long, ctypes.c_long, ctypes.c_void_p, ctypes.c_void_p]
PTRACE_TRACEME, PTRACE_PEEKDATA, PTRACE_POKEDATA, PTRACE_CONT = 0, 2, 5, 7
PTRACE_GETREGS, PTRACE_SETREGS, PTRACE_SETOPTIONS = 12, 13, 0x4200
PTRACE_O_TRACECLONE, PTRACE_O_EXITKILL = 0x8, 0x100000
WALL = 0x40000000


class Regs(ctypes.Structure):
    _fields_ = [(n, ctypes.c_ulonglong) for n in (
        "r15 r14 r13 r12 rbp rbx r11 r10 r9 r8 rax rcx rdx rsi rdi orig_rax rip cs eflags rsp ss "
        "fs_base gs_base ds es fs gs").split()]


def ptrace(req, tid, addr=0, data=0):
    ctypes.set_errno(0)
    r = libc.ptrace(req, tid, ctypes.c_void_p(addr), ctypes.c_void_p(data))
    if r == -1 and ctypes.get_errno():
        raise OSError(ctypes.get_errno(), f"ptrace {req} tid {tid}: {os.strerror(ctypes.get_errno())}")
    return r & 0xFFFFFFFFFFFFFFFF


def getregs(tid):
    regs = Regs()
    ptrace(PTRACE_GETREGS, tid, 0, ctypes.addressof(regs))
    return regs


def setregs(tid, regs):
    ptrace(PTRACE_SETREGS, tid, 0, ctypes.addressof(regs))


def poke_byte(tid, addr, value):
    word = ptrace(PTRACE_PEEKDATA, tid, addr)
    ptrace(PTRACE_POKEDATA, tid, addr, (word & ~0xFF) | value)
    return word & 0xFF


def traced_link(argv, env, cwd, stderr_path, sites, max_hold):
    stderr_fd = os.open(stderr_path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o644)
    sys.stdout.flush()
    pid = os.fork()
    if pid == 0:
        try:
            os.chdir(cwd)
            os.dup2(stderr_fd, 2)
            ptrace(PTRACE_TRACEME, 0)
            os.execve(argv[0], argv, env)
        except BaseException as e:
            os.write(2, f"trace start failed: {e!r}\n".encode())
        os._exit(127)
    os.close(stderr_fd)
    _, status = os.waitpid(pid, 0)
    if not os.WIFSTOPPED(status):
        sys.exit(f"the traced zig did not stop at its exec (status {status:#x}): {open(stderr_path).read().strip()}")
    ptrace(PTRACE_SETOPTIONS, pid, 0, PTRACE_O_TRACECLONE | PTRACE_O_EXITKILL)
    store, ret, entry = sites["store_head"], sites["ret"], sites["register_target"]
    original = {store: poke_byte(pid, store, 0xCC), ret: poke_byte(pid, ret, 0xCC)}
    entry_byte = poke_byte(pid, entry, 0xCC)
    t0 = time.monotonic()
    events = []
    held = None
    released = False
    entries_logged = 0

    def log(msg):
        events.append(f"+{time.monotonic() - t0:6.2f}s {msg}")

    def name(target):
        return {sites["x86_target"]: "x86", sites["x86_64_target"]: "x86-64"}.get(target, hex(target))

    def finish_store(tid, regs):
        ptrace(PTRACE_POKEDATA, tid, sites["first_target"], regs.rdi)
        regs.rip = store + 7
        setregs(tid, regs)
        ptrace(PTRACE_CONT, tid)

    def release(reason):
        nonlocal held, released
        tid, regs, since = held
        log(f"thread {tid} writes the list head to x86 after {time.monotonic() - since:.2f}s held ({reason})")
        for addr, byte in original.items():
            poke_byte(tid, addr, byte)
        finish_store(tid, regs)
        held, released = None, True

    ptrace(PTRACE_CONT, pid)
    status_main = None
    while True:
        if held and time.monotonic() - held[2] > max_hold:
            release(f"no other thread finished registering x86-64 within {max_hold}s")
        try:
            tid, status = os.waitpid(-1, os.WNOHANG | WALL)
        except ChildProcessError:
            break
        if tid == 0:
            time.sleep(0.0005)
            continue
        if os.WIFEXITED(status) or os.WIFSIGNALED(status):
            if tid == pid:
                status_main = status
                break
            continue
        sig, event = os.WSTOPSIG(status), status >> 16
        if event:
            ptrace(PTRACE_CONT, tid)
            continue
        if sig != signal.SIGTRAP:
            ptrace(PTRACE_CONT, tid, 0, 0 if sig == signal.SIGSTOP else sig)
            continue
        regs = getregs(tid)
        at = regs.rip - 1
        if at == store:
            if not held and not released and regs.rdi == sites["x86_target"]:
                held = (tid, regs, time.monotonic())
                log(f"thread {tid} holds at its write of the list head while registering x86 (head read {regs.rax:#x})")
            else:
                if held:
                    log(f"thread {tid} writes {name(regs.rdi)} into the list head while thread {held[0]} is held")
                finish_store(tid, regs)
        elif at == ret:
            if held and tid != held[0] and regs.rdi == sites["x86_64_target"]:
                log(f"thread {tid} has finished registering x86-64")
                release("another thread finished registering x86-64")
            regs.rip = ptrace(PTRACE_PEEKDATA, tid, regs.rsp)
            regs.rsp += 8
            setregs(tid, regs)
            ptrace(PTRACE_CONT, tid)
        elif at == entry:
            if (held and tid != held[0]) or (released and entries_logged < 6):
                entries_logged += 1
                when = f"while thread {held[0]} is held" if held else "after the hold"
                log(f"thread {tid} enters RegisterTarget for {name(regs.rdi)} {when}")
                if released and entries_logged >= 6:
                    poke_byte(tid, entry, entry_byte)
            regs.rsp -= 8
            ptrace(PTRACE_POKEDATA, tid, regs.rsp, regs.rbp)
            regs.rip = entry + 1
            setregs(tid, regs)
            ptrace(PTRACE_CONT, tid)
        else:
            ptrace(PTRACE_CONT, tid)
    if not events:
        log("no thread reached the x86 list-head write")
    if status_main is None:
        code = -1
    elif os.WIFEXITED(status_main):
        code = os.WEXITSTATUS(status_main)
    else:
        code = 128 + os.WTERMSIG(status_main)
    return code, events


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--work", required=True)
    ap.add_argument("--versions", default="0.15.2,0.17.1")
    ap.add_argument("--runs", type=int, default=3)
    ap.add_argument("--max-hold", type=float, default=10.0)
    ap.add_argument("--source", default="bazel/sh/test-path-refuse.c")
    args = ap.parse_args()
    work = os.path.abspath(args.work)
    os.makedirs(work, exist_ok=True)
    source = os.path.abspath(args.source)
    status = open("/proc/self/status").read()
    scope = open("/proc/sys/kernel/yama/ptrace_scope").read().strip() if os.path.exists("/proc/sys/kernel/yama/ptrace_scope") else "none"
    print("ptrace: yama ptrace_scope " + scope + ", " + ", ".join(
        line.replace("\t", " ") for line in status.splitlines() if line.split(":")[0] in ("CapEff", "Seccomp", "NoNewPrivs")))
    summary = []
    for version in args.versions.split(","):
        root = fetch_zig(version, work)
        zig = os.path.join(root, "zig")
        sites = find_sites(zig)
        warm = os.path.join(work, f"warm-{version}")
        obj = os.path.join(work, f"test-{version}.o")
        base_env = {"PATH": "/bin:/usr/bin:/usr/local/bin", "PWD": "/proc/self/cwd", "ZIG_LIB_DIR": os.path.join(root, "lib")}
        env = dict(base_env, ZIG_LOCAL_CACHE_DIR=warm, ZIG_GLOBAL_CACHE_DIR=warm)
        if os.spawnve(os.P_WAIT, zig, [zig, "cc", "-fno-sanitize=undefined", "-c", source, "-o", obj, "-target", TARGET], env):
            sys.exit(f"zig {version} could not compile {source}")
        for run in range(1, args.runs + 1):
            rundir = os.path.join(work, f"run-{version}-{run}")
            shutil.rmtree(rundir, ignore_errors=True)
            os.makedirs(rundir)
            cache = os.path.join(rundir, "cache")
            out = os.path.join(rundir, "test_path_refuse")
            env = dict(base_env, ZIG_LOCAL_CACHE_DIR=cache, ZIG_GLOBAL_CACHE_DIR=cache)
            argv = [zig, "c++", "-fno-sanitize=undefined", "-o", out, obj, "-Wl,-S", "-fno-lto",
                    "-fsanitize-undefined-strip-path-components=-1", "-fno-sanitize=undefined", "-target", TARGET]
            stderr_path = os.path.join(rundir, "zig.stderr")
            start = time.monotonic()
            code, events = traced_link(argv, env, rundir, stderr_path, sites, args.max_hold)
            secs = time.monotonic() - start
            text = open(stderr_path, errors="replace").read()
            recorded = all(line in text for line in RECORDED)
            binary = "none"
            if code == 0:
                r = os.spawnv(os.P_WAIT, out, [out])
                binary = "runs (exit 127)" if r == 127 else f"exit {r}"
            print(f"== zig {version} run {run}: zig exit {code} in {secs:.1f}s; the three recorded lines: "
                  f"{'yes' if recorded else 'no'}; binary: {binary}")
            for e in events:
                print("   " + e)
            for line in text.splitlines()[:12]:
                print("   | " + line)
            summary.append((version, run, code, recorded, binary))
            shutil.rmtree(cache, ignore_errors=True)
    print("== summary")
    for version, run, code, recorded, binary in summary:
        print(f"zig {version} run {run}: exit {code}, recorded lines {'yes' if recorded else 'no'}, binary {binary}")


if __name__ == "__main__":
    main()
