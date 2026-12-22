/*
 * launcher: the recorder the prepush strace control names in LEGION_PREPUSH_STRACE
 * (scripts/e2e/docs/prepush-strace-helpers.md). It takes exactly the arguments the leak guard's
 * push rig gives its recorder,
 *
 *   launcher -f -qq -v -e trace=execve -e signal=none -s 65535 -o TRACE COMMAND [ARG...]
 *
 * and refuses any other list. It reads its arm from the directory its own file is in: inner, the
 * arm's recorder; outer, the corrected recorder that traces it; supervisor; and mode, fault or
 * nofault. Each launch makes a directory launch.XXXXXX there for launcher.log, supervisor.log and
 * outer.trace.
 *
 * The launcher is the parent of the two processes it starts, and waits for both:
 *   - the supervisor, started first, never traced and outside the filter;
 *   - the outer recorder, `outer -qq -e trace=ptrace -e signal=none -o outer.trace launcher
 *     --filtered FD INNER ARG...`, upstream's outer tracer with no -f, so it traces the one
 *     process it starts and stays outside the filter. That process, this program again, sets
 *     no_new_privs, installs a filter that notifies ptrace(PTRACE_GETSIGINFO, ...) and allows
 *     every other call, passes the listener to the supervisor over FD, waits for its answer, and
 *     execs INNER with the rig's arguments unchanged.
 * The inner recorder and every process of the push it starts inherit the filter. The supervisor is
 * no child of either recorder, so neither recorder's wait for any child (strace's wait4(-1,
 * __WALL)) can reap it or report it, and it holds none of the push's standard streams. Once the
 * outer recorder has exited the launcher tells the supervisor so, waits for it, and exits as the
 * outer recorder did, which exits as the inner one did.
 *
 * Build: gcc -std=c11 -O2 -Wall -Wextra -Werror -o launcher launcher.c
 */
#define _GNU_SOURCE
#include <errno.h>
#include <fcntl.h>
#include <limits.h>
#include <linux/audit.h>
#include <linux/filter.h>
#include <linux/seccomp.h>
#include <signal.h>
#include <stddef.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/prctl.h>
#include <sys/ptrace.h>
#include <sys/socket.h>
#include <sys/syscall.h>
#include <sys/wait.h>
#include <unistd.h>

#if defined(__x86_64__)
#define NATIVE_AUDIT_ARCH AUDIT_ARCH_X86_64
#elif defined(__aarch64__)
#define NATIVE_AUDIT_ARCH AUDIT_ARCH_AARCH64
#else
#error "launcher names the audit architecture of x86_64 and aarch64 only"
#endif
static void fail(const char *what) __attribute__((noreturn));

static const char *const rig_flags[] = {"-f", "-qq", "-v", "-e", "trace=execve", "-e", "signal=none",
                                        "-s", "65535", "-o"};
enum { RIG_FLAGS = sizeof rig_flags / sizeof rig_flags[0] };

static void fail(const char *what) {
  fprintf(stderr, "launcher: %s: %s\n", what, strerror(errno));
  exit(2);
}

static void join(char *out, const char *dir, const char *name) {
  if (snprintf(out, PATH_MAX, "%s/%s", dir, name) >= PATH_MAX) {
    errno = ENAMETOOLONG;
    fail(name);
  }
}

/* rig_arguments is whether argv, whose first word is the program, is the rig's recorder list. */
static int rig_arguments(int argc, char **argv) {
  if (argc < RIG_FLAGS + 3) return 0;
  for (int i = 0; i < RIG_FLAGS; i++)
    if (strcmp(argv[1 + i], rig_flags[i]) != 0) return 0;
  return argv[RIG_FLAGS + 1][0] == '/';
}

