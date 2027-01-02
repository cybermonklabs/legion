#include <errno.h>
#include <fcntl.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <sys/mman.h>
#include <sys/prctl.h>
#include <sys/syscall.h>
#include <time.h>
#include <unistd.h>

static const volatile uint64_t *floor_ns;
static char slow_file[4096];

__attribute__((constructor)) static void open_floor(void) {
  const char *file = getenv("SYNC_FLOOR_FILE");
  if (file == NULL || *file == '\0') return;
  int fd = open(file, O_RDONLY | O_CLOEXEC);
  if (fd < 0) abort();
  void *map = mmap(NULL, sizeof *floor_ns, PROT_READ, MAP_SHARED, fd, 0);
  close(fd);
  if (map == MAP_FAILED) abort();
  prctl(PR_SET_TIMERSLACK, 1UL, 0UL, 0UL, 0UL);
  snprintf(slow_file, sizeof slow_file, "%s.slow", file);
  floor_ns = map;
}

int fdatasync(int fd) {
  struct timespec until;
  clock_gettime(CLOCK_MONOTONIC, &until);
  if (*slow_file != '\0' && access(slow_file, F_OK) == 0) {
    struct timespec more = {0, 400000};
    nanosleep(&more, NULL);
  }
  int result = (int)syscall(SYS_fdatasync, fd);
  int failed = errno;
  uint64_t least = floor_ns == NULL ? 0 : *floor_ns;
  if (result == 0 && least > 0) {
    uint64_t at = (uint64_t)until.tv_nsec + least;
    until.tv_sec += (time_t)(at / 1000000000);
    until.tv_nsec = (long)(at % 1000000000);
    while (clock_nanosleep(CLOCK_MONOTONIC, TIMER_ABSTIME, &until, NULL) == EINTR) {
    }
  }
  errno = failed;
  return result;
}
