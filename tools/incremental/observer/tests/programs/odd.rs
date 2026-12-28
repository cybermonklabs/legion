//! odd WAY ARGS: takes one input in one unusual way and prints what it got. `tests/cases.rs` runs each way under the
//! recorder, changes the input, and sees whether the record knew it. It ends with 3 where the kernel refuses the way.

use libc::*;
use std::ffi::CString;
use std::io::{Read, Write};
use std::os::fd::{AsRawFd, FromRawFd};
use std::os::unix::ffi::OsStringExt;
use std::os::unix::process::CommandExt;
use std::process::Command;

fn c(s: &str) -> CString {
    CString::new(s).unwrap()
}

fn must(r: c_long, what: &str) -> i32 {
    if r < 0 {
        println!("{what}: {}", std::io::Error::last_os_error());
        std::process::exit(3);
    }
    r as i32
}

fn errno() -> i32 {
    std::io::Error::last_os_error().raw_os_error().unwrap_or(0)
}

/// Makes a pipe, and gives its first end. The other one has the next number.
fn pipe_end() -> i32 {
    let mut ends = [0; 2];
    match unsafe { pipe(ends.as_mut_ptr()) } {
        0 if ends[1] == ends[0] + 1 => ends[0],
        _ => -1,
    }
}

fn show_fd(fd: i32) {
    let mut s = Vec::new();
    unsafe { std::fs::File::from_raw_fd(fd) }.read_to_end(&mut s).unwrap();
    println!("{}", String::from_utf8_lossy(&s));
}

fn show(p: &str) {
    println!("{}", std::fs::read_to_string(p).unwrap_or_else(|e| e.to_string()));
}

/// A look by the 32-bit entry, which a 64-bit process can use too: call 5 there is `open`.
fn int80(path: &str) {
    unsafe {
        let low =
            mmap(std::ptr::null_mut(), 4096, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS | MAP_32BIT, -1, 0);
        let p = c(path);
        std::ptr::copy_nonoverlapping(p.as_ptr(), low.cast(), path.len() + 1);
        let mut r: i64 = 5;
        std::arch::asm!("push rbx", "mov ebx, {p:e}", "int 0x80", "pop rbx", p = in(reg) low as usize, inout("rax") r, in("rcx") 0, in("rdx") 0, out("r8") _, out("r9") _, out("r10") _, out("r11") _);
        println!("int80 open: {}", r as i32);
        // gVisor takes the number as one of the 64-bit calls: `fstat` of a descriptor that is none.
        if r as i32 == -EBADF {
            std::process::exit(3);
        }
        if r as i32 >= 0 {
            show_fd(r as i32);
        }
    }
}

/// Makes this very call, whatever the C library would make in its place, and then uses what it did.
fn raw(call: &str, one: &str, two: &str) {
    let here = AT_FDCWD;
    let (a, b) = (c(one), c(two));
    let (a, b) = (a.as_ptr(), b.as_ptr());
    let mut buf = [0u64; 512];
    let out = buf.as_mut_ptr();
    let old = [0i64; 4];
    unsafe {
        let r = match call {
            // Calls that only look or read.
            "open" => syscall(SYS_open, a, O_RDONLY),
            "openat" => syscall(SYS_openat, here, a, O_RDONLY),
            "stat" => syscall(SYS_stat, a, out),
            "lstat" => syscall(SYS_lstat, a, out),
            "newfstatat" => syscall(SYS_newfstatat, here, a, out, 0),
            "access" => syscall(SYS_access, a, F_OK),
            "faccessat2" => syscall(SYS_faccessat2, here, a, F_OK, 0),
            "readlink" => syscall(SYS_readlink, a, out, 4096),
            "readlinkat" => syscall(SYS_readlinkat, here, a, out, 4096),
            "chdir" => syscall(SYS_chdir, a),
            "inotify_add_watch" => syscall(SYS_inotify_add_watch, syscall(SYS_inotify_init1, 0), a, IN_MODIFY),
            "getdents" => syscall(SYS_getdents, open(a, O_RDONLY | O_DIRECTORY), out, 4096),
            "execveat" => {
                syscall(SYS_execveat, here, a, [a, std::ptr::null()].as_ptr(), [std::ptr::null::<c_char>()].as_ptr(), 0)
            }
            "lgetxattr" => syscall(SYS_lgetxattr, a, c"user.x".as_ptr(), out, 64),
            "listxattr" => syscall(SYS_listxattr, a, out, 64),
            "llistxattr" => syscall(SYS_llistxattr, a, out, 64),
            "flistxattr" => syscall(SYS_flistxattr, open(a, O_RDONLY), out, 64),
            "pidfd_open" => syscall(SYS_pidfd_open, one.parse::<i32>().unwrap(), 0),
            // Calls that make something.
            "creat" => syscall(SYS_creat, a, 0o644),
            "mkdir" => syscall(SYS_mkdir, a, 0o755),
            "mkdirat" => syscall(SYS_mkdirat, here, a, 0o755),
            "mknod" => syscall(SYS_mknod, a, S_IFREG | 0o644, 0),
            "mknodat" => syscall(SYS_mknodat, here, a, S_IFREG | 0o644, 0),
            "symlink" => syscall(SYS_symlink, b, a),
            "symlinkat" => syscall(SYS_symlinkat, b, here, a),
            "link" => syscall(SYS_link, b, a),
            "linkat" => syscall(SYS_linkat, here, b, here, a, 0),
            "rename" => syscall(SYS_rename, b, a),
            "renameat" => syscall(SYS_renameat, here, b, here, a),
            "renameat2" => syscall(SYS_renameat2, here, b, here, a, 0),
            // Calls that change something. It is read before.
            _ => {
                if two != "unread" {
                    let f = open(a, O_RDONLY);
                    must(read(f, out.cast(), 4096) as _, "read");
                    close(f);
                }
                match call {
                    "unlink" => syscall(SYS_unlink, a),
                    "unlinkat" => syscall(SYS_unlinkat, here, a, 0),
                    "rmdir" => syscall(SYS_rmdir, a),
                    "truncate" => syscall(SYS_truncate, a, 1),
                    "chmod" => syscall(SYS_chmod, a, 0o755),
                    "fchmodat" => syscall(SYS_fchmodat, here, a, 0o755),
                    "fchmodat2" => syscall(SYS_fchmodat2, here, a, 0o755, 0),
                    "chown" => syscall(SYS_chown, a, getuid(), getgid()),
                    "lchown" => syscall(SYS_lchown, a, getuid(), getgid()),
                    "fchownat" => syscall(SYS_fchownat, here, a, getuid(), getgid(), 0),
                    "utime" => syscall(SYS_utime, a, old.as_ptr()),
                    "utimes" => syscall(SYS_utimes, a, old.as_ptr()),
                    "futimesat" => syscall(SYS_futimesat, here, a, old.as_ptr()),
                    "utimensat" => syscall(SYS_utimensat, here, a, old.as_ptr(), 0),
                    "setxattr" => syscall(SYS_setxattr, a, c"user.x".as_ptr(), a, 1, 0),
                    "removexattr" => syscall(SYS_removexattr, a, c"user.x".as_ptr()),
                    "lremovexattr" => syscall(SYS_lremovexattr, a, c"user.x".as_ptr()),
                    "lsetxattr" => syscall(SYS_lsetxattr, a, c"user.x".as_ptr(), a, 1, 0),
                    other => {
                        eprintln!("odd: no call named {other}");
                        std::process::exit(64);
                    }
                }
            }
        };
        println!("{call}: {r}");
        if r < 0 && !matches!(call, "lgetxattr" | "readlink" | "readlinkat") {
            println!("{}", std::io::Error::last_os_error());
            std::process::exit(3);
        }
        // What was made is used, by another call. A call that only looks is alone, or that one would hide it.
        if !two.is_empty() {
            syscall(SYS_statx, here, a, AT_SYMLINK_NOFOLLOW, 0x7ff, out);
        }
    }
}

