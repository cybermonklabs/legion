// price MODE N PROCESSES: what one call takes for the one who makes it. Each process is a program of its own (the same file, started again).
#define _GNU_SOURCE
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <sys/wait.h>
#include <time.h>
#include <unistd.h>
static double now(void) { struct timespec t; clock_gettime(CLOCK_MONOTONIC, &t); return t.tv_sec * 1e9 + t.tv_nsec; }
int main(int count, char **args) {
  const char *mode = args[1]; int n = atoi(args[2]), processes = atoi(args[3]);
  if (count > 4) { // one of them: warm first, then wait for the common start
    struct stat s; char path[4200], here[4096], file[4200]; ssize_t w = readlink("/proc/self/exe", here, 4000); here[w] = 0; *strrchr(here, '/') = 0; snprintf(file, sizeof file, "%s/page.bin", here); int new = !strcmp(mode, "new"), open_ = !strcmp(mode, "open"), make = !strcmp(mode, "make"); // make: two calls that write, in a directory of its own
    double from; char b;
    if (make) { snprintf(path, sizeof path, "made-%s", args[4]); mkdir(path, 0700); }
    fstatat(AT_FDCWD, file, &s, 0); if (read(3, &b, 1) != 1) return 1;
    from = now();
    for (int i = 0; i < n; i++) {
      if (new) { snprintf(path, sizeof path, "%s/missing-%s-%d", here, args[4], i); if (!fstatat(AT_FDCWD, path, &s, 0)) return 2; }
      else if (open_) { int fd = openat(AT_FDCWD, file, O_RDONLY | O_CLOEXEC); if (fd < 0) return 3; close(fd); }
      else if (make) { snprintf(path, sizeof path, "made-%s/%d", args[4], i); int fd = openat(AT_FDCWD, path, O_WRONLY | O_CREAT | O_EXCL | O_CLOEXEC, 0600); if (fd < 0) return 3; close(fd); if (unlink(path)) return 4; }
      else if (fstatat(AT_FDCWD, file, &s, 0)) return 5;
    }
    double took = (now() - from) / n / (make ? 2 : 1); if (write(4, &took, sizeof took) < 0) return 6;
    return 0;
  }
  int go[2], said[2]; if (pipe(go) || pipe(said)) return 7;
  dup2(go[0], 13); dup2(said[1], 14); int to = dup2(go[1], 15), from = dup2(said[0], 16);
  for (int i = 3; i < 13; i++) close(i);
  dup2(13, 3); dup2(14, 4); fcntl(to, F_SETFD, 1); fcntl(from, F_SETFD, 1); close(13); close(14);
  char self[4096]; ssize_t l = readlink("/proc/self/exe", self, 4095); self[l] = 0;
  for (int i = 0; i < processes; i++) if (!fork()) { char name[16]; snprintf(name, 16, "%d", i); execl(self, "price", mode, args[2], args[3], name, (char *)0); _exit(9); }
  usleep(300000); char all[256] = {1}; if (write(to, all, processes) != processes) return 8;
  close(4); double sum = 0, most = 0, one; int k = 0; while (read(from, &one, sizeof one) == sizeof one) { sum += one; if (one > most) most = one; k++; }
  int bad = 0, status; while (wait(&status) > 0) bad += status != 0;
  printf("%-6s %2d processes: %7.0f ns a call in the middle, %7.0f ns for the slowest%s\n", mode, processes, sum / k, most, bad || k != processes ? "  FAILED" : "");
  return bad != 0;
}
