/* A C compiler: `cc` with `-DNUMBER=…`. While the file `<itself>.swap` is there, a compile of a `.c` file first puts
   `<itself>.next` in its own place and runs that one, so that the C compiler is replaced while a step runs. */
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

#define TEXT(x) #x
#define FLAG(x) "-DNUMBER=" TEXT(x)

int main(int argc, char **argv) {
    int compiles = 0;
    for (int i = 1; i < argc; i++) {
        size_t n = strlen(argv[i]);
        if (n > 2 && strcmp(argv[i] + n - 2, ".c") == 0) compiles = 1;
    }
    if (SWAP && compiles) {
        char swap[4096], next[4096];
        snprintf(swap, sizeof swap, "%s.swap", argv[0]);
        snprintf(next, sizeof next, "%s.next", argv[0]);
        if (unlink(swap) == 0) {
            if (rename(next, argv[0]) != 0) {
                perror("rename");
                return 1;
            }
            execv(argv[0], argv);
            perror("execv");
            return 1;
        }
    }
    char **args = calloc((size_t)argc + 2, sizeof *args);
    args[0] = "cc";
    args[1] = FLAG(NUMBER);
    for (int i = 1; i < argc; i++) args[i + 1] = argv[i];
    execvp("cc", args);
    perror("execvp");
    return 1;
}