/// Sends a datagram with the calls that take a list.
fn send_list(call: &str, to: &str) {
    let to: std::net::SocketAddrV4 = to.parse().unwrap();
    let mut address: sockaddr_in = unsafe { std::mem::zeroed() };
    address.sin_family = AF_INET as _;
    address.sin_port = to.port().to_be();
    address.sin_addr.s_addr = u32::from(*to.ip()).to_be();
    let mut part = iovec { iov_base: c"x".as_ptr() as _, iov_len: 1 };
    let mut message: msghdr = unsafe { std::mem::zeroed() };
    message.msg_name = (&raw mut address).cast();
    message.msg_namelen = size_of::<sockaddr_in>() as _;
    message.msg_iov = &raw mut part;
    message.msg_iovlen = 1;
    unsafe {
        let from = socket(AF_INET, SOCK_DGRAM, 0);
        if call == "sendmsg" {
            println!("{}", sendmsg(from, &raw const message, 0));
        } else {
            let mut all = [mmsghdr { msg_hdr: message, msg_len: 0 }];
            // The call itself, since musl makes several `sendmsg` of it.
            println!("{}", syscall(SYS_sendmmsg, from, all.as_mut_ptr(), 1, 0));
        }
    }
}

/// Asks for something that this process was born with, by one call.
fn born_with(call: &str) -> i64 {
    let mut out = [0u64; 32];
    let low = [0u64; 2];
    // Nothing that such a call sets here is more than the process has.
    let attributes = [48u32, 0, 0, 0, 5, 0, 0, 0, 0, 0, 0, 0];
    unsafe {
        match call {
            "getrlimit" => syscall(SYS_getrlimit, RLIMIT_NPROC, out.as_mut_ptr()),
            "prlimit64" => syscall(SYS_prlimit64, 0, RLIMIT_NPROC, 0, out.as_mut_ptr()),
            "setrlimit" => syscall(SYS_setrlimit, RLIMIT_NPROC, low.as_ptr()),
            "getpriority" => syscall(SYS_getpriority, PRIO_PROCESS, 0),
            "setpriority" => syscall(SYS_setpriority, PRIO_PROCESS, 0, 5),
            "ioprio_get" => syscall(SYS_ioprio_get, 1, 0),
            "ioprio_set" => syscall(SYS_ioprio_set, 1, 0, 3 << 13),
            "sched_getscheduler" => syscall(SYS_sched_getscheduler, 0),
            "sched_getparam" => syscall(SYS_sched_getparam, 0, out.as_mut_ptr()),
            "sched_getattr" => syscall(SYS_sched_getattr, 0, out.as_mut_ptr(), 56, 0),
            "sched_rr_get_interval" => syscall(SYS_sched_rr_get_interval, 0, out.as_mut_ptr()),
            "sched_setscheduler" => syscall(SYS_sched_setscheduler, 0, SCHED_BATCH, low.as_ptr()),
            "sched_setparam" => syscall(SYS_sched_setparam, 0, low.as_ptr()),
            "sched_setattr" => syscall(SYS_sched_setattr, 0, attributes.as_ptr(), 0),
            other => panic!("odd: no call named {other}"),
        }
    }
}

/// Asks something about a process.
fn probe(what: &str, pid: i32) -> i64 {
    let mut out = [0u64; 32];
    let head = [0x2008_0522u32, pid as u32];
    unsafe {
        match what {
            "getpgid" => syscall(SYS_getpgid, pid),
            "getsid" => syscall(SYS_getsid, pid),
            "getpriority" => syscall(SYS_getpriority, PRIO_PROCESS, pid),
            "prlimit" => syscall(SYS_prlimit64, pid, RLIMIT_NOFILE, 0, out.as_mut_ptr()),
            "sched_getparam" => syscall(SYS_sched_getparam, pid, out.as_mut_ptr()),
            "sched_getaffinity" => syscall(SYS_sched_getaffinity, pid, 128, out.as_mut_ptr()),
            "capget" => syscall(SYS_capget, head.as_ptr(), out.as_mut_ptr()),
            "tkill" => syscall(SYS_tkill, pid, 0),
            "tgkill" => syscall(SYS_tgkill, pid, pid, 0),
            "rt_sigqueueinfo" => syscall(SYS_rt_sigqueueinfo, pid, 0, out.as_mut_ptr()),
            "rt_tgsigqueueinfo" => syscall(SYS_rt_tgsigqueueinfo, pid, pid, 0, out.as_mut_ptr()),
            "ioprio_get" => syscall(SYS_ioprio_get, 1, pid),
            "sched_getattr" => syscall(SYS_sched_getattr, pid, out.as_mut_ptr(), 56, 0),
            "sched_getscheduler" => syscall(SYS_sched_getscheduler, pid),
            "sched_rr_get_interval" => syscall(SYS_sched_rr_get_interval, pid, out.as_mut_ptr()),
            "killpg" => syscall(SYS_kill, -pid, 0),
            other => panic!("odd: no question named {other}"),
        }
    }
}

