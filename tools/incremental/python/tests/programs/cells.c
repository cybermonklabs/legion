// cells <call> <answer>: makes one call of the table in tests/test_watch_library.py, in a directory that the test made,
// and prints what the caller got: the answer, errno, then each variable as its name and a hash of its value, so that the
// test can name the variables that differ from a run without the library and print no value. Without arguments, as a
// program that a call starts, it prints `ran` and the same.
// The test reads the lines of CELL and LOOK below: each is one row of the table, LOOK one for each of the three answers.
//
//   yes    the call finds what it asks for, or does what it is asked
//   no     what it asks for is not there (ENOENT)
//   error  it fails for another reason; in LOOK, a path in a directory that its user may not search (EACCES)
#define _GNU_SOURCE
#include <dirent.h>
#include <dlfcn.h>
#include <errno.h>
#include <fcntl.h>
#include <fts.h>
#include <ftw.h>
#include <glob.h>
#include <linux/io_uring.h>
#include <linux/openat2.h>
#include <spawn.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/inotify.h>
#include <sys/mman.h>
#include <sys/stat.h>
#include <sys/statfs.h>
#include <sys/statvfs.h>
#include <sys/syscall.h>
#include <sys/time.h>
#include <sys/wait.h>
#include <sys/xattr.h>
#include <unistd.h>
#include <utime.h>

#include "machine.h"

extern char **environ;
extern int __open_2(const char *, int), __open64_2(const char *, int), __openat_2(int, const char *, int),
    __openat64_2(int, const char *, int), __open(const char *, int, ...), __open64(const char *, int, ...);
extern char *__realpath_chk(const char *, char *, size_t);
extern ssize_t __readlink_chk(const char *, char *, size_t, size_t), __readlinkat_chk(int, const char *, char *, size_t, size_t);
__asm__(".symver old_xstat, __xstat@" FIRST);
__asm__(".symver old_xstat64, __xstat64@" FIRST);
__asm__(".symver old_lxstat, __lxstat@" FIRST);
__asm__(".symver old_lxstat64, __lxstat64@" FIRST);
__asm__(".symver old_fxstatat, __fxstatat@" FXSTATAT);
__asm__(".symver old_fxstatat64, __fxstatat64@" FXSTATAT);
#if BEFORE_2_17
__asm__(".symver old_realpath, realpath@GLIBC_2.2.5");
__asm__(".symver old_posix_spawn, posix_spawn@GLIBC_2.2.5");
__asm__(".symver old_posix_spawnp, posix_spawnp@GLIBC_2.2.5");
__asm__(".symver old_nftw, nftw@GLIBC_2.2.5");
__asm__(".symver old_nftw64, nftw64@GLIBC_2.2.5");
__asm__(".symver old_secure_getenv, __secure_getenv@GLIBC_2.2.5");
#endif
__asm__(".symver old_glob, glob@" FIRST);
__asm__(".symver old_glob64, glob64@" FIRST);
extern int old_xstat(int, const char *, struct stat *), old_xstat64(int, const char *, struct stat64 *),
    old_lxstat(int, const char *, struct stat *), old_lxstat64(int, const char *, struct stat64 *),
    old_fxstatat(int, int, const char *, struct stat *, int), old_fxstatat64(int, int, const char *, struct stat64 *, int);
extern char *old_realpath(const char *, char *), *old_secure_getenv(const char *);
extern int old_posix_spawn(pid_t *, const char *, const posix_spawn_file_actions_t *, const posix_spawnattr_t *,
                           char *const[], char *const[]),
    old_posix_spawnp(pid_t *, const char *, const posix_spawn_file_actions_t *, const posix_spawnattr_t *, char *const[],
                     char *const[]);
extern int old_glob(const char *, int, int (*)(const char *, int), glob_t *),
    old_glob64(const char *, int, int (*)(const char *, int), glob64_t *);
extern int old_nftw(const char *, int (*)(const char *, const struct stat *, int, struct FTW *), int, int),
    old_nftw64(const char *, int (*)(const char *, const struct stat64 *, int, struct FTW *), int, int);

static int all(const struct dirent *d) { return d != NULL; }
static int all64(const struct dirent64 *d) { return d != NULL; }
static int each(const char *p, const struct stat *s, int f) { return (void)p, (void)s, (void)f, 0; }
static int each64(const char *p, const struct stat64 *s, int f) { return (void)p, (void)s, (void)f, 0; }
static int each_n(const char *p, const struct stat *s, int f, struct FTW *w) { return (void)p, (void)s, (void)f, (void)w, 0; }
static int each_n64(const char *p, const struct stat64 *s, int f, struct FTW *w) { return (void)p, (void)s, (void)f, (void)w, 0; }

static int report(long answer) {
    int error = errno;
    printf("%ld %d\n", answer, error);
    if (!environ) puts("no environ");
    for (char **v = environ; v && *v; v++) {
        size_t name = strcspn(*v, "=");
        uint64_t hash = 1469598103934665603u;
        for (const char *c = *v + name; *c; c++) hash = (hash ^ (unsigned char)*c) * 1099511628211u;
        printf("%.*s %016llx\n", (int)name, *v, (unsigned long long)hash);
    }
    fflush(stdout);
    return 0;
}

