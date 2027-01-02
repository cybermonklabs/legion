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
pub const ARCH_X86_64: u32 = 0xc000_003e;
const X32_BIT: u32 = 0x4000_0000;

/// Those that read from a descriptor, by the place of that among their arguments. They stop where that is standard output or standard
/// error, which can be a pipe, a socket or a terminal. Those that read only from a file are not here, since what is in that is a
/// question from the start ([`crate::world::World::inherited`]). `io_submit` has its descriptors in memory, so each one stops.
#[rustfmt::skip]
pub const FROM_A_DESCRIPTOR: &[(c_long, u32)] = &[
    (SYS_read, 0), (SYS_readv, 0), (SYS_preadv2, 0), (SYS_recvfrom, 0), (SYS_recvmsg, 0), (SYS_recvmmsg, 0), (SYS_splice, 0),
    (SYS_tee, 0), (SYS_vmsplice, 0), (SYS_sendfile, 1),
];

#[rustfmt::skip]
const HARMLESS: &[c_long] = &[
    // descriptors already seen
    SYS_read, SYS_write, SYS_close, SYS_fstat, SYS_poll, SYS_lseek, SYS_pread64, SYS_pwrite64,
    SYS_readv, SYS_writev, SYS_preadv, SYS_pwritev, SYS_preadv2, SYS_pwritev2, SYS_select, SYS_pselect6,
    SYS_ppoll, SYS_dup, SYS_dup2, SYS_dup3, SYS_fsync, SYS_fdatasync, SYS_ftruncate,
    SYS_fallocate, SYS_fadvise64, SYS_readahead, SYS_sendfile, SYS_splice, SYS_tee,
    SYS_vmsplice, SYS_copy_file_range, SYS_sync_file_range, SYS_syncfs, SYS_sync, SYS_close_range,
    SYS_epoll_create, SYS_epoll_create1, SYS_epoll_ctl, SYS_epoll_wait, SYS_epoll_pwait, SYS_epoll_pwait2,
    SYS_io_setup, SYS_io_destroy, SYS_io_cancel, SYS_io_getevents,
    SYS_inotify_init, SYS_inotify_init1, SYS_inotify_rm_watch,
    // new descriptors that name nothing outside
    SYS_pipe, SYS_pipe2, SYS_socketpair, SYS_eventfd, SYS_eventfd2, SYS_signalfd, SYS_signalfd4,
    SYS_timerfd_create, SYS_timerfd_settime, SYS_timerfd_gettime, SYS_memfd_create,
    // sockets whose peer was seen at connect, or that listen
    SYS_accept, SYS_accept4, SYS_recvfrom, SYS_recvmsg, SYS_recvmmsg, SYS_shutdown, SYS_getsockname,
    SYS_getpeername, SYS_getsockopt,
    // memory
    SYS_mmap, SYS_mprotect, SYS_munmap, SYS_brk, SYS_mremap, SYS_msync, SYS_mincore, SYS_madvise, SYS_mlock,
    SYS_mlock2, SYS_munlock, SYS_mlockall, SYS_munlockall, SYS_membarrier, SYS_pkey_alloc, SYS_pkey_free,
    SYS_pkey_mprotect, SYS_remap_file_pages, SYS_mbind, SYS_set_mempolicy, SYS_get_mempolicy,
    // processes, threads, signals
    SYS_exit, SYS_exit_group, SYS_wait4, SYS_waitid,
    SYS_rt_sigprocmask, SYS_rt_sigreturn,
    SYS_rt_sigpending, SYS_rt_sigtimedwait, SYS_rt_sigsuspend,
    SYS_sigaltstack, SYS_pause, SYS_restart_syscall, SYS_futex, SYS_futex_waitv, SYS_set_robust_list,
    SYS_get_robust_list, SYS_set_tid_address, SYS_rseq, SYS_getpid, SYS_getppid, SYS_gettid,
    SYS_getpgrp, SYS_setpgid, SYS_setsid, SYS_arch_prctl, SYS_personality,
    // the identity and the limits the process was given (the record holds them from its start)
    SYS_getuid, SYS_geteuid, SYS_getgid, SYS_getegid, SYS_getresuid, SYS_getresgid, SYS_getgroups,
    SYS_getrlimit, SYS_setrlimit, SYS_getrusage, SYS_umask, SYS_ioprio_set,
    // scheduling; to set a priority stops, since whether it may depends on the one before (`World::priority`)
    SYS_sched_yield, SYS_sched_setaffinity,
    SYS_sched_get_priority_max, SYS_sched_get_priority_min,
    SYS_getcpu,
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
const AND: u16 = 0x54;

/// Calls that ask about a process, by the place of its number among the arguments. There 0 is the caller itself. A call for
/// a priority is not here: it stops also for the caller's own (`World::priority`).
const OF_A_PROCESS: &[(c_long, u32)] =
    &[(SYS_getpgid, 0), (SYS_getsid, 0), (SYS_sched_rr_get_interval, 0), (SYS_prlimit64, 0)];

/// By these a thread ends itself. They bring nothing in. Where the kernel can take the answer for a call and still give that up, they stop
/// too: a thread that is gone and asked for none of them was killed ([`crate::notify`]).
pub const ENDS: [c_long; 2] = [SYS_exit, SYS_exit_group];

/// The signals that a thread gets for a fault of its own, so never while it waits for a call. Each program in Rust has
/// a handler for some of them, and no such handler counts. So the record names it where one process sends another such
/// a signal ([`crate::world::World::take`]).
pub const OF_A_FAULT: [c_int; 6] = [SIGILL, SIGTRAP, SIGBUS, SIGFPE, SIGSEGV, SIGSYS];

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
///
/// Where `ends_stop`, a thread that ends by itself says so before ([`ENDS`]).
pub fn build(stop: u32, blind: &[c_long], ends_stop: bool) -> Filter {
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
    for call in ENDS.iter().filter(|_| ends_stop) {
        p.extend([i(JEQ, 0, 1, *call as u32), i(RET, 0, 0, stop)]);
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
    // What the work was born with as its output can be a socket or a terminal, and then something can come in there as well.
    for (call, at) in FROM_A_DESCRIPTOR {
        block(&mut p, *call, &[i(LD, 0, 0, 16 + 8 * at), i(JEQ, 1, 0, 1), i(JEQ, 0, 1, 2), no, go]);
    }
    // A socket of the Unix, IPv4 or IPv6 family: its peers are seen at connect or sendto. A raw one of IPv4 or IPv6 needs none.
    block(
        &mut p,
        SYS_socket,
        &[
            i(LD, 0, 0, 16),
            i(JEQ, 5, 0, AF_UNIX as u32),
            i(JEQ, 1, 0, AF_INET as u32),
            i(JEQ, 0, 4, AF_INET6 as u32),
            i(LD, 0, 0, 24),
            i(AND, 0, 0, 0xf), // without the bits that say how the descriptor is
            i(JEQ, 1, 0, SOCK_RAW as u32),
            go,
            no,
        ],
    );
    for (call, at) in OF_A_PROCESS {
        block(&mut p, *call, &[i(LD, 0, 0, 16 + 8 * at), i(JEQ, 0, 1, 0), go, no]);
    }
    // Go sends this signal to its own threads all the time.
    for (call, at) in [(SYS_tkill, 1), (SYS_tgkill, 2)] {
        block(&mut p, call, &[i(LD, 0, 0, 16 + 8 * at), i(JEQ, 0, 1, SIGURG as u32), go, no]);
    }
    // fcntl stops to take a lock, to ask who has one, and to listen to a directory. flock stops only to take one, not to give it back.
    const F_OFD_GETLK: c_int = 36;
    let locks =
        [F_SETLK, F_SETLKW, F_OFD_SETLK, F_OFD_SETLKW, F_GETLK, F_OFD_GETLK, F_SETLEASE, F_NOTIFY].map(|c| c as u32);
    let mut body = vec![i(LD, 0, 0, 24)];
    body.extend(locks.iter().enumerate().map(|(at, lock)| i(JEQ, (locks.len() - at) as u8, 0, *lock)));
    body.extend([go, no]);
    block(&mut p, SYS_fcntl, &body);
    block(&mut p, SYS_flock, &[i(LD, 0, 0, 24), i(JEQ, 0, 1, LOCK_UN as u32), go, no]);
    // ioctl 0x89xx asks about network interfaces, and 0x8Bxx about wireless ones; the rest works on a descriptor already seen.
    block(&mut p, SYS_ioctl, &[i(LD, 0, 0, 24), i(JGE, 0, 2, 0x8900), i(JGT, 1, 0, 0x8bff), no, go]);
    // clone stops where it makes a process and no thread, and where a thread gets a network or other answers of its own.
    // clone3 has its flags in memory, so it always stops.
    let (thread, world) = (CLONE_THREAD as u32, (CLONE_NEWNET | CLONE_NEWNS | crate::world::OTHER_ANSWERS) as u32);
    block(&mut p, SYS_clone, &[i(LD, 0, 0, 16), i(JSET, 2, 0, world), i(JSET, 0, 1, thread), go, no]);
    // rt_sigaction stops where it sets a handler. A signal ends a call that the recorder has not taken yet
    // ([`crate::guard`]), but none that a tracer watches. Without a new handler it only asks for the one that is there.
    if stop == RET_USER_NOTIF {
        let mut body = vec![i(LD, 0, 0, 16)];
        let to_go = |at: usize| (OF_A_FAULT.len() - at + 3) as u8;
        body.extend(OF_A_FAULT.iter().enumerate().map(|(at, signal)| i(JEQ, to_go(at), 0, *signal as u32)));
        body.extend([i(LD, 0, 0, 24), i(JEQ, 0, 3, 0), i(LD, 0, 0, 28), i(JEQ, 0, 1, 0), go, no]);
        block(&mut p, SYS_rt_sigaction, &body);
    } else {
        block(&mut p, SYS_rt_sigaction, &[go]);
    }
    // prctl stops where a process says that it takes in the orphans below it, and where it changes what a later program of
    // it may do.
    let stops = [PR_SET_CHILD_SUBREAPER, PR_CAPBSET_DROP, PR_SET_SECUREBITS, PR_CAP_AMBIENT, PR_SET_SECCOMP];
    let mut body = vec![i(LD, 0, 0, 16)];
    body.extend(stops.iter().enumerate().map(|(at, what)| i(JEQ, (stops.len() - at) as u8, 0, *what as u32)));
    body.extend([go, no]);
    block(&mut p, SYS_prctl, &body);
    // unshare stops where it makes a user namespace, in which a process has other capabilities, a network, which its sockets made
    // before are not in, or another name or other limits of the machine.
    block(&mut p, SYS_unshare, &[i(LD, 0, 0, 16), i(JSET, 1, 0, CLONE_NEWUSER as u32 | world), go, no]);
    // ptrace stops where it takes hold of a process, which may be a stranger's, and where a process gives itself to its parent.
    #[allow(clippy::unnecessary_cast)] // musl gives these another type than glibc
    let (own, attach, seize) = (PTRACE_TRACEME as u32, PTRACE_ATTACH as u32, PTRACE_SEIZE as u32);
    block(&mut p, SYS_ptrace, &[i(LD, 0, 0, 16), i(JEQ, 3, 0, own), i(JEQ, 2, 0, attach), i(JEQ, 1, 0, seize), go, no]);
    // setsockopt stops where it says whether a socket for every address of IPv6 is one for IPv4 too, and for a netlink socket.
    let (level, what, netlink) = (IPPROTO_IPV6 as u32, IPV6_V6ONLY as u32, SOL_NETLINK as u32);
    let body =
        [i(LD, 0, 0, 24), i(JEQ, 4, 0, netlink), i(JEQ, 0, 2, level), i(LD, 0, 0, 32), i(JEQ, 1, 0, what), go, no];
    block(&mut p, SYS_setsockopt, &body);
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
                AND => {
                    a &= i.k;
                    continue;
                }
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
        let filter = build(RET_USER_NOTIF, &[], false);
        let answer = |call: c_long, first: u64| filter.answer(call as u32, ARCH_X86_64, [first, 0, 0, 0, 0, 0]);
        for call in [SYS_openat, SYS_mount, SYS_kill, SYS_capget, SYS_fgetxattr, SYS_flistxattr, SYS_pidfd_open, 9999] {
            assert_eq!(answer(call, 0), RET_USER_NOTIF, "call {call}");
        }
        assert_eq!(answer(SYS_read, 0), RET_ALLOW);
        assert_eq!(answer(SYS_io_uring_setup, 0), RET_ERRNO | ENOSYS as u32);
        // About itself, and about another process.
        for (call, at) in OF_A_PROCESS {
            assert_eq!(answer(*call, 0), RET_ALLOW, "call {call}");
            let mut args = [0; 6];
            args[*at as usize] = 77;
            assert_eq!(filter.answer(*call as u32, ARCH_X86_64, args), RET_USER_NOTIF, "call {call}");
        }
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
        for (family, kind, wants) in [
            (AF_UNIX, SOCK_RAW, RET_ALLOW),
            (AF_INET, SOCK_STREAM, RET_ALLOW),
            (AF_INET6, SOCK_DGRAM | SOCK_CLOEXEC, RET_ALLOW),
            (AF_INET, SOCK_RAW | SOCK_CLOEXEC, RET_USER_NOTIF),
            (AF_INET6, SOCK_RAW, RET_USER_NOTIF),
            (AF_NETLINK, SOCK_RAW, RET_USER_NOTIF),
            (AF_PACKET, SOCK_DGRAM, RET_USER_NOTIF),
            (AF_VSOCK, SOCK_STREAM, RET_USER_NOTIF),
        ] {
            let args = [family as u64, kind as u64, 0, 0, 0, 0];
            assert_eq!(filter.answer(SYS_socket as u32, ARCH_X86_64, args), wants, "socket {family} {kind}");
        }
        for (what, wants) in [
            (0x5401, RET_ALLOW),
            (0x8912, RET_USER_NOTIF),
            (0x8b01, RET_USER_NOTIF),
            (0x8bff, RET_USER_NOTIF),
            (0x8c00, RET_ALLOW),
        ] {
            assert_eq!(filter.answer(SYS_ioctl as u32, ARCH_X86_64, [3, what, 0, 0, 0, 0]), wants, "ioctl {what:#x}");
        }
        for (level, what, wants) in [
            (IPPROTO_IPV6, IPV6_V6ONLY, RET_USER_NOTIF),
            (IPPROTO_IPV6, IPV6_UNICAST_HOPS, RET_ALLOW),
            (IPPROTO_TCP, IPV6_V6ONLY, RET_ALLOW),
            (SOL_NETLINK, NETLINK_EXT_ACK, RET_USER_NOTIF),
            (SOL_SOCKET, SO_RCVBUF, RET_ALLOW),
        ] {
            let args = [3, level as u64, what as u64, 0, 4, 0];
            assert_eq!(filter.answer(SYS_setsockopt as u32, ARCH_X86_64, args), wants, "option {what} of {level}");
        }
        // What gives rights away stops, and what cannot is not waited for.
        for call in [SYS_setuid, SYS_setresgid, SYS_setgroups, SYS_capset, SYS_fchdir] {
            assert_eq!(answer(call, 0), RET_USER_NOTIF, "call {call}");
        }
        for (call, what, wants) in [
            (SYS_unshare, CLONE_NEWUSER | CLONE_NEWNS, RET_USER_NOTIF),
            (SYS_unshare, CLONE_NEWNET, RET_USER_NOTIF),
            (SYS_unshare, CLONE_NEWUTS, RET_USER_NOTIF),
            (SYS_unshare, CLONE_FS | CLONE_FILES, RET_ALLOW),
            (SYS_clone, CLONE_VM | CLONE_THREAD | CLONE_SIGHAND, RET_ALLOW),
            (SYS_clone, CLONE_VM | CLONE_THREAD | CLONE_SIGHAND | CLONE_NEWNET, RET_USER_NOTIF),
            (SYS_clone, CLONE_VM | CLONE_THREAD | CLONE_SIGHAND | CLONE_NEWUTS, RET_USER_NOTIF),
            (SYS_clone, SIGCHLD, RET_USER_NOTIF),
            (SYS_prctl, PR_SET_CHILD_SUBREAPER, RET_USER_NOTIF),
            (SYS_prctl, PR_CAPBSET_DROP, RET_USER_NOTIF),
            (SYS_prctl, PR_SET_SECUREBITS, RET_USER_NOTIF),
            (SYS_prctl, PR_CAP_AMBIENT, RET_USER_NOTIF),
            (SYS_prctl, PR_SET_NAME, RET_ALLOW),
        ] {
            assert_eq!(answer(call, what as u64), wants, "call {call} with {what}");
        }
        // A planted fault comes before every other rule, so that nothing can hide it.
        let blind = build(RET_USER_NOTIF, &[SYS_openat], false);
        assert_eq!(blind.answer(SYS_openat as u32, ARCH_X86_64, [0; 6]), RET_ALLOW);
        assert_eq!(blind.answer(SYS_execve as u32, ARCH_X86_64, [0; 6]), RET_USER_NOTIF);
        assert_eq!(filter.answer(SYS_read as u32, 0x4000_0003, [0; 6]), RET_USER_NOTIF, "a 32-bit call");
    }

    #[test]
    fn the_end_of_a_thread_stops_only_where_that_was_asked() {
        for (ends_stop, wants) in [(true, RET_USER_NOTIF), (false, RET_ALLOW)] {
            let filter = build(RET_USER_NOTIF, &[], ends_stop);
            ENDS.iter().for_each(|call| assert_eq!(filter.answer(*call as u32, ARCH_X86_64, [0; 6]), wants, "{call}"));
            assert_eq!(filter.answer(SYS_read as u32, ARCH_X86_64, [0; 6]), RET_ALLOW);
        }
    }

    #[test]
    fn a_new_handler_stops_where_a_signal_can_end_a_call() {
        for (stop, wants) in [(RET_USER_NOTIF, RET_USER_NOTIF), (RET_TRACE, RET_ALLOW)] {
            let filter = build(stop, &[], false);
            // The address of the handler is in one half of the number, or in the other.
            for (handler, signal) in [0x7f00_0000_0000, 0x1000, 0].iter().flat_map(|at| (1..=64).map(move |s| (*at, s)))
            {
                let wants = if handler == 0 || OF_A_FAULT.contains(&signal) { RET_ALLOW } else { wants };
                let args = [signal as u64, handler, 0, 8, 0, 0];
                let answer = filter.answer(SYS_rt_sigaction as u32, ARCH_X86_64, args);
                assert_eq!(answer, wants, "a handler at {handler:#x} for {signal}");
            }
        }
    }
}
