// open-log.c: an LD_PRELOAD library that appends to $OPEN_LOG_FILE every path a process opens,
// stats, executes, lists or enters, when the path (made absolute against the working directory)
// starts with $OPEN_LOG_PREFIX, one line "<call> <path>". Statically linked programs (Go's kubectl)
// bypass it; they read only the files their arguments name.
// Build: gcc -shared -fPIC -O2 -o open-log.so open-log.c -ldl
#define _GNU_SOURCE
#include <dirent.h>
#include <dlfcn.h>
#include <fcntl.h>
#include <limits.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <sys/syscall.h>
#include <unistd.h>

static void note(const char *call, int dirfd, const char *path) {
  const char *prefix = getenv("OPEN_LOG_PREFIX"), *file = getenv("OPEN_LOG_FILE");
  char full[PATH_MAX * 2], line[PATH_MAX * 2 + 64];
  if (!prefix || !file || !path || !*prefix) return;
  if (path[0] == '/' || dirfd != AT_FDCWD) {
    if (path[0] != '/') return;
    snprintf(full, sizeof full, "%s", path);
  } else {
    char cwd[PATH_MAX];
    if (!getcwd(cwd, sizeof cwd)) return;
    snprintf(full, sizeof full, "%s/%s", cwd, path);
  }
  if (strncmp(full, prefix, strlen(prefix)) != 0) return;
  int n = snprintf(line, sizeof line, "%s %s\n", call, full);
  int fd = (int)syscall(SYS_openat, AT_FDCWD, file, O_WRONLY | O_APPEND | O_CREAT | O_CLOEXEC, 0644);
  if (fd < 0) return;
  syscall(SYS_write, fd, line, (size_t)n);
  syscall(SYS_close, fd);
}

#define NEXT(name) static __typeof__(name) *real; if (!real) real = dlsym(RTLD_NEXT, #name)

int open(const char *p, int f, ...) { va_list a; va_start(a, f); mode_t m = va_arg(a, mode_t); va_end(a); NEXT(open); note("open", AT_FDCWD, p); return real(p, f, m); }
int open64(const char *p, int f, ...) { va_list a; va_start(a, f); mode_t m = va_arg(a, mode_t); va_end(a); NEXT(open64); note("open", AT_FDCWD, p); return real(p, f, m); }
int openat(int d, const char *p, int f, ...) { va_list a; va_start(a, f); mode_t m = va_arg(a, mode_t); va_end(a); NEXT(openat); note("open", d, p); return real(d, p, f, m); }
int openat64(int d, const char *p, int f, ...) { va_list a; va_start(a, f); mode_t m = va_arg(a, mode_t); va_end(a); NEXT(openat64); note("open", d, p); return real(d, p, f, m); }
int __open_2(const char *p, int f) { NEXT(__open_2); note("open", AT_FDCWD, p); return real(p, f); }
int __open64_2(const char *p, int f) { NEXT(__open64_2); note("open", AT_FDCWD, p); return real(p, f); }
int __openat_2(int d, const char *p, int f) { NEXT(__openat_2); note("open", d, p); return real(d, p, f); }
int __openat64_2(int d, const char *p, int f) { NEXT(__openat64_2); note("open", d, p); return real(d, p, f); }
FILE *fopen(const char *p, const char *m) { NEXT(fopen); note("open", AT_FDCWD, p); return real(p, m); }
FILE *fopen64(const char *p, const char *m) { NEXT(fopen64); note("open", AT_FDCWD, p); return real(p, m); }
int stat(const char *p, struct stat *s) { NEXT(stat); note("stat", AT_FDCWD, p); return real(p, s); }
int lstat(const char *p, struct stat *s) { NEXT(lstat); note("stat", AT_FDCWD, p); return real(p, s); }
int stat64(const char *p, struct stat64 *s) { NEXT(stat64); note("stat", AT_FDCWD, p); return real(p, s); }
int lstat64(const char *p, struct stat64 *s) { NEXT(lstat64); note("stat", AT_FDCWD, p); return real(p, s); }
int fstatat(int d, const char *p, struct stat *s, int f) { NEXT(fstatat); note("stat", d, p); return real(d, p, s, f); }
int fstatat64(int d, const char *p, struct stat64 *s, int f) { NEXT(fstatat64); note("stat", d, p); return real(d, p, s, f); }
int statx(int d, const char *p, int f, unsigned int m, struct statx *s) { NEXT(statx); note("stat", d, p); return real(d, p, f, m, s); }
int access(const char *p, int m) { NEXT(access); note("access", AT_FDCWD, p); return real(p, m); }
int faccessat(int d, const char *p, int m, int f) { NEXT(faccessat); note("access", d, p); return real(d, p, m, f); }
int eaccess(const char *p, int m) { NEXT(eaccess); note("access", AT_FDCWD, p); return real(p, m); }
int euidaccess(const char *p, int m) { NEXT(euidaccess); note("access", AT_FDCWD, p); return real(p, m); }
int execve(const char *p, char *const v[], char *const e[]) { NEXT(execve); note("exec", AT_FDCWD, p); return real(p, v, e); }
int execv(const char *p, char *const v[]) { NEXT(execv); note("exec", AT_FDCWD, p); return real(p, v); }
DIR *opendir(const char *p) { NEXT(opendir); note("list", AT_FDCWD, p); return real(p); }
int chdir(const char *p) { NEXT(chdir); note("chdir", AT_FDCWD, p); return real(p); }
