// raw: looks at two files, one by the C library and one by a call of its own that nobody has heard of.
#include <fcntl.h>
#include <unistd.h>
int main(void) {
  close(open("/etc/hostname", O_RDONLY));
  long fd; const char *path = "/etc/hosts";
  register long flags asm("rdx") = 0;
  asm volatile("syscall\n nop\n nop" : "=a"(fd) : "a"(257L), "D"(-100L), "S"(path), "r"(flags), "m"(*path) : "rcx", "r11", "memory");
  return fd < 0;
}
