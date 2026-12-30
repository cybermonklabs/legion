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

/// Starts a process that opens a file once its parent has ended, and gives its number once it has.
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

/// Sends a file over a socket. Then only the message holds it.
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

fn main() {
    let mark_at = std::env::var_os("INCREMENTAL_MARK").map(PathBuf::from);
    let mut over: Vec<std::process::Child> = Vec::new();
    let mut threads: Vec<std::thread::JoinHandle<()>> = Vec::new();
    let mut servers = Vec::new();
    let mut held: Vec<std::fs::File> = Vec::new();
    let mut drawn: Option<*mut u8> = None;
    let mut helper: Option<std::process::Child> = None;
    let mut lost: Option<(i32, std::io::PipeReader)> = None;
    let mut beside: Option<(i32, std::io::PipeWriter)> = None;
    let mut listening: Option<(i32, std::io::PipeWriter)> = None;
    let mut calling: Option<(i32, std::io::PipeWriter)> = None;
    if std::env::args().nth(1).as_deref() == Some("again") {
        println!("ok");
    }
    for line in std::io::stdin().lock().lines() {
        let line = line.expect("an order");
        let mut words = line.split_whitespace();
        let (order, what) = (words.next().unwrap_or(""), words.next().unwrap_or("").to_owned());
        let piped = || std::process::Stdio::piped();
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
            // The same for writing too, and a write there with no call that names the file.
            "keep" => held.push(std::fs::File::options().read(true).write(true).open(&what).expect("a file")),
            "write" => {
                let file = held.last().expect("a file that is kept");
                std::os::unix::fs::FileExt::write_all_at(file, b"late", 0).expect("a write");
            }
            // Maps a file for writing, closes it and writes its first letter. The next time it only writes another one there.
            "draw" => {
                let at = *drawn.get_or_insert_with(|| {
                    let file = std::fs::File::options().read(true).write(true).open(&what).expect("a file");
                    let (both, shared) = (libc::PROT_READ | libc::PROT_WRITE, libc::MAP_SHARED);
                    let at = unsafe { libc::mmap(std::ptr::null_mut(), 1, both, shared, file.as_raw_fd(), 0) };
                    assert_ne!(at, libc::MAP_FAILED);
                    at.cast::<u8>()
                });
                unsafe { at.write_volatile(at.read_volatile() + 1) };
            }
            "run" => {
                let mut program = std::process::Command::new(&what);
                program.stdin(std::process::Stdio::null()).status().expect("a program");
            }
            // A program with its arguments, from its begin to its end.
            "runs" => {
                let mut program = std::process::Command::new(&what);
                program.args(words).stdin(std::process::Stdio::null()).stdout(std::process::Stdio::null());
                program.status().expect("a program");
            }
            // Another program in this very process, which a second thread starts while this one looks for `<directory>/0`,
            // `<directory>/1` and so on. That program answers in the place of this one.
            "becomes" => {
                let (program, rest) = (words.next().expect("a program").to_owned(), words.map(str::to_owned));
                let rest: Vec<String> = rest.collect();
                std::thread::spawn(move || {
                    std::thread::sleep(std::time::Duration::from_millis(5));
                    let mut program = std::process::Command::new(&program);
                    panic!("{}", std::os::unix::process::CommandExt::exec(program.args(rest)));
                });
                let mut number = 0_u64;
                loop {
                    let _ = read(&format!("{what}/{number}"));
                    number += 1;
                }
            }
            // The same program once more in this very process. It answers in the place of this one.
            "again" => {
                let mut program = std::process::Command::new(&what);
                panic!("{what}: {}", std::os::unix::process::CommandExt::exec(program.arg("again")));
            }
            // A process below this one begins the unit, and ends it at the next `ask`.
            "begins" => {
                let line = format!(
                    "test -e $INCREMENTAL_MARK/begin/{what}; echo; read end; test -e $INCREMENTAL_MARK/end/{what}; echo; \
                     read end"
                );
                let mut started = std::process::Command::new("/bin/sh");
                let started = started
                    .args(["-c", &line])
                    .stdin(std::process::Stdio::piped())
                    .stdout(std::process::Stdio::piped());
                let mut started = started.spawn().expect("a helper");
                std::io::Read::read_exact(started.stdout.as_mut().expect("its output"), &mut [0u8; 1])
                    .expect("its word");
                helper = Some(started);
            }
            // A process that asks for this address and ends at once.
            "binds" => {
                let child = unsafe { libc::fork() };
                if child == 0 {
                    let is_there = std::net::UdpSocket::bind(&what).is_ok();
                    unsafe { libc::_exit(is_there.into()) };
                }
                unsafe { libc::waitpid(child, std::ptr::null_mut(), 0) };
            }
            // A process below this one begins the unit. It reads what `ask` names. Where that is `ready` or `end`, it looks at that
            // mark of the unit instead, and `both` is `ready` of this unit and of `two`.
            "works" => {
                let line = format!(
                    "test -e $INCREMENTAL_MARK/begin/{what}; while read one; do case $one in \
                     ready|end) test -e $INCREMENTAL_MARK/$one/{what};; \
                     both) test -e $INCREMENTAL_MARK/ready/{what}; test -e $INCREMENTAL_MARK/ready/two;; *) read kept < $one;; esac; echo; done"
                );
                let mut started = std::process::Command::new("/bin/sh");
                helper = Some(started.args(["-c", &line]).stdin(piped()).stdout(piped()).spawn().expect("a helper"));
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
            // Processes with threads that each call this server and read this file once. The process ends in the middle, each
            // time a little later. Threads of this one look at the file all the time, so that each call waits for the recorder.
            "dies" => {
                let file = words.next().expect("a file").to_owned();
                let is_over = std::sync::Arc::new(std::sync::atomic::AtomicBool::new(false));
                let looks = [(); 4].map(|()| {
                    let (file, is_over) = (file.clone(), is_over.clone());
                    std::thread::spawn(move || {
                        while !is_over.load(std::sync::atomic::Ordering::Relaxed) {
                            drop(std::fs::symlink_metadata(&file));
                        }
                    })
                });
                for round in 0..300 {
                    let child = unsafe { libc::fork() };
                    if child == 0 {
                        for _ in 0..4 {
                            let (what, file) = (what.clone(), file.clone());
                            std::thread::spawn(move || {
                                let server = std::os::unix::net::UnixStream::connect(&what);
                                let file = std::fs::File::open(&file);
                                std::thread::sleep(std::time::Duration::from_secs(9));
                                drop((server, file));
                            });
                        }
                        std::thread::sleep(std::time::Duration::from_micros(round * 10));
                        unsafe { libc::_exit(0) };
                    }
                    unsafe { libc::waitpid(child, std::ptr::null_mut(), 0) };
                }
                is_over.store(true, std::sync::atomic::Ordering::Relaxed);
                looks.into_iter().for_each(|one| one.join().expect("a thread that looks"));
            }
            // Opens the files `0`, `1` and so on of a directory, each in a process that ends right after that.
            "leaves" => {
                for number in 0..words.next().expect("how many").parse().expect("a number") {
                    let path = std::ffi::CString::new(format!("{what}/{number}")).expect("a path");
                    let child = unsafe { libc::fork() };
                    if child == 0 {
                        unsafe {
                            libc::open(path.as_ptr(), libc::O_RDONLY);
                            libc::_exit(0)
                        };
                    }
                    unsafe { libc::waitpid(child, std::ptr::null_mut(), 0) };
                }
            }
            // The same in this process, while a signal comes all the time. After its handler the kernel makes a call again.
            "rings" => {
                extern "C" fn nothing(_: libc::c_int) {}
                let every = |micros| {
                    let time = libc::timeval { tv_sec: 0, tv_usec: micros };
                    let timer = libc::itimerval { it_interval: time, it_value: time };
                    assert_eq!(
                        unsafe { libc::setitimer(libc::ITIMER_REAL, &raw const timer, std::ptr::null_mut()) },
                        0
                    );
                };
                let mut action: libc::sigaction = unsafe { std::mem::zeroed() };
                action.sa_sigaction = nothing as extern "C" fn(libc::c_int) as usize;
                action.sa_flags = libc::SA_RESTART;
                assert_eq!(unsafe { libc::sigaction(libc::SIGALRM, &raw const action, std::ptr::null_mut()) }, 0);
                every(100);
                for number in 0..words.next().expect("how many").parse().expect("a number") {
                    drop(std::fs::File::open(format!("{what}/{number}")).expect("a file"));
                }
                every(0);
            }
            // A process that answers over a pipe, with what it read when it was asked first.
            "helper" => {
                let line = "while read what; do test -n \"$kept\" || read kept < $what; echo $kept; done";
                let mut started = std::process::Command::new("/bin/sh");
                helper = Some(started.args(["-c", line]).stdin(piped()).stdout(piped()).spawn().expect("a helper"));
            }
            // The same, with what it reads each time.
            "reader" => {
                let line = "while read what; do read one < $what; echo $one; done";
                let mut started = std::process::Command::new("/bin/sh");
                let started = started.args(["-c", line]).stdin(piped()).stdout(piped());
                helper = Some(started.spawn().expect("a helper"));
            }
            // Another program that answers so.
            "starts" => {
                let mut started = std::process::Command::new(&what);
                helper = Some(started.args(words).stdin(piped()).stdout(piped()).spawn().expect("a helper"));
            }
            "ask" => {
                let one = helper.as_mut().expect("a helper");
                // At once, since a helper can take what it reads for the whole line.
                let line = format!("{what}\n");
                one.stdin.as_mut().expect("its input").write_all(line.as_bytes()).expect("the helper takes it");
                let mut said = [0u8; 1];
                while said != *b"\n" {
                    std::io::Read::read_exact(one.stdout.as_mut().expect("its output"), &mut said).expect("an answer");
                }
            }
            // Asks the helper, which ends without an answer, and writes on until then. No call of this stops.
            "ask-the-last" => {
                let one = helper.as_mut().expect("a helper");
                let said = std::os::fd::AsRawFd::as_raw_fd(one.stdout.as_ref().expect("its output"));
                let mut poll = libc::pollfd { fd: said, events: 0, revents: 0 };
                while unsafe { libc::poll(&raw mut poll, 1, 0) } == 0 {
                    let _ = one.stdin.as_mut().expect("its input").write_all(b"\n");
                }
            }
            // Maps a file and closes it.
            "map" => {
                let file = std::fs::File::open(&what).expect("a file");
                let (read, own) = (libc::PROT_READ, libc::MAP_PRIVATE);
                let at = unsafe { libc::mmap(std::ptr::null_mut(), 1, read, own, file.as_raw_fd(), 0) };
                assert_ne!(at, libc::MAP_FAILED);
            }
            // Sends a file to a socket that nobody has read yet, and closes it.
            "send" => send(&what),
            // An orphan that has a file open.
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
            // A thread that is in the middle of the call that opens this pipe, for as long as nobody writes to it.
            "opens" => {
                let pipe = std::ffi::CString::new(what.clone()).expect("a path");
                assert_eq!(unsafe { libc::mkfifo(pipe.as_ptr(), 0o600) }, 0);
                let (say, said) = std::sync::mpsc::channel();
                std::thread::spawn(move || {
                    say.send(unsafe { libc::gettid() }).expect("somebody waits");
                    std::fs::File::open(&what)
                });
                let tid = said.recv().expect("its number");
                let stat = || std::fs::read_to_string(format!("/proc/self/task/{tid}/stat")).expect("its state");
                while !stat().contains(") S ") {
                    std::thread::yield_now();
                }
            }
            // A process of this program that does a whole unit and has nothing open that this one has.
            "forks" => {
                let at = mark_at.as_ref().expect("a mark");
                let child = unsafe { libc::fork() };
                if child == 0 {
                    unsafe { libc::syscall(libc::SYS_close_range, 3, libc::c_int::MAX, 0) };
                    ["begin", "ready", "end"].iter().for_each(|word| mark(at, word, &what));
                    unsafe { libc::_exit(0) };
                }
                unsafe { libc::waitpid(child, std::ptr::null_mut(), 0) };
            }
            // A process of this program that is in a unit of its own and has a file open, until this one ends.
            "beside" => {
                let at = mark_at.as_ref().expect("a mark");
                let (mut ended, end) = std::io::pipe().expect("a pipe");
                let (mut opened, open) = std::io::pipe().expect("a pipe");
                let child = unsafe { libc::fork() };
                if child == 0 {
                    drop(end);
                    mark(at, "begin", "beside");
                    let _file = std::fs::File::open(&what).expect("a file");
                    unsafe { libc::write(open.as_raw_fd(), c"x".as_ptr().cast(), 1) };
                    let _ = std::io::Read::read(&mut ended, &mut [0]);
                    unsafe { libc::_exit(0) };
                }
                std::io::Read::read_exact(&mut opened, &mut [0]).expect("it has the file");
                beside = Some((child, end));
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
            "lock" => drop(std::fs::File::open(&what).expect("a file").try_lock()),
            "serve" => {
                let server = std::os::unix::net::UnixListener::bind(&what).expect("an address");
                servers.push(server.try_clone().expect("the same server"));
                std::thread::spawn(move || while server.accept().is_ok() {});
            }
            "call" => drop(std::os::unix::net::UnixStream::connect(&what).expect("a server")),
            // A call over TCP, whatever it gets.
            "tcp-call" => drop(std::net::TcpStream::connect(&what)),
            // A process of this program in the unit `what` that listens for TCP at the address of the next word, until `ends`.
            "listens" => {
                let at = mark_at.as_ref().expect("a mark");
                let to = words.next().expect("an address").to_owned();
                let (mut ended, end) = std::io::pipe().expect("a pipe");
                let (mut there, is_there) = std::io::pipe().expect("a pipe");
                let child = unsafe { libc::fork() };
                if child == 0 {
                    // The other children's pipes: a child that holds one keeps that child from its end.
                    drop((end, beside.take(), calling.take()));
                    mark(at, "begin", &what);
                    let server = std::net::TcpListener::bind(&to).expect("the address");
                    unsafe { libc::write(is_there.as_raw_fd(), c"x".as_ptr().cast(), 1) };
                    let _ = std::io::Read::read(&mut ended, &mut [0]);
                    drop(server);
                    mark(at, "end", &what);
                    unsafe { libc::_exit(0) };
                }
                drop(is_there);
                std::io::Read::read_exact(&mut there, &mut [0]).expect("it listens");
                listening = Some((child, end));
            }
            "ends" => {
                let (child, end) = listening.take().expect("a process that listens");
                drop(end);
                unsafe { libc::waitpid(child, std::ptr::null_mut(), 0) };
            }
            // A process of this program in the unit `what` that calls the address of the next word over TCP, whatever it gets,
            // and with a third word `listens` then listens there itself, until `called`. It is no process of another unit, so
            // that a unit of `listens` is beside it and not below it.
            "calls" => {
                let at = mark_at.as_ref().expect("a mark");
                let to = words.next().expect("an address").to_owned();
                let listens = words.next() == Some("listens");
                let (mut ended, end) = std::io::pipe().expect("a pipe");
                let (mut done, is_done) = std::io::pipe().expect("a pipe");
                let child = unsafe { libc::fork() };
                if child == 0 {
                    drop((end, beside.take(), listening.take()));
                    mark(at, "begin", &what);
                    drop(std::net::TcpStream::connect(&to));
                    let server = listens.then(|| std::net::TcpListener::bind(&to).expect("the address"));
                    unsafe { libc::write(is_done.as_raw_fd(), c"x".as_ptr().cast(), 1) };
                    let _ = std::io::Read::read(&mut ended, &mut [0]);
                    drop(server);
                    mark(at, "end", &what);
                    unsafe { libc::_exit(0) };
                }
                drop(is_done);
                std::io::Read::read_exact(&mut done, &mut [0]).expect("it called");
                calling = Some((child, end));
            }
            "called" => {
                let (child, end) = calling.take().expect("a process that called");
                drop(end);
                unsafe { libc::waitpid(child, std::ptr::null_mut(), 0) };
            }
            "dir" => std::fs::create_dir(&what).expect("a directory"),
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
    // An orphan goes to the process that runs all the tests, and there another recorder takes it for one of its own work.
    if let Some((child, end)) = beside {
        drop(end);
        unsafe { libc::waitpid(child, std::ptr::null_mut(), 0) };
    }
    if let Some((child, end)) = listening {
        drop(end);
        unsafe { libc::waitpid(child, std::ptr::null_mut(), 0) };
    }
    if let Some((child, end)) = calling {
        drop(end);
        unsafe { libc::waitpid(child, std::ptr::null_mut(), 0) };
    }
}
