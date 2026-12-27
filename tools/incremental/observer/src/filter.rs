//! Which system calls the kernel lets through without asking, and the seccomp program that says so.
//!
//! The list is of the calls known to bring nothing in: each works on a descriptor whose opening was
//! seen, or on the process itself. Every other call stops, also one that no list here names, so a
//! call this file does not know becomes a named gap and never passes unseen.

use libc::*;

pub const RET_TRACE: u32 = 0x7ff0_0000;
pub const RET_ALLOW: u32 = 0x7fff_0000;
pub const RET_USER_NOTIF: u32 = 0x7fc0_0000;
const ARCH_X86_64: u32 = 0xc000_003e;
const X32_BIT: u32 = 0x4000_0000;

#[rustfmt::skip]
const HARMLESS: &[c_long] = &[
    // descriptors already seen
    SYS_read, SYS_write, SYS_close, SYS_fstat, SYS_poll, SYS_lseek, SYS_pread64, SYS_pwrite64,
    SYS_readv, SYS_writev, SYS_preadv, SYS_pwritev, SYS_preadv2, SYS_pwritev2, SYS_select, SYS_pselect6,
    SYS_ppoll, SYS_dup, SYS_dup2, SYS_dup3, SYS_fsync, SYS_fdatasync, SYS_ftruncate,
    SYS_fchmod, SYS_fchown, SYS_fallocate, SYS_fadvise64, SYS_readahead, SYS_sendfile, SYS_splice, SYS_tee,
    SYS_vmsplice, SYS_copy_file_range, SYS_sync_file_range, SYS_syncfs, SYS_sync, SYS_close_range,
    SYS_fsetxattr, SYS_fremovexattr, SYS_fchdir,
    SYS_epoll_create, SYS_epoll_create1, SYS_epoll_ctl, SYS_epoll_wait, SYS_epoll_pwait, SYS_epoll_pwait2,
    SYS_io_setup, SYS_io_destroy, SYS_io_submit, SYS_io_cancel, SYS_io_getevents,
    SYS_inotify_init, SYS_inotify_init1, SYS_inotify_rm_watch,
    // new descriptors that name nothing outside
    SYS_pipe, SYS_pipe2, SYS_socketpair, SYS_eventfd, SYS_eventfd2, SYS_signalfd, SYS_signalfd4,
    SYS_timerfd_create, SYS_timerfd_settime, SYS_timerfd_gettime, SYS_memfd_create,
    // sockets whose peer was seen at connect, or that listen
    SYS_accept, SYS_accept4, SYS_recvfrom, SYS_recvmsg, SYS_recvmmsg, SYS_shutdown, SYS_getsockname,
    SYS_getpeername, SYS_setsockopt, SYS_getsockopt,
    // memory
    SYS_mmap, SYS_mprotect, SYS_munmap, SYS_brk, SYS_mremap, SYS_msync, SYS_mincore, SYS_madvise, SYS_mlock,
    SYS_mlock2, SYS_munlock, SYS_mlockall, SYS_munlockall, SYS_membarrier, SYS_pkey_alloc, SYS_pkey_free,
    SYS_pkey_mprotect, SYS_remap_file_pages, SYS_mbind, SYS_set_mempolicy, SYS_get_mempolicy,
    // processes, threads, signals
    SYS_fork, SYS_vfork, SYS_exit, SYS_exit_group, SYS_wait4, SYS_waitid,
    SYS_tkill, SYS_tgkill, SYS_pidfd_send_signal, SYS_rt_sigaction, SYS_rt_sigprocmask, SYS_rt_sigreturn,
    SYS_rt_sigpending, SYS_rt_sigtimedwait, SYS_rt_sigqueueinfo, SYS_rt_tgsigqueueinfo, SYS_rt_sigsuspend,
    SYS_sigaltstack, SYS_pause, SYS_restart_syscall, SYS_futex, SYS_futex_waitv, SYS_set_robust_list,
    SYS_get_robust_list, SYS_set_tid_address, SYS_rseq, SYS_getpid, SYS_getppid, SYS_gettid, SYS_getpgid,
    SYS_getpgrp, SYS_setpgid, SYS_getsid, SYS_setsid, SYS_arch_prctl, SYS_prctl, SYS_personality,
    // the identity and the limits the process was given (the record holds them from its start)
    SYS_getuid, SYS_geteuid, SYS_getgid, SYS_getegid, SYS_getresuid, SYS_getresgid, SYS_getgroups,
    SYS_setuid, SYS_setgid, SYS_setreuid, SYS_setregid, SYS_setresuid, SYS_setresgid, SYS_setgroups,
    SYS_setfsuid, SYS_setfsgid, SYS_capget, SYS_capset, SYS_getrlimit, SYS_setrlimit, SYS_prlimit64,
    SYS_getrusage, SYS_getpriority, SYS_setpriority, SYS_umask, SYS_ioprio_get, SYS_ioprio_set,
    // scheduling
    SYS_sched_yield, SYS_sched_setaffinity, SYS_sched_getparam, SYS_sched_setparam, SYS_sched_getscheduler,
    SYS_sched_setscheduler, SYS_sched_get_priority_max, SYS_sched_get_priority_min, SYS_sched_getattr,
    SYS_sched_setattr, SYS_sched_rr_get_interval, SYS_getcpu,
    // clocks and random numbers: never watched, and every record says so (NEVER_SEEN in main.rs)
    SYS_clock_gettime, SYS_clock_getres, SYS_clock_nanosleep, SYS_gettimeofday, SYS_time, SYS_times,
    SYS_nanosleep, SYS_getitimer, SYS_setitimer, SYS_alarm, SYS_timer_create, SYS_timer_settime,
    SYS_timer_gettime, SYS_timer_getoverrun, SYS_timer_delete, SYS_getrandom,
];

