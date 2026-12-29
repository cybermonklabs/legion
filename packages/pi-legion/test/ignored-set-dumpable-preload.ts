import { dlopen, FFIType, ptr } from "bun:ffi";

const PR_SET_DUMPABLE = 4;
const PR_SET_SECCOMP = 22;
const PR_SET_NO_NEW_PRIVS = 38;
const PRCTL_SYSTEM_CALL = process.arch === "arm64" ? 167 : 157;

const SECCOMP_MODE_FILTER = 2;
const ALLOW_THE_CALL = 0x7fff0000;
const ANSWER_ZERO_WITHOUT_THE_CALL = 0x00050000;
const SYSTEM_CALL_OFFSET = 0;
const FIRST_ARGUMENT_OFFSET = 16;

const LOAD_WORD = 0x20;
const JUMP_IF_EQUAL = 0x15;
const RETURN = 0x06;

function instruction(code: number, operand: number, skipIfNot = 0): [number, number] {
  return [code | (skipIfNot << 24), operand];
}

const instructions = [
  instruction(LOAD_WORD, SYSTEM_CALL_OFFSET),
  instruction(JUMP_IF_EQUAL, PRCTL_SYSTEM_CALL, 3),
  instruction(LOAD_WORD, FIRST_ARGUMENT_OFFSET),
  instruction(JUMP_IF_EQUAL, PR_SET_DUMPABLE, 1),
  instruction(RETURN, ANSWER_ZERO_WITHOUT_THE_CALL),
  instruction(RETURN, ALLOW_THE_CALL),
];
const filter = new Uint32Array(instructions.flat());
const program = new BigUint64Array([BigInt(instructions.length), BigInt(ptr(filter))]);

const { i32, u64 } = FFIType;
const libc = dlopen("libc.so.6", {
  prctl: { args: [i32, u64, u64, u64, u64], returns: i32 },
});
const noNewPrivileges = libc.symbols.prctl(PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0);
const installed = libc.symbols.prctl(PR_SET_SECCOMP, SECCOMP_MODE_FILTER, ptr(program), 0, 0);
if (noNewPrivileges !== 0 || installed !== 0) {
  throw new Error(
    `the kernel refused the seccomp filter: prctl(PR_SET_NO_NEW_PRIVS) answered ${noNewPrivileges}, prctl(PR_SET_SECCOMP) ${installed}`
  );
}
