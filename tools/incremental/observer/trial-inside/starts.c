// starts N PROGRAM ARGS...: how long N starts of a program take, one after the other. `-p` before N: each is traced from its start, three calls are made
// in it from outside as `rr` does, and then it is let go.
#define _GNU_SOURCE
#include <fcntl.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/ptrace.h>
#include <sys/user.h>
#include <sys/wait.h>
#include <sys/syscall.h>
#include <time.h>
#include <unistd.h>
static double now(void) { struct timespec t; clock_gettime(CLOCK_MONOTONIC, &t); return t.tv_sec * 1e6 + t.tv_nsec / 1e3; }
int main(int count, char **args) {
  int traced = !strcmp(args[1], "-p"); args += traced; int n = atoi(args[1]); args += 2;
  double from = now(), inner = 0;
  for (int i = 0; i < n; i++) {
    int hold[2]; if (traced && pipe2(hold, O_CLOEXEC)) return 2;
    pid_t pid = vfork == 0 ? 0 : fork();
    if (!pid) { char b; if (traced && read(hold[0], &b, 1) != 1) _exit(8); int null = open("/dev/null", O_WRONLY); dup2(null, 1); dup2(null, 2); execvp(args[0], args); _exit(127); }
    int status;
    if (traced) {
      if (ptrace(PTRACE_SEIZE, pid, 0, PTRACE_O_TRACEEXEC)) { perror("seize"); return 3; }
      if (write(hold[1], "g", 1) != 1) return 4; close(hold[0]); close(hold[1]);
      waitpid(pid, &status, 0); if (status >> 8 != (SIGTRAP | PTRACE_EVENT_EXEC << 8)) { fprintf(stderr, "no exec: %x\n", status); return 5; }
      double t = now(); struct user_regs_struct r, s; ptrace(PTRACE_GETREGS, pid, 0, &r);
      long old = ptrace(PTRACE_PEEKTEXT, pid, r.rip, 0); ptrace(PTRACE_POKETEXT, pid, r.rip, (old & ~0xffffl) | 0x050f);
      for (int k = 0; k < 3; k++) { s = r; s.rax = SYS_mmap; s.rdi = 0x100000 + k * 0x100000l; s.rsi = 4096; s.rdx = 3; s.r10 = 0x22; s.r8 = -1; s.r9 = 0; s.orig_rax = -1; ptrace(PTRACE_SETREGS, pid, 0, &s); ptrace(PTRACE_SINGLESTEP, pid, 0, 0); waitpid(pid, &status, 0); }
      ptrace(PTRACE_POKETEXT, pid, r.rip, old); ptrace(PTRACE_SETREGS, pid, 0, &r); ptrace(PTRACE_DETACH, pid, 0, 0); inner += now() - t;
    }
    waitpid(pid, &status, 0); if (status) { fprintf(stderr, "start %d ended with %x\n", i, status); return 6; }
  }
  printf("%d starts of %s: %.0f us each%s", n, args[0], (now() - from) / n, traced ? "" : "\n"); if (traced) printf(", %.0f us of that in the tracer\n", inner / n);
  return 0;
}
