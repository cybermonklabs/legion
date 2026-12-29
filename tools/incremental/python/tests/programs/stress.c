// stress <case> <directory> [<count>]: what a program may do to a library that it does not know of.
//   threads      <count> threads open <count> files each, at once
//   fork         four threads open files while the main thread forks <count> times; each child opens one file
//   close-all    closes every descriptor, then opens <count> files, and writes <count> into <directory>/close-all.out
//   errno        prints errno after calls that leave it as it was or set it
//   signal       opens files while a handler of a signal that comes often opens one too
#define _GNU_SOURCE
#include <errno.h>
#include <fcntl.h>
#include <pthread.h>
#include <signal.h>
#include <stdatomic.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <sys/syscall.h>
#include <sys/time.h>
#include <sys/wait.h>
#include <unistd.h>

static const char *dir;
static int count;
static atomic_int go, stop;

static void open_one(const char *what, long a, long b) {
    char path[4096];
    snprintf(path, sizeof path, "%s/%s-%ld-%ld", dir, what, a, b);
    int fd = open(path, O_RDONLY);
    if (fd >= 0) close(fd);
}

static void *many(void *number) {
    while (!atomic_load(&go)) {}
    for (int j = 0; j < count; j++) open_one("thread", (long)number, j);
    return NULL;
}

static void *busy(void *number) {
    for (long j = 0; !atomic_load(&stop); j++) open_one("busy", (long)number, j);
    return NULL;
}

static atomic_int signals;
static void handler(int number) {
    (void)number;
    int before = errno;
    open_one("signal", atomic_fetch_add(&signals, 1), 0);
    errno = before;
}

int main(int n, char **a) {
    if (n < 3) return 2;
    const char *what = a[1];
    dir = a[2];
    count = n > 3 ? atoi(a[3]) : 100;
    if (!strcmp(what, "threads")) {
        pthread_t t[count];
        for (long i = 0; i < count; i++) pthread_create(&t[i], NULL, many, (void *)i);
        atomic_store(&go, 1);
        for (int i = 0; i < count; i++) pthread_join(t[i], NULL);
    } else if (!strcmp(what, "fork")) {
        pthread_t t[4];
        for (long i = 0; i < 4; i++) pthread_create(&t[i], NULL, busy, (void *)i);
        for (int i = 0; i < count; i++) {
            pid_t child = fork();
            if (child == 0) {
                open_one("child", i, 0);
                _exit(0);
            }
            int status;
            if (child < 0 || waitpid(child, &status, 0) != child || !WIFEXITED(status) || WEXITSTATUS(status)) return 1;
        }
        atomic_store(&stop, 1);
        for (int i = 0; i < 4; i++) pthread_join(t[i], NULL);
    } else if (!strcmp(what, "close-all")) {
        syscall(SYS_close_range, 0, ~0u, 0);
        for (int i = 0; i < count; i++) open_one("after-close", i, 0);
        char path[4096];
        snprintf(path, sizeof path, "%s/close-all.out", dir);
        int out = open(path, O_WRONLY | O_CREAT | O_TRUNC, 0644);
        if (out < 0) return 3;
        dprintf(out, "%d\n", count);
        return 0;
    } else if (!strcmp(what, "errno")) {
        char path[4096];
        struct stat s;
        errno = 1234;
        getenv("WATCH_TEST_VARIABLE");
        printf("getenv %d\n", errno);
        snprintf(path, sizeof path, "%s/there", dir);
        close(open(path, O_RDONLY));
        printf("open %d\n", errno);
        snprintf(path, sizeof path, "%s/absent", dir);
        stat(path, &s);
        printf("stat %d\n", errno);
        snprintf(path, sizeof path, "%s/there", dir);
        errno = 1234;
        readlink(path, path, sizeof path);
        printf("readlink %d\n", errno);
        errno = 1234;
        stat(dir, &s);
        printf("stat-found %d\n", errno);
        errno = 1234;
        snprintf(path, sizeof path, "%s/made", dir);
        mkdir(path, 0755);
        printf("mkdir %d\n", errno);
        mkdir(path, 0755);
        printf("mkdir-again %d\n", errno);
    } else if (!strcmp(what, "signal")) {
        struct sigaction act = {.sa_handler = handler};
        sigaction(SIGALRM, &act, NULL);
        struct itimerval every = {{0, 200}, {0, 200}};
        setitimer(ITIMER_REAL, &every, NULL);
        for (int i = 0; i < count; i++) open_one("main", i, 0);
        struct itimerval none = {{0, 0}, {0, 0}};
        setitimer(ITIMER_REAL, &none, NULL);
        printf("%d\n", atomic_load(&signals));
    } else return 2;
    return 0;
}
