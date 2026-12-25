/*
 * disposable: the helper that the prepush strace control's overlay of the leak guard's push tests
 * runs before the shared leak check reads its update lines (scripts/e2e/docs/prepush-strace-helpers.md).
 *
 *   disposable
 *
 * It takes no argument, so both pushes of the case start it with the same argument vector and the
 * case's comparison of their programs holds. In a push whose PATH names no directory ending in
 * /stepless/bin, the push through the kit with the step, it exits 0 at once.
 *
 * In the push through the stepless kit it forks one child, which execs nothing, so the recorder
 * logs no program more for it. The child leaves the push's session and puts /dev/null on its
 * standard streams, so it holds none of the push's pipes; installs a SIGUSR1 handler that returns;
 * writes its pid whole to disposable.pid beside the file PREPUSH_HARNESS_CHECK_LOG names, by a
 * rename, so the supervisor never reads half of it; raises SIGUSR1, whose signal-delivery stop is
 * where the inner recorder makes the one PTRACE_GETSIGINFO query the supervisor selects; and waits
 * for SIGKILL. The parent waits for the child and writes its wait status to
 * records/<child pid>.status beside this program's own file, which outlives the push's directory.
 * It exits 0 only when the child died of SIGKILL. If no kill comes within 60 s it kills the child
 * itself, so no process of the push is left, and exits 1, which fails the leak check and so the
 * push: a missing kill is never a pass.
 *
 * Build: gcc -std=c11 -O2 -Wall -Wextra -Werror -o disposable disposable.c
 */
#define _GNU_SOURCE
#include <errno.h>
#include <fcntl.h>
#include <limits.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/wait.h>
#include <unistd.h>

static volatile sig_atomic_t expired;

static void on_signal(int sig) {
  if (sig == SIGALRM) expired = 1;
}

static void fail(const char *what) __attribute__((noreturn));
static void fail(const char *what) {
  fprintf(stderr, "disposable: %s: %s\n", what, strerror(errno));
  exit(2);
}

static void join(char *out, const char *dir, const char *name) {
  if (snprintf(out, PATH_MAX, "%s/%s", dir, name) >= PATH_MAX) {
    errno = ENAMETOOLONG;
    fail(name);
  }
}

static int stepless(const char *path) {
  static const char suffix[] = "/stepless/bin";
  const size_t tail = sizeof suffix - 1;
  while (path != NULL && *path != '\0') {
    size_t n = strcspn(path, ":");
    if (n >= tail && memcmp(path + n - tail, suffix, tail) == 0) return 1;
    path += n;
    if (*path == ':') path++;
  }
  return 0;
}

static void child(const char *push) __attribute__((noreturn));
static void child(const char *push) {
  char published[PATH_MAX], partial[PATH_MAX];
  join(published, push, "disposable.pid");
  join(partial, push, "disposable.pid.partial");
  int null = open("/dev/null", O_RDWR);
  if (setsid() < 0 || null < 0 || dup2(null, 0) < 0 || dup2(null, 1) < 0 || dup2(null, 2) < 0)
    _exit(2);
  if (null > 2) close(null);
  struct sigaction handler = {.sa_handler = on_signal};
  sigemptyset(&handler.sa_mask);
  if (sigaction(SIGUSR1, &handler, NULL) != 0) _exit(2);
  FILE *file = fopen(partial, "wx");
  if (file == NULL || fprintf(file, "%d\n", (int)getpid()) < 0 || fclose(file) != 0 ||
      rename(partial, published) != 0)
    _exit(2);
  raise(SIGUSR1);
  for (;;) pause();
}

int main(int argc, char **argv) {
  (void)argv;
  if (argc != 1) {
    fputs("usage: disposable (it takes no argument)\n", stderr);
    return 2;
  }
  if (!stepless(getenv("PATH"))) return 0;
  const char *log = getenv("PREPUSH_HARNESS_CHECK_LOG");
  if (log == NULL || log[0] != '/' || strlen(log) >= PATH_MAX) {
    fputs("disposable: PREPUSH_HARNESS_CHECK_LOG names no absolute path\n", stderr);
    return 2;
  }
  char push[PATH_MAX], self[PATH_MAX], records[PATH_MAX];
  strcpy(push, log);
  *strrchr(push, '/') = '\0';
  ssize_t length = readlink("/proc/self/exe", self, sizeof self - 1);
  if (length < 0) fail("readlink /proc/self/exe");
  self[length] = '\0';
  *strrchr(self, '/') = '\0';
  join(records, self, "records");

  struct sigaction handler = {.sa_handler = on_signal};
  sigemptyset(&handler.sa_mask);
  if (sigaction(SIGALRM, &handler, NULL) != 0) fail("sigaction SIGALRM");
  pid_t pid = fork();
  if (pid < 0) fail("fork");
  if (pid == 0) child(push);
  alarm(60);
  int status = 0, killed_here = 0;
  while (waitpid(pid, &status, 0) != pid) {
    if (errno != EINTR) fail("waitpid");
    if (expired && !killed_here) {
      killed_here = 1;
      if (kill(pid, SIGKILL) != 0) fail("kill the child after 60 s");
    }
  }
  alarm(0);

  int sigkill = WIFSIGNALED(status) && WTERMSIG(status) == SIGKILL;
  char name[32], record[PATH_MAX];
  snprintf(name, sizeof name, "%d.status", (int)pid);
  join(record, records, name);
  FILE *file = fopen(record, "wx");
  if (file == NULL ||
      fprintf(file,
              "helper=%d\nchild=%d\npush=%s\nwait_status=%d\nsignaled=%d\ntermsig=%d\n"
              "exited=%d\nexit_code=%d\nkilled_by_helper=%d\n",
              (int)getpid(), (int)pid, push, status, WIFSIGNALED(status) ? 1 : 0,
              WIFSIGNALED(status) ? WTERMSIG(status) : 0, WIFEXITED(status) ? 1 : 0,
              WIFEXITED(status) ? WEXITSTATUS(status) : 0, killed_here) < 0 ||
      fclose(file) != 0)
    fail(record);
  if (!sigkill || killed_here) {
    fprintf(stderr, "disposable: child %d ended with wait status %d%s, want the supervisor's SIGKILL\n",
            (int)pid, status, killed_here ? " after this helper killed it at 60 s" : "");
    return 1;
  }
  return 0;
}
