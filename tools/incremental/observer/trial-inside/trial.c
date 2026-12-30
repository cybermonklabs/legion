// trial.c: starts a program with the recorder's filter and serves its stops. A trial, no product code.
// trial -m plain|filter|stop|page [-c NS: each note costs the recorder that much more] [-k NS: the same for a note about what some unit noted before] [-s NS: the same for each call that stops] [-g FILE: one recorder for all who name it: they pay one after another] [-G: but a lock for each] [-o TABLE] [-t THREADS] [-w PREFIX: own, never remembered] [-n: nothing is remembered] [-e: the table lapses at each new link and each move of a directory or a link] [-S: the repairs for the courses in which a changed file is kept; twice: the page takes no young file for the unit's own, and the listing of a young directory stops] [-d: open door] [-l: say each stopped look] -- PROGRAM ...
#define _GNU_SOURCE
#include "inside.h"
#include <dirent.h>
#include <elf.h>
#include <errno.h>
#include <fcntl.h>
#include <linux/filter.h>
#include <linux/seccomp.h>
#include <pthread.h>
#include <signal.h>
#include <stdatomic.h>
#include <stddef.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/ioctl.h>
#include <sys/mman.h>
#include <sys/prctl.h>
#include <sys/stat.h>
#include <sys/syscall.h>
#include <sys/uio.h>
#include <sys/wait.h>
#include <time.h>
#include <unistd.h>
#ifndef SECCOMP_FILTER_FLAG_WAIT_KILLABLE_RECV
#define SECCOMP_FILTER_FLAG_WAIT_KILLABLE_RECV (1UL << 5)
#endif
static const struct sock_filter own_filter[] = {
#include "filter.inc"
};
static const int INSIDE[] = {SYS_newfstatat, SYS_openat, SYS_open, SYS_stat, SYS_lstat, SYS_statx, SYS_access, SYS_faccessat, SYS_faccessat2, SYS_readlink, SYS_readlinkat, SYS_getdents64, SYS_getcwd, SYS_rt_sigaction};
#define MANY(x) (sizeof(x) / sizeof *(x))
#define MAGIC_PATCH 0x0ffffff3
enum { PLAINMODE, FILTER, STOP, PAGE } mode = PAGE;
static int listener, memfd, says, door, lapses, watched, own_lock;
static struct shared *S;
static u8 *code;
static double now(void) { struct timespec t; clock_gettime(CLOCK_MONOTONIC, &t); return t.tv_sec * 1e6 + t.tv_nsec / 1e3; }

// ---- what is known of a file with code
struct site { u32 off; u8 patched; };
struct patch { u32 off, len, pre; u8 bytes[16], was[16]; }; // pre: bytes before the call that are changed too
struct module { u8 head[4096]; u64 base; int is_static, nsites, npatches; struct site *sites; struct patch *patches; u32 end; u32 cave, cavelen, away; u8 *cavebytes; u32 direct[256]; char name[64]; };
static struct module *modules[4096]; static _Atomic int nmodules; static pthread_mutex_t adding = PTHREAD_MUTEX_INITIALIZER;
static _Atomic u64 setups, setup_ns, learned, learn_ns, refused[8], patches_ns, patched_modules;
static const char *WHY[8] = {"", "more than one thread", "no such file", "no room for the first step", "memory not written", "no room behind the code", "no site", "setup failed"};

static int inside_nr(u32 nr) { for (u32 i = 0; i < MANY(INSIDE); i++) if ((u32)INSIDE[i] == nr) return 1; return 0; }
static u8 *put(u8 *p, const void *b, int n) { memcpy(p, b, n); return p + n; }
static u8 *put32(u8 *p, u32 v) { return put(p, &v, 4); }

