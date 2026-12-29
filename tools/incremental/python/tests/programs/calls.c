// calls <function> <path> [<second path>]: calls that one function of the C library with the path, as a C program would.
#define _GNU_SOURCE
#include <dirent.h>
#include <errno.h>
#include <fcntl.h>
#include <linux/openat2.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <sys/syscall.h>
#include <unistd.h>

extern int __open_2(const char *, int), __open64_2(const char *, int), __openat_2(int, const char *, int),
    __openat64_2(int, const char *, int);
// The names that stat had before glibc 2.33, as a program that was built then asks for them.
__asm__(".symver old_xstat, __xstat@GLIBC_2.2.5");
__asm__(".symver old_xstat64, __xstat64@GLIBC_2.2.5");
__asm__(".symver old_lxstat, __lxstat@GLIBC_2.2.5");
__asm__(".symver old_lxstat64, __lxstat64@GLIBC_2.2.5");
__asm__(".symver old_fxstatat, __fxstatat@GLIBC_2.4");
__asm__(".symver old_fxstatat64, __fxstatat64@GLIBC_2.4");
extern int old_xstat(int, const char *, struct stat *), old_xstat64(int, const char *, struct stat64 *),
    old_lxstat(int, const char *, struct stat *), old_lxstat64(int, const char *, struct stat64 *),
    old_fxstatat(int, int, const char *, struct stat *, int), old_fxstatat64(int, int, const char *, struct stat64 *, int);

static int all(const struct dirent *d) { return d != NULL; }
static int all64(const struct dirent64 *d) { return d != NULL; }