static long spawned(int how, const char *path, posix_spawn_file_actions_t *actions) {
    char *argv[] = {(char *)path, NULL};
    pid_t child;
#if BEFORE_2_17
    __typeof__(&posix_spawn) way = how == 0 ? posix_spawn : how == 1 ? posix_spawnp : how == 2 ? old_posix_spawn : old_posix_spawnp;
#else
    __typeof__(&posix_spawn) way = how == 0 ? posix_spawn : posix_spawnp;
#endif
    int status = 0, answer = way(&child, path, actions, NULL, argv, environ);
    if (!answer) waitpid(child, &status, 0);
    return answer ? (errno = answer, -1) : status;
}

static long walked(const char *p, int big) {
    char *paths[] = {(char *)p, NULL};
    if (big) {
        FTS64 *f = fts64_open(paths, FTS_PHYSICAL, NULL);
        while (f && fts64_read(f)) {}
        return f ? fts64_close(f) : -1;
    }
    FTS *f = fts_open(paths, FTS_PHYSICAL, NULL);
    while (f && fts_read(f)) {}
    return f ? fts_close(f) : -1;
}

static long listed(const char *p, int how) {
    char b[4096];
    long base = 0;
    int fd = open(p, O_RDONLY | O_DIRECTORY);
    if (fd < 0) return -1;
    return how == 0 ? getdents64(fd, b, sizeof b)
           : how == 1 ? syscall(SYS_getdents64, fd, b, sizeof b)
           : how == 2 ? syscall(SYS_getdents, fd, b, sizeof b)
           : how == 3 ? getdirentries(fd, b, sizeof b, &base)
                      : getdirentries64(fd, b, sizeof b, (off64_t *)&base);
}

static long ring(void) {
    struct io_uring_params given = {0};
    long fd = syscall(SYS_io_uring_setup, 1, &given);
    return fd < 0 ? fd : close((int)fd);
}

static long by_handle(const char *p) {
    struct {
        struct file_handle h;
        unsigned char room[128];
    } handle = {.h.handle_bytes = 128};
    int mount;
    return name_to_handle_at(AT_FDCWD, p, &handle.h, &mount, 0);
}

static long watched(const char *p) {
    int fd = inotify_init1(IN_CLOEXEC);
    long answer = inotify_add_watch(fd, p, IN_MODIFY);
    return close(fd), answer < 0 ? -1 : 0;
}

static long mapped(const char *p) {
    int fd = open(p, O_RDONLY);
    if (fd < 0) return -1;
    void *at = mmap(NULL, 4, PROT_READ, MAP_PRIVATE, fd, 0);
    return at == MAP_FAILED ? -1 : *(char *)at;
}

static long popened(const char *command) {
    FILE *f = popen(command, "r");
    if (!f) return -1;
    for (char line[512]; fgets(line, sizeof line, f);) fputs(line, stdout);
    return pclose(f);
}

