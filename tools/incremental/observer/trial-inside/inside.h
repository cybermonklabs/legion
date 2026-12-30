// What the recorder and the page inside a program share. A trial, no product code.
#pragma once
#include <stdint.h>
typedef uint64_t u64; typedef uint32_t u32; typedef uint16_t u16; typedef uint8_t u8;
#define CODE 0x100000ul        // the page with the one call that passes; below every program (ld links at 0x400000, lld at 0x200000)
#define CODELEN 0x4000ul
#define PASS_IP (CODE + 0x12)  // where the program goes on after that call: the kernel names a call by this address
#define PLAIN_IP (CODE + 0x22) // the same for a call that stops
#define ENTRY_C (CODE + 0x40)
#define ENTRY_GO (CODE + 0x50)
#define BOOT2 (CODE + 0x60)
#define LOCAL 0x110000ul       // a process's own: stacks for programs whose own are too small
#define STACKS (LOCAL + 0x1000)
#define LOCALLEN (0x1000 + 64 * 0x1000ul)
#define SHARED 0x200000000000ul
#define MAGIC_OK 0x0ffffff1
#define MAGIC_FAIL 0x0ffffff2
#define MAGIC_TOLD 0x0ffffff4  // the note comes by a stop: the recorder has to act before the program goes on. First argument: why
enum { T_YOUNG = 1, T_MADEUP, T_FULL, TELLS };
#define MEMO (1u << 18)
#define CHUNKS 16384
#define RINGS 64
#define RING (6ul << 20)
enum { K_STAT, K_LSTAT, K_OPEN, K_LIST, K_ACCESS, K_LINK, K_CWD, K_SIGNAL, K_SELF, KINDS };
struct local { u64 busy; u32 chunk, prog; u64 resume; u64 inside[8]; };
struct slot { _Atomic u32 busy; u32 nr; u64 path, before; u32 chunk, turn; u64 rest[4]; };       // a call that began; busy: the thread that makes it
struct memo { _Atomic u64 hash, note; };
struct chunk { char name[24]; _Atomic u32 hits[KINDS], notes[KINDS], again[KINDS]; u32 pad[3]; }; // counts of one program that was started
struct note { u32 len; u8 kind, done; u16 pad; u32 prog, chunk, tid; int res; u16 at, path; u32 mode; u64 hash, before, after, st[6]; char text[]; };
struct ring { _Atomic u64 head; u64 pad[7]; };
struct shared {
  _Atomic u64 writes, epoch; u64 pad[6];  // epoch: with each new one the table of what is known begins empty
  char own[256]; u32 ownlen, usememo; _Atomic u64 strict, names_moved; u64 pad2[5]; // strict: the repairs for the courses in which a changed file is kept
  struct ring ring[RINGS];
  _Atomic u64 full;
  struct slot slot[256][4];
  struct chunk chunk[CHUNKS];
  struct memo memo[MEMO];
  _Alignas(4096) char notes[RINGS][RING];
};
