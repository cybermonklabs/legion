// The watch of a stage in C: a library that is loaded before all others (LD_PRELOAD). It stands in for the functions of the
// C library that open, look at, list, make, rename or link something by its name, read a variable or start a program, notes
// what they were asked, and calls the real one. It hands itself on to each program that is started while a stage runs.
//
// The notes: one file for each stage, mapped shared by the process of the stage and by each program that it starts. A note
// is a copy into that memory, with no system call, and survives a process that is killed.
//
//   offset  0  char   magic[8]      "WATCH\0\0\1", written last
//           8  uint64 used          the offset of the next free byte
//          16  uint64 ready         up to here the file has blocks of its own, so that a full disk is no SIGBUS
//          24  uint64 lost          notes that had no place
//          32  uint64 first         the offset of the first record
//          40  uint64 known[4096]   programs and libraries that were looked at: a hash of the stamp of the file or of its
//                                   build id, whose lowest 3 bits say what was found (`enum verdict`)
//
// Then the records, each at a multiple of 8: uint32 size (of kind and text, without the padding), char kind, text. Bit 31
// of size is set as the place is taken; when kind and text are there, size is written again without it, with release
// order. A record whose bit 31 stays set had a writer that was killed: a reader steps over it and counts it as lost.
//
//   r w b                  a file opened to read, to write anew, for both, before the call. w is also the new name of a
//                          rename or a link, after the call, where it worked
//   d                      a directory listed, before the call
//   s                      a look at a path that found nothing (ENOENT, ENOTDIR), after the call
//   l                      a link or a real path that was read, after the call, where there was an answer
//   m                      a directory that was made, after the call, where it was
//   v                      a variable asked for
//   p <name>               a program asked for by a name that PATH gives nowhere (execvp, posix_spawnp and the like)
//   P <process> <parent>   a program has this library
//   X <process> <path>     that process is about to become this program; x: it did not
//   S <process> <path>     a program was started as that process
//   C <process> /bin/sh    that process starts a shell (system, popen)
//   U <path>: <why>        a program that this library can't hear
//   L <path>               a loaded library whose machine code calls the kernel itself
//   A <words>              the words of a docker, podman or nerdctl that is started, separated by \x1f
//
// A path is whole: one that was relative begins with the directory that it was relative to. In the process that called
// watch_begin (and its forks), a call from the interpreter itself, the main program or libpython, with no directory
// descriptor is left out where Python's own hooks hear it: a look always, an open, listing, mkdir, rename or link where
// Python announced it by an audit event just before, in the same thread (see `left_out`).
#define _GNU_SOURCE
#undef _FORTIFY_SOURCE
#include <dirent.h>
#include <dlfcn.h>
#include <elf.h>
#include <errno.h>
#include <fcntl.h>
#include <limits.h>
#include <link.h>
#include <spawn.h>
#include <stdarg.h>
#include <stdatomic.h>
#include <stddef.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <linux/openat2.h>
#include <sys/auxv.h>
#include <sys/mman.h>
#include <sys/resource.h>
#include <sys/stat.h>
#include <sys/syscall.h>
#include <sys/xattr.h>
#include <unistd.h>

#define OUT __attribute__((visibility("default")))
#define FROM __builtin_return_address(0)

extern char **environ;
extern const char __ehdr_start[] __attribute__((visibility("hidden")));

static long kernel6(long n, long a, long b, long c, long d, long e, long f) {
    register long r10 __asm__("r10") = d, r8 __asm__("r8") = e, r9 __asm__("r9") = f;
    long answer;
    __asm__ volatile("syscall" : "=a"(answer) : "a"(n), "D"(a), "S"(b), "d"(c), "r"(r10), "r"(r8), "r"(r9) : "rcx", "r11", "memory");
    return answer;
}
#define K6(n, a, b, c, d, e, f) kernel6(n, (long)(a), (long)(b), (long)(c), (long)(d), (long)(e), (long)(f))
#define K4(n, a, b, c, d) K6(n, a, b, c, d, 0, 0)
#define K3(n, a, b, c) K6(n, a, b, c, 0, 0, 0)
#define K2(n, a, b) K6(n, a, b, 0, 0, 0, 0)
#define K1(n, a) K6(n, a, 0, 0, 0, 0, 0)
#define K0(n) K6(n, 0, 0, 0, 0, 0, 0)

// The notes.

#define KNOWN 4096
#define TAKEN (1u << 31)
#define CHUNK 65536ull

struct notes {
    char magic[8];
    _Atomic uint64_t used, ready, lost, first;
    _Atomic uint64_t known[KNOWN];
};
static const char MAGIC[8] = "WATCH\0\0\1";
static const char WATCH[] = "INCREMENTAL_WATCH=";
static const char PRELOAD[] = "LD_PRELOAD=";

struct place {
    struct notes *notes;
    uint64_t length;  // of the mapping in this process
    char variable[];  // INCREMENTAL_WATCH=<path>
};
#define PATH_OF(p) ((p)->variable + sizeof WATCH - 1)

static _Atomic(struct place *) here;
static _Atomic long writing;  // calls that may use `here`: while none does, its map can go
static struct place *enter(void) {
    atomic_fetch_add(&writing, 1);
    struct place *p = atomic_load(&here);
    if (!p || memcmp(p->notes->magic, MAGIC, 8)) {
        atomic_fetch_sub(&writing, 1);
        return NULL;
    }
    return p;
}
static void leave(void) { atomic_fetch_sub(&writing, 1); }
static inline int listening(void) { return atomic_load_explicit(&here, memory_order_relaxed) != NULL; }

static int fsize_allows(uint64_t size) {
    struct rlimit limit;
    return K4(SYS_prlimit64, 0, RLIMIT_FSIZE, 0, &limit) || limit.rlim_cur == RLIM_INFINITY || size <= limit.rlim_cur;
}

static int grow(struct place *p, uint64_t need) {
    struct notes *n = p->notes;
    uint64_t ready = atomic_load(&n->ready), want = ready * 2 > need ? ready * 2 : need;
    want = (want + CHUNK - 1) & ~(CHUNK - 1);
    if (want > p->length) want = p->length;
    if (want < need) return 0;
    if (!fsize_allows(want)) want = need;
    if (!fsize_allows(want)) return 0;
    int fd = (int)K3(SYS_openat, AT_FDCWD, PATH_OF(p), O_RDWR | O_CLOEXEC);
    if (fd < 0) return 0;
    long got = K4(SYS_fallocate, fd, 0, ready, want - ready);
    K1(SYS_close, fd);
    if (got < 0) return 0;
    while (ready < want && !atomic_compare_exchange_weak(&n->ready, &ready, want)) {}
    return 1;
}

struct part {
    const char *text;
    size_t size;
};

static void put_in(struct place *p, char kind, const struct part *parts, int count) {
    struct notes *n = p->notes;
    uint64_t size = 1;
    for (int i = 0; i < count; i++) size += parts[i].size;
    if (size >= TAKEN) {
        atomic_fetch_add(&n->lost, 1);
        return;
    }
    uint64_t total = (4 + size + 7) & ~7ull;
    _Atomic uint32_t *head;
    for (;;) {
        uint64_t at = atomic_load(&n->used);
        if (at + total > p->length || (at + total > atomic_load(&n->ready) && !grow(p, at + total))) {
            atomic_fetch_add(&n->lost, 1);
            return;
        }
        head = (_Atomic uint32_t *)((char *)n + at);
        uint32_t theirs = 0;
        if (atomic_compare_exchange_strong(head, &theirs, (uint32_t)size | TAKEN)) {
            atomic_compare_exchange_strong(&n->used, &at, at + total);
            break;
        }
        uint64_t past = at + ((4 + (theirs & ~TAKEN) + 7) & ~7ull);
        atomic_compare_exchange_strong(&n->used, &at, past);
    }
    char *text = (char *)head + 4;
    *text++ = kind;
    for (int i = 0; i < count; i++) memcpy(text, parts[i].text, parts[i].size), text += parts[i].size;
    atomic_store_explicit(head, (uint32_t)size, memory_order_release);
}

static void put(char kind, const struct part *parts, int count) {
    struct place *p = enter();
    if (p) put_in(p, kind, parts, count), leave();
}

static size_t decimal(char *into, long value) {
    char digits[24];
    size_t n = 0, out = 0;
    unsigned long v = value < 0 ? -(unsigned long)value : (unsigned long)value;
    do digits[n++] = (char)('0' + v % 10), v /= 10;
    while (v);
    if (value < 0) into[out++] = '-';
    while (n) into[out++] = digits[--n];
    return out;
}

// A note of a process and a path: "<process> <path>", with the directory before a relative path.
static void say(char kind, long process, const char *path) {
    char number[24], cwd[PATH_MAX];
    size_t size = decimal(number, process);
    number[size++] = ' ';
    struct part parts[4] = {{number, size}, {"", 0}, {"", 0}, {path, strlen(path)}};
    if (*path != '/') {
        long got = K2(SYS_getcwd, cwd, sizeof cwd);
        if (got > 1) parts[1] = (struct part){cwd, (size_t)got - 1}, parts[2] = (struct part){"/", 1};
    }
    put(kind, parts, 4);
}

// What each process has noted already, so that a loop notes a path once: a table of hashes, which a hash may push out.

#define NOTED 65536
static _Atomic(_Atomic uint64_t *) noted;
static _Atomic unsigned moves;  // of the working directory

static _Atomic uint64_t *noted_table(void) {
    _Atomic uint64_t *table = atomic_load(&noted);
    if (table) return table;
    void *made = (void *)K6(SYS_mmap, 0, NOTED * 8, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS | MAP_NORESERVE, -1, 0);
    if ((unsigned long)made > -4096ul) return NULL;
    _Atomic uint64_t *none = NULL;
    if (atomic_compare_exchange_strong(&noted, &none, made)) return made;
    K2(SYS_munmap, made, NOTED * 8);
    return none;
}