#define RUN(function, variant, answer, ...) \
    if (!strcmp(asked, #function variant " " #answer)) return report((long)(__VA_ARGS__));
#define CELL(function, variant, answer, ...) RUN(function, variant, answer, __VA_ARGS__)
#define LOOK(function, variant, ...) \
    RUN(function, variant, yes, ({ const char *P = "file"; __VA_ARGS__; })) \
    RUN(function, variant, no, ({ const char *P = "absent"; __VA_ARGS__; })) \
    RUN(function, variant, error, ({ const char *P = "closed/file"; __VA_ARGS__; }))

int main(int count, char **a) {
    if (count == 1) return puts("ran"), report(0);
    if (count != 3) return 2;
    char asked[256], b[4096], *argv[] = {"prog", NULL};
    snprintf(asked, sizeof asked, "%s %s", a[1], a[2]);
    struct stat s;
    struct stat64 s64;
    struct statx x;
    struct statfs f;
    struct statfs64 f64;
    struct statvfs v;
    struct statvfs64 v64;
    struct dirent **d;
    struct dirent64 **d64;
    struct timeval times[2] = {{1, 0}, {1, 0}};
    struct timespec spans[2] = {{1, 0}, {1, 0}};
    glob_t g = {0};
    glob64_t g64 = {0};
    posix_spawn_file_actions_t actions;

    LOOK(stat, "", stat(P, &s))
    LOOK(stat64, "", stat64(P, &s64))
    LOOK(lstat, "", lstat(P, &s))
    LOOK(lstat64, "", lstat64(P, &s64))
    LOOK(fstatat, "", fstatat(AT_FDCWD, P, &s, 0))
    LOOK(fstatat64, "", fstatat64(AT_FDCWD, P, &s64, 0))
    LOOK(statx, "", statx(AT_FDCWD, P, 0, STATX_BASIC_STATS, &x))
    LOOK(__xstat, "", old_xstat(STAT_VERSION, P, &s))
    LOOK(__xstat64, "", old_xstat64(STAT_VERSION, P, &s64))
    LOOK(__lxstat, "", old_lxstat(STAT_VERSION, P, &s))
    LOOK(__lxstat64, "", old_lxstat64(STAT_VERSION, P, &s64))
    LOOK(__fxstatat, "", old_fxstatat(STAT_VERSION, AT_FDCWD, P, &s, 0))
    LOOK(__fxstatat64, "", old_fxstatat64(STAT_VERSION, AT_FDCWD, P, &s64, 0))
    LOOK(access, "", access(P, R_OK))
    LOOK(faccessat, "", faccessat(AT_FDCWD, P, R_OK, 0))
    LOOK(euidaccess, "", euidaccess(P, R_OK))
    LOOK(eaccess, "", eaccess(P, R_OK))
    LOOK(statfs, "", statfs(P, &f))
    LOOK(statfs64, "", statfs64(P, &f64))
    LOOK(statvfs, "", statvfs(P, &v))
    LOOK(statvfs64, "", statvfs64(P, &v64))
    LOOK(pathconf, "", pathconf(P, _PC_NAME_MAX) < 0 ? -1 : 0)
    LOOK(realpath, "", realpath(P, b) ? 0 : -1)
#if BEFORE_2_17
    LOOK(old_realpath, "", old_realpath(P, b) ? 0 : -1)
#endif
    LOOK(__realpath_chk, "", __realpath_chk(P, b, sizeof b) ? 0 : -1)
    LOOK(canonicalize_file_name, "", canonicalize_file_name(P) ? 0 : -1)
    LOOK(name_to_handle_at, "", by_handle(P))
    LOOK(inotify_add_watch, "", watched(P))
    LOOK(chmod, "", chmod(P, 0644))
    LOOK(fchmodat, "", fchmodat(AT_FDCWD, P, 0644, 0))
    LOOK(chown, "", chown(P, getuid(), (gid_t)-1))
    LOOK(lchown, "", lchown(P, getuid(), (gid_t)-1))
    LOOK(fchownat, "", fchownat(AT_FDCWD, P, getuid(), (gid_t)-1, 0))
    LOOK(utime, "", utime(P, &(struct utimbuf){1, 1}))
    LOOK(utimes, "", utimes(P, times))
    LOOK(lutimes, "", lutimes(P, times))
    LOOK(futimesat, "", futimesat(AT_FDCWD, P, times))
    LOOK(utimensat, "", utimensat(AT_FDCWD, P, spans, 0))
    LOOK(getxattr, "", getxattr(P, "user.watch", b, sizeof b))
    LOOK(lgetxattr, "", lgetxattr(P, "user.watch", b, sizeof b))
    LOOK(listxattr, "", listxattr(P, b, sizeof b))
    LOOK(llistxattr, "", llistxattr(P, b, sizeof b))
    LOOK(setxattr, "", setxattr(P, "user.watch", "2", 1, 0))
    LOOK(lsetxattr, "", lsetxattr(P, "user.watch", "2", 1, 0))
    LOOK(removexattr, "", removexattr(P, "user.watch"))
    LOOK(lremovexattr, "", lremovexattr(P, "user.watch"))
    LOOK(syscall, "-stat", syscall(SYS_stat, P, &s))
    LOOK(syscall, "-lstat", syscall(SYS_lstat, P, &s))
    LOOK(syscall, "-newfstatat", syscall(SYS_newfstatat, AT_FDCWD, P, &s, 0))
    LOOK(syscall, "-statx", syscall(SYS_statx, AT_FDCWD, P, 0, STATX_BASIC_STATS, &x))
    LOOK(syscall, "-access", syscall(SYS_access, P, R_OK))
    LOOK(syscall, "-faccessat", syscall(SYS_faccessat, AT_FDCWD, P, R_OK))
    LOOK(syscall, "-faccessat2", syscall(SYS_faccessat2, AT_FDCWD, P, R_OK, 0))
    LOOK(syscall, "-statfs", syscall(SYS_statfs, P, &f))
    LOOK(syscall, "-chmod", syscall(SYS_chmod, P, 0644))
    LOOK(syscall, "-fchmodat", syscall(SYS_fchmodat, AT_FDCWD, P, 0644))
    LOOK(syscall, "-chown", syscall(SYS_chown, P, getuid(), -1))
    LOOK(syscall, "-lchown", syscall(SYS_lchown, P, getuid(), -1))
    LOOK(syscall, "-fchownat", syscall(SYS_fchownat, AT_FDCWD, P, getuid(), -1, 0))
    LOOK(syscall, "-utime", syscall(SYS_utime, P, NULL))
    LOOK(syscall, "-utimes", syscall(SYS_utimes, P, times))
    LOOK(syscall, "-futimesat", syscall(SYS_futimesat, AT_FDCWD, P, times))
    LOOK(syscall, "-utimensat", syscall(SYS_utimensat, AT_FDCWD, P, spans, 0))
    LOOK(syscall, "-getxattr", syscall(SYS_getxattr, P, "user.watch", b, sizeof b))
    LOOK(syscall, "-lgetxattr", syscall(SYS_lgetxattr, P, "user.watch", b, sizeof b))
    LOOK(syscall, "-listxattr", syscall(SYS_listxattr, P, b, sizeof b))
    LOOK(syscall, "-llistxattr", syscall(SYS_llistxattr, P, b, sizeof b))
    LOOK(syscall, "-setxattr", syscall(SYS_setxattr, P, "user.watch", "2", 1, 0))
    LOOK(syscall, "-lsetxattr", syscall(SYS_lsetxattr, P, "user.watch", "2", 1, 0))
    LOOK(syscall, "-removexattr", syscall(SYS_removexattr, P, "user.watch"))
    LOOK(syscall, "-lremovexattr", syscall(SYS_lremovexattr, P, "user.watch"))
    LOOK(syscall, "-name_to_handle_at", syscall(SYS_name_to_handle_at, AT_FDCWD, P,
                                                &(struct { struct file_handle h; unsigned char room[128]; }){.h.handle_bytes = 128},
                                                &(int){0}, 0))

    CELL(readlink, "", yes, readlink("link", b, sizeof b))
    CELL(readlink, "", no, readlink("absent", b, sizeof b))
    CELL(readlink, "", error, readlink("file", b, sizeof b))
    CELL(readlinkat, "", yes, readlinkat(AT_FDCWD, "link", b, sizeof b))
    CELL(readlinkat, "", no, readlinkat(AT_FDCWD, "absent", b, sizeof b))
    CELL(readlinkat, "", error, readlinkat(AT_FDCWD, "file", b, sizeof b))
    CELL(__readlink_chk, "", yes, __readlink_chk("link", b, sizeof b, sizeof b))
    CELL(__readlink_chk, "", no, __readlink_chk("absent", b, sizeof b, sizeof b))
    CELL(__readlink_chk, "", error, __readlink_chk("file", b, sizeof b, sizeof b))
    CELL(__readlinkat_chk, "", yes, __readlinkat_chk(AT_FDCWD, "link", b, sizeof b, sizeof b))
    CELL(__readlinkat_chk, "", no, __readlinkat_chk(AT_FDCWD, "absent", b, sizeof b, sizeof b))
    CELL(__readlinkat_chk, "", error, __readlinkat_chk(AT_FDCWD, "file", b, sizeof b, sizeof b))
    CELL(syscall, "-readlink", yes, syscall(SYS_readlink, "link", b, sizeof b))
    CELL(syscall, "-readlink", no, syscall(SYS_readlink, "absent", b, sizeof b))
    CELL(syscall, "-readlink", error, syscall(SYS_readlink, "file", b, sizeof b))
    CELL(syscall, "-readlinkat", yes, syscall(SYS_readlinkat, AT_FDCWD, "link", b, sizeof b))
    CELL(syscall, "-readlinkat", no, syscall(SYS_readlinkat, AT_FDCWD, "absent", b, sizeof b))
    CELL(syscall, "-readlinkat", error, syscall(SYS_readlinkat, AT_FDCWD, "file", b, sizeof b))

    LOOK(open, "", open(P, O_RDONLY) < 0 ? -1 : 0)
    LOOK(open64, "", open64(P, O_RDONLY) < 0 ? -1 : 0)
    LOOK(openat, "", openat(AT_FDCWD, P, O_RDONLY) < 0 ? -1 : 0)
    LOOK(openat64, "", openat64(AT_FDCWD, P, O_RDONLY) < 0 ? -1 : 0)
    LOOK(__open_2, "", __open_2(P, O_RDONLY) < 0 ? -1 : 0)
    LOOK(__open64_2, "", __open64_2(P, O_RDONLY) < 0 ? -1 : 0)
    LOOK(__openat_2, "", __openat_2(AT_FDCWD, P, O_RDONLY) < 0 ? -1 : 0)
    LOOK(__openat64_2, "", __openat64_2(AT_FDCWD, P, O_RDONLY) < 0 ? -1 : 0)
    LOOK(__open, "", __open(P, O_RDONLY) < 0 ? -1 : 0)
    LOOK(__open64, "", __open64(P, O_RDONLY) < 0 ? -1 : 0)
    LOOK(fopen, "", fopen(P, "r") ? 0 : -1)
    LOOK(fopen64, "", fopen64(P, "r") ? 0 : -1)
    LOOK(freopen, "", freopen(P, "r", stdin) ? 0 : -1)
    LOOK(freopen64, "", freopen64(P, "r", stdin) ? 0 : -1)
    LOOK(syscall, "-open", syscall(SYS_open, P, O_RDONLY) < 0 ? -1 : 0)
    LOOK(syscall, "-openat", syscall(SYS_openat, AT_FDCWD, P, O_RDONLY) < 0 ? -1 : 0)
    LOOK(syscall, "-openat2", syscall(SYS_openat2, AT_FDCWD, P, &(struct open_how){.flags = O_RDONLY}, sizeof(struct open_how)) < 0 ? -1 : 0)
    LOOK(open, "-path", open(P, O_PATH) < 0 ? -1 : 0)
    LOOK(mmap, "", mapped(P))
    LOOK(posix_spawn_file_actions_addopen, "", ({
             posix_spawn_file_actions_init(&actions);
             posix_spawn_file_actions_addopen(&actions, 0, P, O_RDONLY, 0);
             spawned(0, "prog", &actions);
         }))
    CELL(open, "-write", yes, open("file", O_WRONLY | O_CREAT | O_TRUNC, 0644) < 0 ? -1 : 0)
    CELL(open, "-write", no, open("absent/new", O_WRONLY | O_CREAT | O_TRUNC, 0644) < 0 ? -1 : 0)
    CELL(open, "-write", error, open("dir", O_WRONLY | O_CREAT | O_TRUNC, 0644) < 0 ? -1 : 0)
    CELL(open, "-new", yes, open("new", O_WRONLY | O_CREAT | O_EXCL, 0644) < 0 ? -1 : 0)
    CELL(open, "-new", no, open("absent/new", O_WRONLY | O_CREAT | O_EXCL, 0644) < 0 ? -1 : 0)
    CELL(open, "-new", error, open("file", O_WRONLY | O_CREAT | O_EXCL, 0644) < 0 ? -1 : 0)
    CELL(open, "-both", yes, open("file", O_RDWR | O_CREAT, 0644) < 0 ? -1 : 0)
    CELL(open, "-both", no, open("absent/new", O_RDWR | O_CREAT, 0644) < 0 ? -1 : 0)
    CELL(open, "-both", error, open("dir", O_RDWR | O_CREAT, 0644) < 0 ? -1 : 0)
    CELL(open, "-append", yes, open("file", O_WRONLY | O_APPEND | O_CREAT, 0644) < 0 ? -1 : 0)
    CELL(open, "-append", no, open("absent/new", O_WRONLY | O_APPEND | O_CREAT, 0644) < 0 ? -1 : 0)
    CELL(open, "-append", error, open("dir", O_WRONLY | O_APPEND | O_CREAT, 0644) < 0 ? -1 : 0)
    CELL(open, "-change", yes, open("file", O_RDWR) < 0 ? -1 : 0)
    CELL(open, "-change", no, open("absent", O_RDWR) < 0 ? -1 : 0)
    CELL(open, "-change", error, open("dir", O_RDWR) < 0 ? -1 : 0)
    CELL(open, "-directory", yes, open("dir", O_RDONLY | O_DIRECTORY) < 0 ? -1 : 0)
    CELL(open, "-directory", no, open("absent", O_RDONLY | O_DIRECTORY) < 0 ? -1 : 0)
    CELL(open, "-directory", error, open("file", O_RDONLY | O_DIRECTORY) < 0 ? -1 : 0)
    CELL(open, "-tmpfile", yes, open("dir", O_TMPFILE | O_RDWR, 0644) < 0 ? -1 : 0)
    CELL(open, "-tmpfile", no, open("absent", O_TMPFILE | O_RDWR, 0644) < 0 ? -1 : 0)
    CELL(open, "-tmpfile", error, open("file", O_TMPFILE | O_RDWR, 0644) < 0 ? -1 : 0)
    CELL(creat, "", yes, creat("file", 0644) < 0 ? -1 : 0)
    CELL(creat, "", no, creat("absent/new", 0644) < 0 ? -1 : 0)
    CELL(creat, "", error, creat("dir", 0644) < 0 ? -1 : 0)
    CELL(creat64, "", yes, creat64("file", 0644) < 0 ? -1 : 0)
    CELL(creat64, "", no, creat64("absent/new", 0644) < 0 ? -1 : 0)
    CELL(creat64, "", error, creat64("dir", 0644) < 0 ? -1 : 0)
    CELL(syscall, "-creat", yes, syscall(SYS_creat, "file", 0644) < 0 ? -1 : 0)
    CELL(syscall, "-creat", no, syscall(SYS_creat, "absent/new", 0644) < 0 ? -1 : 0)
    CELL(syscall, "-creat", error, syscall(SYS_creat, "dir", 0644) < 0 ? -1 : 0)
    CELL(fopen, "-w", yes, fopen("file", "w") ? 0 : -1)
    CELL(fopen, "-w", no, fopen("absent/new", "w") ? 0 : -1)
    CELL(fopen, "-w", error, fopen("dir", "w") ? 0 : -1)
    CELL(fopen, "-a", yes, fopen("file", "a") ? 0 : -1)
    CELL(fopen, "-a", no, fopen("absent/new", "a") ? 0 : -1)
    CELL(fopen, "-a", error, fopen("dir", "a") ? 0 : -1)
    CELL(fopen, "-x", yes, fopen("new", "wx") ? 0 : -1)
    CELL(fopen, "-x", no, fopen("absent/new", "wx") ? 0 : -1)
    CELL(fopen, "-x", error, fopen("file", "wx") ? 0 : -1)
    CELL(fopen, "-r+", yes, fopen("file", "r+") ? 0 : -1)
    CELL(fopen, "-r+", no, fopen("absent", "r+") ? 0 : -1)
    CELL(fopen, "-r+", error, fopen("dir", "r+") ? 0 : -1)
    CELL(mkstemp, "", yes, mkstemp(strcpy(b, "dir/tXXXXXX")) < 0 ? -1 : 0)
    CELL(mkstemp, "", no, mkstemp(strcpy(b, "absent/tXXXXXX")) < 0 ? -1 : 0)
    CELL(mkstemp, "", error, mkstemp(strcpy(b, "file/tXXXXXX")) < 0 ? -1 : 0)
    CELL(mkstemp64, "", yes, mkstemp64(strcpy(b, "dir/tXXXXXX")) < 0 ? -1 : 0)
    CELL(mkostemp, "", yes, mkostemp(strcpy(b, "dir/tXXXXXX"), O_CLOEXEC) < 0 ? -1 : 0)
    CELL(mkostemp64, "", yes, mkostemp64(strcpy(b, "dir/tXXXXXX"), O_CLOEXEC) < 0 ? -1 : 0)
    CELL(mkstemps, "", yes, mkstemps(strcpy(b, "dir/tXXXXXX.c"), 2) < 0 ? -1 : 0)
    CELL(mkstemps64, "", yes, mkstemps64(strcpy(b, "dir/tXXXXXX.c"), 2) < 0 ? -1 : 0)
    CELL(mkostemps, "", yes, mkostemps(strcpy(b, "dir/tXXXXXX.c"), 2, O_CLOEXEC) < 0 ? -1 : 0)
    CELL(mkostemps64, "", yes, mkostemps64(strcpy(b, "dir/tXXXXXX.c"), 2, O_CLOEXEC) < 0 ? -1 : 0)
    CELL(mkdtemp, "", yes, mkdtemp(strcpy(b, "dir/tXXXXXX")) ? 0 : -1)
    CELL(mkdtemp, "", no, mkdtemp(strcpy(b, "absent/tXXXXXX")) ? 0 : -1)
    CELL(mkdtemp, "", error, mkdtemp(strcpy(b, "file/tXXXXXX")) ? 0 : -1)
    CELL(mktemp, "", yes, *mktemp(strcpy(b, "dir/tXXXXXX")) ? 0 : -1)
    CELL(tmpfile, "", yes, tmpfile() ? 0 : -1)
    CELL(tmpfile64, "", yes, tmpfile64() ? 0 : -1)

    CELL(opendir, "", yes, opendir("dir") ? 0 : -1)
    CELL(opendir, "", no, opendir("absent") ? 0 : -1)
    CELL(opendir, "", error, opendir("file") ? 0 : -1)
    CELL(fdopendir, "", yes, fdopendir(open("dir", O_RDONLY | O_DIRECTORY)) ? 0 : -1)
    CELL(scandir, "", yes, scandir("dir", &d, all, alphasort))
    CELL(scandir, "", no, scandir("absent", &d, all, alphasort))
    CELL(scandir, "", error, scandir("file", &d, all, alphasort))
    CELL(scandir64, "", yes, scandir64("dir", &d64, all64, alphasort64))
    CELL(scandirat, "", yes, scandirat(AT_FDCWD, "dir", &d, all, alphasort))
    CELL(scandirat64, "", yes, scandirat64(AT_FDCWD, "dir", &d64, all64, alphasort64))
    CELL(scandirat64, "", no, scandirat64(AT_FDCWD, "absent", &d64, all64, alphasort64))
    CELL(glob, "", yes, glob("dir/*", 0, NULL, &g))
    CELL(glob, "", no, glob("absent/*", 0, NULL, &g))
    CELL(glob64, "", yes, glob64("dir/*", 0, NULL, &g64))
    CELL(old_glob, "", yes, old_glob("dir/*", 0, NULL, &g))
    CELL(old_glob64, "", yes, old_glob64("dir/*", 0, NULL, &g64))
    CELL(ftw, "", yes, ftw("dir", each, 4))
    CELL(ftw, "", no, ftw("absent", each, 4))
    CELL(ftw64, "", yes, ftw64("dir", each64, 4))
    CELL(nftw, "", yes, nftw("dir", each_n, 4, 0))
    CELL(nftw64, "", yes, nftw64("dir", each_n64, 4, 0))
#if BEFORE_2_17
    CELL(old_nftw, "", yes, old_nftw("dir", each_n, 4, 0))
    CELL(old_nftw64, "", yes, old_nftw64("dir", each_n64, 4, 0))
#endif
    CELL(fts_read, "", yes, walked("dir", 0))
    CELL(fts_read, "", no, walked("absent", 0))
    CELL(fts64_read, "", yes, walked("dir", 1))
    CELL(getdents64, "", yes, listed("dir", 0) > 0 ? 0 : -1)
    CELL(syscall, "-getdents64", yes, listed("dir", 1) > 0 ? 0 : -1)
    CELL(syscall, "-getdents", yes, listed("dir", 2) > 0 ? 0 : -1)
    CELL(getdirentries, "", yes, listed("dir", 3) > 0 ? 0 : -1)
    CELL(getdirentries64, "", yes, listed("dir", 4) > 0 ? 0 : -1)

    CELL(mkdir, "", yes, mkdir("new", 0755))
    CELL(mkdir, "", no, mkdir("absent/new", 0755))
    CELL(mkdir, "", error, mkdir("file", 0755))
    CELL(mkdirat, "", yes, mkdirat(AT_FDCWD, "new", 0755))
    CELL(mkdirat, "", no, mkdirat(AT_FDCWD, "absent/new", 0755))
    CELL(mkdirat, "", error, mkdirat(AT_FDCWD, "file", 0755))
    CELL(syscall, "-mkdir", yes, syscall(SYS_mkdir, "new", 0755))
    CELL(syscall, "-mkdir", no, syscall(SYS_mkdir, "absent/new", 0755))
    CELL(syscall, "-mkdir", error, syscall(SYS_mkdir, "file", 0755))
    CELL(syscall, "-mkdirat", yes, syscall(SYS_mkdirat, AT_FDCWD, "new", 0755))
    CELL(mkfifo, "", yes, mkfifo("new", 0644))
    CELL(mkfifo, "", no, mkfifo("absent/new", 0644))
    CELL(mkfifo, "", error, mkfifo("file", 0644))
    CELL(mkfifoat, "", yes, mkfifoat(AT_FDCWD, "new", 0644))
    CELL(mknod, "", yes, mknod("new", S_IFIFO | 0644, 0))
    CELL(mknod, "", no, mknod("absent/new", S_IFIFO | 0644, 0))
    CELL(mknod, "", error, mknod("file", S_IFIFO | 0644, 0))
    CELL(mknodat, "", yes, mknodat(AT_FDCWD, "new", S_IFIFO | 0644, 0))
    CELL(syscall, "-mknod", yes, syscall(SYS_mknod, "new", S_IFIFO | 0644, 0))
    CELL(syscall, "-mknodat", yes, syscall(SYS_mknodat, AT_FDCWD, "new", S_IFIFO | 0644, 0))
    CELL(rename, "", yes, rename("file", "new"))
    CELL(rename, "", no, rename("absent", "new"))
    CELL(rename, "", error, rename("file", "dir"))
    CELL(renameat, "", yes, renameat(AT_FDCWD, "file", AT_FDCWD, "new"))
    CELL(renameat, "", no, renameat(AT_FDCWD, "absent", AT_FDCWD, "new"))
    CELL(renameat, "", error, renameat(AT_FDCWD, "file", AT_FDCWD, "dir"))
    CELL(renameat2, "", yes, renameat2(AT_FDCWD, "file", AT_FDCWD, "new", 0))
    CELL(renameat2, "", no, renameat2(AT_FDCWD, "absent", AT_FDCWD, "new", 0))
    CELL(renameat2, "", error, renameat2(AT_FDCWD, "file", AT_FDCWD, "link", RENAME_NOREPLACE))
    CELL(syscall, "-rename", yes, syscall(SYS_rename, "file", "new"))
    CELL(syscall, "-rename", no, syscall(SYS_rename, "absent", "new"))
    CELL(syscall, "-rename", error, syscall(SYS_rename, "file", "dir"))
    CELL(link, "", yes, link("file", "new"))
    CELL(link, "", no, link("absent", "new"))
    CELL(link, "", error, link("file", "dir"))
    CELL(linkat, "", yes, linkat(AT_FDCWD, "file", AT_FDCWD, "new", 0))
    CELL(linkat, "", no, linkat(AT_FDCWD, "absent", AT_FDCWD, "new", 0))
    CELL(linkat, "", error, linkat(AT_FDCWD, "file", AT_FDCWD, "dir", 0))
    CELL(syscall, "-link", yes, syscall(SYS_link, "file", "new"))
    CELL(syscall, "-link", no, syscall(SYS_link, "absent", "new"))
    CELL(syscall, "-link", error, syscall(SYS_link, "file", "dir"))
    CELL(syscall, "-linkat", yes, syscall(SYS_linkat, AT_FDCWD, "file", AT_FDCWD, "new", 0))
    CELL(symlink, "", yes, symlink("file", "new"))
    CELL(symlink, "", no, symlink("file", "absent/new"))
    CELL(symlink, "", error, symlink("file", "dir"))
    CELL(symlinkat, "", yes, symlinkat("file", AT_FDCWD, "new"))
    CELL(symlinkat, "", no, symlinkat("file", AT_FDCWD, "absent/new"))
    CELL(symlinkat, "", error, symlinkat("file", AT_FDCWD, "dir"))
    CELL(syscall, "-symlink", yes, syscall(SYS_symlink, "file", "new"))
    CELL(syscall, "-symlink", no, syscall(SYS_symlink, "file", "absent/new"))
    CELL(syscall, "-symlinkat", yes, syscall(SYS_symlinkat, "file", AT_FDCWD, "new"))
    CELL(unlink, "", yes, unlink("file"))
    CELL(unlink, "", no, unlink("absent"))
    CELL(unlink, "", error, unlink("dir"))
    CELL(unlinkat, "", yes, unlinkat(AT_FDCWD, "file", 0))
    CELL(unlinkat, "", no, unlinkat(AT_FDCWD, "absent", 0))
    CELL(unlinkat, "", error, unlinkat(AT_FDCWD, "dir", AT_REMOVEDIR))
    CELL(rmdir, "", yes, rmdir("empty"))
    CELL(rmdir, "", no, rmdir("absent"))
    CELL(rmdir, "", error, rmdir("dir"))
    CELL(remove, "", yes, remove("file"))
    CELL(remove, "", no, remove("absent"))
    CELL(remove, "", error, remove("dir"))
    CELL(syscall, "-unlink", yes, syscall(SYS_unlink, "file"))
    CELL(syscall, "-unlink", no, syscall(SYS_unlink, "absent"))
    CELL(syscall, "-unlink", error, syscall(SYS_unlink, "dir"))
    CELL(syscall, "-unlinkat", yes, syscall(SYS_unlinkat, AT_FDCWD, "file", 0))
    CELL(syscall, "-rmdir", yes, syscall(SYS_rmdir, "empty"))
    CELL(syscall, "-rmdir", no, syscall(SYS_rmdir, "absent"))
    CELL(syscall, "-rmdir", error, syscall(SYS_rmdir, "dir"))
    CELL(truncate, "", yes, truncate("file", 0))
    CELL(truncate, "", no, truncate("absent", 0))
    CELL(truncate, "", error, truncate("dir", 0))
    CELL(truncate, "-keep", yes, truncate("file", 2))
    CELL(truncate64, "", yes, truncate64("file", 0))
    CELL(syscall, "-truncate", yes, syscall(SYS_truncate, "file", 0))
    CELL(syscall, "-truncate", no, syscall(SYS_truncate, "absent", 0))
    CELL(chdir, "", yes, chdir("dir"))
    CELL(chdir, "", no, chdir("absent"))
    CELL(chdir, "", error, chdir("file"))
    CELL(fchdir, "", yes, fchdir(open("dir", O_RDONLY | O_DIRECTORY)))
    CELL(syscall, "-chdir", yes, syscall(SYS_chdir, "dir"))
    CELL(syscall, "-chdir", no, syscall(SYS_chdir, "absent"))
    CELL(chroot, "", error, chroot("dir"))

    CELL(execve, "", yes, execve("prog", argv, environ))
    CELL(execve, "", no, execve("absent", argv, environ))
    CELL(execve, "", error, execve("plain", argv, environ))
    CELL(execv, "", yes, execv("prog", argv))
    CELL(execv, "", no, execv("absent", argv))
    CELL(execvp, "", yes, execvp("./prog", argv))
    CELL(execvp, "", no, execvp("./absent", argv))
    CELL(execvp, "-path", yes, (setenv("PATH", "bin1:bin2", 1), execvp("prog2", argv)))
    CELL(execvp, "-path", no, (setenv("PATH", "bin1:bin2", 1), execvp("absent", argv)))
    CELL(execvpe, "-path", yes, (setenv("PATH", "bin1:bin2", 1), execvpe("prog2", argv, environ)))
    CELL(execl, "", yes, execl("prog", "prog", (char *)NULL))
    CELL(execl, "", no, execl("absent", "absent", (char *)NULL))
    CELL(execlp, "-path", yes, (setenv("PATH", "bin1:bin2", 1), execlp("prog2", "prog2", (char *)NULL)))
    CELL(execle, "", yes, execle("prog", "prog", (char *)NULL, environ))
    CELL(fexecve, "", yes, fexecve(open("prog", O_RDONLY | O_CLOEXEC), argv, environ))
    CELL(execveat, "", yes, execveat(AT_FDCWD, "prog", argv, environ, 0))
    CELL(execveat, "", no, execveat(AT_FDCWD, "absent", argv, environ, 0))
    CELL(syscall, "-execve", yes, syscall(SYS_execve, "prog", argv, environ))
    CELL(syscall, "-execve", no, syscall(SYS_execve, "absent", argv, environ))
    CELL(syscall, "-execveat", yes, syscall(SYS_execveat, AT_FDCWD, "prog", argv, environ, 0))
    CELL(posix_spawn, "", yes, spawned(0, "prog", NULL))
    CELL(posix_spawn, "", no, spawned(0, "absent", NULL))
    CELL(posix_spawn, "", error, spawned(0, "plain", NULL))
    CELL(posix_spawnp, "-path", yes, (setenv("PATH", "bin1:bin2", 1), spawned(1, "prog2", NULL)))
    CELL(posix_spawnp, "-path", no, (setenv("PATH", "bin1:bin2", 1), spawned(1, "absent", NULL)))
#if BEFORE_2_17
    CELL(old_posix_spawn, "", yes, spawned(2, "prog", NULL))
    CELL(old_posix_spawn, "", no, spawned(2, "absent", NULL))
    CELL(old_posix_spawnp, "-path", yes, (setenv("PATH", "bin1:bin2", 1), spawned(3, "prog2", NULL)))
#endif
    CELL(system, "", yes, system("./prog"))
    CELL(system, "", no, system("./absent 2>/dev/null"))
    CELL(popen, "", yes, popened("./prog"))
    CELL(popen, "", no, popened("./absent 2>/dev/null"))
    CELL(dlopen, "", yes, dlopen("./lib.so", RTLD_NOW) ? 0 : -1)
    CELL(dlopen, "", no, dlopen("./absent.so", RTLD_NOW) ? 0 : -1)
    CELL(dlopen, "", error, dlopen("./plain", RTLD_NOW) ? 0 : -1)
    CELL(dlmopen, "", yes, dlmopen(LM_ID_NEWLM, "./lib.so", RTLD_NOW) ? 0 : -1)

    CELL(getenv, "", yes, getenv("WATCH_SET") ? 0 : -1)
    CELL(getenv, "", no, getenv("WATCH_ABSENT") ? 0 : -1)
    CELL(secure_getenv, "", yes, secure_getenv("WATCH_SET") ? 0 : -1)
    CELL(secure_getenv, "", no, secure_getenv("WATCH_ABSENT") ? 0 : -1)
#if BEFORE_2_17
    CELL(__secure_getenv, "", yes, old_secure_getenv("WATCH_SET") ? 0 : -1)
    CELL(__secure_getenv, "", no, old_secure_getenv("WATCH_ABSENT") ? 0 : -1)
#endif
    CELL(syscall, "-io_uring_setup", yes, ring())
    return 2;
}
