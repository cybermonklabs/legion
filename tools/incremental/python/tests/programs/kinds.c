// Programs of the kinds that the library can't hear, built from this one file:
//   -DOWN_CALL       kinds cat <path>: opens by an instruction of its own (syscall, or svc #0 on arm64), past the C library
//   -static          kinds cat <path> | kinds run <program> [<word>...]: without the C library beside it
//   -fsanitize=address  kinds cat <path>: a program whose sanitizer's library has to come before any other
//   -DLIBRARY        a library whose machine code opens by its own instruction (own_open)
//   -DPLAIN_LIBRARY  a library whose own_open opens by the C library
//   -DUSES_LIBRARY   kinds linked <path> | kinds loaded <library> <path>: calls own_open of that library
#define _GNU_SOURCE
#include <dlfcn.h>
#include <fcntl.h>
#include <string.h>
#include <unistd.h>

extern char **environ;

#if defined(OWN_CALL) || defined(LIBRARY)
#include <sys/syscall.h>
long own_open(const char *path) {
#if defined(__x86_64__)
    long answer;
    __asm__ volatile("syscall" : "=a"(answer) : "a"(257L), "D"((long)AT_FDCWD), "S"(path), "d"((long)O_RDONLY) : "rcx", "r11", "memory");
    return answer;
#elif defined(__aarch64__)
    register long x0 __asm__("x0") = AT_FDCWD, x1 __asm__("x1") = (long)path, x2 __asm__("x2") = O_RDONLY;
    __asm__ volatile("mov x8, #%3\n\tsvc #0" : "+r"(x0) : "r"(x1), "r"(x2), "i"(SYS_openat) : "x8", "memory");
    return x0;
#endif
}
#endif

#ifdef PLAIN_LIBRARY
long own_open(const char *path) { return open(path, O_RDONLY); }
#endif

#if !defined(LIBRARY) && !defined(PLAIN_LIBRARY)
#ifdef USES_LIBRARY
long own_open(const char *path);
#endif
static int show(long fd) {
    char b[4096];
    long n = fd < 0 ? -1 : read((int)fd, b, sizeof b);
    return n < 0 || write(1, b, n) != n;
}

int main(int count, char **a) {
    if (count < 3) return 2;
#if defined(OWN_CALL)
    if (!strcmp(a[1], "cat")) return show(own_open(a[2]));
#elif defined(USES_LIBRARY)
    if (!strcmp(a[1], "linked")) return show(own_open(a[2]));
    if (!strcmp(a[1], "loaded") && count > 3) {
        void *library = dlopen(a[2], RTLD_NOW);
        long (*opener)(const char *) = library ? (long (*)(const char *))dlsym(library, "own_open") : NULL;
        return opener ? show(opener(a[3])) : 3;
    }
#else
    if (!strcmp(a[1], "cat")) return show(open(a[2], O_RDONLY));
    if (!strcmp(a[1], "run")) return execve(a[2], a + 2, environ), 127;
#endif
    return 2;
}
#endif
