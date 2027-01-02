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

/// This name at a place in memory that the kernel may not read.
unsafe fn hides(name: &str) -> *const c_char {
    unsafe {
        let page = mmap(std::ptr::null_mut(), 4096, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
        std::ptr::copy_nonoverlapping(name.as_ptr(), page.cast(), name.len());
        must(mprotect(page, 4096, PROT_NONE) as _, "mprotect");
        page.cast_const().cast()
    }
}

/// Says that it is ready, and waits until somebody has made a file.
fn waits_for_somebody() {
    std::fs::write("ready", "").unwrap();
    while std::fs::symlink_metadata("go-on").is_err() {
        std::thread::sleep(std::time::Duration::from_millis(2));
    }
}

fn must(r: c_long, what: &str) -> i32 {
    if r < 0 {
        println!("{what}: {}", std::io::Error::last_os_error());
        std::process::exit(3);
    }
    r as i32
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

/// Sets a handler that does nothing.
unsafe fn handle(signal: c_int, restarts: bool) {
    extern "C" fn nothing(_: c_int) {}
    unsafe {
        let mut action: sigaction = std::mem::zeroed();
        action.sa_sigaction = nothing as extern "C" fn(c_int) as usize;
        action.sa_flags = if restarts { SA_RESTART } else { 0 };
        must(sigaction(signal, &raw const action, std::ptr::null_mut()) as _, "sigaction");
    }
}

/// How many looks of this program and of all that it forks were ended by a signal ([`count`]).
static ENDED: std::sync::atomic::AtomicPtr<std::sync::atomic::AtomicU32> =
    std::sync::atomic::AtomicPtr::new(std::ptr::null_mut());

/// The memory of that count, which every process that comes from this one shares.
fn count() -> &'static std::sync::atomic::AtomicU32 {
    use std::sync::atomic::Ordering::SeqCst;
    unsafe {
        if ENDED.load(SeqCst).is_null() {
            let shared = mmap(std::ptr::null_mut(), 4096, PROT_READ | PROT_WRITE, MAP_SHARED | MAP_ANONYMOUS, -1, 0);
            ENDED.store(shared.cast(), SeqCst);
        }
        &*ENDED.load(SeqCst)
    }
}

/// Looks at a path until this signal ends a look. One comes every 0.3 ms. Then it goes on, or it ends right there with
/// this call, and makes no other one that stops. With `later` the signals only come once the program that started this
/// one waits for it.
unsafe fn ended(restarts: bool, signal: c_int, then: &str) {
    unsafe {
        handle(signal, restarts);
        if then == "later" {
            std::thread::sleep(std::time::Duration::from_millis(100));
            (0..300).for_each(|_| drop(std::fs::metadata("/")));
        }
        let mut event: sigevent = std::mem::zeroed();
        (event.sigev_notify, event.sigev_signo) = (SIGEV_SIGNAL, signal);
        let mut timer = 0i32;
        must(syscall(SYS_timer_create, CLOCK_MONOTONIC, &raw mut event, &raw mut timer), "timer_create");
        must(syscall(SYS_timer_settime, timer, 0, [0i64, 300_000, 0, 300_000].as_ptr(), 0), "timer_settime");
        let until = std::time::Instant::now() + std::time::Duration::from_millis(400);
        let mut was_ended = false;
        while !was_ended && std::time::Instant::now() < until {
            was_ended = is_ended(1);
        }
        match then {
            "exit" => syscall(SYS_exit, 0),
            "exit_group" => syscall(SYS_exit_group, 0),
            _ => syscall(SYS_timer_settime, timer, 0, [0i64; 4].as_ptr(), 0),
        };
        println!("{was_ended}");
    }
}

/// Whether a signal ended one of these many looks.
unsafe fn is_ended(looks: usize) -> bool {
    let is_ended = unsafe { (0..looks).any(|_| access(c"/".as_ptr(), F_OK) != 0 && *__errno_location() == EINTR) };
    count().fetch_add(u32::from(is_ended), std::sync::atomic::Ordering::SeqCst);
    is_ended
}

/// Makes a process that does this again and again, until the one that made it ends or kills it.
unsafe fn beside(what: impl Fn()) -> i32 {
    unsafe {
        let made = fork();
        if made == 0 {
            let first = getppid();
            while getppid() == first {
                what();
            }
            _exit(0);
        }
        made
    }
}

/// Looks at a path until a signal ended a look, which comes to it in this way. Says whether one did.
unsafe fn hears(from: &str) {
    unsafe {
        count(); // before any fork
        let me = getpid();
        let nap = || _ = usleep(100);
        let until = std::time::Instant::now() + std::time::Duration::from_millis(400);
        let is_early = || std::time::Instant::now() < until;
        let looks = || while !is_ended(50) && is_early() {};
        // A child ends after a moment, with this signal for the one that made it.
        let children = |make: &dyn Fn() -> i32| {
            for round in 0.. {
                let child = make();
                if child == 0 {
                    (0..round % 40).for_each(|_| _ = getppid());
                    _exit(0);
                }
                // Without this, the wait for a child that is not there never ends.
                assert!(child > 0, "no child was made: {}", std::io::Error::last_os_error());
                let was_ended = is_ended(12);
                while waitpid(child, std::ptr::null_mut(), __WALL) < 0 {}
                if was_ended || !is_early() {
                    break;
                }
            }
        };
        match from {
            "kill" | "tgkill" | "rt_sigqueueinfo" | "pidfd_send_signal" => {
                handle(SIGUSR1, false);
                let of = syscall(SYS_pidfd_open, me, 0);
                let mut about: [i32; 32] = [0; 32];
                about[2] = SI_QUEUE;
                let child = beside(|| {
                    match from {
                        "kill" => syscall(SYS_kill, me, SIGUSR1),
                        "tgkill" => syscall(SYS_tgkill, me, me, SIGUSR1),
                        "rt_sigqueueinfo" => syscall(SYS_rt_sigqueueinfo, me, SIGUSR1, about.as_ptr()),
                        _ => syscall(SYS_pidfd_send_signal, of, SIGUSR1, 0, 0),
                    };
                    nap();
                });
                looks();
                kill(child, SIGKILL);
            }
            // It is the first call of a thread, and that thread alone gets the signals.
            "first-of-a-thread" => {
                let mut its: sigset_t = std::mem::zeroed();
                sigaddset(&raw mut its, SIGUSR1);
                pthread_sigmask(SIG_BLOCK, &raw const its, std::ptr::null_mut());
                let its = &its;
                std::thread::scope(|all| {
                    all.spawn(|| {
                        pthread_sigmask(SIG_UNBLOCK, std::ptr::from_ref(its), std::ptr::null_mut());
                        handle(SIGUSR1, false);
                        let child = beside(|| {
                            kill(me, SIGUSR1);
                            nap();
                        });
                        looks();
                        kill(child, SIGKILL);
                    });
                });
            }
            // At first it is one after which the kernel makes the call again.
            "no-more-again" => {
                (0..20).for_each(|_| handle(SIGUSR1, true));
                let child = beside(|| {
                    kill(me, SIGUSR1);
                    nap();
                });
                is_ended(50);
                handle(SIGUSR1, false);
                looks();
                kill(child, SIGKILL);
            }
            "setitimer" => {
                handle(SIGALRM, false);
                setitimer_real(300);
                looks();
            }
            // The other end of a pipe has something, and says so by the usual signal or by one that was asked for.
            "ready" | "ready-by-another" => {
                let signal = if from == "ready" { SIGIO } else { SIGUSR2 };
                handle(signal, false);
                let mut pipe = [0i32; 2];
                must(pipe2(pipe.as_mut_ptr(), O_NONBLOCK) as _, "pipe2");
                fcntl(pipe[0], F_SETOWN, me);
                if signal != SIGIO {
                    must(fcntl(pipe[0], 10 /* F_SETSIG */, signal) as _, "F_SETSIG");
                }
                must(fcntl(pipe[0], F_SETFL, O_ASYNC | O_NONBLOCK) as _, "O_ASYNC");
                let child = beside(|| {
                    write(pipe[1], c".".as_ptr().cast(), 1);
                    nap();
                });
                let mut bytes = [0u8; 4096];
                while !is_ended(20) && is_early() {
                    read(pipe[0], bytes.as_mut_ptr().cast(), 4096);
                }
                kill(child, SIGKILL);
            }
            "child" => {
                handle(SIGCHLD, false);
                children(&|| fork());
            }
            "child-by-another" => {
                handle(SIGUSR2, false);
                children(&|| syscall(SYS_clone, SIGUSR2, 0, 0, 0, 0) as i32);
            }
            "child-by-clone3" => {
                handle(SIGUSR2, false);
                let mut how = [0u64; 11];
                how[4] = SIGUSR2 as u64;
                children(&|| syscall(SYS_clone3, how.as_ptr(), 88) as i32);
            }
            // A child of it stops and goes on, and does not end.
            "child-stops" => {
                handle(SIGCHLD, false);
                let child = beside(|| _ = raise(SIGSTOP));
                let other = beside(|| {
                    kill(child, SIGCONT);
                    nap();
                });
                looks();
                kill(other, SIGKILL);
                kill(child, SIGKILL);
            }
            "child-is-traced" => {
                handle(SIGCHLD, false);
                let child = fork();
                if child == 0 {
                    ptrace(PTRACE_TRACEME, 0, 0, 0);
                    loop {
                        raise(SIGUSR1);
                    }
                }
                while !is_ended(5) && is_early() {
                    if waitpid(child, std::ptr::null_mut(), WNOHANG) == child {
                        ptrace(PTRACE_CONT, child, 0, 0);
                    }
                }
                kill(child, SIGKILL);
            }
            "parent-ends" => {
                must(prctl(PR_SET_CHILD_SUBREAPER, 1) as _, "PR_SET_CHILD_SUBREAPER");
                for round in 0.. {
                    let parent = fork();
                    if parent == 0 {
                        let above = getpid();
                        if fork() == 0 {
                            handle(SIGUSR2, false);
                            prctl(PR_SET_PDEATHSIG, SIGUSR2);
                            let mut was_ended = false;
                            while !was_ended && getppid() == above {
                                was_ended = is_ended(5);
                            }
                            _exit(was_ended as i32);
                        }
                        usleep(300 + round % 7 * 50);
                        _exit(0);
                    }
                    let mut how = 0;
                    let mut was_ended = false;
                    while waitpid(-1, &raw mut how, 0) > 0 {
                        was_ended |= WIFEXITED(how) && WEXITSTATUS(how) == 1;
                    }
                    if was_ended || !is_early() {
                        break;
                    }
                }
            }
            // Somebody types Ctrl-C at its terminal.
            "terminal" => {
                let keys = must(posix_openpt(O_RDWR | O_NOCTTY) as _, "posix_openpt");
                must(grantpt(keys) as _, "grantpt");
                must(unlockpt(keys) as _, "unlockpt");
                let name = CString::from(std::ffi::CStr::from_ptr(ptsname(keys)));
                let child = fork();
                if child == 0 {
                    handle(SIGINT, false);
                    setsid();
                    must(open(name.as_ptr(), O_RDWR) as _, "its terminal");
                    looks();
                    _exit(0);
                }
                while waitpid(child, std::ptr::null_mut(), WNOHANG) == 0 {
                    write(keys, c"\x03".as_ptr().cast(), 1);
                    let mut bytes = [0u8; 256];
                    let mut one = pollfd { fd: keys, events: POLLIN, revents: 0 };
                    if poll(&raw mut one, 1, 0) == 1 {
                        read(keys, bytes.as_mut_ptr().cast(), 256);
                    }
                    nap();
                }
            }
            // The signals come already when it sets the handler, and other threads of it look all the time. Then it starts
            // itself again, as a new program, 20 times. Another process sends them: the kernel sets a timer again only once
            // its signal was taken, and nobody takes one that is ignored.
            "early" => {
                let before = std::env::var("EARLY").unwrap_or_default();
                let mut before = before.split(' ').map_while(|number| number.parse::<i32>().ok());
                let (round, ended) = (before.next().unwrap_or(0), before.next().unwrap_or(0));
                signal(SIGALRM, SIG_IGN);
                let sender = before.next().unwrap_or_else(|| {
                    let sender = fork();
                    if sender == 0 {
                        while getppid() == me && kill(me, SIGALRM) == 0 {
                            usleep(50);
                        }
                        _exit(0);
                    }
                    sender
                });
                for _ in 0..3 {
                    std::thread::spawn(|| {
                        loop {
                            is_ended(100);
                        }
                    });
                }
                usleep(500);
                handle(SIGALRM, false);
                is_ended(300);
                signal(SIGALRM, SIG_IGN);
                let ended = ended + count().load(std::sync::atomic::Ordering::SeqCst).cast_signed();
                if round < 20 {
                    let state = format!("{} {ended} {sender}", round + 1);
                    let again = Command::new("/proc/self/exe").args(["hears", "early"]).env("EARLY", state).exec();
                    panic!("{again}");
                }
                kill(sender, SIGKILL);
                waitpid(sender, std::ptr::null_mut(), 0);
                println!("{ended}");
                return;
            }
            other => panic!("odd: no way to hear by {other}"),
        }
        println!("{}", count().load(std::sync::atomic::Ordering::SeqCst));
    }
}

/// Asks for names below its directory all the time, in five threads, and sets a handler in the middle of that. Without
/// `restarts` the recorder traces it from then on. Each name is asked for once.
unsafe fn moves(restarts: bool) {
    unsafe fn look(name: &str) {
        unsafe { access(c(name).as_ptr(), F_OK) };
    }
    unsafe {
        look("before");
        let others: Vec<_> = (0..4)
            .map(|at| std::thread::spawn(move || (0..500).for_each(|n| look(&format!("across-{at}-{n}")))))
            .collect();
        usleep(300);
        handle(SIGALRM, restarts);
        setitimer_real(200);
        (0..500).for_each(|n| look(&format!("across-4-{n}")));
        others.into_iter().for_each(|other| other.join().unwrap());
        setitimer_real(0);
        look("after");
        must(chdir(c"below".as_ptr()) as _, "chdir");
        look("in-another-directory");
        let child = fork();
        if child == 0 {
            look("child");
            _exit(0);
        }
        waitpid(child, std::ptr::null_mut(), 0);
    }
}

/// Gives the error of a wait to which a signal comes after 50 ms. Another process ends it after two seconds.
unsafe fn interrupted(ends: impl Fn() -> i32, mut waits: impl FnMut() -> i64) -> Vec<i32> {
    unsafe {
        let late = fork();
        if late == 0 {
            usleep(2_000_000);
            ends();
            _exit(0);
        }
        let timer = [0i64, 0, 0, 50_000];
        must(syscall(SYS_setitimer, ITIMER_REAL, timer.as_ptr(), 0), "setitimer");
        let done = waits();
        let said = vec![i32::from(done < 0), if done < 0 { *__errno_location() } else { 0 }];
        kill(late, SIGKILL);
        waitpid(late, std::ptr::null_mut(), 0);
        said
    }
}

/// Waits several times from the same place while a signal that the process ignores comes every 20 ms for eight seconds. Says for each
/// wait what it gives, and whether it ended before its time or only with the signals.
unsafe fn beside_signals(ms: u128, mut waits: impl FnMut() -> Vec<i32>) -> Vec<i32> {
    unsafe {
        let parent = getpid();
        let sends = fork();
        if sends == 0 {
            for _ in 0..400 {
                usleep(20_000);
                kill(parent, SIGWINCH);
            }
            _exit(0);
        }
        let mut said = vec![];
        for _ in 0..2 {
            let began = std::time::Instant::now();
            said.extend(waits());
            let took = began.elapsed().as_millis();
            said.push(i32::from(took + 1 < ms) + 2 * i32::from(took > 4000));
        }
        kill(sends, SIGKILL);
        waitpid(sends, std::ptr::null_mut(), 0);
        said
    }
}

/// Waits with a handler for something, and says what the wait gives. A signal ends such a wait for good also when nobody
/// watches, or it comes and has to end nothing.
unsafe fn waits(what: &str, path: &str) {
    unsafe {
        let error = |done: i64| if done < 0 { *__errno_location() } else { 0 };
        let after = |ms: i64| {
            let timer = [0i64, 0, 0, ms * 1000];
            must(syscall(SYS_setitimer, ITIMER_REAL, timer.as_ptr(), 0), "setitimer");
        };
        handle(SIGALRM, false);
        let said: Vec<i32> = match what {
            // The same call twice, from the same place.
            "a named pipe" => {
                must(mkfifo(c(path).as_ptr(), 0o600) as _, "mkfifo");
                let path = c(path);
                (0..2)
                    .map(|_| {
                        after(50);
                        error(open(path.as_ptr(), O_RDONLY).into())
                    })
                    .collect()
            }
            "a lock" => {
                let open = |_| must(open(c(path).as_ptr(), O_RDWR | O_CREAT, 0o600) as _, "open") as i32;
                let (one, other) = (open(0), open(1));
                flock(one, LOCK_EX);
                (0..2)
                    .map(|_| {
                        after(50);
                        error(flock(other, LOCK_EX).into())
                    })
                    .collect()
            }
            "a pause" => {
                after(50);
                vec![error(pause().into())]
            }
            "a sleep" => {
                after(50);
                vec![error(usleep(2_000_000).into())]
            }
            // A child ends, and the process has no handler for that, so nothing wakes it.
            "events" => {
                let events = epoll_create1(0);
                if fork() == 0 {
                    usleep(50_000);
                    _exit(0);
                }
                let mut one: epoll_event = std::mem::zeroed();
                let done = epoll_wait(events, &raw mut one, 1, 200);
                vec![done, error(done.into())]
            }
            // One that it has a handler for comes too.
            "events and a signal" => {
                let events = epoll_create1(0);
                after(50);
                let mut one: epoll_event = std::mem::zeroed();
                vec![error(epoll_wait(events, &raw mut one, 1, 1000).into())]
            }
            // The register that has the time has it after the call too.
            "events beside signals" => {
                let events = epoll_create1(0);
                let mut one: epoll_event = std::mem::zeroed();
                beside_signals(200, || {
                    let (mut done, mut time) = (SYS_epoll_wait, 200i64);
                    std::arch::asm!("syscall", inlateout("rax") done, in("rdi") i64::from(events), in("rsi") &raw mut one,
                        in("rdx") 1, inlateout("r10") time, out("rcx") _, out("r11") _);
                    vec![done as i32, time as i32]
                })
            }
            "a semaphore beside signals" => {
                let all = must(semget(IPC_PRIVATE, 1, 0o600) as _, "semget");
                let mut takes = sembuf { sem_num: 0, sem_op: -1, sem_flg: 0 };
                let time = timespec { tv_sec: 0, tv_nsec: 200_000_000 };
                let said = beside_signals(200, || {
                    vec![error(syscall(SYS_semtimedop, all, &raw mut takes, 1, &raw const time))]
                });
                semctl(all, 0, IPC_RMID);
                said
            }
            "a signal beside signals" => {
                let mut awaited: sigset_t = std::mem::zeroed();
                sigaddset(&raw mut awaited, SIGUSR1);
                let time = timespec { tv_sec: 0, tv_nsec: 200_000_000 };
                beside_signals(200, || {
                    vec![error(sigtimedwait(&raw const awaited, std::ptr::null_mut(), &raw const time).into())]
                })
            }
            // One that the process ignores, and right behind it one that it has a handler for.
            "events and two signals" => {
                let (events, parent) = (epoll_create1(0), getpid());
                handle(SIGRTMIN(), false);
                let mut one: epoll_event = std::mem::zeroed();
                // It sleeps nowhere else between its fork and that wait. Which call it is in, not every machine tells a child.
                let is_there = || {
                    let now = std::fs::read_to_string(format!("/proc/{parent}/stat")).expect("its state");
                    now.rsplit(") ").next().unwrap().starts_with('S')
                };
                let ended = (0..5).filter(|_| {
                    let sends = fork();
                    if sends == 0 {
                        while !is_there() {
                            usleep(2000);
                        }
                        kill(parent, SIGWINCH);
                        kill(parent, SIGRTMIN());
                        _exit(0);
                    }
                    let is_ended = error(epoll_wait(events, &raw mut one, 1, 500).into()) == EINTR;
                    while waitpid(sends, std::ptr::null_mut(), 0) < 0 {}
                    is_ended
                });
                vec![ended.count() as i32]
            }
            // It stops and goes on, and its parent sees both.
            "a stop" => {
                let child = fork();
                if child == 0 {
                    raise(SIGSTOP);
                    _exit(7);
                }
                let mut how = 0;
                waitpid(child, &raw mut how, WUNTRACED);
                let is_stopped = WIFSTOPPED(how);
                kill(child, SIGCONT);
                waitpid(child, &raw mut how, 0);
                vec![i32::from(is_stopped), WEXITSTATUS(how)]
            }
            // Somebody ends the wait in the end, so that it is no wait for good where the signal does not.
            "a message" => {
                let name = c(&format!("/observer-{}", getpid()));
                let mut how: mq_attr = std::mem::zeroed();
                (how.mq_maxmsg, how.mq_msgsize) = (1, 8);
                let queue = must(mq_open(name.as_ptr(), O_RDWR | O_CREAT, 0o600, &raw mut how) as _, "mq_open");
                mq_unlink(name.as_ptr());
                let late = || mq_send(queue, c"late".as_ptr(), 4, 0);
                let mut text = [0; 8];
                interrupted(late, || mq_receive(queue, text.as_mut_ptr(), 8, std::ptr::null_mut()) as _)
            }
            "a queue" => {
                let queue = must(msgget(IPC_PRIVATE, 0o600) as _, "msgget");
                let ends = || msgctl(queue, IPC_RMID, std::ptr::null_mut());
                let mut text = [0u64; 4];
                let said = interrupted(ends, || msgrcv(queue, text.as_mut_ptr().cast(), 8, 0, 0) as _);
                ends();
                said
            }
            "a semaphore" => {
                let all = must(semget(IPC_PRIVATE, 1, 0o600) as _, "semget");
                let ends = || semctl(all, 0, IPC_RMID);
                let mut takes = sembuf { sem_num: 0, sem_op: -1, sem_flg: 0 };
                let said = interrupted(ends, || semop(all, &raw mut takes, 1).into());
                ends();
                said
            }
            "standard error" => {
                let mut ends = [0; 2];
                must(socketpair(AF_UNIX, SOCK_STREAM, 0, ends.as_mut_ptr()) as _, "socketpair");
                must(dup2(ends[0], 2) as _, "dup2");
                let mut said = [0u8; 4];
                let late = || write(ends[1], c"late".as_ptr().cast(), 4) as i32;
                interrupted(late, || read(2, said.as_mut_ptr().cast(), 4) as _)
            }
            "its end" => {
                println!("ends");
                _exit(7)
            }
            "its death" => {
                println!("dies");
                raise(SIGKILL);
                vec![]
            }
            other => panic!("odd: no wait for {other}"),
        };
        println!("{said:?}");
    }
}

/// Has a handler for this signal and looks at a path all the time, while a child of it loses calls that the kernel makes
/// again. No such signal comes to it. With `after`, a child of it has ended before.
unsafe fn looks_beside(signal: c_int, after: bool) {
    unsafe {
        handle(signal, false);
        if after {
            let child = fork();
            if child == 0 {
                _exit(0);
            }
            while waitpid(child, std::ptr::null_mut(), 0) < 0 {}
        }
        let mut ends = [0i32; 2];
        must(pipe(ends.as_mut_ptr()) as _, "pipe");
        let child = fork();
        if child == 0 {
            close(ends[1]);
            handle(SIGALRM, true);
            setitimer_real(300);
            let mut end = pollfd { fd: ends[0], events: POLLIN, revents: 0 };
            // A signal ends the poll too.
            while poll(&raw mut end, 1, 0) <= 0 {
                (0..20).for_each(|_| _ = access(c"/".as_ptr(), F_OK));
            }
            _exit(0);
        }
        close(ends[0]);
        let until = std::time::Instant::now() + std::time::Duration::from_millis(400);
        let mut was_ended = false;
        while std::time::Instant::now() < until {
            was_ended |= is_ended(20);
        }
        close(ends[1]);
        while waitpid(child, std::ptr::null_mut(), 0) < 0 {}
        println!("{was_ended}");
    }
}

unsafe fn setitimer_real(every: i64) {
    unsafe { must(syscall(SYS_setitimer, ITIMER_REAL, [0i64, every, 0, every].as_ptr(), 0), "setitimer") };
}

/// Ends the first thread, and does this by another one after that.
unsafe fn by_another_thread(does: impl FnOnce() + Send + 'static) {
    static FIRST: std::sync::atomic::AtomicI32 = std::sync::atomic::AtomicI32::new(1);
    std::thread::spawn(move || {
        // The kernel writes 0 there when the first thread has ended.
        while FIRST.load(std::sync::atomic::Ordering::SeqCst) != 0 {
            std::thread::sleep(std::time::Duration::from_millis(1));
        }
        does();
    });
    unsafe {
        syscall(SYS_set_tid_address, FIRST.as_ptr());
        syscall(SYS_exit, 0);
    }
}

/// Answers each line with what is in the file that the first one names, by another thread than its first one. It ends with its
/// input.
fn answers() {
    let mut kept = None;
    for line in std::io::stdin().lines() {
        let path = line.expect("a line");
        let kept: &mut String = kept.get_or_insert_with(|| std::fs::read_to_string(path).unwrap_or_default());
        println!("{}", kept.trim_end());
    }
    unsafe { _exit(0) };
}

/// Writes its number to each file that a line names, by another thread than its first one. It ends with its input.
fn writes() {
    for line in std::io::stdin().lines() {
        std::fs::write(line.expect("a line"), std::process::id().to_string()).expect("a file");
        println!("ok");
    }
    unsafe { _exit(0) };
}

/// Answers the first line, and with the second one it makes one look, which signals try to end, and ends. No call of it
/// stops but that look. It writes to `said` whether the look was ended. A signal comes with each byte of its input.
///
/// It does that itself (`stays`), also after it waited while a process below it made some looks (`rested`), by a second
/// thread once the first one has ended (`thread`), or by a process that has the handler from the one that made it. That
/// one waits (`below`), has ended (`left`), or is another program by then (`replaced`).
unsafe fn loses(shape: &str, said: &str) {
    unsafe {
        let first = getpid();
        handle(SIGIO, false);
        let mut only: sigset_t = std::mem::zeroed();
        sigaddset(&raw mut only, SIGIO);
        sigprocmask(SIG_BLOCK, &raw const only, std::ptr::null_mut());
        let said = std::fs::File::create(said).unwrap();
        let is_left = shape == "left";
        let does = move || {
            while is_left && getppid() == first {
                std::thread::yield_now();
            }
            fcntl(0, F_SETOWN, getpid());
            fcntl(0, F_SETFL, O_ASYNC);
            let mut line = [0u8; 16];
            if read(0, line.as_mut_ptr().cast(), 16) > 0 {
                write(1, c"\n".as_ptr().cast(), 1);
            }
            if read(0, line.as_mut_ptr().cast(), 16) > 0 {
                pthread_sigmask(SIG_UNBLOCK, &raw const only, std::ptr::null_mut());
                let was_ended = access(c"/none/first".as_ptr(), F_OK) != 0 && *__errno_location() == EINTR;
                pthread_sigmask(SIG_BLOCK, &raw const only, std::ptr::null_mut());
                if was_ended {
                    write(said.as_raw_fd(), c"ended".as_ptr().cast(), 5);
                }
            }
            _exit(0);
        };
        match shape {
            "stays" => does(),
            "rested" => {
                if fork() == 0 {
                    // Only below such a program the recorder asks whether the one above it rests.
                    handle(SIGUSR1, true);
                    std::thread::sleep(std::time::Duration::from_millis(20));
                    (0..50).for_each(|_| drop(std::fs::metadata("/none")));
                    _exit(0);
                }
                wait(std::ptr::null_mut());
                does();
            }
            "thread" => by_another_thread(does),
            _ if fork() == 0 => does(),
            "below" => {
                wait(std::ptr::null_mut());
            }
            "left" => {}
            "replaced" => {
                close(1);
                panic!("{}", Command::new("sleep").arg("0.3").exec());
            }
            other => panic!("odd: no shape named {other}"),
        }
        _exit(0);
    }
}

/// Makes this very call, whatever the C library would make in its place, and then uses what it did. The kernel may refuse
/// it only where `is_try` says so.
fn raw(call: &str, one: &str, two: &str, is_try: bool) {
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
            "fchdir" => syscall(SYS_fchdir, open(a, O_RDONLY | O_DIRECTORY)),
            "inotify_add_watch" => syscall(SYS_inotify_add_watch, syscall(SYS_inotify_init1, 0), a, IN_MODIFY),
            "fanotify_mark" => syscall(SYS_fanotify_mark, -1, FAN_MARK_ADD, FAN_OPEN, here, a),
            "F_NOTIFY" => syscall(SYS_fcntl, open(a, O_RDONLY | O_DIRECTORY), F_NOTIFY, 1 /* DN_ACCESS */),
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
            std::process::exit(if is_try { 0 } else { 3 });
        }
        // What was made is used, by another call. A call that only looks is alone, or that one would hide it.
        if !two.is_empty() {
            syscall(SYS_statx, here, a, AT_SYMLINK_NOFOLLOW, 0x7ff, out);
        }
    }
}

