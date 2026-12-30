// What happens inside the program for each call that is recorded there. No library, no state but the two areas. A trial.
#include "inside.h"
#include <asm/unistd.h>
#include <asm/stat.h>
#include <linux/stat.h>
#include <linux/fcntl.h>
#include <asm/fcntl.h>
#define L ((struct local *)LOCAL)
#define S ((struct shared *)SHARED)
#define RELAXED __ATOMIC_RELAXED
typedef struct { u64 rax, rdi, rsi, rdx, r10, r8, r9, link; } regs;
#define CALL(at, nr, a, b, c, d) ({ long r_; register long r10_ asm("r10") = (long)(d); register long r8_ asm("r8") = 0; register long r9_ asm("r9") = 0; \
  asm volatile("call *%1" : "=a"(r_) : "r"((u64)(at)), "a"((long)(nr)), "D"((long)(a)), "S"((long)(b)), "d"((long)(c)), "r"(r10_), "r"(r8_), "r"(r9_) : "rcx", "r11", "memory"); r_; })
#define PASS(nr, a, b, c, d) CALL(CODE + 0x10, nr, a, b, c, d)
#define PLAIN(nr, a, b, c, d) CALL(CODE + 0x20, nr, a, b, c, d)

static inline u32 cpu(void) { u32 at = 0; asm("lsl %1,%0" : "=r"(at) : "r"(0x7b)); return at & 0xfff; }
static inline u64 mix(u64 h, u64 word) { unsigned __int128 m = (unsigned __int128)(h ^ word) * 0x9e3779b97f4a7c15ull; return (u64)m ^ (u64)(m >> 64); }
static inline u32 length(const char *s) {
  const u64 *w = (const u64 *)((u64)s & ~7ull); u32 skip = (u64)s & 7;
  u64 v = *w | ((1ull << (8 * skip)) - 1);
  for (;;) { u64 zero = (v - 0x0101010101010101ull) & ~v & 0x8080808080808080ull; if (zero) return (const char *)w + (__builtin_ctzll(zero) >> 3) - s; v = *++w; }
}
static inline u64 hash(u64 h, const char *s, u32 n) {
  while (n >= 8) { h = mix(h, *(const u64 *)s); s += 8; n -= 8; }
  u64 last = n; for (u32 at = 0; at < n; at++) last = last << 8 | (u8)s[at];
  return mix(h, last);
}
static inline int same(const char *a, const char *b, u32 n) {
  for (; n >= 8; n -= 8, a += 8, b += 8) if (*(const u64 *)a != *(const u64 *)b) return 0;
  while (n--) if (*a++ != *b++) return 0;
  return 1;
}
static inline void copy(char *to, const char *from, u32 n) {
  for (; n >= 8; n -= 8, to += 8, from += 8) *(u64 *)to = *(const u64 *)from;
  while (n--) *to++ = *from++;
}
static inline void of_stat(u64 *st, const struct stat *s) {
  st[0] = s->st_dev; st[1] = s->st_ino; st[2] = s->st_mode; st[3] = s->st_size;
  st[4] = s->st_mtime * 1000000000ull + s->st_mtime_nsec; st[5] = s->st_ctime * 1000000000ull + s->st_ctime_nsec;
}
static struct slot *claim(u32 tid) {
  u32 group = cpu(); // all taken, by threads that wait or by some that died: the next CPU's
  for (u32 at = 0;; at = (at + 1) & 3) {
    struct slot *one = &S->slot[group & 255][at]; u32 none = 0;
    if (!__atomic_load_n(&one->busy, RELAXED) && __atomic_compare_exchange_n(&one->busy, &none, tid, 0, __ATOMIC_SEQ_CST, RELAXED)) { one->turn++; return one; }
    if (at == 3) group++;
  }
}

