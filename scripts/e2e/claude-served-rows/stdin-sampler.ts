#!/usr/bin/env bun
// The witness of the bridge's writes to Claude Code: how many bytes wait unread in Claude Code's
// stdin pipe, every millisecond, from a read end of that pipe opened through /proc/<pid>/fd/0 that
// reads nothing (FIONREAD alone). It prints one JSON line each time the count changes, with the
// time in epoch milliseconds, until Claude Code's process ends. A rise is a write of the bridge's;
// where Claude Code reads a line within a millisecond of its write, no rise shows for it.
//
//   bun scripts/e2e/claude-served-rows/stdin-sampler.ts <claude pid>
import { dlopen, FFIType } from "bun:ffi";
import { constants, existsSync, openSync, writeSync } from "node:fs";

// asm-generic/ioctls.h, which x86-64 Linux uses.
const FIONREAD = 0x541b;
// ioctl is variadic; x86-64 passes its third argument in the register a fixed one takes.
const { ioctl } = dlopen("libc.so.6", {
  ioctl: { args: [FFIType.i32, FFIType.u64, FFIType.ptr], returns: FFIType.i32 },
}).symbols;

const given = process.argv[2];
if (given === undefined || !/^\s*[+-]?\d+\s*$/.test(given)) {
  throw new Error(`usage: stdin-sampler.ts <claude pid>, not ${given}`);
}
const pid = Number(given);
const fd = openSync(`/proc/${pid}/fd/0`, constants.O_RDONLY | constants.O_NONBLOCK);
const count = new Int32Array(1);
let last = -1;
while (existsSync(`/proc/${pid}`)) {
  if (ioctl(fd, FIONREAD, count) !== 0) throw new Error(`FIONREAD of /proc/${pid}/fd/0 failed`);
  const queued = count[0];
  if (queued !== last) {
    // Unbuffered, so each line is in the file as soon as it is seen.
    writeSync(1, `{"at": ${Date.now()}, "queued": ${queued}}\n`);
    last = queued;
  }
  Bun.sleepSync(1);
}