/// Reads a file, gives the directory that it is in other rights or another time by a descriptor, and reads it again.
fn holds_directory(call: &str, dir: &str) {
    let read = || std::fs::read(format!("{dir}/x")).expect("a file");
    read();
    let at = std::ffi::CString::new(dir).unwrap();
    std::thread::sleep(std::time::Duration::from_millis(15)); // into another tick of the clock
    let name = c"user.x".as_ptr();
    unsafe {
        let held = open(at.as_ptr(), O_RDONLY | O_DIRECTORY);
        must(held as _, "open");
        let r = match call {
            "fchmod" => syscall(SYS_fchmod, held, 0o750),
            "fchown" => syscall(SYS_fchown, held, getuid(), getgid()),
            "futimens" => syscall(SYS_utimensat, held, std::ptr::null::<c_char>(), std::ptr::null::<timespec>(), 0),
            "fsetxattr" => syscall(SYS_fsetxattr, held, name, name, 1, 0),
            "fremovexattr" => syscall(SYS_fremovexattr, held, name),
            other => panic!("odd: no call named {other}"),
        };
        must(r as _, call);
    }
    read();
}

/// Two threads make one call each at about the same time, in each of so many directories, and the calls meet at one name there. Says
/// what the first one saw, or what is there once both are over.
fn meets(shape: &str, dir: &str, rounds: u64) {
    use std::sync::atomic::{AtomicU64, Ordering::SeqCst};
    let read = |path: &str| std::fs::read_to_string(path).unwrap_or_else(|_| "none".to_owned());
    let (came, done, saw) = (AtomicU64::new(0), AtomicU64::new(0), std::cell::RefCell::new(String::new()));
    let held = std::cell::Cell::new(-1);
    // Of a thread that only spins for longer nobody can say that the kernel is through with its last call, and that is a gap. So it sleeps
    // then, until the other one wakes it.
    let both: [std::sync::OnceLock<std::thread::Thread>; 2] = Default::default();
    let until = |is_so: &dyn Fn() -> bool| {
        let began = std::time::Instant::now();
        while !is_so() {
            if began.elapsed() < std::time::Duration::from_millis(1) {
                std::hint::spin_loop();
            } else {
                std::thread::park_timeout(std::time::Duration::from_millis(20));
            }
        }
    };
    let counts = |what: &AtomicU64| {
        what.fetch_add(1, SeqCst);
        both.iter().filter_map(|one| one.get()).for_each(std::thread::Thread::unpark);
    };
    // One of them waits once both are there, for no longer than about what the other one takes. To make a file or a directory takes longest.
    let most = if matches!(shape, "lists" | "counts") { 1_000_000 } else { 150_000 };
    let meet = |round: u64, is_first: bool| {
        counts(&came);
        until(&|| came.load(SeqCst) >= 2 * round + 2);
        let chance = round.wrapping_mul(0x9e37_79b9_7f4a_7c15) >> 40;
        if chance % 2 == u64::from(is_first) {
            let (from, wait) = (std::time::Instant::now(), std::time::Duration::from_nanos(chance % most));
            while from.elapsed() < wait {}
        }
    };
    let first = |at: &dyn Fn(&str) -> String| match shape {
        "link" | "behind" | "second" => *saw.borrow_mut() = read(&at("l/f")),
        "lists" => {
            let mut names: Vec<String> = std::fs::read_dir(at("one"))
                .unwrap()
                .map(|name| name.unwrap().file_name().into_string().unwrap())
                .collect();
            names.sort();
            *saw.borrow_mut() = names.join(" ");
        }
        "counts" => {
            use std::os::unix::fs::MetadataExt as _;
            *saw.borrow_mut() = std::fs::metadata(at("one")).unwrap().nlink().to_string();
        }
        "links" => *saw.borrow_mut() = read(&at("ll/f")),
        "directory" => *saw.borrow_mut() = read(&at("one/f")),
        "goes" => *saw.borrow_mut() = read("f"),
        "open" => unsafe {
            let (dir, mut text) = (held.get(), [0u8; 8]);
            let file = openat(dir, c"f".as_ptr(), O_RDONLY);
            let many = pread(file, text.as_mut_ptr().cast(), text.len(), 0).max(0) as usize;
            close(file);
            close(dir);
            *saw.borrow_mut() = String::from_utf8(text[..many].to_vec()).unwrap();
        },
        "removes" => drop(std::fs::remove_file(at("l/f"))),
        "makes" => drop(std::fs::File::create_new(at("l/g"))),
        "moves" => drop(std::fs::rename(at("a"), at("b"))),
        other => panic!("odd: no shape named {other}"),
    };
    let other = |at: &dyn Fn(&str) -> String| match shape {
        "directory" | "behind" => {
            std::fs::rename(at("one"), at("old")).and_then(|()| std::fs::rename(at("two"), at("one")))
        }
        "goes" => std::env::set_current_dir(at("two")),
        "open" | "second" => std::fs::rename(at("two/f"), at("one/f")),
        "lists" => std::fs::write(at("one/g"), "g"),
        "counts" => std::fs::create_dir(at("one/g")),
        "moves" => std::fs::remove_file(at("a")).or(Ok(())),
        _ => std::fs::rename(at("new"), at("l")),
    };
    let place = |round: u64| move |name: &str| format!("{dir}/{round}/{name}");
    std::thread::scope(|threads| {
        let (meet, done, counts, both) = (&meet, &done, &counts, &both);
        let _ = both[0].set(std::thread::current());
        threads.spawn(move || {
            let _ = both[1].set(std::thread::current());
            for round in 0..rounds {
                meet(round, false);
                other(&place(round)).unwrap();
                counts(done);
            }
        });
        for round in 0..rounds {
            let at = place(round);
            match shape {
                "goes" => std::env::set_current_dir(at("one")).unwrap(),
                "open" => held.set(unsafe { open(c(&at("one")).as_ptr(), O_RDONLY | O_DIRECTORY) }),
                _ => (),
            }
            meet(round, true);
            first(&at);
            until(&|| done.load(SeqCst) > round);
            let left = || ["one/f", "two/f", "one/g", "two/g", "b"].map(|name| read(&at(name))).join(" ");
            println!("{}", if matches!(shape, "removes" | "makes" | "moves") { left() } else { saw.take() });
        }
    });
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

/// Asks for its own priority, or sets it, by one way, and only by that way: a planted fault hides one call.
fn own_priority(way: &str) -> i64 {
    let mut out = [0u64; 8];
    // `struct sched_attr` of 48 bytes: its size, SCHED_OTHER, no flags, and niceness 19, which anybody may take.
    let attr = [48u32, 0, 0, 0, 19, 0, 0, 0, 0, 0, 0, 0];
    unsafe {
        match way {
            "getpriority" => syscall(SYS_getpriority, PRIO_PROCESS, 0),
            "group" => syscall(SYS_getpriority, PRIO_PGRP, 0),
            // The C library asks the kernel for the niceness that it gives back.
            "nice" => nice(0).into(),
            "sched_getattr" => syscall(SYS_sched_getattr, 0, out.as_mut_ptr(), 48, 0),
            "sched_getparam" => syscall(SYS_sched_getparam, 0, out.as_mut_ptr()),
            "sched_getscheduler" => syscall(SYS_sched_getscheduler, 0),
            "ioprio_get" => syscall(SYS_ioprio_get, 1, 0),
            "setpriority" => syscall(SYS_setpriority, PRIO_PROCESS, 0, 19),
            "sched_setparam" => syscall(SYS_sched_setparam, 0, out.as_ptr()),
            "sched_setscheduler" => syscall(SYS_sched_setscheduler, 0, SCHED_OTHER, out.as_ptr()),
            "sched_setattr" => syscall(SYS_sched_setattr, 0, attr.as_ptr(), 0),
            other => panic!("odd: no way named {other}"),
        }
    }
}

/// Lets a process of its own do the rest, and ends only after somebody else had time for a change: it makes the file `used`
/// and waits until something is in it. It looks at that file by its own descriptor, so no question comes of the wait.
fn waits_after() {
    unsafe {
        let does = fork();
        if does == 0 {
            return;
        }
        let mut how = 0;
        waitpid(does, &raw mut how, 0);
        let used = must(open(c"used".as_ptr(), O_RDWR | O_CREAT | O_EXCL, 0o644) as _, "used");
        for _ in 0..10_000 {
            let mut there: stat = std::mem::zeroed();
            fstat(used, &raw mut there);
            if there.st_size > 0 {
                // It ends well, unless the kernel refuses the way itself.
                _exit(if WIFEXITED(how) && WEXITSTATUS(how) == 3 { 3 } else { 0 });
            }
            usleep(1000);
        }
        println!("nobody answered in 10 seconds");
        _exit(4);
    }
}

/// Marks where a unit begins or ends, where the recorder gave a place for that.
fn mark(which: &str, unit: &str) {
    if let Some(at) = std::env::var_os("INCREMENTAL_MARK") {
        let _ = std::fs::metadata(std::path::Path::new(&at).join(which).join(unit));
    }
}

/// 127.0.0.1 at this port.
fn loopback(port: u16) -> sockaddr_in {
    let sin_addr = in_addr { s_addr: u32::from_ne_bytes([127, 0, 0, 1]) };
    sockaddr_in { sin_family: AF_INET as _, sin_port: port.to_be(), sin_addr, sin_zero: [0; 8] }
}

/// Calls there with a socket of its own, and gives what the other end sends first, or the error.
unsafe fn calls(fd: c_int, port: u16) -> Result<[u8; 8], c_int> {
    unsafe {
        let to = loopback(port);
        if connect(fd, (&raw const to).cast(), size_of::<sockaddr_in>() as _) != 0 {
            return Err(*__errno_location());
        }
        let mut got = [0u8; 8];
        read(fd, got.as_mut_ptr().cast(), got.len());
        Ok(got)
    }
}

fn said(got: Result<[u8; 8], c_int>) {
    match got {
        Ok(got) => println!("got {}", String::from_utf8_lossy(&got).trim_end_matches('\0')),
        Err(error) => println!("connect: {}", std::io::Error::from_raw_os_error(error)),
    }
}

/// Its own server at the port, with a socket made before, closes, and it says so. A stranger takes the port meanwhile.
unsafe fn own_server_closes(fd: c_int, port: u16) {
    unsafe {
        let (on, at) = (1 as c_int, loopback(port));
        setsockopt(fd, SOL_SOCKET, SO_REUSEADDR, (&raw const on).cast(), size_of::<c_int>() as _);
        must(bind(fd, (&raw const at).cast(), size_of::<sockaddr_in>() as _) as _, "bind");
        must(listen(fd, 1) as _, "listen");
        close(fd);
    }
    std::fs::write("ready", "").unwrap();
    std::thread::sleep(std::time::Duration::from_millis(900));
}

/// What the thread in a network of its own got: the error, or 0 and the first bytes. -1 until it is done.
static THREAD_ERROR: std::sync::atomic::AtomicI32 = std::sync::atomic::AtomicI32::new(-1);
static THREAD_GOT: std::sync::atomic::AtomicU64 = std::sync::atomic::AtomicU64::new(0);
static THREAD_PORT: std::sync::atomic::AtomicU16 = std::sync::atomic::AtomicU16::new(0);

/// A thread that the C library did not make: it shares its memory with its process, and uses nothing of Rust's own.
extern "C" fn calls_from_a_thread(fd: *mut c_void) -> c_int {
    use std::sync::atomic::Ordering::SeqCst;
    match unsafe { calls(fd as usize as c_int, THREAD_PORT.load(SeqCst)) } {
        Ok(got) => {
            THREAD_GOT.store(u64::from_ne_bytes(got), SeqCst);
            THREAD_ERROR.store(0, SeqCst);
        }
        Err(error) => THREAD_ERROR.store(error, SeqCst),
    }
    0
}

/// Sends a descriptor over a Unix socket.
unsafe fn send_fd(over: c_int, fd: c_int) {
    unsafe {
        let mut room = [0u64; 4];
        let mut byte = *b"x";
        let mut part = iovec { iov_base: byte.as_mut_ptr().cast(), iov_len: 1 };
        let mut m: msghdr = std::mem::zeroed();
        (m.msg_iov, m.msg_iovlen) = (&raw mut part, 1);
        (m.msg_control, m.msg_controllen) = (room.as_mut_ptr().cast(), CMSG_SPACE(size_of::<c_int>() as _) as _);
        let head = CMSG_FIRSTHDR(&raw const m);
        ((*head).cmsg_level, (*head).cmsg_type) = (SOL_SOCKET, SCM_RIGHTS);
        (*head).cmsg_len = CMSG_LEN(size_of::<c_int>() as _) as _;
        CMSG_DATA(head).cast::<c_int>().write_unaligned(fd);
        must(sendmsg(over, &raw const m, 0) as _, "sendmsg");
    }
}

/// Takes a descriptor that came over a Unix socket.
unsafe fn received_fd(over: c_int) -> c_int {
    unsafe {
        let mut room = [0u64; 4];
        let mut byte = [0u8];
        let mut part = iovec { iov_base: byte.as_mut_ptr().cast(), iov_len: 1 };
        let mut m: msghdr = std::mem::zeroed();
        (m.msg_iov, m.msg_iovlen) = (&raw mut part, 1);
        (m.msg_control, m.msg_controllen) = (room.as_mut_ptr().cast(), size_of_val(&room) as _);
        must(recvmsg(over, &raw mut m, 0) as _, "recvmsg");
        let head = CMSG_FIRSTHDR(&raw const m);
        assert!(!head.is_null(), "no descriptor came");
        CMSG_DATA(head).cast::<c_int>().read_unaligned()
    }
}

/// Takes the loopback interface up or down, by a request that names no address: it goes to the kernel all the same.
unsafe fn sets_the_interface(is_up: bool) {
    unsafe {
        let mut request = [0_u32; 8];
        request[0] = 32;
        request[1] = u32::from(RTM_NEWLINK) | ((NLM_F_REQUEST | NLM_F_ACK) as u32) << 16;
        (request[5], request[6], request[7]) = (1, if is_up { IFF_UP as u32 } else { 0 }, IFF_UP as u32);
        let over = must(socket(AF_NETLINK, SOCK_RAW, NETLINK_ROUTE) as _, "socket");
        must(send(over, request.as_ptr().cast(), 32, 0) as _, "send");
        let mut answer = [0_i32; 64];
        must(recv(over, answer.as_mut_ptr().cast(), 256, 0) as _, "recv");
        if answer[4] != 0 {
            println!("the kernel refuses it: {}", std::io::Error::from_raw_os_error(-answer[4]));
            std::process::exit(3);
        }
        close(over);
    }
}

/// Asks for something of the network over a netlink socket: with an address in the form of the C library, or with none.
unsafe fn asks_over(over: c_int, kind: u16, has_address: bool) -> isize {
    unsafe {
        let mut request = [0_u32; 5];
        request[0] = 20;
        request[1] = u32::from(kind) | ((NLM_F_REQUEST | NLM_F_DUMP) as u32) << 16;
        let mut to: sockaddr_nl = std::mem::zeroed();
        to.nl_family = AF_NETLINK as _;
        let at = if has_address { (&raw const to).cast() } else { std::ptr::null() };
        sendto(over, request.as_ptr().cast(), 20, 0, at, if has_address { 12 } else { 0 })
    }
}

/// Whether the loopback interface is up, as the C library says.
unsafe fn is_interface_up() -> bool {
    unsafe {
        let mut first: *mut ifaddrs = std::ptr::null_mut();
        must(getifaddrs(&raw mut first) as _, "getifaddrs");
        (*first).ifa_flags as c_int & IFF_UP != 0
    }
}

/// Gives the machine the name that it has, or asks for the network in a way in which it can be changed too.
unsafe fn changes_the_machine(what: &str) {
    unsafe {
        let mut is: utsname = std::mem::zeroed();
        uname(&raw mut is);
        match what {
            "sethostname" => drop(sethostname(is.nodename.as_ptr(), strlen(is.nodename.as_ptr()))),
            "setdomainname" => drop(setdomainname(is.domainname.as_ptr(), strlen(is.domainname.as_ptr()))),
            "setting" => drop(std::fs::OpenOptions::new().write(true).open("/proc/sys/kernel/hostname")),
            "setting-by-link" => drop(std::fs::OpenOptions::new().write(true).open("setting")),
            // An interface that is not there.
            "ioctl" | "ioctl-asks" => {
                let mut of: ifreq = std::mem::zeroed();
                of.ifr_name[..4].copy_from_slice(&[b'n' as _, b'o' as _, b'n' as _, b'e' as _]);
                let call = if what == "ioctl" { SIOCSIFFLAGS } else { SIOCGIFMTU };
                ioctl(socket(AF_INET, SOCK_DGRAM, 0), call as _, &raw mut of);
            }
            "netlink" | "netlink-asks" => {
                let mut request = [0_u32; 8];
                request[0] = 32;
                request[1] = u32::from(if what == "netlink" { RTM_DELLINK } else { RTM_GETROUTE })
                    | (NLM_F_REQUEST as u32) << 16;
                request[5] = u32::MAX >> 1; // the number of no interface
                let mut to: sockaddr_nl = std::mem::zeroed();
                to.nl_family = AF_NETLINK as _;
                let over = socket(AF_NETLINK, SOCK_RAW, NETLINK_ROUTE);
                sendto(over, request.as_ptr().cast(), 32, 0, (&raw const to).cast(), 12);
            }
            _ => panic!("{what}"),
        }
    }
}

/// Something made before a change of its world, used after that: a socket of the network before, a handle or a path of the mounts
/// and the root before, or the machine's name. Where it marks units, the change is in the first and the use in the second.
unsafe fn world(how: &str, port: u16) {
    unsafe {
        // The socket that calls, and one for a server of its own, both made before any change.
        let (calling, serving) = (socket(AF_INET, SOCK_STREAM, 0), socket(AF_INET, SOCK_STREAM, 0));
        let user_and_net = CLONE_NEWUSER | CLONE_NEWNET;
        let in_a_child = |start: &dyn Fn() -> c_long| {
            let child = must(start(), "clone");
            if child == 0 {
                said(calls(calling, port));
                _exit(0);
            }
            let mut how = 0;
            waitpid(child, &raw mut how, 0);
        };
        match how {
            "stays" => {
                own_server_closes(serving, port);
                said(calls(calling, port));
            }
            "unshare" | "unshare-net" => {
                own_server_closes(serving, port);
                must(unshare(if how == "unshare" { user_and_net } else { CLONE_NEWNET }) as _, "unshare");
                said(calls(calling, port));
            }
            "clone" => {
                own_server_closes(serving, port);
                in_a_child(&|| syscall(SYS_clone, user_and_net | SIGCHLD, 0, 0, 0, 0));
            }
            "clone3" => {
                own_server_closes(serving, port);
                let args = [user_and_net as u64, 0, 0, 0, SIGCHLD as u64, 0, 0, 0, 0, 0, 0];
                in_a_child(&|| syscall(SYS_clone3, args.as_ptr(), size_of_val(&args)));
            }
            "thread" => {
                use std::sync::atomic::Ordering::SeqCst;
                own_server_closes(serving, port);
                THREAD_PORT.store(port, SeqCst);
                let size = 1 << 20;
                let stack =
                    mmap(std::ptr::null_mut(), size, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
                let shares = CLONE_VM | CLONE_FS | CLONE_FILES | CLONE_SIGHAND | CLONE_THREAD | CLONE_SYSVSEM;
                let top = stack.cast::<u8>().add(size).cast();
                must(
                    clone(calls_from_a_thread, top, shares | CLONE_NEWNET, calling as usize as *mut c_void) as _,
                    "clone",
                );
                while THREAD_ERROR.load(SeqCst) == -1 {
                    usleep(1000);
                }
                let error = THREAD_ERROR.load(SeqCst);
                said(if error == 0 { Ok(THREAD_GOT.load(SeqCst).to_ne_bytes()) } else { Err(error) });
            }
            "units" | "units-setns" => {
                mark("begin", "one");
                if how == "units" {
                    must(unshare(user_and_net) as _, "unshare");
                } else {
                    let holder = std::fs::read_to_string("holder").unwrap();
                    let net = must(open(c(&format!("/proc/{}/ns/net", holder.trim())).as_ptr(), O_RDONLY) as _, "open");
                    must(setns(net, CLONE_NEWNET) as _, "setns");
                }
                mark("end", "one");
                mark("begin", "two");
                own_server_closes(serving, port);
                said(calls(calling, port));
                mark("end", "two");
            }
            // In unit one a process in a pid namespace of its own, whose number there is this process's number here, takes its
            // policy by d2/x. In unit two a child there asks for the policy of that number.
            "units-pid" => {
                let (me, mut pipe) = (getpid(), [0; 2]);
                must(libc::pipe(pipe.as_mut_ptr()) as _, "pipe");
                let waits = || {
                    let mut byte = [0u8];
                    close(pipe[1]);
                    read(pipe[0], byte.as_mut_ptr().cast(), 1);
                    _exit(0)
                };
                mark("begin", "one");
                must(unshare(CLONE_NEWUSER | CLONE_NEWPID) as _, "unshare");
                if must(fork() as _, "fork") == 0 {
                    waits(); // the first process there has number 1
                }
                let number = [me];
                let args: [u64; 11] = [0, 0, 0, 0, SIGCHLD as u64, 0, 0, 0, number.as_ptr() as u64, 1, 0];
                if must(syscall(SYS_clone3, args.as_ptr(), size_of_val(&args)), "clone3") == 0 {
                    let is_two = std::fs::read_to_string("d2/x").unwrap().trim() == "two";
                    let param = sched_param { sched_priority: 0 };
                    let policy = if is_two { SCHED_BATCH } else { SCHED_IDLE };
                    must(sched_setscheduler(0, policy, &raw const param) as _, "sched_setscheduler");
                    waits();
                }
                usleep(300_000);
                mark("end", "one");
                mark("begin", "two");
                let child = must(fork() as _, "fork");
                if child == 0 {
                    println!("the policy of {me} is {}", sched_getscheduler(me));
                    _exit(0);
                }
                waitpid(child, std::ptr::null_mut(), 0);
                mark("end", "two");
                close(pipe[1]);
                while waitpid(-1, std::ptr::null_mut(), 0) > 0 {} // the two there end now
            }
            "units-mount" | "units-root" | "units-plain" => {
                mark("begin", "one");
                if how == "units-mount" {
                    must(unshare(CLONE_NEWUSER | CLONE_NEWNS) as _, "unshare");
                    must(
                        mount(c"d2".as_ptr(), c"d1".as_ptr(), std::ptr::null(), MS_BIND, std::ptr::null()) as _,
                        "mount",
                    );
                } else if how == "units-root" {
                    must(unshare(CLONE_NEWUSER) as _, "unshare");
                    must(chroot(c"d2".as_ptr()) as _, "chroot");
                }
                mark("end", "one");
                mark("begin", "two");
                show(match how {
                    "units-mount" => "d1/x",
                    "units-root" => "/x",
                    _ => "d2/x",
                });
                mark("end", "two");
            }
            // A netlink socket that was made before the second unit, over which that asks for the routes with no address: one that the first
            // unit left open after it asked for the interfaces, one that a fork handed on, and one that came over a Unix socket.
            "units-netlink" | "units-netlink-forked" | "units-netlink-sent" => {
                let mut pair = [0; 2];
                must(socketpair(AF_UNIX, SOCK_STREAM, 0, pair.as_mut_ptr()) as _, "socketpair");
                let is_forked = how != "units-netlink";
                (!is_forked).then(|| mark("begin", "one"));
                let over = must(socket(AF_NETLINK, SOCK_RAW, NETLINK_ROUTE) as _, "socket") as c_int;
                must(asks_over(over, RTM_GETLINK, true) as _, "sendto");
                (!is_forked).then(|| mark("end", "one"));
                let child = if is_forked { must(fork() as _, "fork") } else { 0 };
                if child != 0 {
                    if how == "units-netlink-sent" {
                        must(read(pair[0], [0_u8; 1].as_mut_ptr().cast(), 1) as _, "read");
                        send_fd(pair[0], over);
                    }
                    must(wait(std::ptr::null_mut()) as _, "wait");
                    return;
                }
                let mut over = over;
                if how == "units-netlink-sent" {
                    close(over);
                }
                mark("begin", "two");
                if how == "units-netlink-sent" {
                    must(write(pair[1], c"1".as_ptr().cast(), 1) as _, "write");
                    over = received_fd(pair[1]);
                }
                println!("two asks: {}", asks_over(over, RTM_GETROUTE, false));
                mark("end", "two");
            }
            // The first unit asks for something that nobody sees, and closes the socket.
            "units-netlink-closed" => {
                mark("begin", "one");
                let over = must(socket(AF_NETLINK, SOCK_RAW, NETLINK_ROUTE) as _, "socket") as c_int;
                asks_over(over, RTM_GETROUTE, false);
                close(over);
                mark("end", "one");
                mark("begin", "two");
                println!("two: up {}", is_interface_up());
                mark("end", "two");
            }
            // A server of its own at a path, before any unit. After the change nobody is at that path.
            "units-socket" => {
                let at = std::env::current_dir().unwrap().join("s");
                let _server = std::os::unix::net::UnixListener::bind(&at).unwrap();
                drop(std::os::unix::net::UnixStream::connect(&at).unwrap());
                mark("begin", "one");
                must(unshare(CLONE_NEWUSER) as _, "unshare");
                must(chroot(c"d2".as_ptr()) as _, "chroot");
                mark("end", "one");
                mark("begin", "two");
                println!("connect: {}", std::os::unix::net::UnixStream::connect(&at).unwrap_err());
                mark("end", "two");
            }
            // The name that the machine has after the change.
            "units-name" | "units-name-setns" => {
                mark("begin", "one");
                if how == "units-name" {
                    must(unshare(CLONE_NEWUSER) as _, "unshare");
                    must(unshare(CLONE_NEWUTS) as _, "unshare");
                } else {
                    let holder = std::fs::read_to_string("holder").unwrap();
                    let uts = must(open(c(&format!("/proc/{}/ns/uts", holder.trim())).as_ptr(), O_RDONLY) as _, "open");
                    must(setns(uts, 0) as _, "setns");
                }
                must(sethostname(c"other".as_ptr(), 5) as _, "sethostname");
                mark("end", "one");
                mark("begin", "two");
                let mut is: utsname = std::mem::zeroed();
                must(uname(&raw mut is) as _, "uname");
                println!("the name is {}", std::ffi::CStr::from_ptr(is.nodename.as_ptr()).to_str().unwrap());
                mark("end", "two");
            }
            // Mounts of its own alone, where the kernel gives each of them another number.
            "units-mounts" => {
                mark("begin", "one");
                must(unshare(CLONE_NEWUSER | CLONE_NEWNS) as _, "unshare");
                mark("end", "one");
                mark("begin", "two");
                println!("two {}", std::fs::read("/proc/self/mountinfo").unwrap().len());
                mark("end", "two");
            }
            // After the unit that got another root, the program goes on and marks nothing.
            "outside-root" => {
                mark("begin", "one");
                must(unshare(CLONE_NEWUSER) as _, "unshare");
                must(chroot(c"d2".as_ptr()) as _, "chroot");
                mark("end", "one");
                show("/x");
            }
            // The first time the interface gets its address, and keeps that.
            "interface-once" => [true, false].iter().for_each(|is_up| sets_the_interface(*is_up)),
            // One child changes the machine itself, in a unit of its own, while the unit of another child is open, which then asks. Without the
            // right to do that it only tries, and with it nothing is another one after the call. The interface goes up and down again by
            // requests without an address, and the other one looks before, in between and after that.
            _ if let Some(what) = how.strip_prefix("beside-") => {
                let mut pair = [0; 2];
                must(socketpair(AF_UNIX, SOCK_STREAM, 0, pair.as_mut_ptr()) as _, "socketpair");
                let says = |over: c_int| must(write(over, c"1".as_ptr().cast(), 1) as _, "write");
                let waits = |over: c_int| must(read(over, [0_u8; 1].as_mut_ptr().cast(), 1) as _, "read");
                let is_sent = what == "sent";
                if what == "setting-by-link" {
                    let to = "/sys/class/net/lo/mtu";
                    must(access(c(to).as_ptr(), F_OK) as _, to);
                    std::os::unix::fs::symlink(to, "setting").unwrap();
                }
                if fork() == 0 {
                    close(pair[0]);
                    waits(pair[1]);
                    mark("begin", "one");
                    if is_sent {
                        sets_the_interface(true);
                        says(pair[1]);
                        waits(pair[1]);
                        sets_the_interface(false);
                    } else {
                        changes_the_machine(what);
                    }
                    mark("end", "one");
                    says(pair[1]);
                    _exit(0);
                }
                close(pair[1]);
                if fork() == 0 {
                    mark("begin", "two");
                    if is_sent {
                        is_interface_up();
                    }
                    says(pair[0]);
                    waits(pair[0]);
                    if is_sent {
                        println!("two: up {}", is_interface_up());
                        says(pair[0]);
                        waits(pair[0]);
                    } else {
                        let mut is: utsname = std::mem::zeroed();
                        must(uname(&raw mut is) as _, "uname");
                        println!("two");
                    }
                    mark("end", "two");
                    _exit(0);
                }
                close(pair[0]);
                let mut ended = 0;
                while wait(&raw mut ended) > 0 {
                    if WEXITSTATUS(ended) != 0 {
                        std::process::exit(WEXITSTATUS(ended));
                    }
                }
            }
            // The same where the child does it in a unit of its own, beside the one that gets the directory.
            "units-beside" => {
                let mut pair = [0; 2];
                must(socketpair(AF_UNIX, SOCK_STREAM, 0, pair.as_mut_ptr()) as _, "socketpair");
                let mut go = 0_u8;
                let child = fork();
                if child == 0 {
                    must(read(pair[1], (&raw mut go).cast(), 1) as _, "read");
                    mark("begin", "one");
                    must(unshare(CLONE_NEWUSER | CLONE_NEWNS) as _, "unshare");
                    must(
                        mount(c"d2".as_ptr(), c"d1".as_ptr(), std::ptr::null(), MS_BIND, std::ptr::null()) as _,
                        "mount",
                    );
                    mark("end", "one");
                    _exit(0);
                }
                mark("begin", "two");
                must(write(pair[0], (&raw const go).cast(), 1) as _, "write");
                let mut ended = 0;
                waitpid(child, &raw mut ended, 0);
                if WEXITSTATUS(ended) != 0 {
                    std::process::exit(WEXITSTATUS(ended));
                }
                show("d2/x");
                mark("end", "two");
            }
            // A child in mounts of its own hands over a directory there.
            "units-handle" => {
                let mut pair = [0; 2];
                must(socketpair(AF_UNIX, SOCK_STREAM, 0, pair.as_mut_ptr()) as _, "socketpair");
                mark("begin", "one");
                let child = fork();
                if child == 0 {
                    must(unshare(CLONE_NEWUSER | CLONE_NEWNS) as _, "unshare");
                    must(
                        mount(c"d2".as_ptr(), c"d1".as_ptr(), std::ptr::null(), MS_BIND, std::ptr::null()) as _,
                        "mount",
                    );
                    send_fd(pair[1], must(open(c"d1".as_ptr(), O_RDONLY | O_DIRECTORY) as _, "open"));
                    _exit(0);
                }
                let mut ended = 0;
                waitpid(child, &raw mut ended, 0);
                if WEXITSTATUS(ended) != 0 {
                    std::process::exit(WEXITSTATUS(ended));
                }
                let there = received_fd(pair[0]);
                mark("end", "one");
                mark("begin", "two");
                show_fd(must(openat(there, c"x".as_ptr(), O_RDONLY) as _, "openat"));
                mark("end", "two");
            }
            other => panic!("odd: no world {other}"),
        }
    }
}

/// Does what its words say.
pub fn main() {
    let mut a: Vec<String> = std::env::args().skip(1).collect();
    if a.first().is_some_and(|word| word == "and-waits") {
        waits_after();
        a.remove(0);
    }
    // Gives up the rights of root first.
    if a.first().is_some_and(|word| word == "powerless") {
        let (head, none) = ([0x2008_0522u32, 0], [0u32; 6]);
        must(unsafe { syscall(SYS_capset, head.as_ptr(), none.as_ptr()) }, "capset");
        a.remove(0);
    }
    // Has a directory open by this number, or is in this one, or is a child, and then does the rest.
    loop {
        let words = match a.first().map(String::as_str) {
            Some(how @ ("holding" | "holding-path")) => unsafe {
                let flags = if how == "holding" { O_RDONLY } else { O_PATH };
                let (at, number) = (must(open(c(&a[1]).as_ptr(), flags) as _, "open"), a[2].parse().unwrap());
                must(dup2(at, number) as _, "dup2");
                close(at);
                3
            },
            Some("in") => {
                std::env::set_current_dir(&a[1]).unwrap();
                2
            }
            Some("child") => unsafe {
                let child = fork();
                if child != 0 {
                    waitpid(child, std::ptr::null_mut(), 0);
                    return;
                }
                1
            },
            _ => break,
        };
        a.drain(..words);
    }
    let s = |i: usize| a.get(i).map(|s| s.as_str()).unwrap_or("");
    // Goes to the first path, maps the files that come after the second one, and reads that one from there. It does not ask
    // where its own program is, as the next line does: that is a whole path.
    if s(0) == "mapped" {
        for name in &a[3..] {
            unsafe {
                let f = must(open(c(name).as_ptr(), O_RDONLY) as _, "open");
                assert_ne!(mmap(std::ptr::null_mut(), 1, PROT_READ, MAP_PRIVATE, f, 0), MAP_FAILED);
                close(f);
            }
        }
        std::env::set_current_dir(s(1)).unwrap();
        println!("{}", std::fs::read(s(2)).unwrap().len());
        return;
    }
    // Asks the C library for the stack of its first thread, which looks for that in the map. Then reads these files itself.
    if s(0) == "stack" {
        unsafe {
            let mut all = std::mem::zeroed();
            assert_eq!(pthread_getattr_np(pthread_self(), &raw mut all), 0);
        }
        a[1..].iter().for_each(|name| drop(std::fs::read(name).unwrap()));
        return;
    }
    // Opens its map with this name of it: `own`, a text in the read-only part of this program, or one that stands in this
    // file, which it maps.
    if s(0) == "opens-its-map-by" {
        unsafe {
            let name = if s(1) == "own" {
                c"/proc/self/maps".as_ptr()
            } else {
                let text = must(open(c(s(1)).as_ptr(), O_RDONLY) as _, "open");
                let at = mmap(std::ptr::null_mut(), 16, PROT_READ, MAP_PRIVATE, text, 0);
                assert_ne!(at, MAP_FAILED);
                at.cast::<c_char>().cast_const()
            };
            must(open(name, O_RDONLY) as _, "open");
        }
        return;
    }
    // Reads its map by its own number, and by the number of its thread.
    if s(0) == "reads-its-map-by-number" {
        let (own, thread) = (std::process::id(), unsafe { syscall(SYS_gettid) as pid_t });
        let names = [format!("/proc/{own}/maps"), format!("/proc/self/task/{thread}/maps")];
        drop(std::fs::read(&names[s(1).parse::<usize>().unwrap()]).unwrap());
        return;
    }
    // Becomes the program at the second path by this call, with its own variables and the ones that come after it.
    if s(0) == "becomes" {
        let program = c(s(2));
        let mut all: Vec<CString> = std::env::vars().map(|(name, value)| c(&format!("{name}={value}"))).collect();
        all.extend(a[3..].iter().map(|one| c(one)));
        let all: Vec<*const c_char> = all.iter().map(|one| one.as_ptr()).chain([std::ptr::null()]).collect();
        let words = [program.as_ptr(), std::ptr::null()];
        // The second call names no variables that anybody can read, and the kernel then starts nothing.
        let bad = std::ptr::without_provenance::<*const c_char>(8);
        unsafe {
            match s(1) {
                "execve" => syscall(SYS_execve, program.as_ptr(), words.as_ptr(), all.as_ptr()),
                "execveat" => syscall(SYS_execveat, AT_FDCWD, program.as_ptr(), words.as_ptr(), all.as_ptr(), 0),
                "execve-none" => {
                    syscall(SYS_execve, program.as_ptr(), words.as_ptr(), std::ptr::null::<*const c_char>())
                }
                "execve-bad" => {
                    assert_eq!(syscall(SYS_execve, program.as_ptr(), words.as_ptr(), bad), -1);
                    return;
                }
                other => panic!("odd: no way to become a program named {other}"),
            }
        };
        panic!("odd: {}: {}", s(2), std::io::Error::last_os_error());
    }
    let own = std::env::current_exe().unwrap();
    match s(0) {
        "read" => show(s(1)),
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
        // The same where the thread that makes the file shares its processor with one that never rests, and gets it last of all. The
        // other thread looks until the file is there, and makes files beside it meanwhile.
        "starved" => unsafe {
            let mut all: cpu_set_t = std::mem::zeroed();
            must(sched_getaffinity(0, size_of::<cpu_set_t>(), &mut all) as _, "sched_getaffinity");
            let mut one: cpu_set_t = std::mem::zeroed();
            CPU_SET((0..CPU_SETSIZE as usize).find(|cpu| CPU_ISSET(*cpu, &all)).unwrap(), &mut one);
            let pin = || must(sched_setaffinity(0, size_of::<cpu_set_t>(), &one) as _, "sched_setaffinity");
            let (b, is_over) = (std::sync::Barrier::new(2), std::sync::atomic::AtomicBool::new(false));
            let (file, over) = (|name: String| c(&format!("{}/{name}", s(1))), std::sync::atomic::Ordering::Relaxed);
            std::thread::scope(|t| {
                t.spawn(|| {
                    pin();
                    while !is_over.load(over) {
                        std::hint::spin_loop();
                    }
                });
                t.spawn(|| {
                    pin();
                    let last: sched_param = std::mem::zeroed();
                    must(sched_setscheduler(0, SCHED_IDLE, &last) as _, "sched_setscheduler");
                    for i in 0..20 {
                        b.wait();
                        close(open(file(format!("r{i}")).as_ptr(), O_CREAT | O_WRONLY, 0o644));
                    }
                    is_over.store(true, over);
                });
                for i in 0..20 {
                    b.wait();
                    let mut looks = 0;
                    while access(file(format!("r{i}")).as_ptr(), F_OK) != 0 {
                        close(open(file(format!("beside{i}-{looks}")).as_ptr(), O_CREAT | O_WRONLY, 0o644));
                        looks += 1;
                    }
                }
            });
        },
        // Opens a pipe by its name in the directory, to read or to write. While that call waits for somebody at the other end, the other
        // thread goes to another directory, and then it is that one.
        "waits-beside" => unsafe {
            must(chdir(c(s(1)).as_ptr()) as _, "chdir");
            let pipe = c(&format!("{}/{}", s(1), s(3)));
            must(mkfifo(pipe.as_ptr(), 0o600) as _, "mkfifo");
            std::thread::scope(|t| {
                let (one, other) = if s(4) == "reads" { (O_RDONLY, O_WRONLY) } else { (O_WRONLY | O_CREAT, O_RDONLY) };
                t.spawn(move || must(open(c(s(3)).as_ptr(), one, 0o600) as _, "open"));
                std::thread::sleep(std::time::Duration::from_millis(300));
                must(chdir(c(s(2)).as_ptr()) as _, "chdir");
                must(open(pipe.as_ptr(), other) as _, "open the other end");
            });
        },
        // Reads a file once by its name in the directory, while another thread, or a process that has the same directory, goes back
        // and forth between two. It says what it read.
        "reads-beside" => unsafe {
            let (one, two) = (c(s(2)), c(s(3)));
            let is_over = std::sync::atomic::AtomicBool::new(false);
            let goes = || {
                while !is_over.load(std::sync::atomic::Ordering::Relaxed) {
                    chdir(one.as_ptr());
                    chdir(two.as_ptr());
                }
            };
            let read = || println!("{}", std::fs::read_to_string(s(4)).unwrap());
            must(chdir(one.as_ptr()) as _, "chdir");
            if s(1) == "thread" {
                std::thread::scope(|t| {
                    t.spawn(goes);
                    std::thread::sleep(std::time::Duration::from_millis(5));
                    read();
                    is_over.store(true, std::sync::atomic::Ordering::Relaxed);
                });
            } else {
                let child = must(syscall(SYS_clone, CLONE_FS | SIGCHLD, 0, 0, 0, 0), "clone");
                if child == 0 {
                    goes();
                }
                std::thread::sleep(std::time::Duration::from_millis(5));
                read();
                kill(child as _, SIGKILL);
                waitpid(child as _, std::ptr::null_mut(), 0);
            }
        },
        // Reads a file so many times by a link that it made to its own directory, while another thread, or a process that has
        // the same directory, goes back and forth between two. It says how often it read which one.
        "beside" => unsafe {
            let by = std::env::current_dir().unwrap();
            let (one, two, file) = (c(s(2)), c(s(3)), by.join("l").join(s(4)));
            let goes = |times: usize| {
                for _ in 0..times {
                    chdir(one.as_ptr());
                    chdir(two.as_ptr());
                }
            };
            let read = || {
                let mut said = std::collections::BTreeMap::new();
                // So many times, and on until it has met both places.
                let least: usize = s(5).parse().unwrap();
                for times in 1..=10_000 {
                    *said.entry(std::fs::read_to_string(&file).unwrap_or_else(|e| e.to_string())).or_insert(0) += 1;
                    if times >= least && said.len() > 1 {
                        break;
                    }
                }
                println!("{said:?}");
            };
            std::os::unix::fs::symlink("/proc/self/cwd", by.join("l")).unwrap();
            goes(1);
            if s(1) == "thread" {
                let ends = std::sync::atomic::AtomicBool::new(false);
                std::thread::scope(|t| {
                    t.spawn(|| {
                        while !ends.load(std::sync::atomic::Ordering::Relaxed) {
                            goes(1);
                        }
                    });
                    read();
                    ends.store(true, std::sync::atomic::Ordering::Relaxed);
                });
            } else {
                let child = must(syscall(SYS_clone, CLONE_FS | SIGCHLD, 0, 0, 0, 0), "clone");
                if child == 0 {
                    goes(200_000);
                    _exit(0);
                }
                read();
                kill(child, SIGKILL);
                waitpid(child, std::ptr::null_mut(), 0);
            }
            std::fs::remove_file(by.join("l")).unwrap();
        },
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
        // Its child reads what the kernel says of it.
        "child-reads" => {
            let at = format!("/proc/{}/{}", std::process::id(), s(1));
            println!("{}", Command::new("/bin/cat").arg(at).output().unwrap().stdout.len());
        }
        "own-reads" => {
            let id = std::process::id();
            let of = if s(1) == "task" { format!("{id}/task/{id}/{}", s(2)) } else { format!("{id}/{}", s(1)) };
            println!("{}", std::fs::read(format!("/proc/{of}")).unwrap().len());
        }
        // Its own memory is closed to other processes of the same user.
        "closed" => unsafe {
            prctl(PR_SET_DUMPABLE, 0);
            show(s(1));
        },
        // It makes a directory, and in it files whose names are not UTF-8.
        "own-ff" => {
            let named = |last: &[u8]| std::ffi::OsString::from_vec([s(1).as_bytes(), last].concat());
            std::fs::create_dir(s(1)).unwrap();
            std::fs::write(named(b"/\xff"), "mine").unwrap();
            std::fs::rename(named(b"/\xff"), named(b"/\xfe")).unwrap();
            println!(
                "{} {}",
                std::fs::read_to_string(named(b"/\xfe")).unwrap(),
                std::fs::read_dir(s(1)).unwrap().count()
            );
            std::fs::remove_dir_all(s(1)).unwrap();
        }
        // The same directory with a link in it that leads to such a name elsewhere.
        "own-link-ff" => {
            std::fs::create_dir(s(1)).unwrap();
            let link = format!("{}/link", s(1));
            let to = std::ffi::OsString::from_vec([s(2).as_bytes(), b"/\xff"].concat());
            std::os::unix::fs::symlink(to, &link).unwrap();
            println!("{}", std::fs::read_to_string(link).is_ok());
            std::fs::remove_dir_all(s(1)).unwrap();
        }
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
        // Listens to the first path, for all that there is or for changes alone, and looks at the file at the second in each way. Says what it
        // heard.
        "listens-to" => unsafe {
            let news = must(inotify_init1(IN_NONBLOCK).into(), "inotify_init1") as i32;
            let what = if s(1) == "all" { IN_ALL_EVENTS } else { IN_MODIFY | IN_ATTRIB | IN_CREATE | IN_DELETE };
            must(inotify_add_watch(news, c(s(2)).as_ptr(), what).into(), "inotify_add_watch");
            let (file, mut there) = (c(s(3)), std::mem::zeroed());
            stat(file.as_ptr(), &raw mut there);
            access(file.as_ptr(), R_OK);
            let held = open(file.as_ptr(), O_RDONLY);
            let mut text = [0u8; 4096];
            read(held, text.as_mut_ptr().cast(), 1);
            close(held);
            let dir = std::path::Path::new(s(3)).parent().unwrap();
            println!("{} names", std::fs::read_dir(dir).unwrap().count());
            stat(file.as_ptr(), &raw mut there);
            let (mut heard, mut at) = (vec![], 0);
            let size = read(news, text.as_mut_ptr().cast(), text.len()).max(0) as usize;
            while at < size {
                let one: inotify_event = std::ptr::read_unaligned(text.as_ptr().add(at).cast());
                heard.push(format!("{:x}", one.mask));
                at += size_of::<inotify_event>() + one.len as usize;
            }
            println!("{}", heard.join(" "));
        },
        "machine" => unsafe { changes_the_machine(s(1)) },
        // Asks for the routes, which are no interfaces.
        "netlink" | "netlink-list" | "netlink-option" | "netlink-connected" | "netlink-two" | "netlink-elsewhere" => unsafe {
            let s1 = socket(AF_NETLINK, SOCK_RAW, NETLINK_ROUTE);
            let mut head: nlmsghdr = std::mem::zeroed();
            head.nlmsg_len = 28;
            head.nlmsg_type = RTM_GETROUTE;
            head.nlmsg_flags = (NLM_F_REQUEST | NLM_F_DUMP) as u16;
            let mut request = [0u8; 28];
            std::ptr::copy_nonoverlapping((&raw const head).cast(), request.as_mut_ptr(), 16);
            let mut to: sockaddr_nl = std::mem::zeroed();
            to.nl_family = AF_NETLINK as _;
            if s(0) == "netlink-option" || s(0) == "netlink-connected" {
                // It asks for the interfaces as others do, and then for the routes with no address.
                let on = 1;
                let way = if s(0) == "netlink-option" {
                    setsockopt(s1, SOL_NETLINK, NETLINK_EXT_ACK, (&raw const on).cast(), 4)
                } else {
                    connect(s1, (&raw const to).cast(), 12)
                };
                println!("{way} {} {}", asks_over(s1, RTM_GETLINK, true), asks_over(s1, RTM_GETROUTE, false));
            } else if s(0) == "netlink-elsewhere" {
                // To itself and not to the kernel.
                bind(s1, (&raw const to).cast(), 12);
                to.nl_pid = getpid() as u32;
                *request.as_mut_ptr().add(4).cast::<u16>() = RTM_GETLINK;
                println!("{}", sendto(s1, request.as_ptr().cast(), 20, 0, (&raw const to).cast(), 12));
            } else if s(0) == "netlink-two" {
                // The interfaces, and behind that in the same message the routes.
                let mut two = [request, request].concat();
                *two.as_mut_ptr().add(4).cast::<u16>() = RTM_GETLINK;
                println!("{}", sendto(s1, two.as_ptr().cast(), 56, 0, (&raw const to).cast(), 12));
            } else if s(0) == "netlink" {
                println!("{}", sendto(s1, request.as_ptr().cast(), 28, 0, (&raw const to).cast(), 12));
            } else {
                let mut part = iovec { iov_base: request.as_mut_ptr().cast(), iov_len: 28 };
                let mut message: msghdr = std::mem::zeroed();
                (message.msg_iov, message.msg_iovlen) = (&raw mut part, 1);
                println!("{}", sendmsg(s1, &raw const message, 0));
            }
        },
        // With no address and nothing else: for the interfaces as musl does it, and for the routes as busybox and iproute2 do.
        "netlink-send" => unsafe {
            let over = socket(AF_NETLINK, SOCK_RAW, NETLINK_ROUTE);
            println!("{}", asks_over(over, if s(1) == "links" { RTM_GETLINK } else { RTM_GETROUTE }, false));
        },
        // Two sockets, and the question that the recorder knows goes over one of them alone.
        "netlink-other-one" => unsafe {
            let (one, other) =
                (socket(AF_NETLINK, SOCK_RAW, NETLINK_ROUTE), socket(AF_NETLINK, SOCK_RAW, NETLINK_ROUTE));
            println!("{} {}", asks_over(one, RTM_GETADDR, true), asks_over(other, RTM_GETROUTE, false));
        },
        // Another program gets the socket.
        "netlink-exec" => unsafe {
            let over = socket(AF_NETLINK, SOCK_RAW, NETLINK_ROUTE);
            asks_over(over, RTM_GETLINK, true);
            let (me, over) = (std::env::current_exe().unwrap(), over.to_string());
            panic!(
                "{}",
                std::os::unix::process::CommandExt::exec(std::process::Command::new(me).args(["netlink-over", &over]))
            );
        },
        "netlink-over" => unsafe { println!("{}", asks_over(s(1).parse().unwrap(), RTM_GETROUTE, false)) },
        "wireless" => unsafe {
            let mut of: ifreq = std::mem::zeroed();
            of.ifr_name[..2].copy_from_slice(&[b'l' as _, b'o' as _]);
            println!("{}", ioctl(socket(AF_INET, SOCK_DGRAM, 0), 0x8b01, &raw mut of));
        },
        "raw-socket" => unsafe { println!("{}", socket(AF_INET, SOCK_RAW | SOCK_CLOEXEC, IPPROTO_ICMP)) },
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
        "ended" => unsafe { ended(s(1) == "restart", s(2).parse().unwrap(), s(3)) },
        // Sets a handler that lets a signal end calls, once it is told to.
        "handles-when-told" => {
            println!("ready");
            let mut line = String::new();
            std::io::stdin().read_line(&mut line).unwrap();
            unsafe { handle(SIGUSR1, false) };
            println!("done");
            std::io::stdin().read_line(&mut line).unwrap();
        }
        // Has a handler for Ctrl-C, as each Python, and waits for the program that it starts.
        "waits" => unsafe {
            handle(SIGINT, false);
            println!("{}", Command::new(s(1)).args(&a[2..]).status().unwrap());
        },
        "loses" => unsafe { loses(s(1), s(2)) },
        "answers" => unsafe { by_another_thread(answers) },
        "writes" => unsafe { by_another_thread(writes) },
        "waits-for" => unsafe { waits(s(1), s(2)) },
        "moves" => unsafe { moves(s(1) == "restart") },
        "hears" => unsafe { hears(s(1)) },
        "looks-beside" => unsafe { looks_beside(s(1).parse().unwrap(), s(2) == "after") },
        // A unit that reads a file, gives it another name and takes that away, so many times.
        "links-often" => {
            let at = std::path::PathBuf::from(std::env::var_os("INCREMENTAL_MARK").expect("a mark"));
            let says = |word: &str| _ = at.join(word).join(s(1)).exists();
            let (file, other) = (s(2).to_owned(), format!("other-{}", s(1)));
            says("begin");
            for _ in 0..s(3).parse::<u32>().unwrap() {
                std::fs::read(&file).unwrap();
                std::fs::hard_link(&file, &other).unwrap();
                std::fs::read(&file).unwrap();
                std::fs::remove_file(&other).unwrap();
            }
            says("end");
        }
        // Ends while all its threads ask, so that their last calls are lost.
        "ends-asking" => {
            for _ in 0..std::env::args().nth(2).map_or(8, |threads| threads.parse().unwrap()) {
                std::thread::spawn(|| {
                    loop {
                        unsafe { access(c"/".as_ptr(), F_OK) };
                    }
                });
            }
            std::thread::sleep(std::time::Duration::from_millis(20));
            unsafe { _exit(0) }
        }
        // Loses calls that the kernel makes again, for so many milliseconds.
        "loses-for" => unsafe {
            handle(SIGALRM, true);
            setitimer_real(300);
            let until = std::time::Instant::now() + std::time::Duration::from_millis(s(1).parse().unwrap());
            while std::time::Instant::now() < until {
                access(c"/".as_ptr(), F_OK);
            }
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
        // Serves at a path and then calls itself by it. In between it waits until somebody has made a file.
        "unix-calls-itself" => {
            let at = s(1).to_owned();
            let server = std::os::unix::net::UnixListener::bind(&at).unwrap();
            waits_for_somebody();
            std::thread::spawn(move || server.accept().map(|(mut to, _)| to.write_all(b"A")));
            let mut said = [0];
            std::os::unix::net::UnixStream::connect(&at).unwrap().read_exact(&mut said).unwrap();
            println!("{}", said[0] as char);
        }
        // The path lies where the program itself may only write. The kernel can read it there.
        "by-write-only" => unsafe {
            let page = mmap(std::ptr::null_mut(), 4096, PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
            assert_ne!(page, MAP_FAILED);
            let name = c(s(1));
            std::ptr::copy_nonoverlapping(name.as_ptr(), page.cast(), name.as_bytes_with_nul().len());
            let mut file = std::fs::File::from_raw_fd(must(open(page.cast(), O_RDONLY) as _, "open"));
            let mut text = String::new();
            file.read_to_string(&mut text).unwrap();
            println!("{text}");
        },
        // What can be another thing for who is watched, each with what it gives.
        "gives-itself" => unsafe {
            handle(SIGALRM, false);
            println!("{}", ptrace(PTRACE_TRACEME, 0, 0, 0));
        },
        "own-strict-mode" => unsafe {
            println!("{}", prctl(PR_SET_SECCOMP, SECCOMP_MODE_STRICT));
            syscall(SYS_exit, 0);
        },
        "own-filter" | "own-filter-by-prctl" | "own-filter-that-refuses" | "own-listener" => unsafe {
            let one = |code: u32, k: u32, jf: u8| sock_filter { code: code as u16, jt: 0, jf, k };
            let action = match s(0) {
                "own-listener" => SECCOMP_RET_ALLOW,
                "own-filter-that-refuses" => SECCOMP_RET_ERRNO | EPERM as u32,
                _ => SECCOMP_RET_TRACE | 123,
            };
            let mut all = [
                one(BPF_LD | BPF_W | BPF_ABS, 0, 0),
                one(BPF_JMP | BPF_JEQ | BPF_K, SYS_access as u32, 1),
                one(BPF_RET | BPF_K, action, 0),
                one(BPF_RET | BPF_K, SECCOMP_RET_ALLOW, 0),
            ];
            let program = sock_fprog { len: all.len() as u16, filter: all.as_mut_ptr() };
            must(prctl(PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) as _, "prctl");
            let flags = if s(0) == "own-listener" { SECCOMP_FILTER_FLAG_NEW_LISTENER } else { 0 };
            let done = if s(0) == "own-filter-by-prctl" {
                prctl(PR_SET_SECCOMP, SECCOMP_MODE_FILTER, &raw const program).into()
            } else {
                syscall(SYS_seccomp, SECCOMP_SET_MODE_FILTER, flags, &raw const program)
            };
            println!("{} {}", done >= 0, syscall(SYS_access, c"input".as_ptr(), F_OK));
        },
        "untraced-child" => unsafe {
            let child = syscall(SYS_clone, CLONE_UNTRACED | SIGCHLD, 0, 0, 0, 0);
            if child == 0 {
                _exit(i32::from(std::fs::metadata("input").is_ok()));
            }
            let mut how = 0;
            waitpid(child as i32, &raw mut how, 0);
            println!("{}", WEXITSTATUS(how));
        },
        // Takes one byte from a descriptor that it was born with, by this call.
        "from-output" => unsafe {
            let (fd, mut said) = (s(1).parse().unwrap(), [0u8]);
            let (mut pipes, none) = ([0; 2], std::ptr::null_mut::<i64>());
            must(pipe(pipes.as_mut_ptr()) as _, "pipe");
            let is_direct = ["read", "vmsplice", "io_submit"].contains(&s(2));
            let done = match s(2) {
                "read" => read(fd, said.as_mut_ptr().cast(), 1),
                "tee" => tee(fd, pipes[1], 1, 0),
                "splice" => splice(fd, none, pipes[1], none, 1, 0),
                "vmsplice" => vmsplice(fd, &iovec { iov_base: said.as_mut_ptr().cast(), iov_len: 1 }, 1, 0),
                "io_submit" => {
                    let (mut of, mut done) = (0_u64, [0_u64; 4]);
                    must(syscall(SYS_io_setup, 1, &raw mut of), "io_setup");
                    // `struct iocb` as eight words: in the third what to do (0 reads) and with which descriptor, then where to, how much
                    // and from where.
                    let asks = [0, 0, (fd as u64) << 32, said.as_mut_ptr() as u64, 1, 0, 0, 0_u64];
                    let all = [&raw const asks];
                    must(syscall(SYS_io_submit, of, 1_i64, all.as_ptr()), "io_submit");
                    must(syscall(SYS_io_getevents, of, 1_i64, 1_i64, done.as_mut_ptr(), none), "io_getevents");
                    done[2] as isize
                }
                "sendfile" => sendfile(pipes[1], fd, none, 1),
                other => panic!("no such call: {other}"),
            };
            must(done as _, s(2));
            if !is_direct {
                must(read(pipes[0], said.as_mut_ptr().cast(), 1) as _, "read");
            }
            std::fs::write("said", said).unwrap();
        },
        // The kernel refuses to make what it asks for. Then somebody else makes that, or not, and it reads what is there.
        "is-refused" => unsafe {
            let (name, hidden) = (c(s(2)), hides(s(2)));
            let (done, error) = match s(1) {
                "open" => (open(hidden, O_RDWR | O_CREAT, 0o600), EFAULT),
                "open-new" => (open(hidden, O_RDWR | O_CREAT | O_EXCL, 0o600), EFAULT),
                "open-empty" => (creat(hidden, 0o600), EFAULT),
                "mkdir" => (mkdir(hidden, 0o700), EFAULT),
                "takes-away" => {
                    must(unlink(name.as_ptr()) as _, "unlink");
                    (open(hidden, O_RDWR | O_CREAT, 0o600), EFAULT)
                }
                "no-descriptor" => {
                    let next = must(dup(0) as _, "dup");
                    close(next);
                    let mut had: rlimit = std::mem::zeroed();
                    getrlimit(RLIMIT_NOFILE, &raw mut had);
                    setrlimit(RLIMIT_NOFILE, &rlimit { rlim_cur: next as _, ..had });
                    let done = open(name.as_ptr(), O_RDWR | O_CREAT, 0o600);
                    let error = *__errno_location();
                    setrlimit(RLIMIT_NOFILE, &raw const had);
                    *__errno_location() = error;
                    (done, EMFILE)
                }
                other => panic!("no such way: {other}"),
            };
            assert_eq!((done, *__errno_location()), (-1, error), "{}", s(1));
            waits_for_somebody();
            println!("{}", std::fs::read_to_string(s(3)).unwrap_or_else(|_| "nothing".to_owned()));
        },
        // The same for forty files, and four threads ask for each of them at once.
        "are-refused" => unsafe {
            let names: Vec<_> = (0..40).map(|at| format!("n{at}")).collect();
            for name in &names {
                let (hidden, all_are_there) = (hides(name) as usize, std::sync::Barrier::new(4));
                let asks = || {
                    all_are_there.wait();
                    let done = open(hidden as *const c_char, O_RDWR | O_CREAT, 0o600);
                    assert_eq!((done, *__errno_location()), (-1, EFAULT));
                };
                std::thread::scope(|scope| (0..4).for_each(|_| _ = scope.spawn(asks)));
            }
            waits_for_somebody();
            let said = names.iter().map(|name| std::fs::read_to_string(name).unwrap_or_else(|_| "-".to_owned()));
            println!("{}", said.collect::<String>());
        },
        // Moves a directory of its own to where the kernel does not put it, and reads what is there.
        "does-not-move" => {
            std::fs::create_dir("own").unwrap();
            std::fs::write(format!("own/{}", s(2)), "own").unwrap();
            println!("{:?}", std::fs::rename("own", s(1)).map_err(|error| error.raw_os_error()));
            println!("{}", std::fs::read_to_string(format!("{}/{}", s(1), s(2))).unwrap());
        }
        // The kernel refuses a call that was to change a file, and later the program reads that. With `before` it has read it once already and kept
        // it open.
        "holds" => unsafe {
            let hidden = hides("full/x");
            let opens = || must(open(c"full/x".as_ptr(), O_RDONLY) as _, "open");
            let reads = |held| {
                let mut text = [0u8; 9];
                let got = must(pread(held, text.as_mut_ptr().cast(), text.len(), 0) as _, "pread");
                print!("{}", String::from_utf8_lossy(&text[..got as usize]));
            };
            let held = (s(2) == "before").then(opens);
            held.into_iter().for_each(reads);
            std::fs::write("own", "own").unwrap();
            std::fs::create_dir("owndir").unwrap();
            let (done, error) = match s(1) {
                "nothing" => (-1, 0),
                "unlink" => (unlink(hidden), EFAULT),
                "away" => (rename(hidden, c"other".as_ptr()), EFAULT),
                "over" => (rename(c"own".as_ptr(), hidden), EFAULT),
                "directory" => (rename(c"owndir".as_ptr(), c"full".as_ptr()), ENOTEMPTY),
                "write" => (open(hidden, O_RDWR), EFAULT),
                "empty" => (open(hidden, O_WRONLY | O_CREAT | O_TRUNC, 0o644), EFAULT),
                "cut" => (truncate(hidden, 0), EFAULT),
                "mode" => (chmod(hidden, 0o755), EFAULT),
                "times" => (utimes(hidden, std::ptr::null()), EFAULT),
                other => panic!("no such call: {other}"),
            };
            assert!(done == -1 && (error == 0 || *__errno_location() == error), "{}", s(1));
            waits_for_somebody();
            reads(held.unwrap_or_else(opens));
            print!("{}", std::fs::read_to_string("full/x").unwrap());
        },
        // Opens what it is told to open, as somebody's terminal, and reads a line there.
        "reads-a-line" => unsafe {
            let fd = must(open(c(s(1)).as_ptr(), O_RDONLY | O_NOCTTY) as _, "open");
            let mut line = [0u8; 80];
            let got = must(read(fd, line.as_mut_ptr().cast(), line.len()) as _, "read");
            println!("{}", String::from_utf8_lossy(&line[..got as usize]).trim());
        },
        "unix-by-fd" => unsafe {
            let dir = must(open(c(s(1)).as_ptr(), O_PATH) as _, "open");
            let path = format!("/proc/self/fd/{dir}/{}", s(2));
            println!("{:?}", std::os::unix::net::UnixStream::connect(path).map(drop));
        },
        "bind" => println!("{:?}", std::net::TcpListener::bind(s(1)).map(drop)),
        // One server after the other on one port, while a signal comes all the time.
        "bind-often" => unsafe {
            extern "C" fn nothing(_: i32) {}
            let mut action: sigaction = std::mem::zeroed();
            action.sa_sigaction = nothing as extern "C" fn(i32) as usize;
            action.sa_flags = if s(3) == "again" { SA_RESTART } else { 0 };
            sigaction(SIGALRM, &raw const action, std::ptr::null_mut());
            let often = timeval { tv_sec: 0, tv_usec: 2000 };
            let often = itimerval { it_interval: often, it_value: often };
            syscall(SYS_setitimer, ITIMER_REAL, &raw const often, 0);
            let at: std::net::SocketAddrV4 = s(1).parse().unwrap();
            let mut to: sockaddr_in = std::mem::zeroed();
            (to.sin_family, to.sin_port) = (AF_INET as _, at.port().to_be());
            to.sin_addr.s_addr = u32::from_ne_bytes(at.ip().octets());
            let mut refused = std::collections::BTreeMap::new();
            for _ in 0..s(2).parse().unwrap() {
                let one = std::os::fd::OwnedFd::from_raw_fd(socket(AF_INET, SOCK_STREAM, 0));
                if bind(one.as_raw_fd(), (&raw const to).cast(), size_of::<sockaddr_in>() as _) != 0 {
                    *refused.entry(std::io::Error::last_os_error().raw_os_error()).or_insert(0) += 1;
                }
            }
            println!("refused: {refused:?}");
        },
        // A handler without SA_RESTART comes at one moment or another, and then or before it asks for the address.
        "bind-handled" => {
            let handles = || unsafe {
                extern "C" fn nothing(_: i32) {}
                let mut action: sigaction = std::mem::zeroed();
                action.sa_sigaction = nothing as extern "C" fn(i32) as usize;
                assert_eq!(sigaction(SIGUSR1, &raw const action, std::ptr::null_mut()), 0);
            };
            let at = s(2).to_owned();
            let asks = move || println!("{:?}", std::net::TcpListener::bind(&at).map(drop));
            match s(1) {
                "before" => {
                    handles();
                    asks();
                }
                "after" => {
                    asks();
                    handles();
                    asks();
                }
                "in a new thread" => {
                    handles();
                    std::thread::spawn(asks).join().unwrap();
                }
                "in an old thread" => {
                    let (go, goes) = std::sync::mpsc::channel();
                    let old = std::thread::spawn(move || {
                        goes.recv().unwrap();
                        asks();
                    });
                    handles();
                    go.send(()).unwrap();
                    old.join().unwrap();
                }
                "in a child" => unsafe {
                    handles();
                    let child = fork();
                    if child == 0 {
                        asks();
                        _exit(0);
                    }
                    waitpid(child, std::ptr::null_mut(), 0);
                },
                "meanwhile" => {
                    let old = std::thread::spawn(move || (0..400).for_each(|_| asks()));
                    std::thread::sleep(std::time::Duration::from_micros(s(3).parse().unwrap()));
                    handles();
                    while !old.is_finished() {
                        unsafe { pthread_kill(std::os::unix::thread::JoinHandleExt::as_pthread_t(&old), SIGUSR1) };
                        std::thread::sleep(std::time::Duration::from_micros(300));
                    }
                    old.join().unwrap();
                }
                how => panic!("{how}"),
            }
        }
        // It has the address, and so has somebody else who listens before it does.
        "listen-late" => unsafe {
            let (one, on) = (socket(AF_INET, SOCK_STREAM, 0), 1);
            setsockopt(one, SOL_SOCKET, SO_REUSEADDR, (&raw const on).cast(), 4);
            let mut at: sockaddr_in = std::mem::zeroed();
            (at.sin_family, at.sin_port) = (AF_INET as _, s(1).parse::<u16>().unwrap().to_be());
            at.sin_addr.s_addr = u32::from_ne_bytes([127, 0, 0, 1]);
            must(bind(one, (&raw const at).cast(), size_of::<sockaddr_in>() as _) as _, "bind");
            std::fs::write("bound", "").unwrap();
            while !std::path::Path::new("listens").exists() {
                std::thread::sleep(std::time::Duration::from_millis(1));
            }
            println!("{} {}", listen(one, 1), std::io::Error::last_os_error());
        },
        // Its own child asks for the address, and it traces that one.
        "bind-traced" => unsafe {
            let (mut ready, mut go) = ([0; 2], [0; 2]);
            assert_eq!((pipe(ready.as_mut_ptr()), pipe(go.as_mut_ptr())), (0, 0));
            let child = fork();
            if child == 0 {
                write(ready[1], c"r".as_ptr().cast(), 1);
                read(go[0], ready.as_mut_ptr().cast(), 1);
                // It ends at once, before anybody could look what became of it.
                _exit(i32::from(std::net::UdpSocket::bind(s(1)).is_err()));
            }
            read(ready[0], ready.as_mut_ptr().cast(), 1);
            println!("traced: {}", ptrace(PTRACE_SEIZE, child, 0, 0) == 0);
            write(go[1], c"g".as_ptr().cast(), 1);
            let mut ended = 0;
            waitpid(child, &raw mut ended, 0);
            println!("{}", if ended == 0 { "Ok" } else { "refused" });
        },
        // It has the first address itself, and asks for the second one.
        "bind-twice" => {
            let _held = std::net::TcpListener::bind(s(1)).unwrap();
            println!("{:?}", std::net::TcpListener::bind(s(2)).map(drop));
        }
        "bind-twice-udp" => {
            let _held = std::net::UdpSocket::bind(s(1)).unwrap();
            println!("{:?}", std::net::UdpSocket::bind(s(2)).map(drop));
        }
        // Two sockets that share a port, both before one listens.
        "bind-shared" => unsafe {
            let mut at: sockaddr_in = std::mem::zeroed();
            (at.sin_family, at.sin_port) = (AF_INET as _, s(1).parse::<u16>().unwrap().to_be());
            for _ in 0..2 {
                let (one, on) = (socket(AF_INET, SOCK_STREAM, 0), 1);
                setsockopt(one, SOL_SOCKET, SO_REUSEPORT, (&raw const on).cast(), 4);
                println!("Ok {}", must(bind(one, (&raw const at).cast(), size_of::<sockaddr_in>() as _) as _, "bind"));
            }
        },
        // Word by word: a server of its own, over TCP or UDP, or a socket that listens without an address; a call to an
        // address; the interfaces; and time for somebody else to change them. It says which error it gets each time.
        "net" => {
            let mut held: Vec<std::os::fd::OwnedFd> = Vec::new();
            for word in &a[1..] {
                let (what, to) = word.split_once('=').unwrap_or((word.as_str(), ""));
                let got = match what {
                    "tcp" => std::net::TcpListener::bind(to).map(|one| held.push(one.into())),
                    "udp" => std::net::UdpSocket::bind(to).map(|one| held.push(one.into())),
                    "listen" => unsafe {
                        held.push(std::os::fd::OwnedFd::from_raw_fd(socket(AF_INET, SOCK_STREAM, 0)));
                        if listen(held[held.len() - 1].as_raw_fd(), 1) == 0 {
                            Ok(())
                        } else {
                            Err(std::io::Error::last_os_error())
                        }
                    },
                    // A server for IPv6 alone.
                    "six" => unsafe {
                        let one = std::os::fd::OwnedFd::from_raw_fd(socket(AF_INET6, SOCK_STREAM, 0));
                        let (on, mut at): (i32, sockaddr_in6) = (1, std::mem::zeroed());
                        must(
                            setsockopt(one.as_raw_fd(), IPPROTO_IPV6, IPV6_V6ONLY, (&raw const on).cast(), 4) as _,
                            "six",
                        );
                        (at.sin6_family, at.sin6_port) = (AF_INET6 as _, to.parse::<u16>().unwrap().to_be());
                        must(bind(one.as_raw_fd(), (&raw const at).cast(), size_of_val(&at) as _) as _, "bind");
                        must(listen(one.as_raw_fd(), 1) as _, "listen");
                        held.push(one);
                        Ok(())
                    },
                    "to" => std::net::TcpStream::connect(to).map(drop),
                    // Over UDP, from a socket that the kernel gives a port: connect, or send there.
                    "uto" | "usend" => {
                        let to: std::net::SocketAddr = to.parse().unwrap();
                        let one = std::net::UdpSocket::bind(if to.is_ipv4() { "0.0.0.0:0" } else { "[::]:0" }).unwrap();
                        if what == "uto" { one.connect(to) } else { one.send_to(b"x", to).map(drop) }
                    }
                    "close" => {
                        held.clear();
                        Ok(())
                    }
                    "asks" => unsafe {
                        let mut first: *mut ifaddrs = std::ptr::null_mut();
                        must(getifaddrs(&raw mut first) as _, "getifaddrs");
                        Ok(())
                    },
                    "waits" => {
                        std::fs::write("waits", "").unwrap();
                        std::thread::sleep(std::time::Duration::from_millis(1500));
                        Ok(())
                    }
                    word => panic!("{word}?"),
                };
                print!("{} ", got.map_or_else(|error| error.raw_os_error().unwrap(), |()| 0));
            }
        }
        "bind-udp" => println!("{:?}", std::net::UdpSocket::bind(s(1)).map(drop)),
        // `-again`: its own server there has closed before, and whoever has the address now is a stranger.
        "again" => {
            drop(std::net::TcpListener::bind(s(1)).unwrap());
            println!("{:?}", std::net::TcpStream::connect(s(1)).map(drop));
        }
        "again-udp" => {
            drop(std::net::UdpSocket::bind(s(1)).unwrap());
            println!("{:?}", std::net::UdpSocket::bind("127.0.0.1:0").unwrap().send_to(b"x", s(1)));
        }
        "bind-abstract" | "again-abstract" => {
            use std::os::linux::net::SocketAddrExt;
            use std::os::unix::net::{SocketAddr, UnixListener, UnixStream};
            let at = SocketAddr::from_abstract_name(s(1)).unwrap();
            let bound = UnixListener::bind_addr(&at).map(drop);
            println!("{:?}", if s(0) == "bind-abstract" { bound } else { UnixStream::connect_addr(&at).map(drop) });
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
        "own-priority" => println!("{}", own_priority(s(1))),
        // Not a priority, which is another process's also where it is the work's own (`own-priority`).
        "probe-own" => {
            let mut child = Command::new("/bin/sleep").arg("5").spawn().unwrap();
            for what in ["getpgid", "getsid", "prlimit", "sched_getaffinity", "capget", "tkill"] {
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
        // To a process of its own, which has ended by then.
        "sends" => unsafe {
            let to = fork();
            if to == 0 {
                loop {
                    pause();
                }
            }
            // Who sent it, which the kernel wants to know: `si_signo`, `si_errno` and `si_code` come first.
            let mut about = [0i32; 32];
            (about[0], about[2]) = (SIGSEGV, SI_QUEUE);
            let about = about.as_ptr();
            let sent = match s(1) {
                "kill" => syscall(SYS_kill, to, SIGSEGV),
                "tkill" => syscall(SYS_tkill, to, SIGSEGV),
                "tgkill" => syscall(SYS_tgkill, to, to, SIGSEGV),
                "rt_sigqueueinfo" => syscall(SYS_rt_sigqueueinfo, to, SIGSEGV, about),
                "rt_tgsigqueueinfo" => syscall(SYS_rt_tgsigqueueinfo, to, to, SIGSEGV, about),
                "pidfd_send_signal" => syscall(SYS_pidfd_send_signal, syscall(SYS_pidfd_open, to, 0), SIGSEGV, 0, 0),
                other => panic!("odd: no way to send a signal named {other}"),
            };
            println!("{sent}");
            kill(to, SIGKILL);
            wait(std::ptr::null_mut());
        },
        "shm" => unsafe { println!("{}", shmget(0x6f6273, 4096, 0)) },
        "raw" => raw(s(1), s(2), s(3), false),
        "holds-directory" => holds_directory(s(1), s(2)),
        "meets" => meets(s(1), s(2), s(3).parse().unwrap()),
        // Holds a file, so that another thread waits to open it. Then it gives the file another name and lets go of it.
        "leases" => unsafe {
            let (file, to) = (c(s(1)), c(s(2)));
            let mut signals: sigset_t = std::mem::zeroed();
            sigaddset(&raw mut signals, SIGIO); // comes when somebody waits for the file
            pthread_sigmask(SIG_BLOCK, &raw const signals, std::ptr::null_mut());
            let held = must(open(file.as_ptr(), O_RDONLY) as _, "open");
            must(fcntl(held, F_SETLEASE, F_WRLCK) as _, "to hold the file");
            std::thread::scope(|threads| {
                threads.spawn(|| must(open(file.as_ptr(), O_RDONLY) as _, "open what is held"));
                let mut came = 0;
                sigwait(&raw const signals, &raw mut came);
                must(rename(file.as_ptr(), to.as_ptr()) as _, "rename");
                must(fcntl(held, F_SETLEASE, F_UNLCK) as _, "to let go of the file");
            });
        },
        "tries" => raw(s(1), s(2), s(3), true),
        // Opens a path with these flags.
        "opens" => {
            let at = c(s(2));
            let opened = unsafe { open(at.as_ptr(), s(1).parse().unwrap(), 0o644) };
            println!("{}", if opened < 0 { std::io::Error::last_os_error().to_string() } else { "opened".to_owned() });
        }
        // The names in a directory, or why it does not get them.
        "names" => println!("{:?}", std::fs::read_dir(s(1)).map(|all| all.count())),
        // A server at this address, in a line of its own since an address is short.
        "serves" => println!("{:?}", std::os::unix::net::UnixListener::bind(s(1)).map(drop)),
        // Asks by this call whether it may do this with a path.
        "may" => unsafe {
            let (at, how) = (c(s(3)), s(2).parse::<c_int>().unwrap());
            println!(
                "{}",
                match s(1) {
                    "access" => syscall(SYS_access, at.as_ptr(), how),
                    "faccessat" => syscall(SYS_faccessat, AT_FDCWD, at.as_ptr(), how),
                    _ => syscall(SYS_faccessat2, AT_FDCWD, at.as_ptr(), how, AT_EACCESS),
                }
            );
        },
        // The kernel refuses each of these here. What counts is that the recorder sees that it was tried.
        "try" => unsafe {
            let call = match s(1) {
                "mount" => SYS_mount,
                "umount2" => SYS_umount2,
                "pivot_root" => SYS_pivot_root,
                "move_mount" => SYS_move_mount,
                "fsmount" => SYS_fsmount,
                "open_tree" => SYS_open_tree,
                "mount_setattr" => SYS_mount_setattr,
                "fspick" => SYS_fspick,
                "setns" => SYS_setns,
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
            must(unshare(CLONE_NEWUSER) as _, "unshare");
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
        "world" => unsafe { world(s(1), s(2).parse().unwrap_or(0)) },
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
                (0..8).map(|k| Command::new(&own).args(["many-one", s(1), &k.to_string()]).spawn().unwrap()).collect();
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
