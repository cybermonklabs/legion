/*
 * supervisor: the seccomp user-notification supervisor of one launch of the prepush strace
 * launcher (scripts/e2e/docs/prepush-strace-helpers.md).
 *
 *   supervisor FD LAUNCH MODE
 *
 * FD is the socket the launcher's filtered process passes the filter's listener over, LAUNCH the
 * launch's directory, which holds the outer recorder's log outer.trace, and MODE fault or nofault.
 * The filter notifies only ptrace(PTRACE_GETSIGINFO, ...), and every notification is answered
 * with SECCOMP_USER_NOTIF_FLAG_CONTINUE, which runs the call in the kernel, but one: the first
 * whose target is the pid the disposable helper's child published (disposable.pid beside the
 * file PREPUSH_HARNESS_CHECK_LOG names in the target's environment). In fault mode that one is
 * answered with -ESRCH; in nofault mode it runs too.
 *
 * An answer the kernel took is no witness. Only once the outer recorder has written the selected
 * query's completed line, with -1 ESRCH in fault mode or = 0 in nofault mode, does the supervisor
 * send the child SIGKILL, through a pidfd opened while the child was stopped, so a pid used again
 * after an early death is never the one killed. The inner recorder is single-threaded and blocked
 * in that query while it is selected, so the first completed line after the selection that names
 * the query is that query's own. The outer recorder's log is read again after each wakeup, at
 * least every 10 ms, as upstream's tests/getsiginfo-esrch.sh reads its outer log. A selected
 * query whose line shows another return gets no kill.
 *
 * Each line of its log, on standard output, starts with the realtime clock in seconds. It ends
 * when the launcher writes to FD, which it does once the outer recorder has exited, or closes it,
 * after it reads the then whole outer log one last time.
 *
 * Build: gcc -std=c11 -O2 -Wall -Wextra -Werror -o supervisor supervisor.c
 */
#define _GNU_SOURCE
#include <errno.h>
#include <fcntl.h>
#include <limits.h>
#include <linux/seccomp.h>
#include <poll.h>
#include <signal.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/ioctl.h>
#include <sys/ptrace.h>
#include <sys/socket.h>
#include <sys/syscall.h>
#include <time.h>
#include <unistd.h>

#ifndef SYS_pidfd_send_signal
#define SYS_pidfd_send_signal 424
#endif
#ifndef SYS_pidfd_open
#define SYS_pidfd_open 434
#endif

enum state { SEARCHING, ARMED, KILLED, FAILED };
static const char *const state_names[] = {"searching", "armed", "killed", "failed"};

static enum state state = SEARCHING;
static int fault;
static pid_t target;
static int pidfd = -1;
static int trace_fd = -1;
static char line[65536];
static size_t used;
static int overlong;

static void note(const char *format, ...) __attribute__((format(printf, 1, 2)));
static void note(const char *format, ...) {
  struct timespec now;
  clock_gettime(CLOCK_REALTIME, &now);
  printf("%lld.%06ld ", (long long)now.tv_sec, now.tv_nsec / 1000);
  va_list args;
  va_start(args, format);
  vprintf(format, args);
  va_end(args);
  putchar('\n');
}

static int receive_listener(int channel) {
  char byte;
  union {
    char buffer[CMSG_SPACE(sizeof(int))];
    struct cmsghdr align;
  } control;
  struct iovec io = {.iov_base = &byte, .iov_len = 1};
  struct msghdr message = {.msg_iov = &io, .msg_iovlen = 1, .msg_control = control.buffer,
                           .msg_controllen = sizeof control.buffer};
  if (recvmsg(channel, &message, MSG_CMSG_CLOEXEC) != 1) return -1;
  struct cmsghdr *header = CMSG_FIRSTHDR(&message);
  if (header == NULL || header->cmsg_level != SOL_SOCKET || header->cmsg_type != SCM_RIGHTS ||
      header->cmsg_len != CMSG_LEN(sizeof(int)))
    return -1;
  int fd;
  memcpy(&fd, CMSG_DATA(header), sizeof fd);
  return fd;
}