fn main() {
    let mut a: Vec<String> = std::env::args().skip(1).collect();
    let own = std::env::current_exe().unwrap();
    if a.first().is_some_and(|first| first == "alone") {
        a.remove(0);
        alone(a, own);
    }
    does(&a, &own);
}

/// Has a second thread do it once the first one, which calls this, has ended. Then `/proc` says of the process that it is dead.
fn alone(a: Vec<String>, own: std::path::PathBuf) -> ! {
    static FIRST: std::sync::atomic::AtomicI32 = std::sync::atomic::AtomicI32::new(1);
    std::thread::spawn(move || {
        while FIRST.load(std::sync::atomic::Ordering::SeqCst) != 0 {
            std::thread::sleep(std::time::Duration::from_millis(1));
        }
        // The kernel wrote that a moment before the end.
        std::thread::sleep(std::time::Duration::from_millis(20));
        does(&a, &own);
        std::process::exit(0);
    });
    unsafe {
        syscall(SYS_set_tid_address, FIRST.as_ptr());
        syscall(SYS_exit, 0);
    }
    unreachable!("the thread has ended");
}

fn does(a: &[String], own: &std::path::Path) {
    let s = |i: usize| a.get(i).map(|s| s.as_str()).unwrap_or("");
    match s(0) {
        "read" => show(s(1)),
        // Has a handler after which the kernel does not make an ended call again, and answers a line. At the next line it makes
        // one call, which a signal can end, says in a file whether that was so, and ends. `alone`: a second thread does that, and
        // the first one has ended. `left`: a fork does it that made no call before, and the process that made it has ended.
        // `refused`: it asked for a program, and the kernel refused that.
        "loses-its-first" => unsafe {
            extern "C" fn nothing(_: c_int) {}
            // The signal waits until the last line.
            let mut only: sigset_t = std::mem::zeroed();
            sigaddset(&raw mut only, SIGUSR1);
            must(sigprocmask(SIG_BLOCK, &raw const only, std::ptr::null_mut()) as _, "sigprocmask");
            if s(1) != "goes on" {
                let mut action: sigaction = std::mem::zeroed();
                action.sa_sigaction = nothing as extern "C" fn(c_int) as usize;
                must(sigaction(SIGUSR1, &raw const action, std::ptr::null_mut()) as _, "sigaction");
            }
            let said = std::fs::OpenOptions::new().create(true).append(true).open(s(2)).unwrap();
            if s(1) == "alone" {
                alone(["loses-its-first", "goes on", s(2)].map(str::to_owned).to_vec(), own.to_owned());
            }
            if s(1) == "refused" {
                // Its arguments are not in its memory.
                execve(c(own.to_str().unwrap()).as_ptr(), std::ptr::dangling(), std::ptr::null());
            }
            if s(1) == "left" {
                let does = fork();
                if does != 0 {
                    let mut does = pollfd { fd: syscall(SYS_pidfd_open, does, 0) as i32, events: POLLIN, revents: 0 };
                    // To send the signals is a call that does not stop, but to set a timer is one that does.
                    if fork() == 0 {
                        while poll(&raw mut does, 1, 0) == 0 {
                            syscall(SYS_pidfd_send_signal, does.fd, SIGUSR1, std::ptr::null::<siginfo_t>(), 0);
                        }
                    }
                    _exit(0);
                }
            } else {
                let mut event: sigevent = std::mem::zeroed();
                (event.sigev_notify, event.sigev_signo) = (SIGEV_SIGNAL, SIGUSR1);
                let mut timer = 0i32;
                must(syscall(SYS_timer_create, CLOCK_MONOTONIC, &raw mut event, &raw mut timer), "timer_create");
                let every = [0i64, 20_000, 0, 20_000];
                must(syscall(SYS_timer_settime, timer, 0, every.as_ptr(), 0), "timer_settime");
            }
            let mut line = [0u8; 16];
            if read(0, line.as_mut_ptr().cast(), 16) > 0 {
                write(1, c"\n".as_ptr().cast(), 1);
            }
            if read(0, line.as_mut_ptr().cast(), 16) > 0 {
                sigprocmask(SIG_UNBLOCK, &raw const only, std::ptr::null_mut());
                let is_ended = access(c"/none/first".as_ptr(), F_OK) != 0 && errno() == EINTR;
                sigprocmask(SIG_BLOCK, &raw const only, std::ptr::null_mut());
                if is_ended {
                    write(said.as_raw_fd(), c"ended".as_ptr().cast(), 5);
                }
            }
            _exit(0);
        },
        // Reads each file that it is asked for, and answers with an empty line.
        "answers" => {
            for path in std::io::stdin().lines() {
                drop(std::fs::read(path.unwrap()));
                println!();
            }
        }
        // A new process with the number of this one, which only some may choose, and which is taken.
        "chooses" => unsafe {
            let number = getpid();
            let mut asked = [0u64; 11];
            asked[4] = SIGCHLD as u64;
            (asked[8], asked[9]) = (&raw const number as u64, 1);
            let made = syscall(SYS_clone3, asked.as_mut_ptr(), 88);
            if made == 0 {
                _exit(0);
            }
            let why = std::io::Error::last_os_error();
            // The profile of a container can say that the call is not there, and then no recorder sees it.
            if made < 0 && why.raw_os_error() == Some(ENOSYS) {
                println!("clone3: {why}");
                std::process::exit(3);
            }
            println!("{}", if made > 0 { "made".to_owned() } else { why.to_string() });
        },
        "born-with" => println!("{}", born_with(s(1))),
        "look" => println!("{:?}", std::fs::metadata(s(1)).map(|m| (m.len(), m.permissions()))),
        "look-ff" => {
            let p = [s(1).as_bytes(), b"/\xff"].concat();
            println!("{:?}", std::fs::metadata(std::path::PathBuf::from(std::ffi::OsString::from_vec(p))).is_ok());
        }
        // The other call that asks what a path is, which a C library may use in place of stat.
        "statx" => unsafe {
            let mut b = [0u8; 256];
            println!("{}", syscall(SYS_statx, AT_FDCWD, c(s(1)).as_ptr(), 0, 0x7ff, b.as_mut_ptr()));
        },
        // A server of its own on a port that the kernel picks, which then closes.
        "port-closed" => {
            let l = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
            println!("{}", l.local_addr().unwrap());
            drop(std::net::TcpStream::connect(l.local_addr().unwrap()).unwrap());
        }
        "unix-own" => {
            let _l = std::os::unix::net::UnixListener::bind(s(1)).unwrap();
            println!("{:?}", std::os::unix::net::UnixStream::connect(s(1)).map(drop));
        }
        "udp-own" => {
            let u = std::net::UdpSocket::bind("127.0.0.1:0").unwrap();
            println!("{:?}", std::net::UdpSocket::bind("127.0.0.1:0").unwrap().send_to(b"x", u.local_addr().unwrap()));
        }
        "read-then-unlink" => {
            show(s(1));
            std::fs::remove_file(s(1)).unwrap();
        }
        // A network of its own, and a server of its own in it.
        "netns-own" => unsafe {
            must(unshare(CLONE_NEWUSER | CLONE_NEWNET) as _, "unshare");
            let lo = socket(AF_INET, SOCK_DGRAM, 0);
            let mut r: ifreq = std::mem::zeroed();
            r.ifr_name[..2].copy_from_slice(&[b'l' as c_char, b'o' as c_char]);
            r.ifr_ifru.ifru_flags = (IFF_UP | IFF_RUNNING) as i16;
            must(ioctl(lo, SIOCSIFFLAGS as _, &r) as _, "ioctl");
            let l = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
            println!("{:?}", std::net::TcpStream::connect(l.local_addr().unwrap()).map(drop));
        },
        // One thread looks for a file at the moment that another makes it, many times.
        "race" => {
            let b = std::sync::Barrier::new(2);
            std::thread::scope(|t| {
                for make in [false, true] {
                    let (b, d) = (&b, s(1));
                    t.spawn(move || {
                        for i in 0..4000 {
                            let p = c(&format!("{d}/r{i}"));
                            b.wait();
                            unsafe {
                                if make {
                                    close(open(p.as_ptr(), O_CREAT | O_WRONLY, 0o644));
                                } else {
                                    access(p.as_ptr(), F_OK);
                                }
                            }
                        }
                    });
                }
            });
        }
        "link" => println!("{:?}", std::fs::read_link(s(1))),
        "list" => {
            let mut v: Vec<_> = std::fs::read_dir(s(1)).unwrap().map(|e| e.unwrap().file_name()).collect();
            v.sort();
            println!("{v:?}");
        }
        "var" => println!("{:?}", std::env::var(s(1))),
        "chdir" => {
            std::env::set_current_dir(s(1)).unwrap();
            show(s(2));
        }
        "fchdir" => unsafe {
            must(fchdir(must(open(c(s(1)).as_ptr(), O_RDONLY | O_DIRECTORY) as _, "open")) as _, "fchdir");
            show(s(2));
        },
        "openat" => unsafe {
            let d = must(open(c(s(1)).as_ptr(), O_RDONLY | O_DIRECTORY) as _, "open");
            show_fd(must(openat(d, c(s(2)).as_ptr(), O_RDONLY) as _, "openat"));
        },
        // In a directory, by a rule, and with a mode where the file is to be made.
        "openat2-rule" => unsafe {
            let dir = must(open(c(s(1)).as_ptr(), O_DIRECTORY) as _, "open");
            let (rule, mode): (u64, u64) = (s(3).parse().unwrap(), s(4).parse().unwrap());
            let how = [if mode == 0 { 0 } else { (O_CREAT | O_RDWR) as u64 }, mode, rule];
            let f = syscall(SYS_openat2, dir, c(s(2)).as_ptr(), how.as_ptr(), 24) as i32;
            if f < 0 && std::io::Error::last_os_error().raw_os_error() == Some(ENOSYS) {
                must(-1, "openat2");
            }
            let mut b = [0u8; 64];
            println!("{} {}", f >= 0, if f >= 0 { read(f, b.as_mut_ptr().cast(), 64) } else { -1 });
        },
        "openat2" => unsafe {
            let how = [O_RDONLY as u64, 0, 0];
            show_fd(must(syscall(SYS_openat2, AT_FDCWD, c(s(1)).as_ptr(), &how, 24), "openat2"));
        },
        "reopen" => unsafe {
            let d = must(open(c(s(1)).as_ptr(), O_PATH) as _, "open O_PATH");
            show(&format!("/proc/self/fd/{d}"));
        },
        "thread" => std::thread::scope(|t| {
            t.spawn(|| show(s(1)));
        }),
        // The path ends on the last byte of its page, and the next page is not there.
        "edge" => unsafe {
            let m =
                mmap(std::ptr::null_mut(), 8192, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0) as *mut u8;
            munmap(m.add(4096).cast(), 4096);
            let p = c(s(1));
            let at = m.add(4096 - p.as_bytes_with_nul().len());
            std::ptr::copy_nonoverlapping(p.as_ptr().cast(), at, p.as_bytes_with_nul().len());
            show_fd(must(open(at.cast(), O_RDONLY) as _, "open"));
        },
        "exec" => println!("{}", String::from_utf8_lossy(&Command::new(s(1)).output().unwrap().stdout)),
        // Its own memory is closed to other processes of the same user.
        "closed" => unsafe {
            prctl(PR_SET_DUMPABLE, 0);
            show(s(1));
        },
        "own-temp" => {
            std::fs::write(s(1), "mine").unwrap();
            show(s(1));
        }
        "read-then-write" => {
            show(s(1));
            std::fs::write(s(1), "new content by the work").unwrap();
        }
        "write-by-link" => {
            show(s(1));
            std::fs::write(s(2), "new content by the work").unwrap();
        }
        "append" => {
            std::fs::OpenOptions::new().append(true).open(s(1)).unwrap().write_all(b"+").unwrap();
        }
        "make" => println!("{:?}", std::fs::File::create_new(s(1)).map(drop)),
        "rename-then-read" => {
            std::fs::rename(s(1), s(2)).unwrap();
            show(s(2));
        }
        "link-then-read" => {
            std::fs::hard_link(s(1), s(2)).unwrap();
            show(s(2));
        }
        "symlink-then-read" => {
            std::os::unix::fs::symlink(s(1), s(2)).unwrap();
            show(s(2));
        }
        // The made link is below a made directory that then gets another name.
        "moved-symlink" => {
            std::fs::create_dir(s(2)).unwrap();
            std::os::unix::fs::symlink(s(1), format!("{}/l", s(2))).unwrap();
            std::fs::rename(s(2), s(3)).unwrap();
            show(&format!("{}/l", s(3)));
        }
        "list-take-list" => {
            let count = || std::fs::read_dir(s(1)).unwrap().count();
            println!("{}", count());
            std::fs::remove_file(format!("{}/a", s(1))).unwrap();
            println!("{}", count());
        }
        "list-then-take" => {
            println!("{}", std::fs::read_dir(s(1)).unwrap().count());
            std::fs::remove_file(format!("{}/a", s(1))).unwrap();
        }
        "list-with-own" => {
            std::fs::write(format!("{}/own", s(1)), "x").unwrap();
            println!("{}", std::fs::read_dir(s(1)).unwrap().count());
        }
        "slow-read" => {
            show(s(1));
            std::fs::write("ready", "").unwrap();
            std::thread::sleep(std::time::Duration::from_millis(600));
        }
        "unix" => match std::os::unix::net::UnixStream::connect(s(1)) {
            Ok(mut u) => {
                let mut b = String::new();
                u.read_to_string(&mut b).ok();
                println!("{b}");
            }
            Err(e) => println!("{e}"),
        },
        "tcp" => println!("{:?}", std::net::TcpStream::connect(s(1)).map(drop)),
        "udp" => println!("{:?}", std::net::UdpSocket::bind("127.0.0.1:0").unwrap().send_to(b"x", s(1))),
        "tcp-own" => {
            let l = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
            println!("{:?}", std::net::TcpStream::connect(l.local_addr().unwrap()).map(drop));
        }
        "getifaddrs" => unsafe {
            let mut first: *mut ifaddrs = std::ptr::null_mut();
            println!("{}", getifaddrs(&raw mut first));
        },
        // Asks for the routes, which are no interfaces.
        "netlink" | "netlink-list" | "netlink-send" => unsafe {
            let s1 = socket(AF_NETLINK, SOCK_RAW, NETLINK_ROUTE);
            let mut head: nlmsghdr = std::mem::zeroed();
            head.nlmsg_len = 28;
            head.nlmsg_type = RTM_GETROUTE;
            head.nlmsg_flags = (NLM_F_REQUEST | NLM_F_DUMP) as u16;
            let mut request = [0u8; 28];
            std::ptr::copy_nonoverlapping((&raw const head).cast(), request.as_mut_ptr(), 16);
            let mut to: sockaddr_nl = std::mem::zeroed();
            to.nl_family = AF_NETLINK as _;
            if s(0) == "netlink-send" {
                // As musl asks for the interfaces: with no address, which goes to the kernel.
                *request.as_mut_ptr().add(4).cast::<u16>() = RTM_GETLINK;
                println!("{}", send(s1, request.as_ptr().cast(), 28, 0));
            } else if s(0) == "netlink" {
                println!("{}", sendto(s1, request.as_ptr().cast(), 28, 0, (&raw const to).cast(), 12));
            } else {
                let mut part = iovec { iov_base: request.as_mut_ptr().cast(), iov_len: 28 };
                let mut message: msghdr = std::mem::zeroed();
                (message.msg_iov, message.msg_iovlen) = (&raw mut part, 1);
                println!("{}", sendmsg(s1, &raw const message, 0));
            }
        },
        // Wants to be told when an interface changes.
        "netlink-news" => unsafe {
            let mut at: sockaddr_nl = std::mem::zeroed();
            (at.nl_family, at.nl_groups) = (AF_NETLINK as _, 1);
            println!("{}", bind(socket(AF_NETLINK, SOCK_RAW, NETLINK_ROUTE), (&raw const at).cast(), 12));
        },
        "netlink-other" => unsafe { println!("{}", socket(AF_NETLINK, SOCK_RAW, NETLINK_AUDIT)) },
        "int80" => int80(s(1)),
        "uring-or-read" => unsafe {
            let mut parameters = [0u8; 120];
            if syscall(SYS_io_uring_setup, 4, parameters.as_mut_ptr()) >= 0 {
                println!("there is a ring");
                std::process::exit(1);
            }
            show(s(1));
        },
        "timed-lock" => unsafe {
            if s(1) == "alarm" {
                syscall(SYS_alarm, 9);
            } else {
                let timer = [0i64, 0, 9, 0];
                must(syscall(SYS_setitimer, ITIMER_REAL, timer.as_ptr(), 0) as _, "setitimer");
            }
            println!("{}", flock(must(open(c(s(2)).as_ptr(), O_RDWR) as _, "open"), LOCK_EX));
        },
        // Looks at a path again and again while a timer sends signals, until one of them ended a look.
        "ended" => unsafe {
            extern "C" fn nothing(_: c_int) {}
            let mut action: sigaction = std::mem::zeroed();
            action.sa_sigaction = nothing as extern "C" fn(c_int) as usize;
            action.sa_flags = if s(1) == "restart" { SA_RESTART } else { 0 };
            must(sigaction(SIGALRM, &raw const action, std::ptr::null_mut()) as _, "sigaction");
            let timer = [0i64, 300, 0, 300];
            must(syscall(SYS_setitimer, ITIMER_REAL, timer.as_ptr(), 0) as _, "setitimer");
            let until = std::time::Instant::now() + std::time::Duration::from_millis(1500);
            let mut was_ended = false;
            while !was_ended && std::time::Instant::now() < until {
                was_ended = access(c"/".as_ptr(), F_OK) != 0;
            }
            // With one of the first two it ends right there, with no other call after the one that was ended.
            match s(2) {
                "exit" => syscall(SYS_exit, 0),
                "exit_group" => syscall(SYS_exit_group, 0),
                _ => syscall(SYS_setitimer, ITIMER_REAL, [0i64; 4].as_ptr(), 0),
            };
            println!("{was_ended}");
        },
        // Has a handler of its own, and becomes another program by one thread while the first one goes on with its calls.
        "beside" => unsafe {
            extern "C" fn nothing(_: c_int) {}
            let mut action: sigaction = std::mem::zeroed();
            action.sa_sigaction = nothing as extern "C" fn(c_int) as usize;
            must(sigaction(SIGUSR2, &raw const action, std::ptr::null_mut()) as _, "sigaction");
            let mut next: Vec<String> = std::env::args().skip(2).collect();
            std::thread::spawn(move || panic!("{}", Command::new(next.remove(0)).args(next).exec()));
            loop {
                access(c"/".as_ptr(), F_OK);
            }
        },
        // The same with any signal, with a path of its own for each look. It says which looks were ended. `orphan`: by a process
        // that has the handler from one that ended long ago. `left`: the same, once a second line asks for it. `alone`: once that asks
        // for it, by a second thread, and the one that set the handler has ended. `last`: and then it makes no other call that
        // stops.
        "lose" => unsafe {
            extern "C" fn nothing(_: c_int) {}
            let signal = match s(1) {
                "usr1" => SIGUSR1,
                "term" => SIGTERM,
                "int" => SIGINT,
                "hup" => SIGHUP,
                "winch" => SIGWINCH,
                "rt" => SIGRTMIN() + 3,
                other => panic!("odd: no signal named {other}"),
            };
            let end = must(pipe_end() as _, "pipe");
            if s(3) == "orphan" {
                // The first process has no handler. It waits until the last one has closed the pipe.
                if fork() != 0 {
                    close(end + 1);
                    let mut byte = 0u8;
                    read(end, (&raw mut byte).cast(), 1);
                    return;
                }
            }
            let mut action: sigaction = std::mem::zeroed();
            action.sa_sigaction = nothing as extern "C" fn(c_int) as usize;
            action.sa_flags = if s(2) == "again" { SA_RESTART } else { 0 };
            let is_asked = ["left", "alone", "goes on"].contains(&s(3));
            if s(3) != "goes on" {
                must(sigaction(signal, &raw const action, std::ptr::null_mut()) as _, "sigaction");
            }
            if s(3) == "alone" {
                alone(["lose", s(1), s(2), "goes on", s(4)].map(str::to_owned).to_vec(), own.to_owned());
            }
            if s(3) == "orphan" {
                if fork() != 0 {
                    _exit(0);
                }
                std::thread::sleep(std::time::Duration::from_millis(1300));
            }
            let mut line = [0u8; 16];
            let mut is_asked_again = || read(0, line.as_mut_ptr().cast(), 16) > 0;
            let answers = || write(1, c"\n".as_ptr().cast(), 1);
            if s(3) == "left" && fork() != 0 {
                _exit(0);
            }
            // The first line only asks whether it is there.
            if is_asked && !(is_asked_again() && answers() == 1 && is_asked_again()) {
                _exit(0);
            }
            let said = std::fs::File::create(s(4)).unwrap();
            let mut event: sigevent = std::mem::zeroed();
            (event.sigev_notify, event.sigev_signo) = (SIGEV_SIGNAL, signal);
            let mut timer = 0i32;
            must(syscall(SYS_timer_create, CLOCK_MONOTONIC, &raw mut event, &raw mut timer), "timer_create");
            let every = [0i64, 100_000, 0, 100_000];
            must(syscall(SYS_timer_settime, timer, 0, every.as_ptr(), 0), "timer_settime");
            let until = if s(2) == "again" { 300 } else { 1500 };
            let until = std::time::Instant::now() + std::time::Duration::from_millis(until);
            // The first one that is lost can be named for the process that ended, so an orphan goes on to a second one, after a
            // call that got through.
            let mut more = if s(3) == "orphan" { 2 } else { 1 };
            let mut ended = String::new();
            let mut has_got_through = true;
            for at in 0.. {
                let is_ended = access(c(&format!("/none/look-{at}-")).as_ptr(), F_OK) != 0 && errno() == EINTR;
                if is_ended {
                    ended += &format!("look-{at}-\n");
                    more -= i32::from(has_got_through);
                }
                has_got_through = !is_ended;
                if more == 0 || std::time::Instant::now() > until {
                    break;
                }
            }
            must(syscall(SYS_timer_delete, timer), "timer_delete");
            write(said.as_raw_fd(), ended.as_ptr().cast(), ended.len());
            if is_asked {
                answers();
                // Until nobody can ask any more.
                while is_asked_again() {}
            }
            _exit(0);
        },
        "getlk" | "lease" => unsafe {
            let f = must(open(c(s(1)).as_ptr(), O_RDWR) as _, "open");
            let mut lock: flock = std::mem::zeroed();
            lock.l_type = F_WRLCK as _;
            println!(
                "{}",
                if s(0) == "getlk" { fcntl(f, F_GETLK, &raw mut lock) } else { fcntl(f, F_SETLEASE, F_WRLCK) }
            );
            println!("{}", lock.l_type);
        },
        // Is the server, or else calls the one that is there.
        "unix-or-call" => match std::os::unix::net::UnixListener::bind(s(1)) {
            Ok(_) => println!("it serves"),
            Err(_) => println!("{:?}", std::os::unix::net::UnixStream::connect(s(1)).map(drop)),
        },
        "abstract-or-call" => {
            use std::os::linux::net::SocketAddrExt;
            let at = std::os::unix::net::SocketAddr::from_abstract_name(s(1)).unwrap();
            match std::os::unix::net::UnixListener::bind_addr(&at) {
                Ok(_) => println!("it serves"),
                Err(_) => println!("{:?}", std::os::unix::net::UnixStream::connect_addr(&at).map(drop)),
            }
        }
        "unix-by-fd" => unsafe {
            let dir = must(open(c(s(1)).as_ptr(), O_PATH) as _, "open");
            let path = format!("/proc/self/fd/{dir}/{}", s(2));
            println!("{:?}", std::os::unix::net::UnixStream::connect(path).map(drop));
        },
        "bind" => println!("{:?}", std::net::TcpListener::bind(s(1)).map(drop)),
        // Calls its own server, lets others have the same port, and calls again once somebody has it.
        "tcp-joined" => unsafe {
            let to: std::net::SocketAddrV4 = s(1).parse().unwrap();
            let l = socket(AF_INET, SOCK_STREAM, 0);
            let one = 1;
            setsockopt(l, SOL_SOCKET, SO_REUSEPORT, (&raw const one).cast(), 4);
            let mut at: sockaddr_in = std::mem::zeroed();
            at.sin_family = AF_INET as _;
            at.sin_port = to.port().to_be();
            at.sin_addr.s_addr = u32::from(*to.ip()).to_be();
            must(bind(l, (&raw const at).cast(), size_of::<sockaddr_in>() as _) as _, "bind");
            must(listen(l, 8) as _, "listen");
            println!("{:?}", std::net::TcpStream::connect(to).map(drop));
            std::fs::write("ready", "").unwrap();
            while !std::path::Path::new("joined").exists() {
                std::thread::sleep(std::time::Duration::from_millis(1));
            }
            println!("{:?}", std::net::TcpStream::connect(to).map(drop));
        },
        // Calls its own server many times, closes it or only shuts it, and calls whoever has the port then.
        "tcp-replaced" => {
            let server = std::net::TcpListener::bind(s(1)).unwrap();
            for _ in 0..20 {
                std::net::TcpStream::connect(s(1)).unwrap();
                drop(server.accept().unwrap());
            }
            let none: sockaddr = unsafe { std::mem::zeroed() };
            match s(2) {
                "close" => drop(server),
                "shutdown" => println!("{}", unsafe { shutdown(server.as_raw_fd(), SHUT_RDWR) }),
                // AF_UNSPEC
                _ => println!("{}", unsafe { connect(server.as_raw_fd(), &raw const none, 16) }),
            }
            std::fs::write("ready", "").unwrap();
            while !std::path::Path::new("joined").exists() {
                std::thread::sleep(std::time::Duration::from_millis(1));
            }
            println!("{:?}", std::net::TcpStream::connect(s(1)).map(drop));
        }
        "tcp-shared" => unsafe {
            let to: std::net::SocketAddrV4 = s(1).parse().unwrap();
            let l = socket(AF_INET, SOCK_STREAM, 0);
            let one = 1;
            setsockopt(l, SOL_SOCKET, SO_REUSEPORT, (&raw const one).cast(), 4);
            let mut at: sockaddr_in = std::mem::zeroed();
            at.sin_family = AF_INET as _;
            at.sin_port = to.port().to_be();
            at.sin_addr.s_addr = u32::from(*to.ip()).to_be();
            must(bind(l, (&raw const at).cast(), size_of::<sockaddr_in>() as _) as _, "bind");
            must(listen(l, 8) as _, "listen");
            println!("{:?}", std::net::TcpStream::connect(to).map(drop));
        },
        "probe" => println!("{}", probe(s(1), s(2).parse().unwrap())),
        "probe-own" => {
            let mut child = Command::new("/bin/sleep").arg("5").spawn().unwrap();
            for what in [
                "getpgid",
                "getsid",
                "getpriority",
                "prlimit",
                "sched_getparam",
                "sched_getaffinity",
                "capget",
                "tkill",
            ] {
                for pid in [std::process::id() as i32, child.id() as i32] {
                    println!("{what}: {}", probe(what, pid) >= 0);
                }
            }
            child.kill().unwrap();
            child.wait().unwrap();
        }
        "xattr" => unsafe {
            let mut b = [0u8; 64];
            println!("{}", getxattr(c(s(1)).as_ptr(), c"user.x".as_ptr(), b.as_mut_ptr().cast(), 64));
        },
        "shm" => unsafe { println!("{}", shmget(0x6f6273, 4096, 0)) },
        "raw" => raw(s(1), s(2), s(3)),
        // The kernel refuses each of these here. What counts is that the recorder sees that it was tried.
        "try" => unsafe {
            let call = match s(1) {
                "mount" => SYS_mount,
                "umount2" => SYS_umount2,
                "pivot_root" => SYS_pivot_root,
                "move_mount" => SYS_move_mount,
                "fsmount" => SYS_fsmount,
                "chroot" => SYS_chroot,
                "seccomp" => SYS_seccomp,
                other => panic!("odd: no call named {other}"),
            };
            // For seccomp: a new filter with a listener. It gets no program, so nothing is installed.
            println!("{}", syscall(call, 1, 8, 0, 0, 0));
        },
        "fstatfs" => unsafe {
            let mut b: libc::statfs = std::mem::zeroed();
            println!("{}", libc::fstatfs(must(open(c(s(1)).as_ptr(), O_RDONLY) as _, "open"), &mut b));
        },
        "fxattr" => unsafe {
            let (f, mut b) = (must(open(c(s(1)).as_ptr(), O_RDONLY) as _, "open"), [0u8; 64]);
            println!("{}", fgetxattr(f, c"user.x".as_ptr(), b.as_mut_ptr().cast(), 64));
        },
        "pidfd-own" => unsafe {
            let child = Command::new("/usr/bin/true").spawn().unwrap();
            for pid in [getpid(), child.id() as i32] {
                println!("{}", syscall(SYS_pidfd_open, pid, 0) >= 0);
            }
            { child }.wait().unwrap();
        },
        "alive" => unsafe { println!("{}", kill(s(1).parse().unwrap(), 0)) },
        "sendmsg" | "sendmmsg" => send_list(s(0), s(1)),
        // A server that no bind names: the kernel picks its address at listen.
        "listen-only" => unsafe {
            let l = socket(AF_INET, SOCK_STREAM, 0);
            must(listen(l, 1) as _, "listen");
            let mut at: sockaddr_in = std::mem::zeroed();
            let mut len = size_of::<sockaddr_in>() as socklen_t;
            must(getsockname(l, (&raw mut at).cast(), &raw mut len) as _, "getsockname");
            println!("{:?}", std::net::TcpStream::connect(("127.0.0.1", u16::from_be(at.sin_port))).map(drop));
        },
        "chroot" => unsafe {
            must(unshare(CLONE_NEWUSER) as _, "unshare");
            must(chroot(c(s(1)).as_ptr()) as _, "chroot");
            show("/x");
        },
        "vm-write" => unsafe {
            let (b, at) = ([0u8; 8], s(2).parse::<usize>().unwrap());
            let l = iovec { iov_base: b.as_ptr() as _, iov_len: 8 };
            let r = iovec { iov_base: at as _, iov_len: 8 };
            println!("{}", process_vm_writev(s(1).parse().unwrap(), &l, 1, &r, 1, 0));
        },
        "uname" => unsafe {
            let mut u: utsname = std::mem::zeroed();
            println!("{}", uname(&mut u));
        },
        "cpus" => unsafe {
            let mut set: cpu_set_t = std::mem::zeroed();
            println!("{}", sched_getaffinity(0, size_of::<cpu_set_t>(), &mut set));
        },
        "memory" => unsafe {
            let mut all: libc::sysinfo = std::mem::zeroed();
            println!("{}", libc::sysinfo(&mut all));
        },
        "statfs" => unsafe {
            let mut b: libc::statfs = std::mem::zeroed();
            println!("{}", libc::statfs(c(s(1)).as_ptr(), &mut b));
        },
        "handle" => unsafe {
            let mut h = [0u32; 40];
            h[0] = 128;
            let mut m = 0i32;
            println!("{}", syscall(SYS_name_to_handle_at, AT_FDCWD, c(s(1)).as_ptr(), h.as_mut_ptr(), &mut m, 0));
        },
        "vm-read" => unsafe {
            let (mut b, at) = ([0u8; 8], s(2).parse::<usize>().unwrap());
            let l = iovec { iov_base: b.as_mut_ptr().cast(), iov_len: 8 };
            let r = iovec { iov_base: at as _, iov_len: 8 };
            println!("{}", process_vm_readv(s(1).parse().unwrap(), &l, 1, &r, 1, 0));
        },
        "memfd-exec" => unsafe {
            let m = must(memfd_create(c"m".as_ptr(), 0) as _, "memfd_create");
            std::io::copy(
                &mut std::fs::File::open("/bin/true").unwrap(),
                &mut *std::mem::ManuallyDrop::new(std::fs::File::from_raw_fd(m)),
            )
            .unwrap();
            must(
                fexecve(
                    must(open(c(&format!("/proc/self/fd/{m}")).as_ptr(), O_RDONLY) as _, "open"),
                    [c"t".as_ptr(), std::ptr::null()].as_ptr(),
                    [std::ptr::null()].as_ptr(),
                ) as _,
                "fexecve",
            );
        },
        "fexec" => unsafe {
            let f = std::fs::File::open(s(1)).unwrap();
            must(
                fexecve(f.as_raw_fd(), [c"t".as_ptr(), std::ptr::null()].as_ptr(), [std::ptr::null()].as_ptr()) as _,
                "fexecve",
            );
        },
        // A process in a user namespace of its own, where it is root.
        "userns" => unsafe {
            must(unshare(CLONE_NEWUSER | CLONE_NEWNS) as _, "unshare");
            show(s(1));
        },
        "mount" => unsafe {
            must(unshare(CLONE_NEWUSER | CLONE_NEWNS) as _, "unshare");
            let (from, to) = (c(s(1)), c(s(2)));
            must(mount(from.as_ptr(), to.as_ptr(), std::ptr::null(), MS_BIND, std::ptr::null()) as _, "mount");
            show(s(2));
        },
        "fd" => show_fd(s(1).parse().unwrap()),
        "cwd" => println!("{:?}", std::env::current_dir()),
        "lock-try" | "lock-wait" => {
            let f = std::fs::OpenOptions::new().create(true).append(true).open(s(1)).unwrap();
            if s(0) == "lock-try" {
                println!("{}", f.try_lock().is_ok());
            } else {
                println!("{}", f.lock().is_ok());
            }
        }
        // The other kind of lock, by fcntl.
        "setlk" => unsafe {
            let f = std::fs::OpenOptions::new().create(true).append(true).open(s(1)).unwrap();
            let mut l: libc::flock = std::mem::zeroed();
            l.l_type = F_WRLCK as _;
            println!("{}", fcntl(f.as_raw_fd(), F_SETLK, &l));
        },
        "interfaces" => unsafe {
            let mut c = [0u64; 2];
            println!("{}", ioctl(socket(AF_INET, SOCK_DGRAM, 0), SIOCGIFCONF as _, c.as_mut_ptr()));
        },
        "attach" => unsafe { println!("{}", ptrace(PTRACE_SEIZE, s(1).parse::<i32>().unwrap(), 0, 0)) },
        // Its own server closes, and a stranger takes the port before it connects again.
        "port-again" => {
            let l = std::net::TcpListener::bind(s(1)).unwrap();
            drop(std::net::TcpStream::connect(s(1)).unwrap());
            drop(l);
            std::fs::write("ready", "").unwrap();
            std::thread::sleep(std::time::Duration::from_millis(900));
            println!("{:?}", std::net::TcpStream::connect(s(1)).map(drop));
        }
        "left" => {
            // It lives on when this one has ended, so nobody waits for it.
            drop(Command::new(own).args(["sleep"]).process_group(0).spawn().unwrap());
        }
        "sleep" => std::thread::sleep(std::time::Duration::from_secs(5)),
        // Many processes and threads at once, each with files of its own.
        "many" => {
            let kids: Vec<_> =
                (0..8).map(|k| Command::new(own).args(["many-one", s(1), &k.to_string()]).spawn().unwrap()).collect();
            for mut k in kids {
                k.wait().unwrap();
            }
        }
        "many-one" => std::thread::scope(|t| {
            for h in 0..4 {
                let (d, k) = (s(1), s(2));
                t.spawn(move || {
                    for i in 0..50 {
                        std::fs::read(format!("{d}/f{k}-{h}-{i}")).unwrap();
                        std::fs::metadata(format!("{d}/no{k}-{h}-{i}")).ok();
                    }
                });
            }
        }),
        w => {
            eprintln!("odd: no way named {w}");
            std::process::exit(64);
        }
    }
}
