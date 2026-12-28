//! Which system calls the kernel lets through without asking, and the seccomp program that says so.
//!
//! The list is of the calls known to bring nothing in: each works on a descriptor whose opening was
//! seen, or on the process itself. Every other call stops, also one that no list here names, so a
//! call this file does not know becomes a named gap and never passes unseen.

use libc::*;

pub const RET_TRACE: u32 = 0x7ff0_0000;
pub const RET_ALLOW: u32 = 0x7fff_0000;
const RET_ERRNO: u32 = 0x0005_0000;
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
    SYS_accept, SYS_accept4, SYS_recvfrom, SYS_recvmsg, SYS_recvmmsg, SYS_getsockname,
    SYS_getpeername, SYS_getsockopt,
    // memory
    SYS_mmap, SYS_mprotect, SYS_munmap, SYS_brk, SYS_mremap, SYS_msync, SYS_mincore, SYS_madvise, SYS_mlock,
    SYS_mlock2, SYS_munlock, SYS_mlockall, SYS_munlockall, SYS_membarrier, SYS_pkey_alloc, SYS_pkey_free,
    SYS_pkey_mprotect, SYS_remap_file_pages, SYS_mbind, SYS_set_mempolicy, SYS_get_mempolicy,
    // processes, threads, signals
    SYS_unshare, SYS_wait4, SYS_waitid, SYS_exit, SYS_exit_group,
    SYS_pidfd_send_signal, SYS_rt_sigprocmask, SYS_rt_sigreturn,
    SYS_rt_sigpending, SYS_rt_sigtimedwait, SYS_rt_sigsuspend,
    SYS_sigaltstack, SYS_pause, SYS_restart_syscall, SYS_futex, SYS_futex_waitv, SYS_set_robust_list,
    SYS_get_robust_list, SYS_set_tid_address, SYS_rseq, SYS_getpid, SYS_getppid, SYS_gettid,
    SYS_getpgrp, SYS_setpgid, SYS_setsid, SYS_arch_prctl, SYS_personality,
    // the identity the process was given (the record holds it from its start)
    SYS_getuid, SYS_geteuid, SYS_getgid, SYS_getegid, SYS_getresuid, SYS_getresgid, SYS_getgroups,
    SYS_setuid, SYS_setgid, SYS_setreuid, SYS_setregid, SYS_setresuid, SYS_setresgid, SYS_setgroups,
    SYS_setfsuid, SYS_setfsgid, SYS_capset, SYS_getrusage, SYS_umask,
    // scheduling
    SYS_sched_yield, SYS_sched_setaffinity, SYS_sched_get_priority_max, SYS_sched_get_priority_min, SYS_getcpu,
    // what a process takes from itself: the right to open files
    SYS_landlock_create_ruleset, SYS_landlock_add_rule, SYS_landlock_restrict_self,
    // how much space is free, through a descriptor: every program that walks a tree asks so for the kind of file system
    // (find, rm -r, grep -r), and no record holds the space (NEVER_SEEN in lib.rs)
    SYS_fstatfs,
    // clocks and random numbers: never watched, and every record says so (NEVER_SEEN in lib.rs)
    SYS_clock_gettime, SYS_clock_getres, SYS_clock_nanosleep, SYS_gettimeofday, SYS_time, SYS_times,
    SYS_nanosleep, SYS_getitimer, SYS_timer_create,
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

/// Calls whose first argument is the number of the process that they ask about. There 0 is the caller itself.
const OF_A_PROCESS: &[c_long] = &[SYS_getpgid, SYS_getsid, SYS_prlimit64];

/// The signals for a fault of the program. Rust and Bun set handlers for them in every program.
const OF_A_FAULT: [c_int; 6] = [SIGILL, SIGTRAP, SIGBUS, SIGFPE, SIGSEGV, SIGSYS];

/// Whether this call never stops, whatever its arguments are.
pub fn is_harmless(call: c_long) -> bool {
    HARMLESS.contains(&call)
}

pub struct Filter(Vec<Insn>);

impl Filter {
    pub fn prog(&self) -> Prog {
        Prog { len: self.0.len() as u16, insns: self.0.as_ptr() }
    }
}