/* published is whether pid is the pid the disposable child wrote, with its file in pidfile. */
static int published(pid_t pid, char *pidfile) {
  static char environ_text[1 << 20];
  char path[64];
  snprintf(path, sizeof path, "/proc/%d/environ", (int)pid);
  int fd = open(path, O_RDONLY | O_CLOEXEC);
  if (fd < 0) return 0;
  size_t length = 0;
  ssize_t n;
  while (length < sizeof environ_text - 1 &&
         (n = read(fd, environ_text + length, sizeof environ_text - 1 - length)) > 0)
    length += (size_t)n;
  close(fd);
  environ_text[length] = '\0';
  static const char key[] = "PREPUSH_HARNESS_CHECK_LOG=";
  for (size_t at = 0; at < length; at += strlen(environ_text + at) + 1) {
    const char *entry = environ_text + at;
    if (strncmp(entry, key, sizeof key - 1) != 0) continue;
    const char *log = entry + sizeof key - 1;
    const char *slash = strrchr(log, '/');
    if (log[0] != '/' || slash == NULL ||
        snprintf(pidfile, PATH_MAX, "%.*s/disposable.pid", (int)(slash - log), log) >= PATH_MAX)
      return 0;
    FILE *file = fopen(pidfile, "re");
    if (file == NULL) return 0;
    int written = 0;
    int read_one = fscanf(file, "%d", &written) == 1;
    fclose(file);
    return read_one && written == (int)pid;
  }
  return 0;
}

static int ends_with(const char *text, const char *end) {
  size_t a = strlen(text), b = strlen(end);
  return a >= b && strcmp(text + a - b, end) == 0;
}

/* judge reads a completed line of the outer log while the selected query waits for its witness. */
static void judge(void) {
  char query[64];
  snprintf(query, sizeof query, "ptrace(PTRACE_GETSIGINFO, %d, ", (int)target);
  if (strncmp(line, query, strlen(query)) != 0) return;
  if (!ends_with(line, fault ? " = -1 ESRCH (No such process)" : " = 0")) {
    note("mismatch target=%d line=%s", (int)target, line);
    state = FAILED;
    return;
  }
  note("witness target=%d line=%s", (int)target, line);
  if (syscall(SYS_pidfd_send_signal, pidfd, SIGKILL, NULL, 0) != 0) {
    note("sigkill target=%d result=%s", (int)target, strerror(errno));
    state = FAILED;
    return;
  }
  note("sigkill target=%d result=ok", (int)target);
  state = KILLED;
}

/* scan reads what the outer log gained, judging each completed line where judging is set. */
static void scan(const char *trace, int judging) {
  if (trace_fd < 0 && (trace_fd = open(trace, O_RDONLY | O_CLOEXEC)) < 0) return;
  char chunk[65536];
  ssize_t n;
  while ((n = read(trace_fd, chunk, sizeof chunk)) > 0) {
    for (ssize_t i = 0; i < n; i++) {
      if (chunk[i] != '\n') {
        if (used < sizeof line - 1)
          line[used++] = chunk[i];
        else
          overlong = 1;
        continue;
      }
      line[used] = '\0';
      if (judging && !overlong && state == ARMED) judge();
      used = 0;
      overlong = 0;
    }
  }
}

