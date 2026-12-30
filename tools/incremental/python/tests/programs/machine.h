// What the test programs take from the machine that they are built on: the first version of glibc there, the version of
// struct stat that the old names of stat take, and the system calls that its kernel has only in a later form.
#include <sys/syscall.h>

// glibc on x86-64 begins at version 2.2.5, on arm64 at 2.17. Before 2.17 realpath, posix_spawn, posix_spawnp, nftw and
// nftw64 got a second version, and in 2.17 __secure_getenv became a name for old programs only. So on arm64 each of the
// five has one version and __secure_getenv none: there BEFORE_2_17 is 0 and the programs leave out what asks for them.
#if defined(__x86_64__)
#define FIRST "GLIBC_2.2.5"
#define FXSTATAT "GLIBC_2.4"  // __fxstatat came in 2.4
#define BEFORE_2_17 1
#define STAT_VERSION 1  // _STAT_VER_LINUX of glibc on x86-64
#elif defined(__aarch64__)
#define FIRST "GLIBC_2.17"
#define FXSTATAT "GLIBC_2.17"
#define BEFORE_2_17 0
#define STAT_VERSION 0  // _STAT_VER_KERNEL of glibc on arm64; it answers any other with EINVAL
#else
#error "the test programs know x86-64 and arm64"
#endif

// The kernel on arm64 has these system calls only in a later form, openat for open and creat, newfstatat for stat and so
// on: its table is that of include/uapi/asm-generic/unistd.h. There each number is -1, which no kernel has, only so that
// the rows that ask for one compile; tests/machine.py leaves those rows out.
#ifndef SYS_open
#define SYS_open -1
#define SYS_creat -1
#define SYS_stat -1
#define SYS_lstat -1
#define SYS_access -1
#define SYS_readlink -1
#define SYS_mkdir -1
#define SYS_mknod -1
#define SYS_rename -1
#define SYS_unlink -1
#define SYS_rmdir -1
#define SYS_link -1
#define SYS_symlink -1
#define SYS_chmod -1
#define SYS_chown -1
#define SYS_lchown -1
#define SYS_utime -1
#define SYS_utimes -1
#define SYS_futimesat -1
#define SYS_getdents -1
#endif