static uint64_t hash_of(uint64_t hash, const char *text, size_t size) {
    for (size_t i = 0; i < size; i++) hash = (hash ^ (unsigned char)text[i]) * 1099511628211u;
    return hash;
}

static int seen_before(uint64_t hash) {
    _Atomic uint64_t *table = noted_table();
    if (!hash) hash = 1;
    return table && atomic_exchange_explicit(&table[hash >> 48], hash, memory_order_relaxed) == hash;
}

// The interpreter's own calls. In the process that called watch_begin, Python's hooks hear a call that Python announces by
// an audit event: the event marks the thread, and the next call of its kind from the interpreter there is left out. A look
// from the interpreter is left out always. Where Python has no audit hooks, so is each call from it. In a started Python,
// a listing that its import makes is left out: one of a whole path that os.listdir announces while the event import is
// the last one. So is a listing of a whole path by os.listdir at once after an import that failed: no event comes between.

enum announced { OPENS = 1, LISTS = 2, MAKES = 4, RENAMES = 8, LINKS = 16, LOOKS = 32, SCANS = 64, IMPORTS = 128 };
static __thread unsigned announced __attribute__((tls_model("initial-exec")));
static int hooked = -1;
static int in_stage;
static struct {
    uintptr_t from, to;
} interpreter[8];
static int interpreters = -1;

// Python's own hooks ask who called (sys._getframe, frame.f_code); those events do nothing else, so they keep the mark.
static int hear_python(const char *event, void *args, void *data) {
    (void)args, (void)data;
    unsigned now = 0;
    if (event[0] == 'o') {
        if (!strcmp(event, "open")) now = OPENS;
        else if (event[1] == 's' && event[2] == '.') {
            const char *rest = event + 3;
            if (!strcmp(rest, "listdir")) now = LISTS | (announced & IMPORTS);
            else if (!strcmp(rest, "scandir")) now = SCANS;
            else if (!strcmp(rest, "mkdir")) now = MAKES;
            else if (!strcmp(rest, "rename")) now = RENAMES;
            else if (!strcmp(rest, "link") || !strcmp(rest, "symlink")) now = LINKS;
        } else if (!strcmp(event, "object.__getattr__")) return 0;
    } else if (event[0] == 's' && (!strcmp(event, "sys._getframe") || !strcmp(event, "sys._getframemodulename"))) {
        return 0;
    } else if (event[0] == 'i' && !strcmp(event, "import")) {
        now = IMPORTS;
    }
    if (announced != now) announced = now;
    return 0;
}

static int find_interpreter(struct dl_phdr_info *info, size_t size, void *first) {
    (void)size;
    int main_program = *(int *)first;
    *(int *)first = 0;
    if (!main_program && !strstr(info->dlpi_name, "/libpython")) return 0;
    for (int i = 0; i < info->dlpi_phnum && interpreters < 8; i++) {
        const ElfW(Phdr) *h = &info->dlpi_phdr[i];
        if (h->p_type == PT_LOAD && (h->p_flags & PF_X))
            interpreter[interpreters].from = info->dlpi_addr + h->p_vaddr,
            interpreter[interpreters++].to = info->dlpi_addr + h->p_vaddr + h->p_memsz;
    }
    return 0;
}

// The hook, and where the interpreter's code is: in the process of a stage always, in a started program where it is Python.
static void hook_python(int always) {
    if (hooked < 0) {
        int (*add)(int (*)(const char *, void *, void *), void *) = (__typeof__(add))dlsym(RTLD_DEFAULT, "PySys_AddAuditHook");
        hooked = add && add(hear_python, NULL) == 0;
    }
    if (interpreters < 0 && (always || hooked == 1)) {
        int first_one = 1;
        interpreters = 0;
        dl_iterate_phdr(find_interpreter, &first_one);
    }
}

static int from_interpreter(const void *from) {
    for (int i = 0; i < interpreters; i++)
        if ((uintptr_t)from >= interpreter[i].from && (uintptr_t)from < interpreter[i].to) return 1;
    return 0;
}

static int left_out(unsigned what, int dir, const char *path, const void *from) {
    if (!what || interpreters <= 0 || !from_interpreter(from)) return 0;
    unsigned had = announced;
    if (!in_stage) {
        if (!(what & LISTS) || (had & (IMPORTS | LISTS)) != (IMPORTS | LISTS)) return 0;
        announced = had & ~LISTS;
        return dir == AT_FDCWD && path && *path == '/';
    }
    if (what == LOOKS || hooked != 1) return dir == AT_FDCWD;
    if (had & what) announced = had & ~what;
    return dir == AT_FDCWD && (had & what);
}

// os.scandir gives DirEntry.stat, which Python does not announce: a look from the interpreter at a path in a directory that
// it listed so is an r, since what it found counts. The directories, as their paths were given, by a hash.
#define SCANNED 64
static uint64_t scanned[SCANNED];
static _Atomic unsigned scans;

static uint64_t directory_key(const char *path, size_t size) {
    while (size && path[size - 1] == '/') size--;
    return hash_of(0x9e3779b97f4a7c15u, path, size);
}

static void remember_scan(const char *path, const void *from) {
    if (in_stage && hooked == 1 && (announced & SCANS) && path && from_interpreter(from))
        scanned[atomic_fetch_add(&scans, 1) % SCANNED] = directory_key(path, strlen(path));
}

static int in_scanned(int dir, const char *path, const void *from) {
    unsigned count = atomic_load_explicit(&scans, memory_order_relaxed);
    if (!count || dir != AT_FDCWD || !path || !in_stage || !from_interpreter(from)) return 0;
    const char *slash = strrchr(path, '/');
    uint64_t key = slash ? directory_key(path, (size_t)(slash - path)) : 0;
    for (unsigned i = 0; slash && i < count && i < SCANNED; i++)
        if (scanned[i] == key) return 1;
    return 0;
}

// A note of a path that was named, with the directory before it where it is relative. `from` is who called, `what` the
// kind of call for left_out.
static void note_at(char kind, unsigned what, int dir, const char *path, const void *from) {
    if (!listening() || !path || !*path || left_out(what, dir, path, from)) return;
    int before = errno;
    char prefix[PATH_MAX];
    struct part parts[3] = {{"", 0}, {"", 0}, {path, strnlen(path, PATH_MAX)}};
    uint64_t hash = 1469598103934665603u ^ (unsigned char)kind;
    if (*path == '/' || kind == 'v' || dir == AT_FDCWD) {
        if (*path != '/' && kind != 'v') hash ^= (uint64_t)atomic_load(&moves) << 8;
        if (seen_before(hash_of(hash, path, parts[2].size))) return (void)(errno = before);
    }
    if (*path != '/' && kind != 'v') {
        long got;
        if (dir == AT_FDCWD) {
            got = K2(SYS_getcwd, prefix, sizeof prefix);
            if (got > 0) got--;
        } else {
            char link[32] = "/proc/self/fd/";
            link[14 + decimal(link + 14, dir)] = 0;
            got = K4(SYS_readlinkat, AT_FDCWD, link, prefix, sizeof prefix);
        }
        if (got > 0) parts[0] = (struct part){prefix, (size_t)got};
        if (path[0] == '.' && !path[1] && got > 0) parts[2].size = 0;
        else parts[1] = (struct part){"/", 1};
        if (dir != AT_FDCWD) {
            uint64_t whole = hash;
            for (int i = 0; i < 3; i++) whole = hash_of(whole, parts[i].text, parts[i].size);
            if (seen_before(whole)) return (void)(errno = before);
        }
    }
    put(kind, parts, 3);
    errno = before;
}

// After a look: a note where it found nothing.
static long looked(long answer, int dir, const char *path, const void *from) {
    if (answer < 0 && (errno == ENOENT || errno == ENOTDIR)) note_at('s', LOOKS, dir, path, from);
    return answer;
}

// After a look of the stat family: an r where it found a file by a DirEntry.stat of os.scandir, else as `looked`.
static long looked_stat(long answer, mode_t mode, int dir, const char *path, const void *from) {
    int error = errno;
    if (answer || !S_ISREG(mode) || !in_scanned(dir, path, from)) return looked(answer, dir, path, from);
    note_at('r', 0, dir, path, from);
    errno = error;
    return answer;
}

// After a call that reads a link or makes a real path: an l where it had an answer.
static long answered(int worked, int dir, const char *path, const void *from) {
    if (worked) note_at('l', LOOKS, dir, path, from);
    else if (errno == ENOENT || errno == ENOTDIR) note_at('s', LOOKS, dir, path, from);
    return worked;
}

static long made(long answer, char kind, unsigned what, int dir, const char *path, const void *from) {
    if (answer == 0) note_at(kind, what, dir, path, from);
    else left_out(what, dir, path, from);
    return answer;
}

// What was found of a program or a library, kept in `known`.

enum verdict { HEARD = 1, NO_LOADER, GO, OWN_CALLS, BITS_32, OTHER_MACHINE, OTHER_LOADER };

static const char *const WHY[] = {
    [NO_LOADER] = "it does not load the C library",
    [GO] = "it is a program of Go and calls the kernel itself",
    [OWN_CALLS] = "its machine code calls the kernel itself",
    [BITS_32] = "it is a program of 32 bits",
    [OTHER_MACHINE] = "it is a program for another machine",
    [OTHER_LOADER] = "it loads another C library",
};
#define RIGHTS 8  // more rights than its user: from the file's mode, so never kept
static const char MORE_RIGHTS[] = "it has more rights than its user";

