/* Stops one process at one call of the system, for `damage.py`: with `LD_PRELOAD` it stands before the C library. `HALT_CALL` names
   the call: `write`; `name`, which is each way in which a file gets its name (a rename or a link); or `gone`, where a name goes
   (an unlink). `HALT_PATH` is a pattern for the path of the file, and for `name` the new one. `HALT_BEGINS` is what the bytes of a
   write begin with.
   `HALT_COUNT` says which of the calls that fit it is, from 1. `HALT_DOES` says what happens then:

   - `kill-before`, `kill-after`, `kill-half`: the process and all of its group get SIGKILL before the call, after it, or after half
     of the bytes of a write.
   - `full`, `full-half`: there is no space on the disk from then on for a write that fits, after none of its bytes or half of them.
   - `wait-before`, `wait-after`: the call waits, until the file `HALT_MARK.go` is there.

   The file `HALT_MARK` comes right before, and holds the path: without it the process never came there. What the process starts has
   none of this: the variables go away before `main`, and a fork makes the plain calls. The recorder's child writes under a filter
   that stops each look at a path until the recorder answers, and that waits for this write. */
#define _GNU_SOURCE
#include <dlfcn.h>
#include <errno.h>
#include <fcntl.h>
#include <fnmatch.h>
#include <limits.h>
#include <pthread.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

static const char *call, *pattern, *begins, *does, *mark;
static int count, seen, is_full;
static pid_t own;
static pthread_mutex_t lock = PTHREAD_MUTEX_INITIALIZER;

static const char *take(const char *name) {
    const char *value = getenv(name);
    value = value ? strdup(value) : NULL;
    unsetenv(name);
    return value;
}

static ssize_t (*real_write(void))(int, const void *, size_t) {
    static ssize_t (*real)(int, const void *, size_t);
    if (!real)
        real = (ssize_t(*)(int, const void *, size_t))dlsym(RTLD_NEXT, "write");
    return real;
}

__attribute__((constructor)) static void begin(void) {
    const char *number = take("HALT_COUNT");
    count = number ? atoi(number) : 1;
    pattern = take("HALT_PATH");
    begins = take("HALT_BEGINS");
    does = take("HALT_DOES");
    mark = take("HALT_MARK");
    unsetenv("LD_PRELOAD");
    own = getpid();
    real_write();
    call = take("HALT_CALL");
}

/* Whether this process is to be stopped at such a call. */
static int stops_at(const char *which) { return call && pattern && does && mark && !strcmp(call, which) && getpid() == own; }

/* Whether this is the call, or one after it on a full disk. */
static int is_it(const char *which, const char *path, const void *bytes, size_t size) {
    if (!stops_at(which) || fnmatch(pattern, path, 0))
        return 0;
    if (is_full)
        return 1;
    if (begins && (size < strlen(begins) || memcmp(bytes, begins, strlen(begins))))
        return 0;
    pthread_mutex_lock(&lock);
    int is = ++seen == count;
    pthread_mutex_unlock(&lock);
    if (is) {
        int to = open(mark, O_WRONLY | O_CREAT | O_TRUNC | O_CLOEXEC, 0644);
        if (to < 0 || real_write()(to, path, strlen(path)) < 0)
            _exit(99);
        close(to);
    }
    return is;
}

static void now(const char *what) {
    if (!strncmp(does, "kill", 4) && !strcmp(does + 5, what)) {
        kill(0, SIGKILL);
        pause();
    }
    if (!strncmp(does, "wait", 4) && !strcmp(does + 5, what)) {
        char go[PATH_MAX];
        snprintf(go, sizeof go, "%s.go", mark);
        while (access(go, F_OK))
            usleep(5000);
    }
}

/* The path of a name below the directory that is open at `dir`. */
static const char *whole(int dir, const char *name, char *to) {
    char link[64], top[PATH_MAX];
    if (dir == AT_FDCWD || *name == '/')
        return name;
    snprintf(link, sizeof link, "/proc/self/fd/%d", dir);
    ssize_t size = readlink(link, top, sizeof top - 1);
    top[size < 0 ? 0 : size] = 0;
    snprintf(to, PATH_MAX, "%.2000s/%.2000s", top, name);
    return to;
}

ssize_t write(int to, const void *bytes, size_t size) {
    char link[64], path[PATH_MAX];
    int old = errno;
    if (!stops_at("write"))
        return real_write()(to, bytes, size);
    snprintf(link, sizeof link, "/proc/self/fd/%d", to);
    ssize_t length = readlink(link, path, sizeof path - 1);
    path[length < 0 ? 0 : length] = 0;
    errno = old;
    if (!is_it("write", path, bytes, size))
        return real_write()(to, bytes, size);
    if (!strncmp(does, "full", 4)) {
        int is_half = !is_full && !strcmp(does, "full-half") && size > 1;
        is_full = 1;
        if (is_half)
            return real_write()(to, bytes, size / 2);
        errno = ENOSPC;
        return -1;
    }
    now("before");
    if (!strcmp(does, "kill-half"))
        real_write()(to, bytes, size / 2);
    now("half");
    ssize_t done = real_write()(to, bytes, size);
    now("after");
    return done;
}

/* A call of the kind `which` at the name `to`. */
#define AT(which, to, real) \
    do { \
        int is = is_it(which, to, NULL, 0); \
        if (is) \
            now("before"); \
        int done = real, old = errno; \
        if (is) \
            now("after"); \
        errno = old; \
        return done; \
    } while (0)

int rename(const char *from, const char *to) {
    static int (*real)(const char *, const char *);
    if (!real)
        real = (int (*)(const char *, const char *))dlsym(RTLD_NEXT, "rename");
    AT("name", to, real(from, to));
}

int renameat2(int from_dir, const char *from, int to_dir, const char *to, unsigned int flags) {
    static int (*real)(int, const char *, int, const char *, unsigned int);
    char path[PATH_MAX];
    if (!real)
        real = (int (*)(int, const char *, int, const char *, unsigned int))dlsym(RTLD_NEXT, "renameat2");
    AT("name", whole(to_dir, to, path), real(from_dir, from, to_dir, to, flags));
}

int linkat(int from_dir, const char *from, int to_dir, const char *to, int flags) {
    static int (*real)(int, const char *, int, const char *, int);
    char path[PATH_MAX];
    if (!real)
        real = (int (*)(int, const char *, int, const char *, int))dlsym(RTLD_NEXT, "linkat");
    AT("name", whole(to_dir, to, path), real(from_dir, from, to_dir, to, flags));
}

int unlink(const char *path) {
    static int (*real)(const char *);
    if (!real)
        real = (int (*)(const char *))dlsym(RTLD_NEXT, "unlink");
    AT("gone", path, real(path));
}

int unlinkat(int dir, const char *name, int flags) {
    static int (*real)(int, const char *, int);
    char path[PATH_MAX];
    if (!real)
        real = (int (*)(int, const char *, int))dlsym(RTLD_NEXT, "unlinkat");
    AT("gone", whole(dir, name, path), real(dir, name, flags));
}
