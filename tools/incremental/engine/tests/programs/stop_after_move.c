// A stop for kill scenes of programs that take the engine in, as Pivot does: load it with LD_PRELOAD. After the first rename
// (rename or renameat2, not an exchange) that moves a path that ends with $INCREMENTAL_STOP_AT to a name of the engine's own
// (a file name that starts with '.' and has ".incremental-" in it), it writes "stopped" to $INCREMENTAL_STOP_MARK where that is
// set. Then it sends signal $INCREMENTAL_STOP_SIGNAL (a number, as 2 or 9) to its own process and returns; with no signal it
// waits there to be killed. That is after the engine moved the thing from its place, and before it asks whose the thing is.
// Each other call is made unchanged. Build: cc -shared -fPIC -O2 -o stop_after_move.so stop_after_move.c
#define _GNU_SOURCE
#include <fcntl.h>
#include <signal.h>
#include <stdatomic.h>
#include <stdlib.h>
#include <string.h>
#include <sys/syscall.h>
#include <unistd.h>

#ifndef RENAME_EXCHANGE
#define RENAME_EXCHANGE (1 << 1)
#endif

static atomic_int taken;

static int ends_with(const char *text, const char *end) {
    size_t all = strlen(text), tail = strlen(end);
    return tail > 0 && all >= tail && strcmp(text + all - tail, end) == 0;
}

static int is_private(const char *path) {
    const char *name = strrchr(path, '/');
    name = name ? name + 1 : path;
    return name[0] == '.' && strstr(name, ".incremental-") != NULL;
}

static int is_armed(const char *old, const char *new_path, unsigned flags) {
    const char *at = getenv("INCREMENTAL_STOP_AT");
    if (!at || !old || !new_path || (flags & RENAME_EXCHANGE) || !ends_with(old, at) || !is_private(new_path)) {
        return 0;
    }
    return atomic_exchange(&taken, 1) == 0;
}

static void stop(void) {
    const char *mark = getenv("INCREMENTAL_STOP_MARK");
    if (mark && *mark) {
        int file = open(mark, O_WRONLY | O_CREAT | O_TRUNC, 0644);
        if (file >= 0) {
            (void)!write(file, "stopped", 7);
            close(file);
        }
    }
    const char *signal = getenv("INCREMENTAL_STOP_SIGNAL");
    if (signal && *signal) {
        kill(getpid(), atoi(signal));
        return;
    }
    for (;;) {
        pause();
    }
}

int renameat2(int old_dir, const char *old, int new_dir, const char *new_path, unsigned flags) {
    int armed = is_armed(old, new_path, flags);
    int done = (int)syscall(SYS_renameat2, old_dir, old, new_dir, new_path, flags);
    if (done == 0 && armed) {
        stop();
    }
    return done;
}

int rename(const char *old, const char *new_path) {
    int armed = is_armed(old, new_path, 0);
    int done = (int)syscall(SYS_renameat2, AT_FDCWD, old, AT_FDCWD, new_path, 0);
    if (done == 0 && armed) {
        stop();
    }
    return done;
}
