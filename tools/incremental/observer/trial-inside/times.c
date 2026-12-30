// times FILE: how often two contents have one state (size, both times), by how old the first one was when it was looked at. A trial.
#define _GNU_SOURCE
#include <fcntl.h>
#include <stdio.h>
#include <sys/stat.h>
#include <time.h>
#include <unistd.h>
int main(int count, char **args) {
  int fd = open(args[1], O_RDWR | O_CREAT | O_TRUNC, 0600); if (count < 2 || fd < 0) return 1;
  int ages[] = {0, 1000, 5000, 20000}, times[] = {20000, 2000, 1000, 1000};
  for (int k = 0; k < 4; k++) {
    int same = 0; char byte = 0;
    for (int i = 0; i < times[k]; i++) {
      struct stat a, b; byte++;
      if (pwrite(fd, &byte, 1, 0) != 1) return 2;
      if (ages[k]) usleep(ages[k]);
      if (stat(args[1], &a)) return 3;
      byte++; if (pwrite(fd, &byte, 1, 0) != 1 || stat(args[1], &b)) return 4;
      same += a.st_size == b.st_size && a.st_mtim.tv_sec == b.st_mtim.tv_sec && a.st_mtim.tv_nsec == b.st_mtim.tv_nsec && a.st_ctim.tv_sec == b.st_ctim.tv_sec && a.st_ctim.tv_nsec == b.st_ctim.tv_nsec;
    }
    printf("looked at %5d us after the first write, then written again: %5d of %5d with one state for two contents\n", ages[k], same, times[k]);
  }
  unlink(args[1]); return 0;
}