static struct module *learn(const char *path, const char *name, u64 at_base) {
  double from = now();
  int fd = open(path, O_RDONLY | O_CLOEXEC); struct stat st;
  if (fd < 0 || fstat(fd, &st) || st.st_size < 4096) return 0;
  u8 *f = mmap(0, st.st_size, PROT_READ, MAP_PRIVATE, fd, 0); close(fd);
  Elf64_Ehdr *e = (void *)f; Elf64_Phdr *ph = (void *)(f + e->e_phoff), *x = 0;
  if (memcmp(f, ELFMAG, 4)) { munmap(f, st.st_size); return 0; }
  u64 low = ~0ull;
  for (int i = 0; i < e->e_phnum; i++) if (ph[i].p_type == PT_LOAD) { if (ph[i].p_vaddr < low) low = ph[i].p_vaddr; if (ph[i].p_flags & PF_X) x = &ph[i]; }
  struct module *m = calloc(1, sizeof *m);
  memcpy(m->head, f, 4096); m->is_static = e->e_type == ET_EXEC; m->base = low & ~4095ull;
  snprintf(m->name, sizeof m->name, "%s", name);
  // offsets below are from the first byte of the first segment
  u32 start = x->p_vaddr - m->base, size = x->p_filesz; const u8 *t = f + x->p_offset;
  m->end = start + size; m->cave = (m->end + 15) & ~15u; u32 room = ((m->end + 4095) & ~4095u) - m->cave;
  int is_go = memmem(f, st.st_size, "\xff Go buildinf:", 14) != 0, cap = 0;
  m->cavebytes = malloc(4096); u8 *c = m->cavebytes; m->patches = malloc(sizeof(struct patch) * 256);
  // Three rounds: what surely looks at paths, then what the caller decides, then nothing more.
  for (const u8 *p = t; (p = memmem(p, t + size - p, "\x0f\x05", 2)); p += 2) {
    if (m->nsites == cap) m->sites = realloc(m->sites, (cap = cap * 2 + 64) * sizeof *m->sites);
    m->sites[m->nsites++] = (struct site){start + (p - t), 0};
  }
  for (int round = 0; round < 2; round++) for (int i = 0; i < m->nsites; i++) {
    const u8 *p = t + m->sites[i].off - start; int moved = 0;
    if (p - t < 64 || p + 16 > t + size || m->sites[i].patched) continue;
    u32 nr = p[-5] == 0xb8 ? *(u32 *)(p - 4) : ~0u;
    for (int back = 6; nr == ~0u && back < 40; back++) if (p[-back] == 0xb8 && *(u32 *)(p - back + 1) < 0x1d0) nr = *(u32 *)(p - back + 1);
    int is_near = p[-5] == 0xb8 && nr < 0x1d0;
    if (p[2] == 0x48 && p[3] == 0x3d && p[6] == 0xff && p[7] == 0xff && p[5] == 0xf0) moved = 6;
    else if (p[2] == 0x3d && p[4] == 0xf0 && p[5] == 0xff && p[6] == 0xff) moved = 5;
    else if (is_go && !memcmp(p + 2, "\x89\x44\x24\x28\xc3", 5)) moved = 4;
    else if (is_near && inside_nr(nr) && (p[2] == 0x48 || p[2] == 0x49 || p[2] == 0x4c || p[2] == 0x4d) && (p[3] == 0x85 || p[3] == 0x89 || p[3] == 0x63) && p[4] >= 0xc0 && p[4] < 0xff) moved = 3;
    else if (is_near && inside_nr(nr) && p[2] == 0x48 && p[3] == 0x83 && p[4] == 0xf8) moved = 4;
    // The same with other instructions between the number and the call. The changed place looks at the number that is there when it runs, so a wrong guess here does no harm.
    else if (!is_go && nr < 0x1d0 && inside_nr(nr) && p[2] >= 0x48 && p[2] <= 0x4d && (p[3] == 0x85 || p[3] == 0x89 || p[3] == 0x63) && p[4] >= 0xc0) moved = 3;
    else if (!is_go && nr < 0x1d0 && inside_nr(nr) && p[2] == 0x83 && p[3] >= 0xf8) moved = 3;
    else if (!is_go && nr < 0x1d0 && inside_nr(nr) && !memcmp(p + 2, "\x89\xc1\xc1\xf9\x1f", 5)) moved = 5;
    int ends = 0, pre = 0;
    // Too little room behind the call, and a move between two registers before it: the change begins there.
    if (!moved && !is_go && nr < 0x1d0 && inside_nr(nr) && p[-3] >= 0x48 && p[-3] <= 0x4d && p[-2] == 0x89 && p[-1] >= 0xc0) pre = 3;
    if (!moved && !pre && !is_go && !memcmp(p + 2, "\x5b\xc3\x0f\x1f", 4)) moved = 2, ends = 1, nr = SYS_openat; // the C library's one place for calls that a thread can be cancelled in
    if (!(moved || pre) || (round == 0) != (nr < 0x1d0 && inside_nr(nr)) || (round == 1 && nr < 0x1d0) || (round == 1 && !is_go)) continue;
    if (c - m->cavebytes + 64 > room || m->npatches == 255) break;
    u32 here = m->cave + (c - m->cavebytes), back = m->sites[i].off + 2 + moved;
    u8 *b = c; c = put(c, p - pre, pre);
    c = put32(put(c, "\x3d", 1), 0x1c0);                         // cmp $0x1c0,%eax
    c = put(c, "\x73\x1a", 2);                                   // jae direct
    c = put32(put(c, "\x0f\xa3\x04\x25", 4), LOCAL + offsetof(struct local, inside)); // bt %eax,inside
    c = put(c, "\x73\x10", 2);                                   // jnc direct
    c = put32(put(c, "\x48\x8d\x0d", 3), 9 + 2);                 // lea ret(%rip),%rcx
    c = put32(put(c, "\x41\xbb", 2), is_go ? ENTRY_GO : ENTRY_C); c = put(c, "\x41\xff\xe3", 3); // jmp entry
    m->direct[m->npatches] = here + (c - b); c = put(c, "\x0f\x05", 2); // direct: syscall
    c = put(c, p + 2, moved);                                    // ret: what stood behind the call
    if (!ends) { c = put(c, "\xe9", 1); c = put32(c, back - (here + (c - b) + 4)); }
    struct patch *q = &m->patches[m->npatches++];
    q->off = m->sites[i].off - pre; q->pre = pre; q->len = ends || pre ? 5 : 2 + moved; memset(q->bytes, 0x90, 16); memcpy(q->was, p - pre, 16); q->bytes[0] = 0xe9; put32(q->bytes + 1, here - (q->off + 5));
    m->sites[i].patched = 1; if (says) fprintf(stderr, "place %s %lx %d\n", name, (unsigned long)(m->base + q->off), q->len);
  }
  // Where a thread is sent that is held in a place which has to change: mov $MAGIC_PATCH,%eax; syscall; jmp *back
  if (m->npatches) { m->away = m->cave + (c - m->cavebytes); c = put32(put(c, "\xb8", 1), MAGIC_PATCH); c = put(c, "\x0f\x05\xe9\0\0\0\0", 7); }
  m->cavelen = c - m->cavebytes;
  munmap(f, st.st_size);
  if (nmodules == 4096) { fprintf(stderr, "trial: 4096 files with code\n"); _exit(9); }
  if (says) fprintf(stderr, "learned %s: %d places, %d changed, end %x, static %d\n", path, m->nsites, m->npatches, m->end, m->is_static);
  modules[nmodules] = m; nmodules++; learned++; learn_ns += (u64)((now() - from) * 1e3);
  return m;
}

static int is_site(struct module *m, u32 off) {
  int low = 0, high = m->nsites - 1;
  while (low <= high) { int at = (low + high) / 2; if (m->sites[at].off == off) return at + 1; if (m->sites[at].off < off) low = at + 1; else high = at - 1; }
  return 0;
}
static int peek(int tid, u64 at, void *to, u64 n) { struct iovec a = {to, n}, b = {(void *)at, n}; return process_vm_readv(tid, &a, 1, &b, 1, 0) == (ssize_t)n; }
static int poke(int tid, u64 at, const void *from, u64 n) { struct iovec a = {(void *)from, n}, b = {(void *)at, n}; return process_vm_writev(tid, &a, 1, &b, 1, 0) == (ssize_t)n; }

static int is_direct(struct module *m, u32 off) { for (int i = 0; i < m->npatches; i++) if (m->direct[i] == off) return 1; return 0; }
/// Which file the code at this place is of, and where its first segment lies.
static struct module *find(int tid, u64 ip, u64 *base) {
  u8 head[4096];
  for (int i = 0; i < nmodules; i++) {
    struct module *m = modules[i];
    if (m->is_static) { if (ip < m->base || ip - m->base > m->cave + m->cavelen || !(is_site(m, ip - 2 - m->base) || is_direct(m, ip - 2 - m->base))) continue; *base = m->base; if (peek(tid, *base, head, 4096) && !memcmp(head, m->head, 4096)) return m; continue; }
    for (int s = 0; s < m->nsites + m->npatches; s++) if (((ip - 2 - (s < m->nsites ? m->sites[s].off : m->direct[s - m->nsites])) & 4095) == 0) {
      *base = ip - 2 - (s < m->nsites ? m->sites[s].off : m->direct[s - m->nsites]);
      if (peek(tid, *base, head, 4096) && !memcmp(head, m->head, 4096)) return m;
    }
  }
  char path[64], line[4400]; snprintf(path, sizeof path, "/proc/%d/maps", tid);
  FILE *f = fopen(path, "re"); struct module *m = 0; u64 first = 0; char prior[4200] = "";
  while (f && fgets(line, sizeof line, f)) {
    u64 from, to, off; char rights[8], file[4200] = ""; unsigned a, b; u64 ino;
    if (sscanf(line, "%lx-%lx %7s %lx %x:%x %lu %4199[^\n]", &from, &to, rights, &off, &a, &b, &ino, file) < 7) continue;
    if (strcmp(file, prior)) { first = from; strcpy(prior, file); }
    if (ip >= from && ip < to) {
      if (file[0] != '/') break;
      snprintf(path, sizeof path, "/proc/%d/map_files/%lx-%lx", tid, from, to);
      pthread_mutex_lock(&adding);
      const char *name = strrchr(file, '/') + 1;
      m = learn(file, name, first);
      pthread_mutex_unlock(&adding);
      *base = first; if (m && !m->is_static) m->base = 0;
      break;
    }
  }
  if (f) fclose(f);
  return m;
}

