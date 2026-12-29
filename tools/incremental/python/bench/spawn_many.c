// spawn_many <count> <program> [<word>...]: starts the program <count> times by posix_spawn, one after the other, waits
// for each, and prints the nanoseconds of one start. SPAWN_PRELOAD and SPAWN_WATCH, where they are given, are LD_PRELOAD
// and INCREMENTAL_WATCH of the programs that it starts, not its own.
#define _GNU_SOURCE
#include <spawn.h>
#include <string.h>
#include <stdio.h>
#include <stdlib.h>
#include <sys/wait.h>
#include <time.h>

extern char **environ;

int main(int n, char **a) {
    if (n < 3) return 2;
    int count = atoi(a[1]);
    char *env[4096], line[2][4096];
    int have = 0;
    for (char **at = environ; *at && have < 4000; at++) {
        if (!strncmp(*at, "SPAWN_PRELOAD=", 14)) snprintf(line[0], sizeof line[0], "LD_PRELOAD=%s", *at + 14), env[have++] = line[0];
        else if (!strncmp(*at, "SPAWN_WATCH=", 12)) snprintf(line[1], sizeof line[1], "INCREMENTAL_WATCH=%s", *at + 12), env[have++] = line[1];
        else env[have++] = *at;
    }
    env[have] = NULL;
    struct timespec begun, ended;
    clock_gettime(CLOCK_MONOTONIC, &begun);
    for (int i = 0; i < count; i++) {
        pid_t child;
        int status;
        if (posix_spawn(&child, a[2], NULL, NULL, a + 2, env) || waitpid(child, &status, 0) != child || status) return 1;
    }
    clock_gettime(CLOCK_MONOTONIC, &ended);
    printf("%.0f\n", ((ended.tv_sec - begun.tv_sec) * 1e9 + (ended.tv_nsec - begun.tv_nsec)) / count);
    return 0;
}
