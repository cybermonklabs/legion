#!/usr/bin/env python3
"""Shows whether the recorder READS what a unit does where this runs, and not only that it starts.

A unit reads a file, a folder and a variable. Its record has to name all three, a second run has to keep it, and a change of each one
has to run it again. The same check then runs with every read of a process's memory refused, and has to fail there. This always ends
with 0, so that what it saw comes back; the verdict is in the last line.
"""
import ctypes
import os
import re
import struct
import subprocess
import sys
import tempfile
import threading
import time

LIBC = ctypes.CDLL(None, use_errno=True)
PTRACE, PROCESS_VM_READV, SECCOMP = 101, 310, 317
PEEKDATA = 2


def lets_through(call, *args):
    ctypes.set_errno(0)
    # Each number has to fill its whole register.
    answer = LIBC.syscall(ctypes.c_long(call), *(ctypes.c_long(arg) if isinstance(arg, int) else arg for arg in args))
    return "let through" if answer >= 0 else os.strerror(ctypes.get_errno())


def refuse_reads():
    """No process of this tree can read the memory of another one: the slow way gets the most silent error, the quick one EPERM."""
    load, equal, give = 0x20, 0x15, 0x06
    eio, eperm, allow = 0x50005, 0x50001, 0x7FFF0000
    lines = [(load, 0, 0, 0), (equal, 5, 0, PROCESS_VM_READV), (equal, 0, 3, PTRACE), (load, 0, 0, 16), (equal, 0, 1, PEEKDATA),
             (give, 0, 0, eio), (give, 0, 0, allow), (give, 0, 0, eperm)]
    code = ctypes.create_string_buffer(b"".join(struct.pack("HBBI", *line) for line in lines))
    program = ctypes.create_string_buffer(struct.pack("HxxxxxxP", len(lines), ctypes.addressof(code)))
    if LIBC.prctl(38, 1, 0, 0, 0) or LIBC.prctl(22, 2, program):
        raise OSError(ctypes.get_errno(), "the reads can not be refused")


def traced_below(top):
    """The programs of the engine's work, each with whether another process traces it."""
    parents, seen = {}, {}
    for pid in filter(str.isdigit, os.listdir("/proc")):
        try:
            status = open(f"/proc/{pid}/status").read()
        except OSError:
            continue
        fields = dict(line.split(":\t", 1) for line in status.splitlines() if ":\t" in line)
        parents[int(pid)] = int(fields["PPid"])
        seen[int(pid)] = (fields["Name"], int(fields["TracerPid"]) != 0)
    found = set()
    for pid, (name, traced) in seen.items():
        above = parents.get(pid)
        while above and above != top:
            above = parents.get(above)
        if above == top:
            found.add((name, traced))
    return found