#[repr(C)]
#[derive(Clone, Copy)]
pub struct Insn {
    code: u16,
    jt: u8,
    jf: u8,
    k: u32,
}

#[repr(C)]
pub struct Prog {
    len: u16,
    insns: *const Insn,
}

const LD: u16 = 0x20;
const JEQ: u16 = 0x15;
const JGE: u16 = 0x35;
const JGT: u16 = 0x25;
const JSET: u16 = 0x45;
const RET: u16 = 0x06;

pub struct Filter(Vec<Insn>);

impl Filter {
    pub fn prog(&self) -> Prog {
        Prog {
            len: self.0.len() as u16,
            insns: self.0.as_ptr(),
        }
    }
}

/// A planted fault: one more call that passes unseen. The tests must then find a miss.
pub static BLIND: std::sync::OnceLock<u32> = std::sync::OnceLock::new();

/// The program: `stop` for every call that is not known to be harmless.
pub fn build(stop: u32) -> Filter {
    let i = |code, jt, jf, k| Insn { code, jt, jf, k };
    let mut p = vec![
        i(LD, 0, 0, 4), // the architecture: an i386 call stops
        i(JEQ, 1, 0, ARCH_X86_64),
        i(RET, 0, 0, stop),
        i(LD, 0, 0, 0), // the number: an x32 call has the x86_64 architecture and this bit
        i(JGE, 0, 1, X32_BIT),
        i(RET, 0, 0, stop),
    ];
    // The planted fault comes before every test below, so that no later rule can hide it.
    if let Some(nr) = BLIND.get() {
        p.extend([i(JEQ, 0, 1, *nr), i(RET, 0, 0, RET_ALLOW)]);
    }
    // Calls that depend on an argument come first: the runs below would only delay them. Each block
    // answers for its own call and leaves the number in place for the next.
    let block = |p: &mut Vec<Insn>, nr: c_long, body: &[Insn]| {
        p.push(i(JEQ, 0, body.len() as u8, nr as u32));
        p.extend_from_slice(body);
    };
    let (go, no) = (i(RET, 0, 0, RET_ALLOW), i(RET, 0, 0, stop));
    // An argument's low half is at 16 + 8 * its index, its high half four bytes on.
    // sendto with no address is `send` on a connected socket: its peer was seen at connect.
    block(
        &mut p,
        SYS_sendto,
        &[
            i(LD, 0, 0, 48),
            i(JEQ, 0, 3, 0),
            i(LD, 0, 0, 52),
            i(JEQ, 0, 1, 0),
            go,
            no,
        ],
    );
    // A socket of the Unix, IPv4 or IPv6 family: its peers are seen at connect or sendto.
    block(
        &mut p,
        SYS_socket,
        &[
            i(LD, 0, 0, 16),
            i(JEQ, 2, 0, AF_UNIX as u32),
            i(JEQ, 1, 0, AF_INET as u32),
            i(JEQ, 0, 1, AF_INET6 as u32),
            go,
            no,
        ],
    );
    // fcntl stops only to take a lock; flock only to take one, not to give it back.
    let sets = [F_SETLK, F_SETLKW, F_OFD_SETLK, F_OFD_SETLKW].map(|c| c as u32);
    block(
        &mut p,
        SYS_fcntl,
        &[
            i(LD, 0, 0, 24),
            i(JEQ, 4, 0, sets[0]),
            i(JEQ, 3, 0, sets[1]),
            i(JEQ, 2, 0, sets[2]),
            i(JEQ, 1, 0, sets[3]),
            go,
            no,
        ],
    );
    block(
        &mut p,
        SYS_flock,
        &[i(LD, 0, 0, 24), i(JEQ, 0, 1, LOCK_UN as u32), go, no],
    );
    // ioctl 0x89xx asks about network interfaces; the rest works on a descriptor already seen.
    block(
        &mut p,
        SYS_ioctl,
        &[
            i(LD, 0, 0, 24),
            i(JGE, 0, 2, 0x8900),
            i(JGT, 1, 0, 0x89ff),
            no,
            go,
        ],
    );
    // clone and unshare stop only where they make another view of the machine, in which a path is not what it is to
    // the recorder. clone3 holds its flags in memory, which no
    // filter can read, so it always stops.
    let worlds =
        (CLONE_NEWNS | CLONE_NEWUSER | CLONE_NEWPID | CLONE_NEWUTS | CLONE_NEWIPC | CLONE_NEWNET)
            as u32;
    for call in [SYS_clone, SYS_unshare] {
        block(
            &mut p,
            call,
            &[i(LD, 0, 0, 16), i(JSET, 1, 0, worlds), go, no],
        );
    }
    // ptrace stops where it takes hold of a process, which may be a stranger's.
    block(
        &mut p,
        SYS_ptrace,
        &[
            i(LD, 0, 0, 16),
            i(JEQ, 2, 0, PTRACE_ATTACH),
            i(JEQ, 1, 0, PTRACE_SEIZE),
            go,
            no,
        ],
    );
    // Runs of neighbouring numbers. Linux 5.11 and later caches the answer for each number that
    // these decide alone, so a harmless call does not run the program at all.
    let mut nrs: Vec<u32> = HARMLESS.iter().map(|n| *n as u32).collect();
    nrs.sort_unstable();
    nrs.dedup();
    let mut at = 0;
    while at < nrs.len() {
        let mut end = at;
        while end + 1 < nrs.len() && nrs[end + 1] == nrs[end] + 1 {
            end += 1;
        }
        p.push(i(JGE, 0, 2, nrs[at]));
        p.push(i(JGT, 1, 0, nrs[end]));
        p.push(go);
        at = end + 1;
    }
    p.push(no);
    Filter(p)
}

