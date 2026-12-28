//! A toy worker for the tests of the marks: it does one unit at a time in one process, and says where each begins and
//! ends by looking at the path that the engine gave it.
//!
//! It takes one order a line and answers `ok` a line. Nothing of the recorder is in it: a worker in any language does the
//! same with the calls that its own standard library has.

use std::io::{BufRead, Write};
use std::os::fd::AsRawFd;
use std::path::{Path, PathBuf};

/// The name of a unit in a mark: every byte outside `A-Z a-z 0-9 . _ -` written `%XX` in upper-case hex.
fn name(unit: &str) -> String {
    let mut name = String::with_capacity(unit.len());
    for byte in unit.bytes() {
        match byte {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'.' | b'_' | b'-' => name.push(char::from(byte)),
            _ => name.push_str(&format!("%{byte:02X}")),
        }
    }
    name
}

/// Looks at the mark. Nothing is there, and that is right: the look is the message.
fn mark(mark: &Path, word: &str, unit: &str) {
    let at: PathBuf = mark.join(word).join(name(unit));
    let _ = std::fs::symlink_metadata(&at);
}

fn read(path: &str) -> usize {
    std::fs::read(path).map(|bytes| bytes.len()).unwrap_or(0)
}

/// Sends a file to a socket of this process, where it stays, and closes it.
fn send(path: &str) {
    let file = std::fs::File::open(path).expect("a file");
    let (to, from) = std::os::unix::net::UnixStream::pair().expect("a pair of sockets");
    let mut part = libc::iovec { iov_base: c"x".as_ptr() as _, iov_len: 1 };
    // The length, the level and the kind, and then the descriptor.
    let mut head = [20u64, 0, 0];
    head[1] = u64::from(libc::SOL_SOCKET.cast_unsigned()) | u64::from(libc::SCM_RIGHTS.cast_unsigned()) << 32;
    head[2] = u64::from(file.as_raw_fd().cast_unsigned());
    let mut message: libc::msghdr = unsafe { std::mem::zeroed() };
    (message.msg_iov, message.msg_iovlen) = (&raw mut part, 1);
    (message.msg_control, message.msg_controllen) = (head.as_mut_ptr().cast(), 24);
    assert_eq!(unsafe { libc::sendmsg(to.as_raw_fd(), &raw const message, 0) }, 1);
    std::mem::forget((to, from));
}

/// Starts a process that keeps a file open and whose parent has ended. Gives its number, and what ends when it does. It makes a
/// first call while it still has its parent.
fn orphan(path: &str) -> (i32, std::io::PipeReader) {
    let (mut from, to) = std::io::pipe().expect("a pipe");
    let path = std::ffi::CString::new(path).expect("a path");
    let child = unsafe { libc::fork() };
    if child == 0 {
        unsafe {
            let parent = libc::getpid();
            let (mut called, call) = std::io::pipe().expect("a pipe");
            if libc::fork() == 0 {
                let pid = libc::getpid();
                libc::access(path.as_ptr(), libc::F_OK);
                libc::write(call.as_raw_fd(), c"x".as_ptr().cast(), 1);
                while libc::getppid() == parent {
                    libc::usleep(1000);
                }
                libc::open(path.as_ptr(), libc::O_RDONLY);
                libc::write(to.as_raw_fd(), (&raw const pid).cast(), 4);
                loop {
                    libc::pause();
                }
            }
            std::io::Read::read_exact(&mut called, &mut [0]).expect("its first call");
            libc::_exit(0);
        }
    }
    unsafe { libc::waitpid(child, std::ptr::null_mut(), 0) };
    drop(to);
    let mut pid = [0; 4];
    std::io::Read::read_exact(&mut from, &mut pid).expect("its number");
    (i32::from_ne_bytes(pid), from)
}

/// Opens each file of a directory in a thread of its own, one short moment after the other, and makes the look in the middle of
/// that. Each thread reads its file only after the look.
fn race(dir: &str, look: &(dyn Fn() + Sync)) {
    let files: Vec<_> = std::fs::read_dir(dir).expect("a directory").map(|entry| entry.unwrap().path()).collect();
    let step = std::time::Duration::from_micros(30);
    let begin = std::time::Instant::now() + std::time::Duration::from_millis(5);
    let wait = |until| while std::time::Instant::now() < until {};
    let looked = std::sync::Barrier::new(files.len() + 1);
    let looked = &looked;
    std::thread::scope(|scope| {
        for (at, file) in (0..).zip(&files) {
            scope.spawn(move || {
                wait(begin + step * at);
                let mut file = std::fs::File::open(file).expect("a file");
                looked.wait();
                std::io::Read::read_to_end(&mut file, &mut Vec::new()).expect("its content");
            });
        }
        wait(begin + step * files.len() as u32 / 2);
        look();
        looked.wait();
    });
}