class Check:
    def __init__(self, engine, plugin, refused):
        self.engine, self.plugin, self.refused = engine, plugin, refused
        self.at = tempfile.mkdtemp()
        self.project = f"{self.at}/project"
        self.word, self.bad, self.seen = "first", [], set()
        os.makedirs(f"{self.project}/folder")
        self.write("input", "one")
        self.write("folder/a", "")

    def write(self, name, text):
        with open(f"{self.project}/{name}", "w") as to:
            to.write(text)

    def start(self, *args):
        env = {"PATH": os.environ["PATH"], "WORD": self.word}
        work = subprocess.Popen([self.engine, *args], cwd=self.at, env=env, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                                preexec_fn=refuse_reads if self.refused else None)
        over = threading.Event()

        def look():
            while not over.is_set():
                self.seen |= traced_below(work.pid)
                time.sleep(0.02)

        looks = threading.Thread(target=look)
        looks.start()
        text = work.communicate(timeout=120)[0]
        over.set()
        looks.join()
        return work.returncode, text

    def holds(self, what, is_so):
        print(f"   {'yes' if is_so else 'NO '} {what}")
        if not is_so:
            self.bad.append(what)

    def run(self, what, reads, true, why=""):
        """The run after `what` has to do this with both units, and has to say `why` it runs the first one."""
        code, text = self.start("run", "--watch", "--give", "WORD", "--store", "store", "--root", "project", "--", os.path.realpath(sys.executable), self.plugin)
        print(f"-- {what}: ended with {code}")
        print("".join(f"      {line[:330]}\n" for line in text.splitlines()), end="")
        for unit, wanted in (("reads", reads), ("true", true)):
            line = next((line for line in text.splitlines() if re.match(rf"(ran|kept) +{unit}:", line)), "")
            self.holds(f"{unit} is {wanted}", line.startswith(wanted))
            if unit == "reads" and why:
                self.holds(f"the reason names {why}", why in line)

    def whole(self):
        self.run("first run", "ran", "ran")
        text = self.start("show", "--store", "store", "reads")[1]
        print("-- the record")
        print("".join(f"      {line[:200]}\n" for line in text.splitlines()[:60]), end="")
        flat = re.sub(r"\s", "", text)
        for name in ('"input"', '"folder"', '"WORD"'):
            self.holds(f"the record names {name}", name in flat)
        self.run("again", "kept", "kept")
        self.write("input", "two")
        self.run("after an edit of the file", "ran", "kept", '"input"')
        self.run("again", "kept", "kept")
        self.write("folder/b", "")
        self.run("after a new name in the folder", "ran", "kept", '"folder"')
        self.run("again", "kept", "kept")
        self.word = "second"
        # Nobody sees who reads a variable, so it counts for each unit.
        self.run("after another value of the variable", "ran", "ran", '"WORD"')
        self.run("again", "kept", "kept")
        way = {name: sorted({traced for other, traced in self.seen if other == name}) for name, _ in self.seen}
        print(f"-- programs of the work, and whether somebody traced them: {way}")
        # Where the calls wait for a listener, the recorder still attaches to a program for a moment. This one lives longer.
        self.is_traced = way.get("sleep")
        return self.bad


def main():
    engine, plugin = map(os.path.realpath, sys.argv[1:])
    own = {line.split(":")[0]: line.split()[1] for line in open("/proc/self/status") if re.match("Seccomp|NoNewPrivs|CapEff", line)}
    scope = open("/proc/sys/kernel/yama/ptrace_scope").read().strip() if os.path.exists("/proc/sys/kernel/yama/ptrace_scope") else "none"
    print(f"host {os.uname().nodename}, kernel {os.uname().release}, user {os.getuid()}, {os.cpu_count()} processors, ptrace_scope {scope}, {own}")
    here, there = ctypes.create_string_buffer(b"word"), ctypes.create_string_buffer(8)
    part = lambda of: ctypes.create_string_buffer(struct.pack("PN", ctypes.addressof(of), 4))
    print("process_vm_readv:", lets_through(PROCESS_VM_READV, os.getpid(), part(there), 1, part(here), 1, 0))
    print("seccomp:", lets_through(SECCOMP, 2, 0, ctypes.byref(ctypes.c_uint32(0x7FFF0000))))
    print("== the check")
    check = Check(engine, plugin, False)
    bad = check.whole()
    ways = {(True,): "ptrace, each call stops", (False,): "a listener, for which a call waits"}
    print("the recorder's way:", ways.get(tuple(check.is_traced or ()), f"UNKNOWN: {check.is_traced}"))
    print("== the control: the same check, and no memory of another process can be read")
    control = Check(engine, plugin, True).whole()
    print(f"== the check: {'all as it has to be' if not bad else f'{len(bad)} NOT: {bad}'}")
    print(f"== the control: {f'fails, as it has to, in {len(control)}: {control}' if control else 'DOES NOT FAIL, so the check shows nothing'}")
    print("VERDICT:", "it reads" if not bad and control else "NOT SHOWN")


main()