/// The program: `stop` for every call that is not known to be harmless.
///
/// `blind` plants a fault: these calls pass unseen as well. Nothing but a test gives any, and a test that does must then
/// find that something is missing from the record. A check that cannot fail is no check.
pub fn build(stop: u32, blind: &[c_long]) -> Filter {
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
    for call in blind {
        p.extend([i(JEQ, 0, 1, *call as u32), i(RET, 0, 0, RET_ALLOW)]);
    }
    // As on a kernel without it: files that are opened through a ring make no call that stops. Programs that can use one,
    // such as Node, do without then, and so they do in most containers.
    p.extend([i(JEQ, 0, 1, SYS_io_uring_setup as u32), i(RET, 0, 0, RET_ERRNO | ENOSYS as u32)]);
    // Calls that depend on an argument come first: the runs below would only delay them. Each block
    // answers for its own call and leaves the number in place for the next.
    let block = |p: &mut Vec<Insn>, nr: c_long, body: &[Insn]| {
        p.push(i(JEQ, 0, body.len() as u8, nr as u32));
        p.extend_from_slice(body);
    };
    let (go, no) = (i(RET, 0, 0, RET_ALLOW), i(RET, 0, 0, stop));
    // An argument's low half is at 16 + 8 * its index, its high half four bytes on.
    // sendto with no address is `send` on a connected socket: its peer was seen at connect.
    block(&mut p, SYS_sendto, &[i(LD, 0, 0, 48), i(JEQ, 0, 3, 0), i(LD, 0, 0, 52), i(JEQ, 0, 1, 0), go, no]);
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
    // A limit that is in the record only where the work asks for it.
    let asked: Vec<u32> = (0u32..).zip(crate::answer::LIMITS).filter(|(_, (_, all))| !all).map(|(at, _)| at).collect();
    let limits = asked.iter().enumerate().map(|(at, limit)| i(JEQ, (asked.len() - at) as u8, 0, *limit));
    let limits: Vec<Insn> = limits.chain([go, no]).collect();
    for call in [SYS_getrlimit, SYS_setrlimit] {
        block(&mut p, call, &[&[i(LD, 0, 0, 16)], &limits[..]].concat());
    }
    for call in OF_A_PROCESS {
        let of_itself = if *call == SYS_prlimit64 { [&[i(LD, 0, 0, 24)], &limits[..]].concat() } else { vec![go, no] };
        let to_no = of_itself.len() as u8 - 1;
        block(&mut p, *call, &[&[i(LD, 0, 0, 16), i(JEQ, 0, to_no, 0)], &of_itself[..]].concat());
    }
    // Go sends this signal to its own threads all the time.
    for (call, at) in [(SYS_tkill, 1), (SYS_tgkill, 2)] {
        block(&mut p, call, &[i(LD, 0, 0, 16 + 8 * at), i(JEQ, 0, 1, SIGURG as u32), go, no]);
    }
    // fcntl stops to take a lock, and to ask who has one. flock stops only to take one, not to give it back.
    const F_OFD_GETLK: c_int = 36;
    let locks = [F_SETLK, F_SETLKW, F_OFD_SETLK, F_OFD_SETLKW, F_GETLK, F_OFD_GETLK, F_SETLEASE].map(|c| c as u32);
    let mut body = vec![i(LD, 0, 0, 24)];
    body.extend(locks.iter().enumerate().map(|(at, lock)| i(JEQ, (locks.len() - at) as u8, 0, *lock)));
    body.extend([go, no]);
    block(&mut p, SYS_fcntl, &body);
    block(&mut p, SYS_flock, &[i(LD, 0, 0, 24), i(JEQ, 0, 1, LOCK_UN as u32), go, no]);
    // ioctl 0x89xx asks about network interfaces; the rest works on a descriptor already seen.
    block(&mut p, SYS_ioctl, &[i(LD, 0, 0, 24), i(JGE, 0, 2, 0x8900), i(JGT, 1, 0, 0x89ff), no, go]);
    // clone stops where it makes a process and no thread. clone3 has its flags in memory, so it always stops.
    block(&mut p, SYS_clone, &[i(LD, 0, 0, 16), i(JSET, 0, 1, CLONE_THREAD as u32), go, no]);
    // rt_sigaction stops where it sets a handler, and not where it only asks for the one that is there. A traced call is not
    // ended by a signal, and neither is any call by the signals for a fault, which come from what the program itself does.
    if stop == RET_USER_NOTIF {
        let mut rule = vec![i(LD, 0, 0, 16)];
        rule.extend((0..).zip(OF_A_FAULT).map(|(at, signal)| i(JEQ, 9 - at, 0, signal as u32)));
        rule.extend([i(LD, 0, 0, 24), i(JEQ, 0, 3, 0), i(LD, 0, 0, 28), i(JEQ, 0, 1, 0), go, no]);
        block(&mut p, SYS_rt_sigaction, &rule);
    } else {
        block(&mut p, SYS_rt_sigaction, &[go]);
    }
    // shutdown stops where a socket takes nothing more. One that listened gives its port back by that.
    block(&mut p, SYS_shutdown, &[i(LD, 0, 0, 24), i(JEQ, 0, 1, SHUT_WR as u32), go, no]);
    // setsockopt stops where it lets others have the same address.
    let share =
        [i(LD, 0, 0, 24), i(JEQ, 0, 3, SOL_SOCKET as u32), i(LD, 0, 0, 32), i(JEQ, 0, 1, SO_REUSEPORT as u32), no, go];
    block(&mut p, SYS_setsockopt, &share);
    // prctl stops where a process says that it takes in the orphans below it.
    block(&mut p, SYS_prctl, &[i(LD, 0, 0, 16), i(JEQ, 1, 0, PR_SET_CHILD_SUBREAPER as u32), go, no]);
    // ptrace stops where it takes hold of a process, which may be a stranger's.
    #[allow(clippy::unnecessary_cast)] // musl gives these another type than glibc
    let (attach, seize) = (PTRACE_ATTACH as u32, PTRACE_SEIZE as u32);
    block(&mut p, SYS_ptrace, &[i(LD, 0, 0, 16), i(JEQ, 2, 0, attach), i(JEQ, 1, 0, seize), go, no]);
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
        let filter = build(RET_USER_NOTIF, &[]);
        let answer = |call: c_long, first: u64| filter.answer(call as u32, ARCH_X86_64, [first, 0, 0, 0, 0, 0]);
        for call in [SYS_openat, SYS_mount, SYS_kill, SYS_capget, SYS_fgetxattr, SYS_flistxattr, SYS_pidfd_open, 9999] {
            assert_eq!(answer(call, 0), RET_USER_NOTIF, "call {call}");
        }
        assert_eq!(answer(SYS_read, 0), RET_ALLOW);
        // A program that a signal keeps from its end dies in another way than it does else.
        assert_eq!((answer(SYS_exit, 0), answer(SYS_exit_group, 0)), (RET_ALLOW, RET_ALLOW));
        // Any signal can come at any moment.
        for (stop, new, wants) in
            [(RET_USER_NOTIF, 1 << 40, RET_USER_NOTIF), (RET_USER_NOTIF, 0, RET_ALLOW), (RET_TRACE, 77, RET_ALLOW)]
        {
            for signal in 1..=64 {
                let is_of_a_fault = OF_A_FAULT.contains(&(signal as c_int));
                let wants = if is_of_a_fault { RET_ALLOW } else { wants };
                let filter = build(stop, &[]);
                assert_eq!(filter.answer(SYS_rt_sigaction as u32, ARCH_X86_64, [signal, new, 0, 8, 0, 0]), wants);
            }
        }
        for (how, wants) in [(SHUT_RD, RET_USER_NOTIF), (SHUT_RDWR, RET_USER_NOTIF), (SHUT_WR, RET_ALLOW)] {
            assert_eq!(filter.answer(SYS_shutdown as u32, ARCH_X86_64, [1, how as u64, 0, 0, 0, 0]), wants);
        }
        assert_eq!(answer(SYS_io_uring_setup, 0), RET_ERRNO | ENOSYS as u32);
        // About itself, and about another process.
        for call in OF_A_PROCESS {
            assert_eq!(answer(*call, 0), RET_ALLOW, "call {call}");
            assert_eq!(answer(*call, 77), RET_USER_NOTIF, "call {call}");
        }
        // A limit that every record has, and one that only a record has whose work asked for it.
        for (which, (name, is_in_all)) in (0u64..).zip(crate::answer::LIMITS) {
            let wants = if is_in_all { RET_ALLOW } else { RET_USER_NOTIF };
            assert_eq!(answer(SYS_getrlimit, which), wants, "{name}");
            assert_eq!(answer(SYS_setrlimit, which), wants, "{name}");
            let of_itself = |pid| filter.answer(SYS_prlimit64 as u32, ARCH_X86_64, [pid, which, 0, 0, 0, 0]);
            assert_eq!((of_itself(0), of_itself(77)), (wants, RET_USER_NOTIF), "{name}");
        }
        assert_eq!(answer(SYS_getpriority, 0), RET_USER_NOTIF);
        for (signal, wants) in [(0, RET_USER_NOTIF), (SIGURG, RET_ALLOW)] {
            assert_eq!(filter.answer(SYS_tgkill as u32, ARCH_X86_64, [1, 1, signal as u64, 0, 0, 0]), wants);
        }
        for (what, wants) in [(F_SETLK, RET_USER_NOTIF), (F_SETLEASE, RET_USER_NOTIF), (F_GETFD, RET_ALLOW)] {
            assert_eq!(
                filter.answer(SYS_fcntl as u32, ARCH_X86_64, [1, what as u64, 0, 0, 0, 0]),
                wants,
                "fcntl {what}"
            );
        }
        // A planted fault comes before every other rule, so that nothing can hide it.
        let blind = build(RET_USER_NOTIF, &[SYS_openat]);
        assert_eq!(blind.answer(SYS_openat as u32, ARCH_X86_64, [0; 6]), RET_ALLOW);
        assert_eq!(blind.answer(SYS_execve as u32, ARCH_X86_64, [0; 6]), RET_USER_NOTIF);
        assert_eq!(filter.answer(SYS_read as u32, 0x4000_0003, [0; 6]), RET_USER_NOTIF, "a 32-bit call");
    }
}