fn main() {
    let mark_at = std::env::var_os("INCREMENTAL_MARK").map(PathBuf::from);
    let mut over: Vec<std::process::Child> = Vec::new();
    let mut threads: Vec<std::thread::JoinHandle<()>> = Vec::new();
    let mut servers = Vec::new();
    let mut held: Vec<std::fs::File> = Vec::new();
    let mut helper: Option<std::process::Child> = None;
    let mut lost = None;
    if std::env::args().nth(1).as_deref() == Some("again") {
        println!("ok");
    }
    for line in std::io::stdin().lock().lines() {
        let line = line.expect("an order");
        let mut words = line.split_whitespace();
        let (order, what) = (words.next().unwrap_or(""), words.next().unwrap_or("").to_owned());
        match order {
            "begin" | "ready" | "end" => {
                if let Some(at) = &mark_at {
                    mark(at, order, &what);
                }
            }
            "read" => drop(read(&what)),
            // Opens a file and keeps it open.
            "hold" => held.push(std::fs::File::open(&what).expect("a file")),
            "let-go" => held.clear(),
            // Other ways to hold one. It is closed here, and its content can still be had with no call that names it.
            "map" => {
                let file = std::fs::File::open(&what).expect("a file");
                let (read, own) = (libc::PROT_READ, libc::MAP_PRIVATE);
                let at = unsafe { libc::mmap(std::ptr::null_mut(), 1, read, own, file.as_raw_fd(), 0) };
                assert_ne!(at, libc::MAP_FAILED);
            }
            "send" => send(&what),
            "orphan" => lost = Some(orphan(&what)),
            "orphan-ends" => {
                let (pid, mut from) = lost.take().expect("an orphan");
                assert_eq!(unsafe { libc::kill(pid, libc::SIGKILL) }, 0);
                std::io::Read::read_to_end(&mut from, &mut Vec::new()).expect("its end");
                // Its files are closed a moment before it has ended.
                let stat = || std::fs::read_to_string(format!("/proc/{pid}/stat")).unwrap_or_default();
                while !stat().is_empty() && !stat().contains(") Z ") {
                    std::thread::yield_now();
                }
            }
            // A thread with a table of descriptors of its own.
            "apart" => {
                let (say, said) = std::sync::mpsc::channel();
                std::thread::spawn(move || {
                    // Not `unshare`: a container can refuse that one. It closes nothing, since no descriptor has this number.
                    let (none, own) = (libc::c_int::MAX, libc::CLOSE_RANGE_UNSHARE);
                    assert_eq!(unsafe { libc::syscall(libc::SYS_close_range, none, none, own) }, 0);
                    let file = std::fs::File::open(&what).expect("a file");
                    say.send(()).expect("somebody waits");
                    loop {
                        std::thread::park();
                        drop(file.metadata());
                    }
                });
                said.recv().expect("it has the file");
            }
            "race" => {
                let at = mark_at.as_ref().expect("a mark");
                race("race", &|| mark(at, "ready", &what));
            }
            "run" => {
                let mut program = std::process::Command::new(&what);
                program.stdin(std::process::Stdio::null()).status().expect("a program");
            }
            // The same program once more in this very process. It answers in the place of this one.
            "again" => {
                let mut program = std::process::Command::new(&what);
                panic!("{what}: {}", std::os::unix::process::CommandExt::exec(program.arg("again")));
            }
            // A process below this one does the unit, and ends it at the next `ask`.
            "begins" => {
                let line = format!(
                    "test -e $INCREMENTAL_MARK/begin/{what}; read kept < a.txt; echo; read end; \
                     test -e $INCREMENTAL_MARK/end/{what}; echo; read end"
                );
                let mut started = std::process::Command::new("/bin/sh");
                let started = started
                    .args(["-c", &line])
                    .stdin(std::process::Stdio::piped())
                    .stdout(std::process::Stdio::piped());
                let mut started = started.spawn().expect("a helper");
                let from = started.stdout.as_mut().expect("its output");
                std::io::Read::read_exact(from, &mut [0u8; 1]).expect("its word that it began");
                helper = Some(started);
            }
            // A process that is only forked tries to become a program that the kernel refuses, and then does this unit itself.
            "refused" => {
                let child = unsafe { libc::fork() };
                if child == 0 {
                    let none = c"none".as_ptr();
                    unsafe { libc::execv(none, [none, std::ptr::null()].as_ptr()) };
                    if let Some(at) = &mark_at {
                        mark(at, "begin", &what);
                        read("b.txt");
                        mark(at, "end", &what);
                    }
                    unsafe { libc::_exit(0) };
                }
                unsafe { libc::waitpid(child, std::ptr::null_mut(), 0) };
            }
            // A process that answers over a pipe, with what it read when it was asked first.
            "helper" => {
                let line = "while read what; do test -n \"$kept\" || read kept < $what; echo $kept; done";
                let mut started = std::process::Command::new("/bin/sh");
                let started =
                    started.args(["-c", line]).stdin(std::process::Stdio::piped()).stdout(std::process::Stdio::piped());
                helper = Some(started.spawn().expect("a helper"));
            }
            // The same, but it reads each file that it is asked for.
            "reader" => {
                let line = "while read what; do read one < $what; echo $one; done";
                let mut started = std::process::Command::new("/bin/sh");
                let started =
                    started.args(["-c", line]).stdin(std::process::Stdio::piped()).stdout(std::process::Stdio::piped());
                helper = Some(started.spawn().expect("a helper"));
            }
            // A program that answers at each `ask`.
            "starts" => {
                let mut started = std::process::Command::new(&what);
                let started =
                    started.args(words).stdin(std::process::Stdio::piped()).stdout(std::process::Stdio::piped());
                helper = Some(started.spawn().expect("a helper"));
            }
            // A program that forks a process and ends. That one answers at the next `ask`.
            "leaves" => {
                let mut started = std::process::Command::new(&what);
                let started =
                    started.args(words).stdin(std::process::Stdio::piped()).stdout(std::process::Stdio::piped());
                let started = started.spawn().expect("a helper");
                // Not `Child::wait`, which would close its input.
                unsafe { libc::waitpid(started.id().cast_signed(), std::ptr::null_mut(), 0) };
                helper = Some(started);
            }
            "ask" => {
                let one = helper.as_mut().expect("a helper");
                // At once, since the helper takes what it reads for a whole line.
                let line = format!("{what}\n");
                one.stdin.as_mut().expect("its input").write_all(line.as_bytes()).expect("the helper takes it");
                let mut said = [0u8; 1];
                while said != *b"\n" {
                    std::io::Read::read_exact(one.stdout.as_mut().expect("its output"), &mut said).expect("an answer");
                }
            }
            // Asks the helper, which ends without an answer. No call of this stops.
            "ask-the-last" => {
                let one = helper.as_mut().expect("a helper");
                // At once, since the helper takes what it reads for a whole line.
                let line = format!("{what}\n");
                one.stdin.as_mut().expect("its input").write_all(line.as_bytes()).expect("the helper takes it");
                let left = std::io::Read::read_to_end(one.stdout.as_mut().expect("its output"), &mut Vec::new());
                assert_eq!(left.expect("its end"), 0);
                // It closes its output a moment before it has ended.
                std::thread::sleep(std::time::Duration::from_millis(5));
            }
            "lock" => drop(std::fs::File::open(&what).expect("a file").try_lock()),
            "serve" => {
                let server = std::os::unix::net::UnixListener::bind(&what).expect("an address");
                servers.push(server.try_clone().expect("the same server"));
                std::thread::spawn(move || while server.accept().is_ok() {});
            }
            "call" => drop(std::os::unix::net::UnixStream::connect(&what).expect("a server")),
            "dir" => std::fs::create_dir(&what).expect("a directory"),
            // Asks the machine for its processors.
            "cpus" => {
                let mut cpus: libc::cpu_set_t = unsafe { std::mem::zeroed() };
                assert_eq!(unsafe { libc::sched_getaffinity(0, size_of::<libc::cpu_set_t>(), &raw mut cpus) }, 0);
            }
            "list" => drop(std::fs::read_dir(&what).expect("a directory").count()),
            "take" => std::fs::remove_file(&what).expect("a file"),
            "make" => std::fs::write(&what, "made\n").expect("a file"),
            // A process that the unit starts and that is still running when the unit ends.
            "child" => {
                let line = format!("sleep 0.3; cat {what} > /dev/null");
                let child = std::process::Command::new("/bin/sh").arg("-c").arg(line).spawn();
                over.extend(child);
            }
            // A thread that goes on after the end mark.
            "thread" => threads.push(std::thread::spawn(move || {
                std::thread::sleep(std::time::Duration::from_millis(300));
                read(&what);
            })),
            "wait" => {
                std::thread::sleep(std::time::Duration::from_millis(500));
                over.iter_mut().for_each(|child| drop(child.wait()));
                threads.drain(..).for_each(|thread| drop(thread.join()));
            }
            "" => continue,
            other => panic!("the toy worker does not know the order {other}"),
        }
        println!("ok");
        std::io::stdout().flush().expect("its answer");
    }
}
