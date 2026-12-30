//! The calls that x86_64 has and aarch64 does not. There a program makes the newer call in their place: openat for open
//! and creat, newfstatat for stat and lstat, faccessat for access, readlinkat, getdents64, mkdirat and mknodat, symlinkat,
//! linkat, renameat2, unlinkat, fchmodat and fchownat, utimensat, setitimer for alarm, and clone for fork and vfork; the
//! recorder knows each of those. Here each old one is a number that no call can have, as the kernel's numbers fit in 32
//! bits, so that the code that names one (an arm of the match in `World::read`) is never reached on aarch64 and one text
//! serves both machines.
#![allow(non_upper_case_globals)]

use libc::c_long;

/// Above every number that the kernel gives a call.
pub const NONE: c_long = 1 << 40;

/// The calls, as libc names them on x86_64.
pub const SYS_access: c_long = NONE;
/// See the module.
pub const SYS_alarm: c_long = NONE + 1;
/// See the module.
pub const SYS_chmod: c_long = NONE + 2;
/// See the module.
pub const SYS_chown: c_long = NONE + 3;
/// See the module.
pub const SYS_creat: c_long = NONE + 4;
/// See the module.
pub const SYS_fork: c_long = NONE + 5;
/// See the module.
pub const SYS_futimesat: c_long = NONE + 6;
/// See the module.
pub const SYS_getdents: c_long = NONE + 7;
/// See the module.
pub const SYS_lchown: c_long = NONE + 8;
/// See the module.
pub const SYS_link: c_long = NONE + 9;
/// See the module.
pub const SYS_lstat: c_long = NONE + 10;
/// See the module.
pub const SYS_mkdir: c_long = NONE + 11;
/// See the module.
pub const SYS_mknod: c_long = NONE + 12;
/// See the module.
pub const SYS_open: c_long = NONE + 13;
/// See the module.
pub const SYS_readlink: c_long = NONE + 14;
/// See the module.
pub const SYS_rename: c_long = NONE + 15;
/// See the module.
pub const SYS_rmdir: c_long = NONE + 16;
/// See the module.
pub const SYS_stat: c_long = NONE + 17;
/// See the module.
pub const SYS_symlink: c_long = NONE + 18;
/// See the module.
pub const SYS_unlink: c_long = NONE + 19;
/// See the module.
pub const SYS_utime: c_long = NONE + 20;
/// See the module.
pub const SYS_utimes: c_long = NONE + 21;
/// See the module.
pub const SYS_vfork: c_long = NONE + 22;