int main(int argc, char **argv) {
  char *end = NULL;
  long fd_number = argc == 4 ? strtol(argv[1], &end, 10) : -1;
  if (argc != 4 || *end != '\0' || fd_number < 3 || fd_number > INT_MAX ||
      (strcmp(argv[3], "fault") != 0 && strcmp(argv[3], "nofault") != 0)) {
    fputs("usage: supervisor FD LAUNCH fault|nofault\n", stderr);
    return 2;
  }
  int channel = (int)fd_number;
  const char *launch = argv[2];
  fault = strcmp(argv[3], "fault") == 0;
  setvbuf(stdout, NULL, _IOLBF, 0);
  char trace[PATH_MAX];
  if (snprintf(trace, sizeof trace, "%s/outer.trace", launch) >= (int)sizeof trace) return 2;
  note("start pid=%d parent=%d mode=%s launch=%s", (int)getpid(), (int)getppid(), argv[3], launch);

  int listener = receive_listener(channel);
  if (listener < 0) {
    note("missing-facility no notification listener came from the launcher: %s", strerror(errno));
    return 2;
  }
  if (write(channel, "A", 1) != 1) {
    note("missing-facility the listener's answer did not reach the launcher: %s", strerror(errno));
    return 2;
  }
  note("listener fd=%d", listener);
  struct seccomp_notif_sizes sizes;
  if (syscall(SYS_seccomp, SECCOMP_GET_NOTIF_SIZES, 0, &sizes) != 0) {
    note("missing-facility SECCOMP_GET_NOTIF_SIZES: %s", strerror(errno));
    return 2;
  }
  size_t request_size = sizes.seccomp_notif > sizeof(struct seccomp_notif) ? sizes.seccomp_notif
                                                                           : sizeof(struct seccomp_notif);
  size_t response_size = sizes.seccomp_notif_resp > sizeof(struct seccomp_notif_resp)
                             ? sizes.seccomp_notif_resp
                             : sizeof(struct seccomp_notif_resp);
  struct seccomp_notif *request = calloc(1, request_size);
  struct seccomp_notif_resp *response = calloc(1, response_size);
  if (request == NULL || response == NULL) {
    note("missing-facility calloc: %s", strerror(errno));
    return 2;
  }

  struct pollfd watch[2] = {{.fd = channel, .events = POLLIN}, {.fd = listener, .events = POLLIN}};
  nfds_t watched = 2;
  unsigned long continued = 0;
  const char *reason = "launcher closed";
  for (;;) {
    if (poll(watch, watched, 10) < 0) {
      if (errno == EINTR) continue;
      note("missing-facility poll: %s", strerror(errno));
      return 2;
    }
    if (watch[0].revents != 0) {
      char byte;
      if (read(channel, &byte, 1) == 1) reason = "recorder ended";
      /* The launcher writes only once the outer recorder has exited, so its log is whole now. A
         base recorder ends within milliseconds of the selected query (its PTRACE_LISTEN fails and
         it detaches every tracee), so the witness can be among the log's last lines, and the
         detached child is still alive for the kill. */
      if (state == ARMED) scan(trace, 1);
      break;
    }
    if (watched == 2 && (watch[1].revents & POLLIN) != 0) {
      memset(request, 0, request_size);
      if (ioctl(listener, SECCOMP_IOCTL_NOTIF_RECV, request) != 0) {
        if (errno != EINTR && errno != ENOENT) {
          note("missing-facility SECCOMP_IOCTL_NOTIF_RECV: %s", strerror(errno));
          return 2;
        }
      } else {
        pid_t pid = (pid_t)request->data.args[1];
        char pidfile[PATH_MAX] = "";
        int chosen = 0;
        if (state == SEARCHING && published(pid, pidfile)) {
          pidfd = (int)syscall(SYS_pidfd_open, pid, 0);
          if (pidfd < 0) {
            note("missing-facility pidfd_open(%d): %s", (int)pid, strerror(errno));
            state = FAILED;
          } else {
            chosen = 1;
            target = pid;
            scan(trace, 0);
            state = ARMED;
            note("armed target=%d pidfile=%s", (int)pid, pidfile);
          }
        }
        memset(response, 0, response_size);
        response->id = request->id;
        if (chosen && fault)
          response->error = -ESRCH;
        else
          response->flags = SECCOMP_USER_NOTIF_FLAG_CONTINUE;
        int sent = ioctl(listener, SECCOMP_IOCTL_NOTIF_SEND, response);
        int error = errno;
        note("notification id=%llu caller=%u request=%#llx target=%d selected=%d answer=%s send=%s",
             (unsigned long long)request->id, request->pid,
             (unsigned long long)request->data.args[0], (int)pid, chosen,
             chosen && fault ? "esrch" : "continue", sent == 0 ? "ok" : strerror(error));
        if (chosen && sent != 0) state = FAILED;
        if (!chosen) continued++;
      }
    } else if (watched == 2 && watch[1].revents != 0) {
      note("listener-closed no process holds the filter");
      watched = 1;
    }
    if (state == ARMED) scan(trace, 1);
  }
  note("end reason=%s state=%s target=%d continued=%lu", reason, state_names[state], (int)target,
       continued);
  return state == ARMED || state == FAILED ? 1 : 0;
}