// Notes one look, unless this program noted the same look with the same answer before. Says whether there was room.
static int note(int kind, u32 mode, const char *at, u32 atlen, const char *path, u32 pathlen, int res, const u64 *st, u64 before, u64 after, u32 tid, int *told) {
  struct chunk *c = &S->chunk[L->chunk];
  u64 h = hash(hash(mix(mix(0, (u64)kind << 32 | mode), L->prog | __atomic_load_n(&S->epoch, __ATOMIC_ACQUIRE) << 32), at, atlen), path, pathlen) | 1;
  // Only the recorder writes this table, once it has judged a note: what is in it needs no further one.
  int is_own = S->ownlen && (atlen ? atlen >= S->ownlen && same(at, S->own, S->ownlen) : pathlen >= S->ownlen && same(path, S->own, S->ownlen));
  if (S->usememo) for (u32 i = 0; i < 16; i++) {
    struct memo *one = &S->memo[(h >> 20 ^ i) & (MEMO - 1)];
    u64 there = __atomic_load_n(&one->hash, __ATOMIC_ACQUIRE);
    if (!there) break;
    if (there != h) continue;
    u64 off = __atomic_load_n(&one->note, __ATOMIC_ACQUIRE);
    if (!off) break;
    struct note *n = (struct note *)((char *)S + off);
    if (n->kind != kind || n->mode != mode || n->prog != L->prog || n->at != atlen || n->path != pathlen || !same(n->text, at, atlen) || !same(n->text + atlen, path, pathlen)) break; // two paths with one number: noted each time
    int is_same = n->res == res;
    for (int k = 0; k < 6; k++) is_same &= n->st[k] == st[k];
    if (is_same && (!is_own || (res == 0 && st[1]))) { __atomic_fetch_add(&c->hits[kind], 1, RELAXED); return 1; } // an own path that is absent is noted each time: a stranger can have made and taken away what was ours
    if (is_same) __atomic_fetch_add(&c->again[kind], 1, RELAXED); // own: the recorder has to see it each time
    break;
  }
  // A file that changed just now can change again with the same time, so its content has to be read while the program stands still. What the unit made
  // itself is no input. What the kernel makes up has no time that says anything.
  const char *whole = atlen ? at : path; u32 wholelen = atlen ? atlen : pathlen;
  #define UNDER(d) (wholelen >= sizeof d - 1 && same(whole, d, sizeof d - 1))
  #define IS(d) (wholelen == sizeof d - 1 && !(atlen && pathlen) && same(whole, d, sizeof d - 1))
  int is_device = IS("/dev/null") || IS("/dev/zero") || IS("/dev/full") || IS("/dev/urandom") || IS("/dev/random"); // these never change
  if (is_device) ;
  else if (kind != K_CWD && kind != K_LIST && (UNDER("/proc/") || UNDER("/sys/") || UNDER("/dev/"))) *told = T_MADEUP;
  else if (st[5] && (S->strict > 1 || !is_own) && (kind == K_STAT || kind == K_LSTAT || kind == K_OPEN)) {
    u64 now[2]; PASS(__NR_clock_gettime, 5, now, 0, 0);
    if (st[5] + 20000000ull > now[0] * 1000000000ull + now[1]) *told = T_YOUNG;
  }
  u32 len = (sizeof(struct note) + atlen + pathlen + 7) & ~7u, ring = cpu() % RINGS;
  u64 off = __atomic_fetch_add(&S->ring[ring].head, len, RELAXED);
  if (off + len > RING) { __atomic_fetch_add(&S->full, 1, RELAXED); *told = T_FULL; return 0; }
  struct note *n = (struct note *)(S->notes[ring] + off);
  n->len = len; n->kind = kind; n->mode = mode; n->prog = L->prog; n->chunk = L->chunk; n->tid = tid; n->res = res; n->at = atlen; n->path = pathlen; n->hash = h;
  n->before = before; n->after = after;
  for (int k = 0; k < 6; k++) n->st[k] = st[k];
  copy(n->text, at, atlen); copy(n->text + atlen, path, pathlen);
  __atomic_store_n(&n->done, 1, __ATOMIC_RELEASE);
  __atomic_fetch_add(&c->notes[kind], 1, RELAXED);
  return 1;
}