// ---- what is known of a thread
static _Atomic u8 *state;   // bit 0: known, 1: the page is there, 2: not to be set up, 3: the first step runs
static u16 *program;        // by thread
static struct { char name[24]; } programs[2048]; static _Atomic int nprograms = 1; static pthread_mutex_t naming = PTHREAD_MUTEX_INITIALIZER;
static _Atomic u32 nchunks = 1; static _Atomic u32 told[2048][TELLS];
static struct pending { int tid; u64 at; u8 old[96]; int len; u32 nr; struct module *m; u64 base; double from; } pending[256];
static _Atomic u32 (*counts)[512][3]; // by program, call, and where it stopped: 0 at a place of its own, 1 sent by the page, 2 in a program without a page

static int name_of(int tid) {
  char path[64], to[4096]; snprintf(path, sizeof path, "/proc/%d/exe", tid);
  ssize_t n = readlink(path, to, sizeof to - 1); if (n < 0) n = 0;
  to[n] = 0; char *base = strrchr(to, '/'); base = base ? base + 1 : to;
  char *gone = strstr(base, " (deleted)"); if (gone) *gone = 0;
  pthread_mutex_lock(&naming);
  int i; for (i = 1; i < nprograms; i++) if (!strncmp(programs[i].name, base, 23)) break;
  if (i == nprograms && i < 2047) { snprintf(programs[i].name, 24, "%.23s", base); nprograms++; }
  pthread_mutex_unlock(&naming);
  return i;
}
static int memory(int tid) { char path[64]; snprintf(path, sizeof path, "/proc/%d/mem", tid); return open(path, O_RDWR | O_CLOEXEC); }
static int threads(int tid) { char path[64]; struct stat s; snprintf(path, sizeof path, "/proc/%d/task", tid); return stat(path, &s) ? 0 : (int)s.st_nlink - 2; }

static const u8 BOOT1[] = {
  0x48,0x8d,0x64,0x24,0x80,             // lea -128(%rsp),%rsp
  0x57,0x56,0x52,0x41,0x52,0x41,0x50,0x41,0x51, // push rdi rsi rdx r10 r8 r9
  0x41,0x89,0xc0,                       // mov %eax,%r8d
  0xbf,0x00,0x00,0x10,0x00,             // mov $CODE,%edi
  0xbe,0x00,0x40,0x00,0x00,             // mov $CODELEN,%esi
  0xba,0x05,0x00,0x00,0x00,             // mov $5,%edx
  0x41,0xba,0x01,0x00,0x10,0x00,        // mov $(NOREPLACE|SHARED),%r10d
  0x45,0x31,0xc9,                       // xor %r9d,%r9d
  0xb8,0x09,0x00,0x00,0x00, 0x0f,0x05,  // mmap
  0xb9,0x60,0x00,0x10,0x00, 0xff,0xe1 }; // jmp boot2

// Changes the places of a file in a process with one thread. `held` is where that thread goes on after its call. If that is behind one of these
// places, the place is changed later: gives 1 and the thread is to make its call again, by way of `away`.
static int gone(u64 id) { return ioctl(listener, SECCOMP_IOCTL_NOTIF_ID_VALID, &id) != 0; }
static _Atomic u64 killed;
static struct { _Atomic int tid; struct module *m; u64 base; int at; u32 nr; } moving[256];
static int patch(u64 id, int tid, int fd, struct module *m, u64 base, u64 held, u32 nr) {
  double from = now(); int later = 0;
  u8 first[2];
  if (!m->npatches) return 0;
  for (int i = 0; i < m->npatches && i < 2; i++) if (pread(fd, first, 1, base + m->patches[i].off) != 1 || first[0] == 0xe9) return 0;
  if (pwrite(fd, m->cavebytes, m->cavelen, base + m->cave) != m->cavelen) { refused[4]++; return 0; }
  for (int i = 0; i < m->npatches; i++) {
    struct patch *p = &m->patches[i];
    if (p->pre && base + p->off + p->pre + 2 == held) continue; // stays as it is in this process
    if (!p->pre && base + p->off + 2 == held) {
      u8 to[5] = {0xe9}; u32 rel = m->away - (p->off + 7); memcpy(to + 1, &rel, 4);
      u8 back[4]; rel = p->off - (m->away + 12); memcpy(back, &rel, 4);
      int k = 0; for (;; k = (k + 1) & 255) { int was = moving[k].tid; if ((was == 0 || was == tid || (kill(was, 0) && errno == ESRCH)) && atomic_compare_exchange_strong(&moving[k].tid, &was, tid)) break; }
      moving[k].m = m; moving[k].base = base; moving[k].at = i; moving[k].nr = nr; later = 1;
      if (pwrite(fd, back, 4, base + m->away + 8) != 4 || pwrite(fd, to, 5, held) != 5) { if (gone(id)) { killed++; moving[k].tid = 0; return 0; } fprintf(stderr, "trial: half written\n"); _exit(9); }
    } else if (pwrite(fd, p->bytes, p->len, base + p->off) != p->len) { refused[4]++; return 0; }
  }
  patched_modules++; patches_ns += (u64)((now() - from) * 1e3);
  return later;
}
static void moved_away(struct seccomp_notif *q, struct seccomp_notif_resp *r) {
  for (int k = 0; k < 256; k++) if (moving[k].tid == (int)q->pid) {
    struct patch *p = &moving[k].m->patches[moving[k].at]; int fd = memory(q->pid);
    u8 all[16]; memcpy(all, p->was, 16); memcpy(all, p->bytes, p->len); // the jump away can have covered more than the place itself: that comes back
    if (pwrite(fd, all, 8, moving[k].base + p->off) != 8) { if (gone(q->id)) { killed++; close(fd); moving[k].tid = 0; return; } fprintf(stderr, "trial: half written\n"); _exit(9); }
    close(fd); *r = (struct seccomp_notif_resp){.id = q->id, .val = moving[k].nr}; moving[k].tid = 0;
    return;
  }
  fprintf(stderr, "trial: %d was sent away by nobody\n", q->pid); _exit(9);
}