static int known_verdict(struct place *p, uint64_t key) {
    for (unsigned i = 0; i < 16; i++) {
        uint64_t one = atomic_load_explicit(&p->notes->known[((key >> 3) + i) % KNOWN], memory_order_relaxed);
        if (!one) return 0;
        if ((one & ~7ull) == (key & ~7ull)) return (int)(one & 7);
    }
    return 0;
}

static void keep_verdict(_Atomic uint64_t *known, uint64_t key, int verdict) {
    uint64_t one = (key & ~7ull) | (uint64_t)verdict;
    for (unsigned i = 0; i < 16; i++) {
        uint64_t there = 0;
        if (atomic_compare_exchange_strong(&known[((key >> 3) + i) % KNOWN], &there, one) || (there & ~7ull) == (key & ~7ull)) return;
    }
}

static uint64_t stamp_key(const struct stat *s) {
    uint64_t parts[7] = {s->st_dev, s->st_ino, (uint64_t)s->st_size, (uint64_t)s->st_mtim.tv_sec, (uint64_t)s->st_mtim.tv_nsec,
                         (uint64_t)s->st_ctim.tv_sec, (uint64_t)s->st_ctim.tv_nsec};
    uint64_t key = hash_of(1469598103934665603u, (const char *)parts, sizeof parts);
    return key & ~7ull ? key : 8;
}

// Does machine code open files by an instruction of its own? Then the C library has no part in it. The mark: the number of
// openat or openat2 is loaded (b8 nn nn 00 00) at most 24 bytes before the instruction syscall (0f 05). That of the old open
// is 2, which code loads for other reasons too, so it is no mark.
static int has_mark(const unsigned char *code, size_t size) {
    for (const unsigned char *c = code; (c = memmem(c, size - (size_t)(c - code), "\x0f\x05", 2)); c += 2)
        for (long back = 5; back <= 29 && c - back >= code; back++)
            if (c[-back] == 0xb8 && c[-back + 2] < 2 && !c[-back + 3] && !c[-back + 4]) {
                int number = c[-back + 1] | c[-back + 2] << 8;
                if (number == SYS_openat || number == SYS_openat2) return 1;
                break;
            }
    return 0;
}

static int file_has_mark(int fd, const Elf64_Phdr *h, int count) {
    for (int i = 0; i < count; i++) {
        if (h[i].p_type != PT_LOAD || !(h[i].p_flags & PF_X)) continue;
        size_t before = h[i].p_offset % 4096, size = h[i].p_filesz + before;
        void *code = (void *)K6(SYS_mmap, 0, size, PROT_READ, MAP_PRIVATE, fd, h[i].p_offset - before);
        if ((unsigned long)code > -4096ul) return 1;  // nobody looked: say so rather than nothing
        int found = has_mark((unsigned char *)code + before, h[i].p_filesz);
        K2(SYS_munmap, code, size);
        if (found) return 1;
    }
    return 0;
}

static int verdict_of_elf(int fd, const unsigned char *b, long n) {
    const Elf64_Ehdr *e = (const void *)b;
    if (b[EI_CLASS] != ELFCLASS64) return BITS_32;
    if (e->e_machine != EM_X86_64) return OTHER_MACHINE;
    if (e->e_phoff + (size_t)e->e_phnum * sizeof(Elf64_Phdr) > (size_t)n) return HEARD;
    const Elf64_Phdr *h = (const void *)(b + e->e_phoff);
    int verdict = NO_LOADER;
    for (int i = 0; i < e->e_phnum; i++) {
        if (h[i].p_type == PT_INTERP) {
            char loader[PATH_MAX] = "";
            long m = K4(SYS_pread64, fd, loader, sizeof loader - 1, h[i].p_offset);
            if (m > 0) loader[m] = 0;
            const char *name = strrchr(loader, '/');
            verdict = name && !strncmp(name, "/ld-linux-x86-64.so", 19) ? HEARD : OTHER_LOADER;
        } else if (h[i].p_type == PT_NOTE) {
            unsigned char notes[1024];
            long m = K4(SYS_pread64, fd, notes, sizeof notes, h[i].p_offset);
            if (m > (long)h[i].p_filesz) m = (long)h[i].p_filesz;
            for (long at = 0; at + 16 <= m; at += 4)
                if (!memcmp(notes + at, "\4\0\0\0", 4) && !memcmp(notes + at + 8, "\4\0\0\0Go\0\0", 8)) return GO;
        }
    }
    if (verdict == HEARD && file_has_mark(fd, h, e->e_phnum)) verdict = OWN_CALLS;
    return verdict;
}

// Why this library would not hear that program: a verdict, RIGHTS, or 0 where it hears it.
static int deaf(const char *path, int depth) {
    struct stat s;
    if (K4(SYS_newfstatat, AT_FDCWD, path, &s, 0) < 0) return 0;
    if (((s.st_mode & S_ISUID) && s.st_uid != (uid_t)K0(SYS_geteuid)) || ((s.st_mode & S_ISGID) && s.st_gid != (gid_t)K0(SYS_getegid)))
        return RIGHTS;
    uint64_t key = stamp_key(&s);
    struct place *p = enter();
    int verdict = p ? known_verdict(p, key) : 0;
    if (verdict) {
        leave();
        return verdict == HEARD ? 0 : verdict;
    }
    unsigned char b[4096];
    int fd = (int)K3(SYS_openat, AT_FDCWD, path, O_RDONLY | O_CLOEXEC);
    long n = fd < 0 ? -1 : K3(SYS_read, fd, b, sizeof b);
    if (n > 4 && !memcmp(b, ELFMAG, 4)) {
        verdict = verdict_of_elf(fd, b, n);
        if (verdict == HEARD && K6(SYS_getxattr, path, "security.capability", 0, 0, 0, 0) >= 0) verdict = RIGHTS;
        if (p && verdict != RIGHTS) keep_verdict(p->notes->known, key, verdict);
    } else if (n > 2 && b[0] == '#' && b[1] == '!' && depth < 4) {
        char *at = (char *)b + 2, *end = (char *)b + (n < (long)sizeof b ? n : (long)sizeof b - 1);
        *end = 0;
        at += strspn(at, " \t");
        at[strcspn(at, " \t\r\n")] = 0;
        if (*at) {
            if (p) leave(), p = NULL;
            note_at('r', 0, AT_FDCWD, at, NULL);
            verdict = deaf(at, depth + 1);
        }
    }
    if (fd >= 0) K1(SYS_close, fd);
    if (p) leave();
    return verdict == HEARD ? 0 : verdict;
}

// Loaded libraries whose machine code calls the kernel itself (L), and those that are not installed, whose content the
// loader read (r). Each is looked at once in a process; the answer about the mark is kept by its build id, or by the stamp
// of its file where it has none.

static char self[PATH_MAX];
static size_t self_size;
static struct {
    uintptr_t base;
    const void *headers;
    int marked, project;
} libraries[1024];
static int library_count;
static unsigned long long library_adds;

static uint64_t build_id_key(const struct dl_phdr_info *info) {
    for (int i = 0; i < info->dlpi_phnum; i++) {
        const ElfW(Phdr) *h = &info->dlpi_phdr[i];
        if (h->p_type != PT_NOTE) continue;
        const char *at = (const char *)(info->dlpi_addr + h->p_vaddr), *end = at + h->p_memsz;
        while (at + sizeof(ElfW(Nhdr)) <= end) {
            const ElfW(Nhdr) *note = (const void *)at;
            const char *name = at + sizeof *note, *desc = name + ((note->n_namesz + 3) & ~3u);
            if (note->n_type == NT_GNU_BUILD_ID && note->n_namesz == 4 && !memcmp(name, "GNU", 4) && desc + note->n_descsz <= end) {
                uint64_t key = hash_of(0x6c62272e07bb0142u, desc, note->n_descsz);
                return key & ~7ull ? key : 8;
            }
            at = desc + ((note->n_descsz + 3) & ~3u);
        }
    }
    return 0;
}

static int is_the_c_library(const struct dl_phdr_info *info) {
    const char *name = strrchr(info->dlpi_name, '/');
    return name && (!strcmp(name, "/libc.so.6") || !strncmp(name, "/ld-linux", 9));
}

static int memory_has_mark(const struct dl_phdr_info *info) {
    for (int i = 0; i < info->dlpi_phnum; i++) {
        const ElfW(Phdr) *h = &info->dlpi_phdr[i];
        if (h->p_type == PT_LOAD && (h->p_flags & PF_X) && has_mark((const void *)(info->dlpi_addr + h->p_vaddr), h->p_filesz))
            return 1;
    }
    return 0;
}

static int installed(const char *path) {
    return !strncmp(path, "/usr/", 5) || !strncmp(path, "/lib/", 5) || !strncmp(path, "/lib64/", 7);
}

static void say_library(const char *path, int marked, int project) {
    if (marked) note_at('L', 0, AT_FDCWD, path, NULL);
    if (project) note_at('r', 0, AT_FDCWD, path, NULL);
}

static int look_at_library(struct dl_phdr_info *info, size_t size, void *again) {
    (void)size;
    if (info->dlpi_adds == library_adds && !*(int *)again) return 1;
    if (!strchr(info->dlpi_name, '/') || info->dlpi_addr == (uintptr_t)__ehdr_start ||
        info->dlpi_addr == getauxval(AT_BASE) || is_the_c_library(info))
        return 0;
    for (int i = 0; i < library_count; i++)
        if (libraries[i].base == info->dlpi_addr && libraries[i].headers == info->dlpi_phdr) {
            if (*(int *)again) say_library(info->dlpi_name, libraries[i].marked, libraries[i].project);
            return 0;
        }
    uint64_t key = build_id_key(info);
    struct stat s;
    if (!key && K4(SYS_newfstatat, AT_FDCWD, info->dlpi_name, &s, 0) == 0) key = stamp_key(&s);
    struct place *p = enter();
    int verdict = p && key ? known_verdict(p, key) : 0;
    if (!verdict) {
        verdict = memory_has_mark(info) ? OWN_CALLS : HEARD;
        if (p && key) keep_verdict(p->notes->known, key, verdict);
    }
    if (p) leave();
    int project = !installed(info->dlpi_name);
    if (library_count < (int)(sizeof libraries / sizeof *libraries))
        libraries[library_count++] = (__typeof__(libraries[0])){info->dlpi_addr, info->dlpi_phdr, verdict == OWN_CALLS, project};
    say_library(info->dlpi_name, verdict == OWN_CALLS, project);
    return 0;
}

