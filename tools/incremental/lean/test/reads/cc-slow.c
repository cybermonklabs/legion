/* A C compiler that waits before and after the compile of `D`, so that somebody can change what that reads in between. It is a
   program and no script, since a build may keep nothing that a script made. With `LOOK` it reads that file itself before the first
   wait. With `SECOND` it gives that file a second name there, as a cache of a compiler can, and takes it away at the end. With
   `AGAIN` it has the compile done between the waits by the program at the path by which it was started, as a driver that starts
   itself again for the compile does; that program adds `EXTRA` to the arguments where it is given. It asks no file whether it
   may go on: that would be a question of the step too. */
#include <fcntl.h>
#include <stdlib.h>
#include <string.h>
#include <sys/wait.h>
#include <unistd.h>

static int run(char *const command[]) {
    int end = 0;
    pid_t child = fork();
    if (child == 0) {
        execvp(command[0], command);
        _exit(127);
    }
    if (child < 0 || waitpid(child, &end, 0) != child)
        return 126;
    return WIFEXITED(end) ? WEXITSTATUS(end) : 125;
}

static int ends_with(const char *text, const char *end) {
    size_t all = strlen(text), last = strlen(end);
    return all >= last && !strcmp(text + all - last, end);
}

int main(int count, char *args[]) {
    int compiles = 0, asks = 0;
    for (int at = 1; at < count; at++) {
        compiles |= ends_with(args[at], "/D.c");
        asks |= !strcmp(args[at], "-###") || !strcmp(args[at], "-E");
    }
#ifdef AGAIN
    char *self = args[0];
#endif
    args[0] = "cc";
    if (!compiles || asks) {
        execvp(args[0], args);
        return 127;
    }
#ifdef AGAIN
    if (getenv("CC_SLOW_AGAIN")) {
        char *more[count + 2];
        memcpy(more, args, count * sizeof *more);
        more[count] = NULL;
#ifdef EXTRA
        more[count] = EXTRA;
        more[count + 1] = NULL;
#endif
        execvp(more[0], more);
        return 127;
    }
#endif
#ifdef LOOK
    char text[256];
    int file = open(LOOK, O_RDONLY);
    if (file < 0 || read(file, text, sizeof text) <= 0)
        return 124;
    close(file);
#endif
#ifdef SECOND
    if (link("native/shim.h", SECOND))
        return 123;
#endif
    run((char *[]){"sleep", "3.01", NULL});
#ifdef AGAIN
    setenv("CC_SLOW_AGAIN", "1", 1);
    args[0] = self;
#endif
    int end = run(args);
    run((char *[]){"sleep", "3.02", NULL});
#ifdef SECOND
    unlink(SECOND);
#endif
    return end;
}