/// The whole name of the directory that a relative path starts at.
static long name_at(long dir, char *at, u64 room) {
  if (dir == AT_FDCWD) return PASS(__NR_getcwd, at, room, 0, 0) - 1;
  char name[32] = "/proc/self/fd/"; int k = 14, v = dir, digits = 1;
  for (int x = v; x > 9; x /= 10) digits++;
  for (int i = digits; i--; v /= 10) name[k + i] = '0' + v % 10;
  name[k + digits] = 0;
  return PASS(__NR_readlink, name, at, room, 0);
}

long core(regs *r) {
  long nr = r->rax, dir = AT_FDCWD, res;
  u64 a = r->rdi, b = r->rsi, c = r->rdx, d = r->r10;
  const char *path = 0;
  int kind; u32 mode = 0;
  struct chunk *chunk = &S->chunk[L->chunk];
  switch (nr) {
  case __NR_newfstatat: dir = (int)a; path = (const char *)b; kind = d & AT_SYMLINK_NOFOLLOW ? K_LSTAT : K_STAT; mode = d; break;
  case __NR_statx: dir = (int)a; path = (const char *)b; kind = c & AT_SYMLINK_NOFOLLOW ? K_LSTAT : K_STAT; mode = c; if ((d & STATX_BASIC_STATS) != STATX_BASIC_STATS) goto plain; break;
  case __NR_stat: path = (const char *)a; kind = K_STAT; break;
  case __NR_lstat: path = (const char *)a; kind = K_LSTAT; mode = AT_SYMLINK_NOFOLLOW; break;
  case __NR_openat: dir = (int)a; path = (const char *)b; kind = K_OPEN; mode = c; if (c & (O_ACCMODE | O_CREAT | O_TRUNC | O_APPEND | O_PATH | (__O_TMPFILE & ~O_DIRECTORY))) goto plain; break;
  case __NR_open: path = (const char *)a; kind = K_OPEN; mode = b; if (b & (O_ACCMODE | O_CREAT | O_TRUNC | O_APPEND | O_PATH | (__O_TMPFILE & ~O_DIRECTORY))) goto plain; break;
  case __NR_access: path = (const char *)a; kind = K_ACCESS; mode = b; break;
  case __NR_faccessat: dir = (int)a; path = (const char *)b; kind = K_ACCESS; mode = c; break;
  case __NR_faccessat2: dir = (int)a; path = (const char *)b; kind = K_ACCESS; mode = c | d << 4; break;
  case __NR_readlink: path = (const char *)a; kind = K_LINK; break;
  case __NR_readlinkat: dir = (int)a; path = (const char *)b; kind = K_LINK; break;
  case __NR_getcwd: kind = K_CWD; break;
  case __NR_getdents64: kind = K_LIST; break;
  case __NR_rt_sigaction:
    // A handler that has the kernel make a call again needs nobody's guard.
    if (b && *(u64 *)b > 1 && !(((u64 *)b)[1] & 0x10000000)) goto plain;
    __atomic_fetch_add(&chunk->hits[K_SIGNAL], 1, RELAXED);
    return PASS(nr, a, b, c, d);
  default: goto plain;
  }
  u32 tid = PASS(__NR_gettid, 0, 0, 0, 0);
  struct slot *slot = claim(tid); // from here on whoever looks sees that a call began, and whose it is
  slot->nr = nr; slot->path = (u64)path; slot->chunk = L->chunk;
  u64 before = slot->before = __atomic_load_n(&S->writes, __ATOMIC_ACQUIRE);
  struct stat s, t;
  u64 st[6] = {0};
  char at[512]; u32 atlen = 0, pathlen = 0;
  if (kind == K_LIST) {
    PASS(__NR_fstat, a, &s, 0, 0);
    if (S->strict > 1) { // names can come within the tick of the last change, and one piece of a listing can't be compared: the recorder looks first, as today
      u64 now[2]; PASS(__NR_clock_gettime, 5, now, 0, 0);
      if (s.st_ctime * 1000000000ull + s.st_ctime_nsec + 20000000ull > now[0] * 1000000000ull + now[1]) { __atomic_store_n(&slot->busy, 0, __ATOMIC_RELEASE); goto plain; }
    }
    res = PASS(nr, a, b, c, d);
    PASS(__NR_fstat, a, &t, 0, 0);
    of_stat(st, &t);
    if (S->strict == 1 && res >= 0) mode = (u32)hash(res, (const char *)b, res) << 1; // the answer itself: a state can stay the same where the names don't
    if (res < 0 || s.st_mtime_nsec != t.st_mtime_nsec || s.st_ctime_nsec != t.st_ctime_nsec) mode = 1; // it changed under the look
    char name[32] = "/proc/self/fd/"; int k = 14, v = a, digits = 1;
    for (int x = v; x > 9; x /= 10) digits++;
    for (int i = digits; i--; v /= 10) name[k + i] = '0' + v % 10;
    name[k + digits] = 0;
    long n = PASS(__NR_readlink, name, at, sizeof at, 0);
    if (n > 0) atlen = n;
    path = at; pathlen = 0;
  } else {
    char was[512]; long waslen = 0;
    int is_relative = S->strict && kind != K_CWD && path && (u64)path > 4096 && path[0] && path[0] != '/';
    if (is_relative) waslen = name_at(dir, was, sizeof was);
    res = PASS(nr, a, b, c, d);
    if (res == -14) goto end;
    if (kind == K_CWD) { path = (const char *)a; pathlen = res > 0 ? res : 0; goto told; }
    if (!path[0]) { __atomic_fetch_add(&chunk->hits[K_SELF], 1, RELAXED); goto end; } // fstat by another name, or a name that is none: neither asks for anything outside
    pathlen = length(path);
    if (path[0] != '/') {
      long n = name_at(dir, at, sizeof at);
      if (is_relative && (n != waslen || (n > 0 && n < (long)sizeof at && !same(at, was, n)))) __atomic_fetch_add(&S->names_moved, 1, RELAXED); // the record would not be complete
      if (n <= 0 || n >= (long)sizeof at - 1) { __atomic_store_n(&slot->busy, 0, __ATOMIC_RELEASE); goto plain; }
      atlen = n;
    }
    if (res >= 0) switch (kind) {
      case K_OPEN: if (PASS(__NR_fstat, res, &s, 0, 0) == 0) of_stat(st, &s); break;
      case K_LINK: st[0] = hash(1, (const char *)(nr == __NR_readlink ? b : c), res); st[1] = hash(2, (const char *)(nr == __NR_readlink ? b : c), res); break;
      case K_STAT: case K_LSTAT:
        if (nr == __NR_statx) {
          const struct statx *x = (const struct statx *)r->r8;
          st[0] = (u64)x->stx_dev_major << 32 | x->stx_dev_minor; st[1] = x->stx_ino; st[2] = x->stx_mode; st[3] = x->stx_size;
          st[4] = x->stx_mtime.tv_sec * 1000000000ull + x->stx_mtime.tv_nsec; st[5] = x->stx_ctime.tv_sec * 1000000000ull + x->stx_ctime.tv_nsec;
        } else of_stat(st, (const struct stat *)(nr == __NR_newfstatat ? c : b));
    }
  }
told:;
  int why = 0;
  note(kind, mode, at, atlen, path, pathlen, (kind == K_OPEN || kind == K_LIST) && res >= 0 ? 0 : res, st, before, __atomic_load_n(&S->writes, __ATOMIC_ACQUIRE), tid, &why);
  __atomic_store_n(&slot->busy, 0, __ATOMIC_RELEASE);
  if (why) PLAIN(MAGIC_TOLD, why, path, 0, 0);
  return res;
end:
  __atomic_store_n(&slot->busy, 0, __ATOMIC_RELEASE);
  return res;
plain:
  { register long r10_ asm("r10") = d; register long r8_ asm("r8") = r->r8; register long r9_ asm("r9") = r->r9;
    asm volatile("call *%1" : "=a"(res) : "r"((u64)(CODE + 0x20)), "a"(nr), "D"(a), "S"(b), "d"(c), "r"(r10_), "r"(r8_), "r"(r9_) : "rcx", "r11", "memory"); }
  return res;
}