static int filtered(int argc, char **argv) {
  char *end = NULL;
  long channel = argc >= 4 ? strtol(argv[2], &end, 10) : -1;
  if (argc < 4 || *end != '\0' || channel < 3 || channel > INT_MAX || !rig_arguments(argc - 3, argv + 3)) {
    fputs("usage: launcher --filtered FD INNER ARG...\n", stderr);
    return 2;
  }
  struct sock_filter filter[] = {
      /* Another architecture's table numbers its calls otherwise; the inner recorder is native,
         so such a call is let through rather than read as a ptrace or end its process. */
      BPF_STMT(BPF_LD | BPF_W | BPF_ABS, offsetof(struct seccomp_data, arch)),
      BPF_JUMP(BPF_JMP | BPF_JEQ | BPF_K, NATIVE_AUDIT_ARCH, 0, 7),
      BPF_STMT(BPF_LD | BPF_W | BPF_ABS, offsetof(struct seccomp_data, nr)),
      BPF_JUMP(BPF_JMP | BPF_JEQ | BPF_K, SYS_ptrace, 0, 5),
      BPF_STMT(BPF_LD | BPF_W | BPF_ABS, offsetof(struct seccomp_data, args[0])),
      BPF_JUMP(BPF_JMP | BPF_JEQ | BPF_K, PTRACE_GETSIGINFO, 0, 3),
      BPF_STMT(BPF_LD | BPF_W | BPF_ABS, offsetof(struct seccomp_data, args[0]) + 4),
      BPF_JUMP(BPF_JMP | BPF_JEQ | BPF_K, 0, 0, 1),
      BPF_STMT(BPF_RET | BPF_K, SECCOMP_RET_USER_NOTIF),
      BPF_STMT(BPF_RET | BPF_K, SECCOMP_RET_ALLOW),
  };
  struct sock_fprog program = {sizeof filter / sizeof filter[0], filter};
  if (prctl(PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) != 0) fail("prctl(PR_SET_NO_NEW_PRIVS)");
  int listener = (int)syscall(SYS_seccomp, SECCOMP_SET_MODE_FILTER, SECCOMP_FILTER_FLAG_NEW_LISTENER, &program);
  if (listener < 0) fail("seccomp(SECCOMP_SET_MODE_FILTER, SECCOMP_FILTER_FLAG_NEW_LISTENER)");

  char byte = 'L';
  union {
    char buffer[CMSG_SPACE(sizeof(int))];
    struct cmsghdr align;
  } control;
  memset(&control, 0, sizeof control);
  struct iovec io = {.iov_base = &byte, .iov_len = 1};
  struct msghdr message = {.msg_iov = &io, .msg_iovlen = 1, .msg_control = control.buffer,
                           .msg_controllen = sizeof control.buffer};
  struct cmsghdr *header = CMSG_FIRSTHDR(&message);
  header->cmsg_level = SOL_SOCKET;
  header->cmsg_type = SCM_RIGHTS;
  header->cmsg_len = CMSG_LEN(sizeof(int));
  memcpy(CMSG_DATA(header), &listener, sizeof listener);
  if (sendmsg((int)channel, &message, 0) != 1) fail("pass the listener to the supervisor");
  if (read((int)channel, &byte, 1) != 1 || byte != 'A') fail("read the supervisor's answer");
  close(listener);
  close((int)channel);
  execv(argv[3], argv + 3);
  fail(argv[3]);
}

static void resolve(char *out, const char *arm, const char *name) {
  char link[PATH_MAX];
  join(link, arm, name);
  if (realpath(link, out) == NULL) fail(link);
}

static int wait_for(pid_t pid) {
  int status;
  while (waitpid(pid, &status, 0) != pid)
    if (errno != EINTR) fail("waitpid");
  return status;
}