/// Sets a program up at its first stop: the thread gets the page's descriptor in place of its call, maps it, and makes the call again.
/// Says whether the call was answered so.
static int set_up(struct seccomp_notif *q) {
  int tid = q->pid; double from = now(); u64 ip = q->data.instruction_pointer, base;
  if (threads(tid) != 1) { refused[1]++; return 0; }
  struct module *m = find(tid, ip, &base);
  if (!m) { refused[2]++; return 0; }
  if (ip + sizeof BOOT1 > base + ((m->end + 4095) & ~4095u)) { refused[3]++; return 0; }
  struct pending *p = 0;
  for (int i = 0; i < 256; i++) if (pending[i].tid == tid) pending[i].tid = 0; // of a process before, killed in the middle
  for (int i = 0; i < 256 && !p; i++) { int was = pending[i].tid; if ((was == 0 || (kill(was, 0) && errno == ESRCH)) && __atomic_compare_exchange_n(&pending[i].tid, &was, tid, 0, __ATOMIC_ACQ_REL, __ATOMIC_RELAXED)) p = &pending[i]; }
  if (!p) { refused[7]++; return 0; }
  int fd = memory(tid);
  p->at = ip; p->len = sizeof BOOT1; p->nr = q->data.nr; p->m = m; p->base = base; p->from = from; // never the whole of it: that would give the place away for a moment
  if (fd < 0 || pread(fd, p->old, p->len, ip) != p->len || pwrite(fd, BOOT1, p->len, ip) != p->len) { refused[4]++; if (fd >= 0) close(fd); p->tid = 0; return 0; }
  close(fd);
  state[tid] = 1 | 8; // before the thread goes on: another one of ours can hear of its next step first
  struct seccomp_notif_addfd add = {.id = q->id, .flags = SECCOMP_ADDFD_FLAG_SEND, .srcfd = memfd};
  if (ioctl(listener, SECCOMP_IOCTL_NOTIF_ADDFD, &add) < 0) { fd = memory(tid); if (fd >= 0) { if (pwrite(fd, p->old, p->len, ip) < 0) {} close(fd); } refused[7]++; p->tid = 0; return errno == ENOENT; }
  return 1;
}
static _Atomic u64 forked;
/// Says to a process whose notes these are, while it is held and surely there. What it notes has this number.
static int number(int tid, int prog, u64 resume) {
  u32 chunk = nchunks++ % CHUNKS; snprintf(S->chunk[chunk].name, 24, "%s", programs[prog].name);
  struct local l = {.busy = 0, .chunk = chunk, .prog = prog, .resume = resume};
  for (u32 i = 0; i < MANY(INSIDE); i++) l.inside[INSIDE[i] / 64] |= 1ull << (INSIDE[i] % 64);
  return poke(tid, LOCAL, &l, sizeof l);
}
static void finish(struct seccomp_notif *q, struct seccomp_notif_resp *r) {
  int tid = q->pid; struct pending *p = 0;
  for (int i = 0; i < 256; i++) if (pending[i].tid == tid) p = &pending[i];
  if (!p) { fprintf(stderr, "trial: %d ends a setup that nobody began\n", tid); _exit(9); }
  int fd = memory(tid);
  if (pwrite(fd, p->old, p->len, p->at) != p->len) { if (gone(q->id)) { killed++; if (fd >= 0) close(fd); p->tid = 0; return; } fprintf(stderr, "trial: the old code of %d is not back\n", tid); _exit(9); }
  patch(q->id, tid, fd, p->m, p->base, 0, 0);
  close(fd);
  int prog = name_of(tid);
  u64 resume = p->at - 2; for (int i = 0; i < p->m->npatches; i++) if (p->m->patches[i].pre && p->base + p->m->patches[i].off + p->m->patches[i].pre == resume) resume -= p->m->patches[i].pre;
  if (!number(tid, prog, resume)) { if (gone(q->id)) { killed++; p->tid = 0; return; } fprintf(stderr, "trial: %d has no area\n", tid); _exit(9); }
  program[tid] = prog; state[tid] = 1 | 2;
  *r = (struct seccomp_notif_resp){.id = q->id, .val = p->nr};
  setups++; setup_ns += (u64)((now() - p->from) * 1e3);
  p->tid = 0;
}