static int note_adds(struct dl_phdr_info *info, size_t size, void *unused) {
    (void)size, (void)unused;
    library_adds = info->dlpi_adds;
    return 1;
}

// `again`: note those that were noted before too, for the notes of a new stage.
static void look_at_libraries(int again) {
    if (!listening()) return;
    int before = errno;
    dl_iterate_phdr(look_at_library, &again);
    dl_iterate_phdr(note_adds, NULL);
    errno = before;
}

// Programs that are started get this library and the notes, as two variables.

static size_t count_of(char *const *envp) {
    size_t n = 0;
    while (envp && envp[n]) n++;
    return n;
}

static const char *value_in(char *const *envp, const char *name, size_t size) {
    for (size_t i = 0; envp && envp[i]; i++)
        if (!strncmp(envp[i], name, size)) return envp[i] + size;
    return NULL;
}

// The variables for a program, in `with` (of count_of(envp) + 3) and `preload` (of preload_size(...)).
static size_t preload_size(char *const *envp) {
    const char *theirs = value_in(envp, PRELOAD, sizeof PRELOAD - 1);
    return sizeof PRELOAD + self_size + 1 + (theirs ? strlen(theirs) : 0);
}

static char *const *hand_on(char *const *envp, int verdict, char **with, char *preload) {
    struct place *p = atomic_load(&here);
    if (!p || !self_size || verdict == BITS_32 || verdict == OTHER_MACHINE || verdict == OTHER_LOADER) return envp;
    const char *theirs = value_in(envp, PRELOAD, sizeof PRELOAD - 1);
    char *at = preload;
    memcpy(at, PRELOAD, sizeof PRELOAD - 1), at += sizeof PRELOAD - 1;
    memcpy(at, self, self_size), at += self_size;
    if (theirs) *at++ = ':', memcpy(at, theirs, strlen(theirs)), at += strlen(theirs);
    *at = 0;
    size_t have = 0;
    for (size_t i = 0; envp && envp[i]; i++)
        if (strncmp(envp[i], PRELOAD, sizeof PRELOAD - 1) && strncmp(envp[i], WATCH, sizeof WATCH - 1)) with[have++] = envp[i];
    with[have++] = preload;
    with[have++] = p->variable;
    with[have] = NULL;
    return with;
}

#define HAND_ON(envp, verdict, into) \
    char *with_[count_of(envp) + 3], preload_[preload_size(envp)]; \
    char *const *into = hand_on(envp, verdict, with_, preload_)

static const char *base_name(const char *path) {
    const char *slash = strrchr(path, '/');
    return slash ? slash + 1 : path;
}

// Before a program starts: X (where `self_process` > 0), U where it can't be heard, A for a container.
static int before_start(const char *path, char *const argv[], long self_process) {
    if (!listening() || !path) return 0;
    int verdict = deaf(path, 0);
    if (self_process > 0) say('X', self_process, path);
    if (verdict) {
        const char *why = verdict == RIGHTS ? MORE_RIGHTS : WHY[verdict];
        char cwd[PATH_MAX];
        struct part parts[5] = {{"", 0}, {"", 0}, {path, strlen(path)}, {": ", 2}, {why, strlen(why)}};
        long got = *path == '/' ? 0 : K2(SYS_getcwd, cwd, sizeof cwd);
        if (got > 1) parts[0] = (struct part){cwd, (size_t)got - 1}, parts[1] = (struct part){"/", 1};
        put('U', parts, 5);
    }
    const char *name = base_name(path);
    if (argv && (!strcmp(name, "docker") || !strcmp(name, "podman") || !strcmp(name, "nerdctl"))) {
        size_t n = count_of(argv);
        struct part parts[2 * n + 1];
        for (size_t i = 0; i < n; i++) parts[2 * i] = (struct part){"\x1f", i > 0}, parts[2 * i + 1] = (struct part){argv[i], strlen(argv[i])};
        put('A', parts, (int)(2 * n));
    }
    return verdict;
}

// The real functions of the C library.