int main(int argc, char **argv) {
  if (argc >= 2 && strcmp(argv[1], "--filtered") == 0) return filtered(argc, argv);
  if (!rig_arguments(argc, argv)) {
    fputs("usage: launcher -f -qq -v -e trace=execve -e signal=none -s 65535 -o TRACE COMMAND [ARG...]\n",
          stderr);
    return 2;
  }
  char self[PATH_MAX], arm[PATH_MAX];
  ssize_t length = readlink("/proc/self/exe", self, sizeof self - 1);
  if (length < 0) fail("readlink /proc/self/exe");
  self[length] = '\0';
  strcpy(arm, self);
  *strrchr(arm, '/') = '\0';
  char inner[PATH_MAX], outer[PATH_MAX], supervisor[PATH_MAX], mode_file[PATH_MAX], mode[16] = "";
  resolve(inner, arm, "inner");
  resolve(outer, arm, "outer");
  join(supervisor, arm, "supervisor");
  join(mode_file, arm, "mode");
  FILE *file = fopen(mode_file, "re");
  if (file == NULL || fgets(mode, sizeof mode, file) == NULL) fail(mode_file);
  fclose(file);
  mode[strcspn(mode, "\n")] = '\0';
  if (strcmp(mode, "fault") != 0 && strcmp(mode, "nofault") != 0) {
    fprintf(stderr, "launcher: %s holds %s, not fault or nofault\n", mode_file, mode);
    return 2;
  }

  char launch[PATH_MAX], trace[PATH_MAX], journal[PATH_MAX], supervisor_log[PATH_MAX];
  join(launch, arm, "launch.XXXXXX");
  if (mkdtemp(launch) == NULL) fail(launch);
  join(trace, launch, "outer.trace");
  join(journal, launch, "launcher.log");
  join(supervisor_log, launch, "supervisor.log");
  FILE *log = fopen(journal, "wxe");
  if (log == NULL) fail(journal);
  setvbuf(log, NULL, _IOLBF, 0);
  for (int i = 0; i < argc; i++) fprintf(log, "argv[%d]=%s\n", i, argv[i]);
  fprintf(log, "inner=%s\nouter=%s\nsupervisor=%s\nmode=%s\n", inner, outer, supervisor, mode);

  int channel[2];
  if (socketpair(AF_UNIX, SOCK_SEQPACKET | SOCK_CLOEXEC, 0, channel) != 0) fail("socketpair");
  pid_t supervisor_pid = fork();
  if (supervisor_pid < 0) fail("fork the supervisor");
  if (supervisor_pid == 0) {
    int output = open(supervisor_log, O_WRONLY | O_CREAT | O_EXCL, 0644);
    int input = open("/dev/null", O_RDONLY);
    if (output < 0 || input < 0 || dup2(input, 0) < 0 || dup2(output, 1) < 0 || dup2(output, 2) < 0 ||
        fcntl(channel[1], F_SETFD, 0) != 0)
      _exit(127);
    char fd[16];
    snprintf(fd, sizeof fd, "%d", channel[1]);
    execl(supervisor, supervisor, fd, launch, mode, (char *)NULL);
    _exit(127);
  }
  close(channel[1]);
  pid_t outer_pid = fork();
  if (outer_pid < 0) fail("fork the outer recorder");
  if (outer_pid == 0) {
    if (fcntl(channel[0], F_SETFD, 0) != 0) _exit(127);
    char fd[16];
    snprintf(fd, sizeof fd, "%d", channel[0]);
    char *head[] = {outer, "-qq", "-e", "trace=ptrace", "-e", "signal=none", "-o", trace, self, "--filtered", fd, inner};
    size_t count = sizeof head / sizeof head[0];
    char **command = calloc(count + (size_t)argc, sizeof *command);
    if (command == NULL) _exit(127);
    memcpy(command, head, sizeof head);
    memcpy(command + count, argv + 1, (size_t)(argc - 1) * sizeof *command);
    execv(outer, command);
    _exit(127);
  }
  fprintf(log, "launcher=%d\nsupervisor_pid=%d\nouter_pid=%d\n", (int)getpid(), (int)supervisor_pid, (int)outer_pid);
  int outer_status = wait_for(outer_pid);
  fprintf(log, "outer_status=%d\n", outer_status);
  if (send(channel[0], "E", 1, MSG_NOSIGNAL) != 1) fprintf(log, "supervisor_told=%s\n", strerror(errno));
  close(channel[0]);
  int supervisor_status = wait_for(supervisor_pid);
  fprintf(log, "supervisor_status=%d\n", supervisor_status);
  fclose(log);
  if (WIFSIGNALED(outer_status)) {
    signal(WTERMSIG(outer_status), SIG_DFL);
    raise(WTERMSIG(outer_status));
  }
  return WIFEXITED(outer_status) ? WEXITSTATUS(outer_status) : 2;
}
