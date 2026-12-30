// low.c: a look from an address whose lower half is that of the page's one call, and one by the 32 bit way. Both have to stop. A trial.
#include <fcntl.h>
#include <stdio.h>
#include <string.h>
#include <sys/mman.h>
int main(void) {
  unsigned char *p = mmap((void *)0x700100000ul, 4096, PROT_READ | PROT_WRITE | PROT_EXEC, MAP_PRIVATE | MAP_ANONYMOUS | MAP_FIXED_NOREPLACE, -1, 0);
  if (p == MAP_FAILED) return 2;
  memcpy(p + 0x10, "\x0f\x05\xc3", 3); // syscall; ret: where the call goes on has the same lower half as the page's
  long r; register long r10 asm("r10") = 0;
  asm volatile("call *%1" : "=a"(r) : "r"(p + 0x10), "a"(257), "D"(AT_FDCWD), "S"("/etc/hosts"), "d"(O_RDONLY), "r"(r10) : "rcx", "r11", "memory");
  return r < 0;
}