// What the real recorder does for each note is not in this trial. It is charged as time that one thread spends, for this unit alone or, with -g, for all.
static u64 charge, again_charge, stop_charge; static _Atomic u64 *asked; static _Atomic u64 first_ever;
#define ASKED (1u << 23)
static _Atomic u32 own_gate, *gate = &own_gate; static _Atomic u64 charged;
static void pay(u64 ns) {
  u32 none = 0;
  if (!atomic_compare_exchange_strong(gate, &none, 1)) while (atomic_exchange(gate, 2)) syscall(SYS_futex, gate, 0 /*WAIT*/, 2, 0, 0, 0);
  double until = now() + ns / 1e3; while (now() < until) __builtin_ia32_pause(); charged++;
  if (atomic_exchange(gate, 0) == 2) syscall(SYS_futex, gate, 1 /*WAKE*/, 1, 0, 0, 0);
}
/// Today's way, priced the same: a look that this unit asked before costs `known`, one that only another unit asked `again_charge`, a new one `charge`;
/// all else `stop_charge`. Only the path is compared, so it errs to the cheap side.
static u64 known_charge; static u64 *mine;
static int is_first_ever(u64 h) { for (u32 i = 0; i < 64; i++) { _Atomic u64 *one = &asked[(h >> 8 ^ i) & (ASKED - 1)]; u64 none = 0; if (*one == h) return 0; if (atomic_compare_exchange_strong(one, &none, h)) { first_ever++; return 1; } if (none == h) return 0; } return 1; }
static u64 stop_price(struct seccomp_notif *q) {
  int nr = q->data.nr, at = -1;
  switch (nr) { case SYS_newfstatat: case SYS_statx: case SYS_faccessat: case SYS_faccessat2: case SYS_readlinkat: at = 1; break;
    case SYS_openat: at = q->data.args[2] & (O_ACCMODE | O_CREAT | O_TRUNC) ? -1 : 1; break; case SYS_open: at = q->data.args[1] & (O_ACCMODE | O_CREAT | O_TRUNC) ? -1 : 0; break;
    case SYS_stat: case SYS_lstat: case SYS_access: case SYS_readlink: at = 0; break; case SYS_getdents64: case SYS_getcwd: case SYS_rt_sigaction: return known_charge; }
  if (at < 0 || !asked) return stop_charge;
  char path[512] = ""; struct iovec a = {path, 511}, b = {(void *)q->data.args[at], 511}; if (process_vm_readv(q->pid, &a, 1, &b, 1, 0) < 0) return stop_charge;
  u64 h = 14695981039346656037ull; for (const char *p = path; *p && p < path + 511; p++) h = (h ^ (u8)*p) * 1099511628211ull; h = (h ^ (u64)nr) * 1099511628211ull; h ^= h >> 29; h |= 1;
  if (!mine) mine = calloc(1 << 22, 8);
  for (u32 i = 0; i < 64; i++) { u64 *one = &mine[(h ^ i) & ((1 << 22) - 1)]; if (*one == h) return known_charge; if (!*one) { *one = h; break; } }
  return is_first_ever(h) ? charge : again_charge;
}
/// Whether nobody asked this before, in any unit that names the same file.
static int is_first(const char *path, const struct note *n) {
  if (!asked) return 1;
  u64 h = 14695981039346656037ull; for (const char *p = path; *p; p++) h = (h ^ (u8)*p) * 1099511628211ull;
  h = (h ^ n->st[1]) * 1099511628211ull; h = (h ^ n->st[5]) * 1099511628211ull; h = (h ^ (u64)(n->res < 0)) * 1099511628211ull; h ^= h >> 29; h |= 1;
  for (u32 i = 0; i < 64; i++) { _Atomic u64 *one = &asked[(h >> 8 ^ i) & (ASKED - 1)]; u64 none = 0; if (*one == h) return 0; if (atomic_compare_exchange_strong(one, &none, h)) { first_ever++; return 1; } if (none == h) return 0; }
  return 1;
}
// Reads all notes so far, before anything else happens to a call that stops. Looks at each path itself and compares that with what the program saw.
static _Atomic int standing[64], nstanding; static _Atomic u64 too_young, held_back; // threads whose link or rename was let go, and which were not heard of since
static void heard(int tid) { if (nstanding) for (int i = 0; i < 64; i++) { int was = tid; if (standing[i] == tid && atomic_compare_exchange_strong(&standing[i], &was, 0)) nstanding--; } }
static pthread_mutex_t draining = PTHREAD_MUTEX_INITIALIZER; static u64 tail[RINGS], unfinished; static _Atomic u64 drain_ns;
enum { SAME, OWN_MOVED, MOVED, COMPARES }; static u64 compared[KINDS][COMPARES]; static char movedpath[8][300];
static void drain(void) {
  int any = 0; for (int i = 0; i < RINGS; i++) any |= atomic_load(&S->ring[i].head) != __atomic_load_n(&tail[i], __ATOMIC_RELAXED);
  if (!any) return;
  pthread_mutex_lock(&draining); double from = now();
  for (int i = 0; i < RINGS; i++) for (u64 head = atomic_load(&S->ring[i].head); tail[i] < head && tail[i] < RING;) {
    struct note *n = (void *)(S->notes[i] + tail[i]);
    if (!__atomic_load_n(&n->done, __ATOMIC_ACQUIRE)) { unfinished++; break; }
    char path[5200]; int k = n->at; memcpy(path, n->text, k); if (n->at && n->path) path[k++] = '/'; memcpy(path + k, n->text + n->at, n->path); path[k + n->path] = 0;
    int is_own = S->ownlen && !strncmp(path, S->own, S->ownlen), is_same = 1; struct stat s;
    if (n->kind == K_STAT || n->kind == K_LSTAT || n->kind == K_OPEN || n->kind == K_LIST) {
      int r = fstatat(AT_FDCWD, path, &s, n->kind == K_LSTAT ? AT_SYMLINK_NOFOLLOW : 0) ? -errno : 0;
      is_same = r == n->res && (r || (s.st_dev == n->st[0] || n->st[0] >> 32) );
      if (!r && is_same) is_same = s.st_ino == n->st[1] && s.st_mode == n->st[2] && (u64)s.st_size == n->st[3] && s.st_mtim.tv_sec * 1000000000ull + s.st_mtim.tv_nsec == n->st[4] && s.st_ctim.tv_sec * 1000000000ull + s.st_ctim.tv_nsec == n->st[5];
      if (n->kind == K_LIST && n->mode & 1) is_same = 0;
    }
    if (charge) pay(is_first(path, n) ? charge : again_charge);
    if (!strncmp(path, "/proc/", 6) || !strncmp(path, "/sys/", 5) || (!strncmp(path, "/dev/", 5) && strcmp(path, "/dev/null") && strcmp(path, "/dev/zero") && strcmp(path, "/dev/full") && strcmp(path, "/dev/urandom") && strcmp(path, "/dev/random"))) { __atomic_store_n(&tail[i], tail[i] + n->len, __ATOMIC_RELAXED); continue; } // came by a stop
    int how = is_same ? SAME : is_own ? OWN_MOVED : MOVED;
    if (how == MOVED && strncmp(path, "/proc/", 6)) { static int k_; if (k_ < 8) snprintf(movedpath[k_++], 300, "%s %s res %d, saw %lu %lu %lo %lu %lu %lu, found %lu %lu %o %lu %lu %lu: %.120s", programs[n->prog].name, n->kind == K_OPEN ? "open" : n->kind == K_LIST ? "list" : "stat", n->res, n->st[0], n->st[1], n->st[2], n->st[3], n->st[4], n->st[5], s.st_dev, s.st_ino, s.st_mode, s.st_size, s.st_mtim.tv_sec * 1000000000ull + s.st_mtim.tv_nsec, s.st_ctim.tv_sec * 1000000000ull + s.st_ctim.tv_nsec, path); }
    compared[n->kind][how]++;
    int may = 1;
    if (S->strict) {
      heard(n->tid);
      struct timespec t; clock_gettime(CLOCK_REALTIME, &t); u64 at = t.tv_sec * 1000000000ull + t.tv_nsec;
      if (n->kind != K_LINK && n->st[5] && n->st[5] + 20000000ull > at) may = 0, too_young++;
      if (nstanding) may = 0, held_back++;
    }
    if (may && S->usememo && is_same && (!is_own || (n->res == 0 && n->st[1]))) for (u32 j = 0; j < 16; j++) {
      struct memo *one = &S->memo[(n->hash >> 20 ^ j) & (MEMO - 1)]; u64 there = atomic_load(&one->hash);
      if (there && there != n->hash) continue;
      atomic_store(&one->note, (u64)((char *)n - (char *)S)); atomic_store(&one->hash, n->hash); break;
    }
    __atomic_store_n(&tail[i], tail[i] + n->len, __ATOMIC_RELAXED);
  }
  drain_ns += (u64)((now() - from) * 1e3); pthread_mutex_unlock(&draining);
}
static _Atomic u64 died, scans;
static int is_dead(int tid) { char path[64], b[256]; snprintf(path, sizeof path, "/proc/%d/stat", tid); int fd = open(path, O_RDONLY | O_CLOEXEC); if (fd < 0) return 1; ssize_t n = read(fd, b, 255); close(fd); if (n <= 0) return 1; b[n] = 0; char *p = strrchr(b, ')'); return p && (p[2] == 'Z' || p[2] == 'X'); }
/// A look that its process did not live to end: the mark goes away again before the program sees an answer, so one that stands belongs to a program that saw none.
static void bury(void) {
  static struct { u32 who, turn; } seen[256 * 4]; scans++;
  for (int i = 0; i < 256 * 4; i++) { struct slot *s = &S->slot[i / 4][i % 4]; u32 who = atomic_load(&s->busy), turn = s->turn;
    if (who && who == seen[i].who && turn == seen[i].turn && is_dead(who)) { if (atomic_compare_exchange_strong(&s->busy, &who, 0)) died++; who = 0; }
    seen[i].who = who; seen[i].turn = turn; }
}
static void *polls(void *_) { for (int i = 0;; i++) { usleep(500); drain(); if (i % 10 == 0) { bury(); if (nstanding) for (int k = 0; k < 64; k++) { int who = standing[k]; if (who && is_dead(who)) heard(who); } } } return 0; }
/// Where everything stands that is below this process, for a run that doesn't end.
static void say_all(int root) {
  char p[320], b[1400]; DIR *d = opendir("/proc");
  for (struct dirent *e; d && (e = readdir(d));) {
    int pid = atoi(e->d_name), above = 0; if (!pid) continue;
    char what[300] = "", call[200] = "", st[600] = ""; ssize_t n;
    snprintf(p, sizeof p, "/proc/%d/cmdline", pid); int fd = open(p, O_RDONLY | O_CLOEXEC); if (fd >= 0) { n = read(fd, what, 200); for (int i = 0; i < n; i++) if (what[i] < 32) what[i] = ' '; close(fd); }
    snprintf(p, sizeof p, "/proc/%d/task", pid); struct stat s; int many = stat(p, &s) ? 0 : (int)s.st_nlink - 2;
    snprintf(p, sizeof p, "/proc/%d/syscall", pid); fd = open(p, O_RDONLY | O_CLOEXEC); if (fd >= 0) { n = read(fd, call, 199); if (n > 0) call[n - 1] = 0; close(fd); }
    snprintf(p, sizeof p, "/proc/%d/stat", pid); fd = open(p, O_RDONLY | O_CLOEXEC); if (fd >= 0) { n = read(fd, st, 599); if (n > 0) st[n] = 0; close(fd); }
    char *z = strrchr(st, ')'); unsigned long ut = 0, sy = 0; if (z) sscanf(z + 2, "%*c %d %*d %*d %*d %*d %*u %*u %*u %*u %*u %lu %lu", &above, &ut, &sy); if (above != root) continue;
    snprintf(b, sizeof b, "trial: stuck: %d %c %d threads, ticks %lu+%lu, call %s, state %d: %s\n", pid, z ? z[2] : '?', many, ut, sy, call, state[pid], what); if (write(2, b, strlen(b)) < 0) {}
    say_all(pid);
  }
  if (d) closedir(d);
}
static void *watches(void *_) {
  sleep(50); fprintf(stderr, "trial: stuck: %d runs for 50 s\n", getpid()); say_all(getpid());
  for (int i = 0; i < 1024; i++) { struct slot *s = &S->slot[i / 4][i % 4]; if (s->busy) fprintf(stderr, "trial: stuck: a mark of %u, call %u\n", s->busy, s->nr); }
  for (int i = 0; i < 256; i++) { if (pending[i].tid) fprintf(stderr, "trial: stuck: %d is set up\n", pending[i].tid); if (moving[i].tid) fprintf(stderr, "trial: stuck: %d is sent away\n", moving[i].tid); }
  return 0;
}
static void crashed(int s) { char t[] = "trial: signal 00 in the recorder\n"; t[14] += s / 10; t[15] += s % 10; if (write(2, t, sizeof t - 1) < 0) {} _exit(9); }