#[cfg(test)]
impl Filter {
    /// What the program answers for one call.
    pub fn answer(&self, nr: u32, arch: u32, args: [u64; 6]) -> u32 {
        let (mut at, mut a) = (0usize, 0u32);
        loop {
            let i = self.0[at];
            at += 1;
            let yes = match i.code {
                LD => {
                    a = match i.k {
                        0 => nr,
                        4 => arch,
                        k => (args[(k as usize - 16) / 8] >> (8 * (k % 8))) as u32,
                    };
                    continue;
                }
                RET => return i.k,
                JEQ => a == i.k,
                JGE => a >= i.k,
                JGT => a > i.k,
                JSET => a & i.k != 0,
                c => panic!("code {c:#x}"),
            };
            at += if yes { i.jt } else { i.jf } as usize;
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_call_that_can_bring_something_in_stops() {
        let filter = build(RET_USER_NOTIF);
        let answer = |call: c_long, first: u64| {
            filter.answer(call as u32, ARCH_X86_64, [first, 0, 0, 0, 0, 0])
        };
        for call in [
            SYS_openat,
            SYS_clone3,
            SYS_kill,
            SYS_fstatfs,
            SYS_fgetxattr,
            SYS_flistxattr,
            SYS_pidfd_open,
            9999,
        ] {
            assert_eq!(answer(call, 0), RET_USER_NOTIF, "call {call}");
        }
        for call in [SYS_clone, SYS_unshare] {
            assert_eq!(
                answer(call, CLONE_NEWNS as u64),
                RET_USER_NOTIF,
                "call {call}"
            );
            assert_eq!(answer(call, CLONE_FILES as u64), RET_ALLOW, "call {call}");
        }
        assert_eq!(answer(SYS_read, 0), RET_ALLOW);
        assert_eq!(
            filter.answer(SYS_read as u32, 0x4000_0003, [0; 6]),
            RET_USER_NOTIF,
            "a 32-bit call"
        );
    }
}
