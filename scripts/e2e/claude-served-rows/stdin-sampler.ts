#!/usr/bin/env bun
import { dlopen, FFIType } from "bun:ffi";
import { constants, existsSync, openSync, writeSync } from "node:fs";

const FIONREAD = 0x541b;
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
    writeSync(1, `{"at": ${Date.now()}, "queued": ${queued}}\n`);
    last = queued;
  }
  Bun.sleepSync(1);
}