static _Atomic u64 lapsed[3];
/// What this call can turn a path to: a new link, or a directory or link that is moved. The table ends before it goes on.
static void lapse(struct seccomp_notif *q) {
  int nr = q->data.nr, is_link = nr == SYS_symlink || nr == SYS_symlinkat || nr == SYS_mount;
  if (!is_link && nr != SYS_rename && nr != SYS_renameat && nr != SYS_renameat2) return;
  if (!is_link) {
    char path[4400], name[4096] = ""; u64 at = q->data.args[nr == SYS_rename ? 0 : 1]; int dir = nr == SYS_rename ? AT_FDCWD : (int)q->data.args[0];
    struct iovec a = {name, 4095}, b = {(void *)at, 4096 - (at & 4095)}; if (b.iov_len > 4095) b.iov_len = 4095;
    ssize_t n = process_vm_readv(q->pid, &a, 1, &b, 1, 0); if (n == (ssize_t)b.iov_len && !memchr(name, 0, n)) { a.iov_base = name + n; a.iov_len = 4095 - n; b.iov_base = (void *)(at + n); b.iov_len = 4095 - n; if (process_vm_readv(q->pid, &a, 1, &b, 1, 0) < 0) {} }
    if (name[0] == '/') snprintf(path, sizeof path, "%s", name); else if (dir == AT_FDCWD) snprintf(path, sizeof path, "/proc/%d/cwd/%s", q->pid, name); else snprintf(path, sizeof path, "/proc/%d/fd/%d/%s", q->pid, dir, name);
    struct stat s; if (lstat(path, &s) == 0 && !S_ISDIR(s.st_mode) && !S_ISLNK(s.st_mode)) return;
  }
  lapsed[is_link ? 0 : 1]++;
  if (S->strict) { int i = 0; for (;; i = (i + 1) & 63) { int none = 0; if (atomic_compare_exchange_strong(&standing[i], &none, (int)q->pid)) break; } nstanding++; }
  if (lapses) atomic_fetch_add(&S->epoch, 1);
}
static void *serve(void *_) {
  for (;;) {
    struct seccomp_notif q = {0}; struct seccomp_notif_resp r = {0};
    if (ioctl(listener, SECCOMP_IOCTL_NOTIF_RECV, &q)) { if (errno == ENOENT || errno == EINTR) { struct { int fd; short a, b; } f = {listener, 0, 0}; if (syscall(SYS_poll, &f, 1, 0) == 1 && f.b & 0x10) return 0; continue; } return 0; }
    r = (struct seccomp_notif_resp){.id = q.id, .flags = SECCOMP_USER_NOTIF_FLAG_CONTINUE};
    if (mode == PAGE) { heard(q.pid); drain(); }
    int tid = q.pid, nr = q.data.nr; u64 ip = q.data.instruction_pointer;
    if (nr == MAGIC_OK) { finish(&q, &r); goto answer; }
    if (nr == MAGIC_TOLD) { told[program[tid]][q.data.args[0] % TELLS]++; r.val = 0; r.flags = 0; goto answer; }
    if (nr == MAGIC_PATCH) { moved_away(&q, &r); goto answer; }
    u8 s = state[tid];
    if (nr == SYS_execve || nr == SYS_execveat) {
      if (!program[tid]) program[tid] = name_of(tid);
      counts[program[tid]][nr][0]++; state[tid] = 0; program[tid] = 0; goto answer;
    }
    if (!(s & 1)) { // the first stop of this thread or of a new program
      u64 magic = 0; struct local l;
      if (mode == PAGE && peek(tid, CODE, &magic, 8) && !memcmp(&magic, "INSIDE01", 8)) { s = 1 | 2; if (peek(tid, LOCAL, &l, sizeof l)) { program[tid] = l.prog; if (!l.prog) { program[tid] = name_of(tid); number(tid, program[tid], 0); forked++; } } }
      else { program[tid] = name_of(tid); s = 1; if (mode == PAGE && set_up(&q)) continue; if (mode == PAGE) s |= 4; }
      state[tid] = s;
    }
    int is_sent = ip == PLAIN_IP;
    if (s & 2 && !is_sent && ip > CODE + CODELEN) { // a file that came later, as the C library: its places are changed while it has one thread
      u64 base; u8 there[2];
      struct module *m = peek(tid, ip - 2, there, 2) && threads(tid) == 1 ? find(tid, ip, &base) : 0;
      if (m) { int fd = memory(tid); if (fd >= 0) { int again = patch(q.id, tid, fd, m, base, ip, nr); close(fd); if (again) { r = (struct seccomp_notif_resp){.id = q.id, .val = nr}; goto answer; } } }
    }
    counts[program[tid]][nr & 511][is_sent ? 1 : s & 2 ? 0 : 2]++;
    if (says && (nr == SYS_openat || nr == SYS_newfstatat)) {
      char path[256] = ""; struct iovec a = {path, 255}, b = {(void *)q.data.args[1], 255}; if (process_vm_readv(tid, &a, 1, &b, 1, 0) < 0) { a.iov_len = b.iov_len = 32; if (process_vm_readv(tid, &a, 1, &b, 1, 0) < 0) {} }
      fprintf(stderr, "stopped: %s %s \"%s\"%s at %lx\n", programs[program[tid]].name, nr == SYS_openat ? "openat" : "newfstatat", path, is_sent ? " (sent by the page)" : "", ip & 4095);
    }
    if (mode == PAGE) { lapse(&q); if (stop_charge) pay(stop_charge); }
    else if (mode == STOP && stop_charge) pay(stop_price(&q));
    __atomic_fetch_add(&S->writes, is_sent, __ATOMIC_RELEASE);
  answer:
    ioctl(listener, SECCOMP_IOCTL_NOTIF_SEND, &r);
  }
}