#define REAL(name, ...) \
    static __typeof__(&name) real_; \
    if (!real_) real_ = (__typeof__(&name))dlsym(RTLD_NEXT, #name); \
    if (!real_) return errno = ENOSYS, __VA_ARGS__

static __typeof__(&execve) real_execve;

static int run_execve(const char *path, char *const argv[], char *const envp[]) {
    if (!real_execve) real_execve = (__typeof__(&execve))dlsym(RTLD_NEXT, "execve");
    if (!real_execve) return errno = ENOSYS, -1;
    int before = errno;
    long me = listening() ? K0(SYS_getpid) : 0;
    int verdict = before_start(path, argv, me);
    HAND_ON(envp, verdict, env);
    errno = before;
    real_execve(path, argv, env);
    before = errno;
    if (me) say('x', me, path);
    errno = before;
    return -1;
}

// Where PATH leads for a name, as execvp does it. A name that it gives nowhere is noted (p): a program that comes there
// later changes what runs.
static int find(const char *file, char *into) {
    if (strchr(file, '/')) {
        size_t n = strnlen(file, PATH_MAX - 1);
        memcpy(into, file, n), into[n] = 0;
        return 1;
    }
    const char *at = value_in(environ, "PATH=", 5);
    if (!at) at = "/bin:/usr/bin";
    size_t length = strlen(file);
    for (;;) {
        size_t n = strcspn(at, ":");
        if (n + length + 2 <= PATH_MAX) {
            memcpy(into, at, n);
            size_t m = n ? (into[n] = '/', n + 1) : 0;
            memcpy(into + m, file, length + 1);
            if (K4(SYS_faccessat, AT_FDCWD, into, X_OK, 0) == 0) return 1;
        }
        if (!at[n]) return put('p', &(struct part){file, length}, 1), 0;
        at += n + 1;
    }
}

static int run_execvpe(const char *file, char *const argv[], char *const envp[]) {
    REAL(execvpe, -1);
    int before = errno;
    char path[PATH_MAX];
    long me = listening() && find(file, path) ? K0(SYS_getpid) : 0;
    int verdict = me ? before_start(path, argv, me) : 0;
    HAND_ON(envp, verdict, env);
    errno = before;
    real_(file, argv, env);
    before = errno;
    if (me) say('x', me, path);
    errno = before;
    return -1;
}

static void proc_fd(char *into, int fd) {
    memcpy(into, "/proc/self/fd/", 14);
    into[14 + decimal(into + 14, fd)] = 0;
}

static int run_execveat(int dir, const char *path, char *const argv[], char *const envp[], int flags) {
    REAL(execveat, -1);
    int before = errno;
    char whole[PATH_MAX + 40], named[PATH_MAX];
    const char *said = whole;
    long me = listening() ? K0(SYS_getpid) : 0;
    if (*path == '/' || dir == AT_FDCWD) {
        snprintf(whole, sizeof whole, "%s", path);
    } else {
        proc_fd(whole, dir);
        long n = me ? K4(SYS_readlinkat, AT_FDCWD, whole, named, sizeof named) : -1;
        size_t more = strlen(path);
        if (n > 0 && (size_t)n + more + 2 <= sizeof named) {
            if (more) named[n++] = '/';
            memcpy(named + n, path, more + 1);
            said = named;
        }
        if (more) snprintf(whole + strlen(whole), sizeof whole - strlen(whole), "/%s", path);
    }
    int verdict = before_start(whole, argv, 0);
    if (me) say('X', me, said);
    HAND_ON(envp, verdict, env);
    errno = before;
    real_(dir, path, argv, env, flags);
    before = errno;
    if (me) say('x', me, said);
    errno = before;
    return -1;
}

OUT int execve(const char *path, char *const argv[], char *const envp[]) { return run_execve(path, argv, envp); }
OUT int execv(const char *path, char *const argv[]) { return run_execve(path, argv, environ); }
OUT int execvpe(const char *file, char *const argv[], char *const envp[]) { return run_execvpe(file, argv, envp); }
OUT int execvp(const char *file, char *const argv[]) { return run_execvpe(file, argv, environ); }
OUT int execveat(int dir, const char *path, char *const argv[], char *const envp[], int flags) {
    return run_execveat(dir, path, argv, envp, flags);
}
OUT int fexecve(int fd, char *const argv[], char *const envp[]) { return run_execveat(fd, "", argv, envp, AT_EMPTY_PATH); }

#define LIST(last) \
    va_list a; \
    size_t n = 1; \
    va_start(a, arg); \
    while (va_arg(a, char *)) n++; \
    va_end(a); \
    char *argv[n + 1]; \
    argv[0] = (char *)arg; \
    va_start(a, arg); \
    for (size_t i = 1; i <= n; i++) argv[i] = va_arg(a, char *); \
    last; \
    va_end(a);
OUT int execl(const char *path, const char *arg, ...) {
    LIST()
    return run_execve(path, argv, environ);
}
OUT int execlp(const char *file, const char *arg, ...) {
    LIST()
    return run_execvpe(file, argv, environ);
}
OUT int execle(const char *path, const char *arg, ...) {
    char *const *envp;
    LIST(envp = va_arg(a, char *const *))
    return run_execve(path, argv, envp);
}

OUT int posix_spawn(pid_t *restrict pid, const char *restrict path, const posix_spawn_file_actions_t *actions,
                    const posix_spawnattr_t *restrict attr, char *const argv[restrict], char *const envp[restrict]) {
    REAL(posix_spawn, ENOSYS);
    int before = errno;
    pid_t child = 0;
    int verdict = before_start(path, argv, 0);
    HAND_ON(envp, verdict, env);
    errno = before;
    int answer = real_(&child, path, actions, attr, argv, env);
    before = errno;
    if (!answer && listening()) say('S', child, path);
    if (pid) *pid = child;
    errno = before;
    return answer;
}

OUT int posix_spawnp(pid_t *restrict pid, const char *restrict file, const posix_spawn_file_actions_t *actions,
                     const posix_spawnattr_t *restrict attr, char *const argv[restrict], char *const envp[restrict]) {
    REAL(posix_spawnp, ENOSYS);
    int before = errno;
    pid_t child = 0;
    char path[PATH_MAX];
    int found = listening() && find(file, path);
    int verdict = found ? before_start(path, argv, 0) : 0;
    HAND_ON(envp, verdict, env);
    errno = before;
    int answer = real_(&child, file, actions, attr, argv, env);
    before = errno;
    if (!answer && found) say('S', child, path);
    if (pid) *pid = child;
    errno = before;
    return answer;
}

// system and popen start the shell by the variables of this process, so these have the two while they run. An array that
// was lent stays, for a thread that reads it then, and serves again while the variables are the same.
static char **lent;
static size_t lent_count;
static struct place *lent_for;

static int same_as_lent(char **before) {
    size_t j = 0;
    for (size_t i = 0; before && before[i]; i++)
        if (strncmp(before[i], PRELOAD, sizeof PRELOAD - 1) && strncmp(before[i], WATCH, sizeof WATCH - 1))
            if (j >= lent_count || lent[j++] != before[i]) return 0;
    return j + 2 == lent_count;
}

// The variables as they were, or NULL where nothing was lent: then they need not come back.
static char **lend(void) {
    char **before = environ;
    struct place *p = atomic_load(&here);
    if (!p || !self_size || before == lent) return NULL;
    if (!lent || lent_for != p || !same_as_lent(before)) {
        size_t n = count_of(before);
        char *with[n + 3], preload[preload_size(before)];
        char *const *env = hand_on(before, 0, with, preload);
        size_t count = count_of(env), size = strlen(preload) + 1;
        char **made = malloc((count + 1) * sizeof *made + size);
        if (!made) return NULL;
        memcpy(made, env, (count + 1) * sizeof *made);
        char *copy = (char *)(made + count + 1);
        memcpy(copy, preload, size);
        made[count - 2] = copy;
        lent = made, lent_count = count, lent_for = p;
    }
    environ = lent;
    return before;
}

static void give_back(char **before) {
    char **now = lent;
    if (before) __atomic_compare_exchange_n(&environ, &now, before, 0, __ATOMIC_SEQ_CST, __ATOMIC_SEQ_CST);
}

static void say_shell(void) {
    if (listening()) say('C', K0(SYS_getpid), "/bin/sh");
}

OUT int system(const char *command) {
    REAL(system, -1);
    say_shell();
    char **before = lend();
    int answer = real_(command);
    int error = errno;
    give_back(before);
    errno = error;
    return answer;
}

OUT FILE *popen(const char *command, const char *mode) {
    REAL(popen, NULL);
    say_shell();
    char **before = lend();
    FILE *answer = real_(command, mode);
    int error = errno;
    give_back(before);
    errno = error;
    return answer;
}

// Files, directories, looks, variables.

#define KIND(flags) (((flags) & O_ACCMODE) == O_RDONLY ? 'r' : ((flags) & (O_TRUNC | O_EXCL)) || ((flags) & O_ACCMODE) == O_WRONLY ? 'w' : 'b')
#define MODE \
    mode_t mode = 0; \
    if ((flags & O_CREAT) || (flags & O_TMPFILE) == O_TMPFILE) { \
        va_list a; \
        va_start(a, flags); \
        mode = va_arg(a, mode_t); \
        va_end(a); \
    }

static void opened(int flags, int dir, const char *path, const void *from) {
    if ((flags & O_TMPFILE) == O_TMPFILE) left_out(OPENS, dir, path, from);
    else note_at(KIND(flags), OPENS, dir, path, from);
}

OUT int open(const char *p, int flags, ...) {
    MODE REAL(open, -1);
    opened(flags, AT_FDCWD, p, FROM);
    return real_(p, flags, mode);
}
OUT int open64(const char *p, int flags, ...) {
    MODE REAL(open64, -1);
    opened(flags, AT_FDCWD, p, FROM);
    return real_(p, flags, mode);
}
OUT int openat(int d, const char *p, int flags, ...) {
    MODE REAL(openat, -1);
    opened(flags, d, p, FROM);
    return real_(d, p, flags, mode);
}
OUT int openat64(int d, const char *p, int flags, ...) {
    MODE REAL(openat64, -1);
    opened(flags, d, p, FROM);
    return real_(d, p, flags, mode);
}
OUT int creat(const char *p, mode_t m) {
    REAL(creat, -1);
    note_at('w', OPENS, AT_FDCWD, p, FROM);
    return real_(p, m);
}
OUT int creat64(const char *p, mode_t m) {
    REAL(creat64, -1);
    note_at('w', OPENS, AT_FDCWD, p, FROM);
    return real_(p, m);
}
extern int __open_2(const char *, int), __open64_2(const char *, int), __openat_2(int, const char *, int), __openat64_2(int, const char *, int);
OUT int __open_2(const char *p, int flags) {
    REAL(__open_2, -1);
    opened(flags, AT_FDCWD, p, FROM);
    return real_(p, flags);
}
OUT int __open64_2(const char *p, int flags) {
    REAL(__open64_2, -1);
    opened(flags, AT_FDCWD, p, FROM);
    return real_(p, flags);
}
OUT int __openat_2(int d, const char *p, int flags) {
    REAL(__openat_2, -1);
    opened(flags, d, p, FROM);
    return real_(d, p, flags);
}
OUT int __openat64_2(int d, const char *p, int flags) {
    REAL(__openat64_2, -1);
    opened(flags, d, p, FROM);
    return real_(d, p, flags);
}

static char how(const char *mode) { return !mode ? 'r' : mode[0] == 'r' ? (strchr(mode, '+') ? 'b' : 'r') : 'w'; }
OUT FILE *fopen(const char *p, const char *m) {
    REAL(fopen, NULL);
    note_at(how(m), OPENS, AT_FDCWD, p, FROM);
    return real_(p, m);
}
OUT FILE *fopen64(const char *p, const char *m) {
    REAL(fopen64, NULL);
    note_at(how(m), OPENS, AT_FDCWD, p, FROM);
    return real_(p, m);
}
OUT FILE *freopen(const char *p, const char *m, FILE *f) {
    REAL(freopen, NULL);
    note_at(how(m), OPENS, AT_FDCWD, p, FROM);
    return real_(p, m, f);
}
OUT FILE *freopen64(const char *p, const char *m, FILE *f) {
    REAL(freopen64, NULL);
    note_at(how(m), OPENS, AT_FDCWD, p, FROM);
    return real_(p, m, f);
}

OUT DIR *opendir(const char *p) {
    REAL(opendir, NULL);
    remember_scan(p, FROM);
    note_at('d', LISTS | SCANS, AT_FDCWD, p, FROM);
    return real_(p);
}
OUT DIR *fdopendir(int d) {
    REAL(fdopendir, NULL);
    note_at('d', LISTS | SCANS, d, ".", FROM);
    return real_(d);
}
typedef int (*chooser)(const struct dirent *);
typedef int (*order)(const struct dirent **, const struct dirent **);
OUT int scandir(const char *p, struct dirent ***l, chooser f, order c) {
    REAL(scandir, -1);
    note_at('d', LISTS | SCANS, AT_FDCWD, p, FROM);
    return real_(p, l, f, c);
}
OUT int scandir64(const char *p, struct dirent64 ***l, int (*f)(const struct dirent64 *),
                  int (*c)(const struct dirent64 **, const struct dirent64 **)) {
    REAL(scandir64, -1);
    note_at('d', LISTS | SCANS, AT_FDCWD, p, FROM);
    return real_(p, l, f, c);
}
OUT int scandirat(int d, const char *p, struct dirent ***l, chooser f, order c) {
    REAL(scandirat, -1);
    note_at('d', LISTS | SCANS, d, p, FROM);
    return real_(d, p, l, f, c);
}

OUT int stat(const char *p, struct stat *s) {
    REAL(stat, -1);
    int answer = real_(p, s);
    return (int)looked_stat(answer, answer ? 0 : s->st_mode, AT_FDCWD, p, FROM);
}
OUT int stat64(const char *p, struct stat64 *s) {
    REAL(stat64, -1);
    int answer = real_(p, s);
    return (int)looked_stat(answer, answer ? 0 : s->st_mode, AT_FDCWD, p, FROM);
}
OUT int lstat(const char *p, struct stat *s) {
    REAL(lstat, -1);
    int answer = real_(p, s);
    return (int)looked_stat(answer, answer ? 0 : s->st_mode, AT_FDCWD, p, FROM);
}
OUT int lstat64(const char *p, struct stat64 *s) {
    REAL(lstat64, -1);
    int answer = real_(p, s);
    return (int)looked_stat(answer, answer ? 0 : s->st_mode, AT_FDCWD, p, FROM);
}
OUT int fstatat(int d, const char *p, struct stat *s, int f) {
    REAL(fstatat, -1);
    int answer = real_(d, p, s, f);
    return (int)looked_stat(answer, answer ? 0 : s->st_mode, d, p, FROM);
}
OUT int fstatat64(int d, const char *p, struct stat64 *s, int f) {
    REAL(fstatat64, -1);
    int answer = real_(d, p, s, f);
    return (int)looked_stat(answer, answer ? 0 : s->st_mode, d, p, FROM);
}
OUT int statx(int d, const char *restrict p, int f, unsigned m, struct statx *restrict s) {
    REAL(statx, -1);
    int answer = real_(d, p, f, m, s);
    return (int)looked_stat(answer, answer ? 0 : s->stx_mode, d, p, FROM);
}
// The names of the same looks before glibc 2.33. Programs that were built on an older system ask for these.
#define OLD(name, type) \
    extern int name(int, const char *, struct type *); \
    OUT int name(int v, const char *p, struct type *s) { \
        REAL(name, -1); \
        int answer = real_(v, p, s); \
        return (int)looked_stat(answer, answer ? 0 : s->st_mode, AT_FDCWD, p, FROM); \
    }
OLD(__xstat, stat)
OLD(__xstat64, stat64)
OLD(__lxstat, stat)
OLD(__lxstat64, stat64)
#define OLD_AT(name, type) \
    extern int name(int, int, const char *, struct type *, int); \
    OUT int name(int v, int d, const char *p, struct type *s, int f) { \
        REAL(name, -1); \
        int answer = real_(v, d, p, s, f); \
        return (int)looked_stat(answer, answer ? 0 : s->st_mode, d, p, FROM); \
    }
OLD_AT(__fxstatat, stat)
OLD_AT(__fxstatat64, stat64)
OUT int access(const char *p, int m) {
    REAL(access, -1);
    return (int)looked(real_(p, m), AT_FDCWD, p, FROM);
}
OUT int faccessat(int d, const char *p, int m, int f) {
    REAL(faccessat, -1);
    return (int)looked(real_(d, p, m, f), d, p, FROM);
}
OUT int euidaccess(const char *p, int m) {
    REAL(euidaccess, -1);
    return (int)looked(real_(p, m), AT_FDCWD, p, FROM);
}
OUT int eaccess(const char *p, int m) {
    REAL(eaccess, -1);
    return (int)looked(real_(p, m), AT_FDCWD, p, FROM);
}
OUT ssize_t readlink(const char *restrict p, char *restrict b, size_t n) {
    REAL(readlink, -1);
    ssize_t answer = real_(p, b, n);
    answered(answer >= 0, AT_FDCWD, p, FROM);
    return answer;
}
OUT ssize_t readlinkat(int d, const char *restrict p, char *restrict b, size_t n) {
    REAL(readlinkat, -1);
    ssize_t answer = real_(d, p, b, n);
    answered(answer >= 0, d, p, FROM);
    return answer;
}
OUT char *realpath(const char *restrict p, char *restrict b) {
    REAL(realpath, NULL);
    char *answer = real_(p, b);
    answered(answer != NULL, AT_FDCWD, p, FROM);
    return answer;
}
OUT char *canonicalize_file_name(const char *p) {
    REAL(canonicalize_file_name, NULL);
    char *answer = real_(p);
    answered(answer != NULL, AT_FDCWD, p, FROM);
    return answer;
}

OUT int mkdir(const char *p, mode_t m) {
    REAL(mkdir, -1);
    return (int)made(real_(p, m), 'm', MAKES, AT_FDCWD, p, FROM);
}
OUT int mkdirat(int d, const char *p, mode_t m) {
    REAL(mkdirat, -1);
    return (int)made(real_(d, p, m), 'm', MAKES, d, p, FROM);
}
OUT int rename(const char *old, const char *new) {
    REAL(rename, -1);
    return (int)made(real_(old, new), 'w', RENAMES, AT_FDCWD, new, FROM);
}
OUT int renameat(int od, const char *old, int nd, const char *new) {
    REAL(renameat, -1);
    return (int)made(real_(od, old, nd, new), 'w', RENAMES, nd, new, FROM);
}
OUT int renameat2(int od, const char *old, int nd, const char *new, unsigned flags) {
    REAL(renameat2, -1);
    return (int)made(real_(od, old, nd, new, flags), 'w', RENAMES, nd, new, FROM);
}
OUT int link(const char *old, const char *new) {
    REAL(link, -1);
    return (int)made(real_(old, new), 'w', LINKS, AT_FDCWD, new, FROM);
}
OUT int linkat(int od, const char *old, int nd, const char *new, int flags) {
    REAL(linkat, -1);
    return (int)made(real_(od, old, nd, new, flags), 'w', LINKS, nd, new, FROM);
}
OUT int symlink(const char *target, const char *new) {
    REAL(symlink, -1);
    return (int)made(real_(target, new), 'w', LINKS, AT_FDCWD, new, FROM);
}
OUT int symlinkat(const char *target, int nd, const char *new) {
    REAL(symlinkat, -1);
    return (int)made(real_(target, nd, new), 'w', LINKS, nd, new, FROM);
}

OUT int chdir(const char *p) {
    REAL(chdir, -1);
    int answer = real_(p);
    atomic_fetch_add(&moves, 1);
    return answer;
}
OUT int fchdir(int d) {
    REAL(fchdir, -1);
    int answer = real_(d);
    atomic_fetch_add(&moves, 1);
    return answer;
}

OUT char *getenv(const char *n) {
    REAL(getenv, NULL);
    note_at('v', 0, AT_FDCWD, n, FROM);
    return real_(n);
}
OUT char *secure_getenv(const char *n) {
    REAL(secure_getenv, NULL);
    note_at('v', 0, AT_FDCWD, n, FROM);
    return real_(n);
}

// syscall() with the numbers of the calls above. A vfork or a clone goes past without a frame of its own, since the child
// may return on the parent's stack or on another.
static long kernel_answer(long answer) {
    if (answer < 0 && answer > -4096) return errno = (int)-answer, -1;
    return answer;
}

__attribute__((used)) long syscall_failed(long answer) { return kernel_answer(answer); }
__attribute__((used)) long watched_syscall(long number, ...);
__asm__(".text\n"
        ".p2align 4\n"
        ".globl syscall\n"
        ".type syscall, @function\n"
        "syscall:\n"
        "    endbr64\n"
        "    cmpq $56, %rdi\n"
        "    je 1f\n"
        "    cmpq $58, %rdi\n"
        "    je 1f\n"
        "    cmpq $435, %rdi\n"
        "    je 1f\n"
        "    jmp watched_syscall\n"
        "1:  mov %rdi, %rax\n"
        "    mov %rsi, %rdi\n"
        "    mov %rdx, %rsi\n"
        "    mov %rcx, %rdx\n"
        "    mov %r8, %r10\n"
        "    mov %r9, %r8\n"
        "    mov 8(%rsp), %r9\n"
        "    syscall\n"
        "    cmpq $-4095, %rax\n"
        "    jae 2f\n"
        "    ret\n"
        "2:  mov %rax, %rdi\n"
        "    jmp syscall_failed\n"
        ".size syscall, .-syscall\n");

long watched_syscall(long number, ...) {
    long a[6];
    va_list all;
    va_start(all, number);
    for (int i = 0; i < 6; i++) a[i] = va_arg(all, long);
    va_end(all);
    const void *from = FROM;
    const char *first = (const char *)a[0], *second = (const char *)a[1];
    int dir = (int)a[0];
    switch (number) {
    case SYS_open: opened((int)a[1], AT_FDCWD, first, from); break;
    case SYS_creat: note_at('w', OPENS, AT_FDCWD, first, from); break;
    case SYS_openat: opened((int)a[2], dir, second, from); break;
    case SYS_openat2: if (a[2]) opened((int)((const struct open_how *)a[2])->flags, dir, second, from); break;
    case SYS_execve: return run_execve(first, (char *const *)a[1], (char *const *)a[2]);
    case SYS_execveat: return run_execveat(dir, second, (char *const *)a[2], (char *const *)a[3], (int)a[4]);
    }
    long answer = kernel_answer(K6(number, a[0], a[1], a[2], a[3], a[4], a[5]));
    switch (number) {
    case SYS_stat: case SYS_lstat: case SYS_access: looked(answer, AT_FDCWD, first, from); break;
    case SYS_newfstatat: case SYS_statx: case SYS_faccessat: case SYS_faccessat2: looked(answer, dir, second, from); break;
    case SYS_readlink: answered(answer >= 0, AT_FDCWD, first, from); break;
    case SYS_readlinkat: answered(answer >= 0, dir, second, from); break;
    case SYS_mkdir: made(answer, 'm', MAKES, AT_FDCWD, first, from); break;
    case SYS_mkdirat: made(answer, 'm', MAKES, dir, second, from); break;
    case SYS_rename: made(answer, 'w', RENAMES, AT_FDCWD, second, from); break;
    case SYS_link: case SYS_symlink: made(answer, 'w', LINKS, AT_FDCWD, second, from); break;
    case SYS_renameat: case SYS_renameat2: made(answer, 'w', RENAMES, (int)a[2], (const char *)a[3], from); break;
    case SYS_linkat: made(answer, 'w', LINKS, (int)a[2], (const char *)a[3], from); break;
    case SYS_symlinkat: made(answer, 'w', LINKS, (int)a[1], (const char *)a[2], from); break;
    case SYS_chdir: case SYS_fchdir: atomic_fetch_add(&moves, 1); break;
    }
    return answer;
}

// The start of each process that has this library.

static struct place *attach(const char *path, struct place *into, size_t room) {
    size_t size = strlen(path);
    if (sizeof WATCH + size > room) return NULL;
    int fd = (int)K3(SYS_openat, AT_FDCWD, path, O_RDWR | O_CLOEXEC);
    if (fd < 0) return NULL;
    void *map = MAP_FAILED;
    uint64_t length = 1ull << 30;
    for (; length >= 1ull << 22; length >>= 4) {
        map = (void *)K6(SYS_mmap, 0, length, PROT_READ | PROT_WRITE, MAP_SHARED | MAP_NORESERVE, fd, 0);
        if ((unsigned long)map <= -4096ul) break;
    }
    K1(SYS_close, fd);
    if ((unsigned long)map > -4096ul) return NULL;
    into->notes = map, into->length = length;
    memcpy(into->variable, WATCH, sizeof WATCH - 1);
    memcpy(PATH_OF(into), path, size + 1);
    return into;
}

static struct {
    struct place place;
    char room[sizeof WATCH + PATH_MAX];
} handed;

__attribute__((constructor)) static void start(void) {
    int before = errno;
    Dl_info info;
    if (dladdr((void *)start, &info) && info.dli_fname && strlen(info.dli_fname) < sizeof self)
        self_size = strlen(info.dli_fname), memcpy(self, info.dli_fname, self_size + 1);
    real_execve = (__typeof__(&execve))dlsym(RTLD_NEXT, "execve");
    char **env = environ, **watch = NULL, **preload = NULL;
    for (size_t i = 0; env && env[i]; i++)
        if (!strncmp(env[i], WATCH, sizeof WATCH - 1)) watch = &env[i];
        else if (!strncmp(env[i], PRELOAD, sizeof PRELOAD - 1)) preload = &env[i];
    if (!watch) return (void)(errno = before);
    char notes[PATH_MAX];
    size_t size = strnlen(*watch + sizeof WATCH - 1, PATH_MAX - 1);
    memcpy(notes, *watch + sizeof WATCH - 1, size), notes[size] = 0;
    char *value = preload ? *preload + sizeof PRELOAD - 1 : NULL;
    int ours = value && self_size && !strncmp(value, self, self_size) && (value[self_size] == ':' || !value[self_size]);
    char **gone[2] = {watch, ours && !value[self_size] ? preload : NULL};
    if (ours && value[self_size]) memmove(value, value + self_size + 1, strlen(value + self_size + 1) + 1);
    size_t to = 0;
    for (size_t i = 0; env[i]; i++)
        if (&env[i] != gone[0] && &env[i] != gone[1]) env[to++] = env[i];
    env[to] = NULL;
    if (*notes && attach(notes, &handed.place, sizeof handed.room)) {
        if (memcmp(handed.place.notes->magic, MAGIC, 8)) {
            K2(SYS_munmap, handed.place.notes, handed.place.length);
        } else {
            atomic_store(&here, &handed.place);
            char line[48];
            size_t n = decimal(line, K0(SYS_getpid));
            line[n++] = ' ';
            n += decimal(line + n, K0(SYS_getppid));
            put('P', &(struct part){line, n}, 1);
            const char *program = (const char *)getauxval(AT_EXECFN);
            if (program) note_at('r', 0, AT_FDCWD, program, NULL);
            look_at_libraries(0);
            hook_python(0);
        }
    }
    errno = before;
}

__attribute__((destructor)) static void stop(void) {
    if (!in_stage) look_at_libraries(0);
}

// What Python calls.

static uint64_t kept[KNOWN];
static int kept_count;
static char keep_at[PATH_MAX];

static void fill_known(_Atomic uint64_t *known) {
    for (int i = 0; i < kept_count; i++) keep_verdict(known, kept[i], (int)(kept[i] & 7));
}

static int in_order(const void *a, const void *b) {
    uint64_t x = *(const uint64_t *)a, y = *(const uint64_t *)b;
    return (x > y) - (x < y);
}

// The answers of this stage go to the file, new ones first, so that the oldest fall out once there are KNOWN / 2.
static void write_kept(struct place *p) {
    if (!*keep_at) return;
    uint64_t now[KNOWN], old[KNOWN];
    memcpy(old, kept, kept_count * sizeof *kept);
    qsort(old, kept_count, sizeof *old, in_order);
    int count = 0;
    for (int i = 0; i < KNOWN; i++) {
        uint64_t one = atomic_load(&p->notes->known[i]);
        if (one && !bsearch(&one, old, kept_count, sizeof *old, in_order)) now[count++] = one;
    }
    if (!count) return;
    for (int j = 0; j < kept_count && count < KNOWN / 2; j++) now[count++] = kept[j];
    memcpy(kept, now, count * sizeof *now), kept_count = count;
    char path[PATH_MAX + 64], final[PATH_MAX + 16];
    snprintf(path, sizeof path, "%s/known.%ld", keep_at, K0(SYS_getpid));
    snprintf(final, sizeof final, "%s/known", keep_at);
    int fd = (int)K4(SYS_openat, AT_FDCWD, path, O_WRONLY | O_CREAT | O_TRUNC | O_CLOEXEC, 0644);
    if (fd < 0) return;
    long wrote = K3(SYS_write, fd, kept, count * sizeof *kept);
    K1(SYS_close, fd);
    if (wrote == (long)(count * sizeof *kept)) K2(SYS_rename, path, final);
    else K1(SYS_unlink, path);
}

static void end(void) {
    struct place *p = atomic_load(&here);
    if (!p) return;
    look_at_libraries(0);
    write_kept(p);
    atomic_store(&here, NULL);
    in_stage = 0;
    if (atomic_load(&writing) == 0)
        K2(SYS_munmap, p->notes, p->length);
    else
        K6(SYS_mmap, p->notes, p->length, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS | MAP_FIXED | MAP_NORESERVE, -1, 0);
}

/// Makes the notes at `notes` (anew, where a file was there), maps them, and notes from now on in this process and in each
/// program that it starts. A stage that was noted before ends. The first call puts an audit hook into Python, where this
/// process has Python. 0, or errno.
OUT int watch_begin(const char *notes) {
    int before = errno;
    if (!notes || !*notes) return EINVAL;
    end();
    char path[PATH_MAX];
    size_t size = strlen(notes), at = 0;
    if (*notes != '/') {
        long got = K2(SYS_getcwd, path, sizeof path);
        if (got <= 0) return (int)-got;
        at = (size_t)got - 1;
        path[at++] = '/';
    }
    if (at + size >= sizeof path) return ENAMETOOLONG;
    memcpy(path + at, notes, size + 1);
    K1(SYS_unlink, path);
    int fd = (int)K4(SYS_openat, AT_FDCWD, path, O_RDWR | O_CREAT | O_EXCL | O_CLOEXEC, 0644);
    if (fd < 0) return -fd;
    uint64_t first = sizeof(struct notes), ready = (first + CHUNK + CHUNK - 1) & ~(CHUNK - 1);
    long got = fsize_allows(ready) ? K4(SYS_fallocate, fd, 0, 0, ready) : -EFBIG;
    K1(SYS_close, fd);
    struct place *p = got < 0 ? NULL : malloc(sizeof *p + sizeof WATCH + strlen(path));
    if (!p || !attach(path, p, sizeof WATCH + strlen(path))) {
        free(p);
        K1(SYS_unlink, path);
        errno = before;
        return got < 0 ? (int)-got : ENOMEM;
    }
    struct notes *n = p->notes;
    atomic_store(&n->used, first);
    atomic_store(&n->ready, ready);
    atomic_store(&n->first, first);
    fill_known(n->known);
    atomic_thread_fence(memory_order_release);
    memcpy(n->magic, MAGIC, 8);
    _Atomic uint64_t *table = atomic_load(&noted);
    if (table) K6(SYS_mmap, table, NOTED * 8, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS | MAP_FIXED | MAP_NORESERVE, -1, 0);
    hook_python(1);
    atomic_store(&scans, 0);
    in_stage = 1;
    atomic_store(&here, p);
    look_at_libraries(1);
    errno = before;
    return 0;
}

/// Stops noting in this process. The file stays for the reader. Threads and forked processes of the stage may still write
/// into it, never into the notes of the next stage that they can be told apart from.
OUT void watch_end(void) {
    int before = errno;
    end();
    errno = before;
}

/// A note of any kind, as it is given: for Python's hooks in a forked child. Each kind and text is noted once in a process.
OUT void watch_note(char kind, const char *text) {
    if (!listening() || !text) return;
    int before = errno;
    size_t size = strlen(text);
    if (!seen_before(hash_of(1469598103934665603u ^ (unsigned char)kind ^ 0x5a00, text, size)))
        put(kind, &(struct part){text, size}, 1);
    errno = before;
}

/// Where the answers about programs and libraries are kept from one run to the next. 0, or errno.
OUT int watch_keep(const char *directory) {
    int before = errno;
    struct stat s;
    long got = directory ? K4(SYS_newfstatat, AT_FDCWD, directory, &s, 0) : -EINVAL;
    if (got < 0) return (int)-got;
    if (!S_ISDIR(s.st_mode)) return ENOTDIR;
    size_t size = strlen(directory);
    if (size + 32 >= sizeof keep_at) return ENAMETOOLONG;
    memcpy(keep_at, directory, size + 1);
    char path[PATH_MAX + 16];
    snprintf(path, sizeof path, "%s/known", keep_at);
    int fd = (int)K3(SYS_openat, AT_FDCWD, path, O_RDONLY | O_CLOEXEC);
    if (fd >= 0) {
        long n = K3(SYS_read, fd, kept, sizeof kept / 2);
        K1(SYS_close, fd);
        kept_count = n > 0 ? (int)(n / 8) : 0;
        for (int i = 0; i < kept_count; i++)
            if (!kept[i]) kept[i--] = kept[--kept_count];
    }
    struct place *p = enter();
    if (p) fill_known(p->notes->known), leave();
    errno = before;
    return 0;
}

// For a process that was not started with this library: our functions go into the tables of each library.

struct stand_in {
    const char *name;
    void *ours;
    int interpreter;  // it goes into the interpreter's tables too: all but the looks, which are left out there anyway
};

void *watch_dlsym(void *, const char *);
__asm__(".text\n"
        ".p2align 4\n"
        ".hidden watch_dlsym\n"
        ".type watch_dlsym, @function\n"
        "watch_dlsym:\n"
        "    endbr64\n"
        "    cmpq $-1, %rdi\n"
        "    je 1f\n"
        "    push %rdi\n"
        "    push %rsi\n"
        "    sub $8, %rsp\n"
        "    mov %rsi, %rdi\n"
        "    call stand_in_for\n"
        "    add $8, %rsp\n"
        "    pop %rsi\n"
        "    pop %rdi\n"
        "    test %rax, %rax\n"
        "    jz 1f\n"
        "    ret\n"
        "1:  jmp *dlsym@GOTPCREL(%rip)\n"
        ".size watch_dlsym, .-watch_dlsym\n");

#define STAND(name, interpreter) {#name, (void *)name, interpreter}
static const struct stand_in stand_ins[] = {
    STAND(__fxstatat, 0), STAND(__fxstatat64, 0), STAND(__lxstat, 0), STAND(__lxstat64, 0), STAND(__open64_2, 1),
    STAND(__open_2, 1), STAND(__openat64_2, 1), STAND(__openat_2, 1), STAND(__xstat, 0), STAND(__xstat64, 0),
    STAND(access, 0), STAND(canonicalize_file_name, 0), STAND(chdir, 1), STAND(creat, 1), STAND(creat64, 1),
    {"dlsym", (void *)watch_dlsym, 0}, STAND(eaccess, 0), STAND(euidaccess, 0), STAND(execl, 1), STAND(execle, 1),
    STAND(execlp, 1), STAND(execv, 1), STAND(execve, 1), STAND(execveat, 1), STAND(execvp, 1), STAND(execvpe, 1),
    STAND(faccessat, 0), STAND(fchdir, 1), STAND(fdopendir, 1), STAND(fexecve, 1), STAND(fopen, 1), STAND(fopen64, 1),
    STAND(freopen, 1), STAND(freopen64, 1), STAND(fstatat, 0), STAND(fstatat64, 0), STAND(getenv, 1), STAND(link, 1),
    STAND(linkat, 1), STAND(lstat, 0), STAND(lstat64, 0), STAND(mkdir, 1), STAND(mkdirat, 1), STAND(open, 1),
    STAND(open64, 1), STAND(openat, 1), STAND(openat64, 1), STAND(opendir, 1), STAND(popen, 1), STAND(posix_spawn, 1),
    STAND(posix_spawnp, 1), STAND(readlink, 0), STAND(readlinkat, 0), STAND(realpath, 0), STAND(rename, 1),
    STAND(renameat, 1), STAND(renameat2, 1), STAND(scandir, 1), STAND(scandir64, 1), STAND(scandirat, 1),
    STAND(secure_getenv, 1), STAND(stat, 0), STAND(stat64, 0), STAND(statx, 0), STAND(symlink, 1), STAND(symlinkat, 1),
    STAND(syscall, 0), STAND(system, 1),
};
#define STAND_INS ((int)(sizeof stand_ins / sizeof *stand_ins))

static const struct stand_in *stand_in_named(const char *name) {
    int low = 0, high = STAND_INS - 1;
    while (low <= high) {
        int middle = (low + high) / 2, order = strcmp(name, stand_ins[middle].name);
        if (!order) return &stand_ins[middle];
        if (order < 0) high = middle - 1;
        else low = middle + 1;
    }
    return NULL;
}

__attribute__((used)) void *stand_in_for(const char *name) {
    const struct stand_in *one = name ? stand_in_named(name) : NULL;
    return one && one->ours != (void *)watch_dlsym ? one->ours : NULL;
}

static struct {
    uintptr_t base;
    const void *headers;
    uintptr_t slot;  // one that holds ours, to see that it still does
    void *ours;
} tabled[1024];
static int tabled_count;

struct tables {
    int changed, error, first;
};

static uintptr_t table_address(const struct dl_phdr_info *info, uintptr_t value) {
    return value >= info->dlpi_addr ? value : info->dlpi_addr + value;
}

// A slot in a part that the loader made read-only after it filled it, or in one that may be written.
static int writable(const struct dl_phdr_info *info, uintptr_t offset, uintptr_t relro, uintptr_t relro_end) {
    uintptr_t slot = info->dlpi_addr + offset;
    if (slot >= relro && slot + sizeof(void *) <= relro_end) return 1;
    for (int i = 0; i < info->dlpi_phnum; i++) {
        const ElfW(Phdr) *h = &info->dlpi_phdr[i];
        if (h->p_type == PT_LOAD && offset >= h->p_vaddr && offset + sizeof(void *) <= h->p_vaddr + h->p_memsz)
            return (h->p_flags & PF_W) != 0;
    }
    return 0;
}

static int put_in_tables(struct dl_phdr_info *info, size_t size, void *state) {
    (void)size;
    struct tables *t = state;
    int main_program = t->first;
    t->first = 0;
    if (!main_program && (info->dlpi_name[0] != '/' || info->dlpi_addr == (uintptr_t)__ehdr_start ||
                          info->dlpi_addr == getauxval(AT_BASE) || is_the_c_library(info)))
        return 0;
    for (int i = 0; i < tabled_count; i++)
        if (tabled[i].base == info->dlpi_addr && tabled[i].headers == info->dlpi_phdr &&
            (!tabled[i].slot || *(void **)tabled[i].slot == tabled[i].ours))
            return 0;
    int interpreter_only = main_program || strstr(info->dlpi_name, "/libpython") != NULL;
    const ElfW(Dyn) *dynamic = NULL;
    uintptr_t relro = 0, relro_end = 0;
    for (int i = 0; i < info->dlpi_phnum; i++) {
        const ElfW(Phdr) *h = &info->dlpi_phdr[i];
        if (h->p_type == PT_DYNAMIC) dynamic = (const void *)(info->dlpi_addr + h->p_vaddr);
        if (h->p_type == PT_GNU_RELRO) relro = info->dlpi_addr + h->p_vaddr, relro_end = relro + h->p_memsz;
    }
    if (!dynamic) return 0;
    uintptr_t strtab = 0, symtab = 0, jmprel = 0, rela = 0;
    size_t pltrelsz = 0, relasz = 0;
    for (const ElfW(Dyn) *d = dynamic; d->d_tag != DT_NULL; d++) switch (d->d_tag) {
        case DT_STRTAB: strtab = table_address(info, d->d_un.d_ptr); break;
        case DT_SYMTAB: symtab = table_address(info, d->d_un.d_ptr); break;
        case DT_JMPREL: jmprel = table_address(info, d->d_un.d_ptr); break;
        case DT_PLTRELSZ: pltrelsz = d->d_un.d_val; break;
        case DT_RELA: rela = table_address(info, d->d_un.d_ptr); break;
        case DT_RELASZ: relasz = d->d_un.d_val; break;
        }
    if (!strtab || !symtab) return 0;
    long page = 4096;
    uintptr_t opened = 0, last_slot = 0;
    void *last_ours = NULL;
    const struct {
        uintptr_t table;
        size_t size;
    } parts[2] = {{jmprel, pltrelsz}, {rela, relasz}};
    for (int part = 0; part < 2; part++) {
        if (!parts[part].table) continue;
        const ElfW(Rela) *r = (const void *)parts[part].table, *end = (const void *)(parts[part].table + parts[part].size);
        for (; r < end; r++) {
            unsigned type = ELF64_R_TYPE(r->r_info), symbol = ELF64_R_SYM(r->r_info);
            if (!symbol || (type != R_X86_64_JUMP_SLOT && type != R_X86_64_GLOB_DAT && type != R_X86_64_64) || r->r_addend) continue;
            const ElfW(Sym) *s = (const ElfW(Sym) *)symtab + symbol;
            if (s->st_shndx != SHN_UNDEF) continue;
            const struct stand_in *one = stand_in_named((const char *)strtab + s->st_name);
            if (!one || (interpreter_only && !one->interpreter)) continue;
            uintptr_t slot = info->dlpi_addr + r->r_offset;
            if (*(void **)slot == one->ours || !writable(info, r->r_offset, relro, relro_end)) continue;
            if (slot >= relro && slot < relro_end && (slot & -page) != opened) {
                if (opened) K3(SYS_mprotect, opened, page, PROT_READ);
                long got = K3(SYS_mprotect, slot & -page, page, PROT_READ | PROT_WRITE);
                if (got < 0) {
                    t->error = (int)-got, opened = 0;
                    continue;
                }
                opened = slot & -page;
            }
            *(void **)slot = one->ours;
            last_slot = slot, last_ours = one->ours;
        }
    }
    if (opened) K3(SYS_mprotect, opened, page, PROT_READ);
    if (last_slot) t->changed++;
    int at = tabled_count;
    for (int i = 0; i < tabled_count; i++)
        if (tabled[i].base == info->dlpi_addr && tabled[i].headers == info->dlpi_phdr) at = i;
    if (at < (int)(sizeof tabled / sizeof *tabled)) {
        tabled[at] = (__typeof__(tabled[0])){info->dlpi_addr, info->dlpi_phdr, last_slot, last_ours};
        if (at == tabled_count) tabled_count++;
    }
    return 0;
}

/// Puts this library's functions into the tables of each library that was loaded since the last call, for a process that
/// was not started with it: the interpreter (main program and libpython) gets all but the looks, the C library, the loader
/// and this library none. A call of `dlsym` for one of these names from such a library finds ours. How many libraries were
/// changed, or -errno.
OUT int watch_tables(void) {
    int before = errno;
    struct tables t = {0, 0, 1};
    dl_iterate_phdr(put_in_tables, &t);
    errno = before;
    return t.error ? -t.error : t.changed;
}
