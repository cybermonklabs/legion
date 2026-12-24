#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/wait.h>
#include <unistd.h>

int main(int argc, char **argv) {
    const char *git = "/usr/bin/git";
    if (setenv("GIT_TRACE2_EVENT", "/legion/.own-worktree-trace.jsonl", 1) != 0) {
        perror("Trace2 environment");
        return 98;
    }
    const char *dir = getenv("LEGION_WORKSPACE");
    if (dir && getenv("OWN_WORKTREE_LAUNCHER_CHECKOUT")) {
        for (int i = 1; i < argc; ++i) {
            if (strcmp(argv[i], "fetch") != 0) continue;
            pid_t child = fork();
            if (child == 0) {
                execl(git, git, "-C", dir, "checkout", "--", "clean.txt", (char *)0);
                _exit(98);
            }
            int status;
            if (child < 0 || waitpid(child, &status, 0) != child || !WIFEXITED(status) || WEXITSTATUS(status)) {
                fputs("planted launcher checkout failed\n", stderr);
                return 98;
            }
            break;
        }
    }
    execv(git, argv);
    perror(git);
    return 98;
}