int main(int count, char **a) {
    if (count < 3) return 2;
    const char *how = a[1], *p = a[2], *q = count > 3 ? a[3] : "";
    struct stat s;
    struct stat64 s64;
    struct statx x;
    struct dirent **list;
    struct dirent64 **list64;
    char b[4096];
    int here = open(".", O_RDONLY | O_DIRECTORY);
    long r = 0;
#define IS(name) !strcmp(how, name)
    if (IS("open")) r = open(p, O_RDONLY);
    else if (IS("open-write")) r = open(p, O_WRONLY | O_CREAT | O_TRUNC, 0644);
    else if (IS("open-both")) r = open(p, O_RDWR | O_CREAT, 0644);
    else if (IS("open64")) r = open64(p, O_RDONLY);
    else if (IS("openat")) r = openat(here, p, O_RDONLY);
    else if (IS("openat64")) r = openat64(here, p, O_RDONLY);
    else if (IS("creat")) r = creat(p, 0644);
    else if (IS("creat64")) r = creat64(p, 0644);
    else if (IS("__open_2")) r = __open_2(p, O_RDONLY);
    else if (IS("__open64_2")) r = __open64_2(p, O_RDONLY);
    else if (IS("__openat_2")) r = __openat_2(here, p, O_RDONLY);
    else if (IS("__openat64_2")) r = __openat64_2(here, p, O_RDONLY);
    else if (IS("fopen")) r = fopen(p, "r") ? 0 : -1;
    else if (IS("fopen64")) r = fopen64(p, "r") ? 0 : -1;
    else if (IS("freopen")) r = freopen(p, "r", stdin) ? 0 : -1;
    else if (IS("freopen64")) r = freopen64(p, "r", stdin) ? 0 : -1;
    else if (IS("opendir")) r = opendir(p) ? 0 : -1;
    else if (IS("fdopendir")) r = fdopendir(open(p, O_RDONLY | O_DIRECTORY)) ? 0 : -1;
    else if (IS("scandir")) r = scandir(p, &list, all, alphasort);
    else if (IS("scandir64")) r = scandir64(p, &list64, all64, alphasort64);
    else if (IS("scandirat")) r = scandirat(here, p, &list, all, alphasort);
    else if (IS("stat")) r = stat(p, &s);
    else if (IS("stat64")) r = stat64(p, &s64);
    else if (IS("lstat")) r = lstat(p, &s);
    else if (IS("lstat64")) r = lstat64(p, &s64);
    else if (IS("fstatat")) r = fstatat(here, p, &s, 0);
    else if (IS("fstatat64")) r = fstatat64(here, p, &s64, 0);
    else if (IS("statx")) r = statx(here, p, 0, STATX_BASIC_STATS, &x);
    else if (IS("__xstat")) r = old_xstat(1, p, &s);
    else if (IS("__xstat64")) r = old_xstat64(1, p, &s64);
    else if (IS("__lxstat")) r = old_lxstat(1, p, &s);
    else if (IS("__lxstat64")) r = old_lxstat64(1, p, &s64);
    else if (IS("__fxstatat")) r = old_fxstatat(1, here, p, &s, 0);
    else if (IS("__fxstatat64")) r = old_fxstatat64(1, here, p, &s64, 0);
    else if (IS("access")) r = access(p, R_OK);
    else if (IS("faccessat")) r = faccessat(here, p, R_OK, 0);
    else if (IS("euidaccess")) r = euidaccess(p, R_OK);
    else if (IS("eaccess")) r = eaccess(p, R_OK);
    else if (IS("readlink")) r = readlink(p, b, sizeof b);
    else if (IS("readlinkat")) r = readlinkat(here, p, b, sizeof b);
    else if (IS("realpath")) r = realpath(p, b) ? 0 : -1;
    else if (IS("canonicalize_file_name")) r = canonicalize_file_name(p) ? 0 : -1;
    else if (IS("mkdir")) r = mkdir(p, 0755);
    else if (IS("mkdirat")) r = mkdirat(here, p, 0755);
    else if (IS("rename")) r = rename(p, q);
    else if (IS("renameat")) r = renameat(here, p, here, q);
    else if (IS("renameat2")) r = renameat2(here, p, here, q, 0);
    else if (IS("link")) r = link(p, q);
    else if (IS("linkat")) r = linkat(here, p, here, q, 0);
    else if (IS("symlink")) r = symlink(p, q);
    else if (IS("symlinkat")) r = symlinkat(p, here, q);
    else if (IS("getenv")) r = getenv(p) ? 0 : -1;
    else if (IS("secure_getenv")) r = secure_getenv(p) ? 0 : -1;
    else if (IS("chdir")) r = chdir(p) || open(q, O_RDONLY) < 0 ? -1 : 0;
    else if (IS("fchdir")) r = fchdir(open(p, O_RDONLY | O_DIRECTORY)) || open(q, O_RDONLY) < 0 ? -1 : 0;
    else if (IS("syscall-open")) r = syscall(SYS_open, p, O_RDONLY);
    else if (IS("syscall-openat")) r = syscall(SYS_openat, here, p, O_RDONLY);
    else if (IS("syscall-openat2")) r = syscall(SYS_openat2, here, p, &(struct open_how){.flags = O_RDONLY}, sizeof(struct open_how));
    else if (IS("syscall-creat")) r = syscall(SYS_creat, p, 0644);
    else if (IS("syscall-stat")) r = syscall(SYS_stat, p, &s);
    else if (IS("syscall-newfstatat")) r = syscall(SYS_newfstatat, here, p, &s, 0);
    else if (IS("syscall-readlink")) r = syscall(SYS_readlink, p, b, sizeof b);
    else if (IS("syscall-mkdir")) r = syscall(SYS_mkdir, p, 0755);
    else if (IS("syscall-rename")) r = syscall(SYS_rename, p, q);
    else if (IS("syscall-renameat2")) r = syscall(SYS_renameat2, here, p, here, q, 0);
    else if (IS("syscall-link")) r = syscall(SYS_link, p, q);
    else if (IS("syscall-symlinkat")) r = syscall(SYS_symlinkat, p, here, q);
    else if (IS("syscall-getpid")) r = syscall(SYS_getpid) == getpid() ? 0 : -1;
    else return 2;
    printf("%ld %d\n", r < 0 ? -1L : 0L, r < 0 ? errno : 0);
    return 0;
}