int main(int count, char **args) {
  int opt, nthreads = 4; const char *out = 0; S = 0; char own[256] = ""; int memo = 1, strict = 0;
  while ((opt = getopt(count, args, "+m:o:t:w:c:k:K:s:g:ndleWGS")) > 0) switch (opt) {
    case 'm': mode = !strcmp(optarg, "plain") ? PLAINMODE : !strcmp(optarg, "filter") ? FILTER : !strcmp(optarg, "stop") ? STOP : PAGE; break;
    case 'o': out = optarg; break; case 't': nthreads = atoi(optarg); break; case 'w': { char *w = !strcmp(optarg, "@") ? getenv("TMPDIR") : optarg; char real[4096]; if (w && realpath(w, real)) snprintf(own, 256, "%.255s", real); break; }
    case 'c': charge = atoll(optarg); if (!again_charge) again_charge = charge; break; case 'k': again_charge = atoll(optarg); break; case 'K': known_charge = atoll(optarg); break; case 's': stop_charge = atoll(optarg); break; case 'g': { int g = open(optarg, O_RDWR | O_CREAT | O_CLOEXEC, 0600); if (g < 0 || ftruncate(g, 4096 + 8ul * ASKED)) return 69; gate = mmap(0, 4096 + 8ul * ASKED, PROT_READ | PROT_WRITE, MAP_SHARED, g, 0); asked = (void *)((char *)gate + 4096); break; }
    case 'S': strict++; break; case 'G': own_lock = 1; break; case 'n': memo = 0; break; case 'd': door = 1; break; case 'e': lapses = 1; break; case 'W': watched = 1; break; case 'l': says = 1; break; default: return 64;
  }
  args += optind; if (own_lock) gate = &own_gate;
  if (mode == PLAINMODE) { execvp(args[0], args); return 127; }
  char self[4096]; ssize_t n = readlink("/proc/self/exe", self, 4000); self[n] = 0; strcpy(strrchr(self, '/') + 1, "page.bin");
  memfd = memfd_create("inside", MFD_CLOEXEC);
  if (ftruncate(memfd, CODELEN + sizeof(struct shared))) return 70;
  code = mmap(0, CODELEN, PROT_READ | PROT_WRITE, MAP_SHARED, memfd, 0);
  S = mmap(0, sizeof(struct shared), PROT_READ | PROT_WRITE, MAP_SHARED, memfd, CODELEN);
  int page = open(self, O_RDONLY | O_CLOEXEC); if (page < 0 || read(page, code, CODELEN) < 100) return 71;
  strcpy(S->own, own); S->ownlen = strlen(own); S->usememo = memo; S->strict = strict;
  state = mmap(0, 1 << 22, 3, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0); program = mmap(0, 1 << 23, 3, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
  counts = mmap(0, 2048 * sizeof *counts, 3, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0); strcpy(programs[0].name, "?");
  // The recorder's filter with a door in it: these calls pass where they come from that one address.
  struct sock_filter f[400]; int at = 6, many = MANY(INSIDE), rest = MANY(own_filter) - 6;
  memcpy(f, own_filter, 6 * sizeof *f);
  if (mode == PAGE) {
    for (int i = 0; i < many; i++) f[at++] = (struct sock_filter){0x15, many - i, 0, INSIDE[i]};
    int check = door ? 1 : 6;
    f[at++] = (struct sock_filter){0x05, 0, 0, check};
    if (!door) {
      f[at++] = (struct sock_filter){0x20, 0, 0, 12}; f[at++] = (struct sock_filter){0x15, 0, 3, 0};
      f[at++] = (struct sock_filter){0x20, 0, 0, 8}; f[at++] = (struct sock_filter){0x15, 0, 1, PASS_IP};
      f[at++] = (struct sock_filter){0x06, 0, 0, SECCOMP_RET_ALLOW}; f[at++] = (struct sock_filter){0x20, 0, 0, 0};
    } else f[at++] = (struct sock_filter){0x06, 0, 0, SECCOMP_RET_ALLOW};
  }
  memcpy(f + at, own_filter + 6, rest * sizeof *f); at += rest;
  if (mode == FILTER) for (int i = 0; i < at; i++) if (f[i].code == 6 && f[i].k == SECCOMP_RET_USER_NOTIF) f[i].k = SECCOMP_RET_ALLOW;
  struct sock_fprog prog = {at, f};
  prctl(PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); signal(SIGSEGV, crashed); signal(SIGBUS, crashed);
  double from = now();
  if (mode == FILTER) { if (syscall(SYS_seccomp, SECCOMP_SET_MODE_FILTER, 0, &prog)) { perror("filter"); return 72; } execvp(args[0], args); return 127; }
  int ready[2]; if (pipe2(ready, O_CLOEXEC)) return 73;
  // The threads that serve have to be there without the filter, so they start first and wait for the listener.
  pthread_t t[64]; static void *(*wait_then_serve)(void *);
  void *begin(void *_) { char b; if (read(ready[0], &b, 1) != 1) return 0; return serve(0); }
  wait_then_serve = begin;
  for (int i = 0; i < nthreads; i++) pthread_create(&t[i], 0, wait_then_serve, 0);
  if (mode == PAGE) { pthread_t w; pthread_create(&w, 0, polls, 0); if (watched) pthread_create(&w, 0, watches, 0); }
  int done[2]; if (pipe2(done, O_CLOEXEC)) return 73;
  // A thread of its own takes the filter, and the work is a fork of it, so that this one stays without.
  void *keep(void *_) {
    listener = syscall(SYS_seccomp, SECCOMP_SET_MODE_FILTER, SECCOMP_FILTER_FLAG_NEW_LISTENER | SECCOMP_FILTER_FLAG_WAIT_KILLABLE_RECV, &prog);
    if (listener < 0) { perror("listener"); _exit(72); }
    if (write(ready[1], "                                                                ", nthreads) < 0) _exit(74);
    pid_t pid = syscall(SYS_clone, SIGCHLD, 0, 0, 0, 0);
    if (!pid) { execvp(args[0], args); _exit(127); }
    if (write(done[1], &pid, 4) != 4) _exit(74);
    return 0;
  }
  pthread_t k; pthread_create(&k, 0, keep, 0); pthread_join(k, 0);
  int pid, status; if (read(done[0], &pid, 4) != 4) return 75;
  waitpid(pid, &status, 0);
  double took = now() - from;
  usleep(20000); if (mode == PAGE) { drain(); bury(); usleep(2000); bury(); }
  char named[4200]; if (out && strchr(out, '%')) { snprintf(named, sizeof named, "%.*s%d%s", (int)(strchr(out, '%') - out), out, getpid(), strchr(out, '%') + 1); out = named; } // one file for each unit
  FILE *o = out ? fopen(out, "w") : stderr;
  fprintf(o, "wall_us\t%.0f\nsetups\t%lu\nsetup_us_each\t%.1f\nmodules_changed\t%lu\nchange_us_each\t%.1f\nfiles_learned\t%lu\nlearn_us_each\t%.0f\nnotes_without_room\t%lu\n", took, setups, setups ? setup_ns / 1e3 / setups : 0, patched_modules, patched_modules ? patches_ns / 1e3 / patched_modules : 0, learned, learned ? learn_ns / 1e3 / learned : 0, (u64)S->full);
  for (int i = 1; i < 8; i++) if (refused[i]) fprintf(o, "refused\t%s\t%lu\n", WHY[i], refused[i]);
  u64 bytes = 0, notes = 0; for (int i = 0; i < RINGS; i++) { u64 h = S->ring[i].head; bytes += h < RING ? h : RING; for (u64 at = 0; at < h && at < RING;) { struct note *q = (void *)(S->notes[i] + at); if (!q->len) break; notes++; if (says) fprintf(o, "noted\t%s\t%d\t%.*s\t%.*s\t%d\n", programs[q->prog].name, q->kind, q->at, q->text, q->path, q->kind == K_LIST ? "" : q->text + q->at, q->res); at += q->len; } }
  // Where the noted looks lead, by the first two parts of the path.
  static struct { char at[64]; u32 n; } wheres[4096]; int many_ = 0;
  for (int i = 0; i < RINGS; i++) for (u64 h = S->ring[i].head, at_ = 0; at_ < h && at_ < RING;) {
    struct note *q = (void *)(S->notes[i] + at_); if (!q->len) break; at_ += q->len; char w[64]; int parts = 0, k = 0;
    if (q->kind == K_LIST) strcpy(w, "(list)"); else { const char *p = q->text; int n_ = q->at ? q->at : q->path; for (; k < n_ && k < 60; k++) { if (p[k] == '/' && ++parts > 3) break; w[k] = p[k] == '\n' || p[k] == '\t' ? '?' : p[k]; } w[k] = 0; }
    int j = 0; while (j < many_ && strcmp(wheres[j].at, w)) j++; if (j == many_ && many_ < 4095) strcpy(wheres[many_++].at, w); wheres[j].n++;
  }
  for (int i = 0; i < many_; i++) if (wheres[i].n > 200) fprintf(o, "noted_below\t%s\t%u\n", wheres[i].at, wheres[i].n);
  fprintf(o, "note_bytes\t%lu\nnotes_read\t%lu\n", bytes, notes);
  int busy = 0; for (int i = 0; i < 256 * 4; i++) busy += S->slot[i / 4][i % 4].busy != 0; fprintf(o, "calls_begun_and_not_ended\t%d\nended_in_the_middle_of_a_look\t%lu\nkilled_while_set_up\t%lu\n", busy, (u64)died, (u64)killed);
  static const char *KIND[] = {"stat", "lstat", "open", "list", "access", "readlink", "getcwd", "sigaction", "fstat by path"};
  for (int i = 0; i < CHUNKS; i++) if (S->chunk[i].name[0]) for (int k = 0; k < KINDS; k++) if (S->chunk[i].hits[k] | S->chunk[i].notes[k]) fprintf(o, "inside\t%s\t%s\t%u\t%u\t%u\n", S->chunk[i].name, KIND[k], S->chunk[i].hits[k], S->chunk[i].notes[k], S->chunk[i].again[k]);
  for (int i = 0; i < nprograms; i++) for (int nr = 0; nr < 512; nr++) for (int w = 0; w < 3; w++) if (counts[i][nr][w]) fprintf(o, "stopped\t%s\t%d\t%s\t%u\n", programs[i].name, nr, w == 0 ? "own" : w == 1 ? "sent" : "nopage", counts[i][nr][w]);
  fprintf(o, "too_young_to_enter\t%lu\nheld_back\t%lu\nnames_moved\t%lu\n", (u64)too_young, (u64)held_back, (u64)S->names_moved); fprintf(o, "asked_for_the_first_time\t%lu\n", (u64)first_ever); fprintf(o, "forked_and_numbered\t%lu\n", (u64)forked); fprintf(o, "links_made\t%lu\ndirectories_and_links_moved\t%lu\n", (u64)lapsed[0], (u64)lapsed[1]); fprintf(o, "charged\t%lu\n", (u64)charged); fprintf(o, "drain_ms\t%.0f\nunfinished_when_read\t%lu\n", drain_ns / 1e6, unfinished);
  for (int k = 0; k < KINDS; k++) if (compared[k][0] + compared[k][1] + compared[k][2]) fprintf(o, "compared\t%s\t%lu\t%lu\t%lu\n", KIND[k], compared[k][SAME], compared[k][OWN_MOVED], compared[k][MOVED]);
  for (int i = 0; i < 8; i++) if (movedpath[i][0]) fprintf(o, "moved\t%s\t\n", movedpath[i]);
  static const char *TOLD[] = {"", "young", "made up", "full"};
  for (int i = 0; i < nprograms; i++) for (int w = 1; w < TELLS; w++) if (told[i][w]) fprintf(o, "told\t%s\t%s\t%u\n", programs[i].name, TOLD[w], told[i][w]);
  if (o != stderr) fclose(o);
  return WIFEXITED(status) ? WEXITSTATUS(status) : 128 + WTERMSIG(status);
}
