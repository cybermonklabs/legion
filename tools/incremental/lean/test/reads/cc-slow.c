/* A C compiler that waits before and after the compile of `D`, so that somebody can change what that reads in between. It is a
   program and no script, since a build may keep nothing that a script made. With `LOOK` it reads that file itself before the first
   wait. With `SECOND` it gives that file a second name there, as a cache of a compiler can, and takes it away at the end. It asks
   no file whether it may go on: that would be a question of the step too. */
#include <fcntl.h>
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
    args[0] = "cc";
    if (!compiles || asks) {
        execvp(args[0], args);
        return 127;
    }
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
    int end = run(args);
    run((char *[]){"sleep", "3.02", NULL});
#ifdef SECOND
    unlink(SECOND);
#endif
    return end;
}
