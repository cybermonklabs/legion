//! Two units at work at the same time, for the tests of what one does to the places of the other.
//!
//! At each line `in <directory>` it makes two processes, the units `a` and `b`, which work in that directory. A line
//! `a <order>` or `b <order>` goes to one of them, and `both <order>|<order>` to the two at once. The answer is what it saw, or
//! the two answers with a `|` between them. `go <order>` gives the first one an order and does not wait for it, and `hear a` does.
//!
//! An order is one call, or a few, with nothing beside it: what a unit says it saw is all that its result can rest on.

use std::ffi::CString;
use std::fs::File;
use std::io::{BufRead, Read, Write};
use std::os::fd::FromRawFd;
use std::os::unix::fs::MetadataExt;
use std::path::PathBuf;

fn error() -> String {
    match std::io::Error::last_os_error().raw_os_error() {
        Some(libc::ENOENT) => "nothing".to_owned(),
        Some(number) => format!("error {number}"),
        None => "error".to_owned(),
    }
}

fn text(path: &str) -> CString {
    CString::new(path).expect("a path without a zero byte")
}

/// The clock that the kernel moves once in each tick.
fn tick() -> (i64, i64) {
    let mut now: libc::timespec = unsafe { std::mem::zeroed() };
    unsafe { libc::clock_gettime(libc::CLOCK_MONOTONIC_COARSE, &raw mut now) };
    (now.tv_sec, now.tv_nsec)
}

fn word(done: i32) -> String {
    if done == 0 { "ok".to_owned() } else { error() }
}

/// What a look says of a path, without its times and its number.
fn look(path: &str, flags: i32) -> String {
    let mut there: libc::stat = unsafe { std::mem::zeroed() };
    match unsafe { libc::fstatat(libc::AT_FDCWD, text(path).as_ptr(), &raw mut there, flags) } {
        0 => match there.st_mode & libc::S_IFMT {
            libc::S_IFREG => format!("file {}", there.st_size),
            libc::S_IFDIR => "directory".to_owned(),
            kind => format!("{kind:o}"),
        },
        _ => error(),
    }
}

fn open(path: &str, flags: i32) -> Result<i32, String> {
    let file = unsafe { libc::open(text(path).as_ptr(), flags | libc::O_CLOEXEC, 0o644) };
    if file < 0 { Err(error()) } else { Ok(file) }
}

fn put(file: i32, what: &str) {
    assert_eq!(unsafe { libc::write(file, what.as_ptr().cast(), what.len()) }, what.len() as isize);
}

fn close(file: i32) {
    unsafe { libc::close(file) };
}

/// The files that a unit has open since an earlier order.
#[derive(Default)]
struct Open {
    to_write: Option<i32>,
    to_read: Option<i32>,
    aside: Option<i32>,
}

fn get(file: i32) -> String {
    let mut what = [0u8; 256];
    let size = unsafe { libc::read(file, what.as_mut_ptr().cast(), what.len()) };
    if size < 0 { error() } else { format!("{:?}", String::from_utf8_lossy(&what[..size as usize])) }
}

/// Does one order and says what it saw.
fn does(order: &str, held: &mut Open) -> String {
    let words: Vec<&str> = order.split(' ').collect();
    let path = words.get(1).copied().unwrap_or("");
    let other = words.get(2).copied().unwrap_or("");
    match words[0] {
        "begin" | "ready" | "end" => {
            let mark = std::env::var_os("INCREMENTAL_MARK").map(PathBuf::from).expect("where the marks are");
            look(mark.join(words[0]).join(path).to_str().expect("a text"), libc::AT_SYMLINK_NOFOLLOW)
        }
        "stat" => look(path, 0),
        "lstat" => look(path, libc::AT_SYMLINK_NOFOLLOW),
        // Orders with ` and ` between them, in a thread of their own. That then counts for 100 ms without a call, and ends.
        "aside" => {
            let (order, (say, hear)) = (order["aside ".len()..].to_owned(), std::sync::mpsc::channel());
            std::thread::spawn(move || {
                let saw: Vec<String> = order.split(" and ").map(|one| does(one, &mut Open::default())).collect();
                say.send((saw.join(" and "), unsafe { libc::gettid() })).expect("somebody hears it");
                let start = std::time::Instant::now();
                while start.elapsed().as_millis() < 100 {
                    std::hint::spin_loop();
                }
            });
            let (saw, thread) = hear.recv().expect("what it saw");
            held.aside = Some(thread);
            saw
        }
        // Waits until the kernel has no such thread any more.
        "gone" => {
            let thread = held.aside.take().expect("a thread of its own");
            while unsafe { libc::syscall(libc::SYS_tgkill, libc::getpid(), thread, 0) } == 0 {
                std::thread::sleep(std::time::Duration::from_millis(1));
            }
            "ok".to_owned()
        }
        // Looks until it sees something else there, for 100 ms at most, and says whether that came in one tick of the kernel's
        // clock with the look before.
        "until" => {
            let (start, mut before) = (std::time::Instant::now(), tick());
            let first = look(path, 0);
            loop {
                let since = tick();
                let now = look(path, 0);
                if now != first || start.elapsed().as_millis() > 100 {
                    break format!("{first} then {now}{}", if tick() == before { " in one tick" } else { "" });
                }
                before = since;
            }
        }
        "readlink" => {
            let mut to = [0u8; 256];
            match unsafe { libc::readlink(text(path).as_ptr(), to.as_mut_ptr().cast(), to.len()) } {
                size @ 0.. => String::from_utf8_lossy(&to[..size as usize]).into_owned(),
                _ => error(),
            }
        }
        "read" => match open(path, libc::O_RDONLY) {
            Ok(file) => {
                let what = get(file);
                close(file);
                what
            }
            Err(error) => error,
        },
        // The same in two parts. No call of the second one stops.
        "open" => match open(path, libc::O_RDONLY) {
            Ok(file) => {
                held.to_read.replace(file).into_iter().for_each(close);
                "ok".to_owned()
            }
            Err(error) => error,
        },
        "get" => held.to_read.map_or_else(|| "none".to_owned(), get),
        // Whether two paths lead to one thing, by its number.
        "same" => {
            let number = |path: &str| std::fs::metadata(path).map(|there| (there.dev(), there.ino())).ok();
            if number(path) == number(other) { "same".to_owned() } else { "two".to_owned() }
        }
        "list" => match std::fs::read_dir(path) {
            Ok(names) => {
                let mut names: Vec<String> =
                    names.map(|name| name.expect("a name").file_name().to_string_lossy().into_owned()).collect();
                names.sort();
                names.join(",")
            }
            Err(wrong) => format!("error {:?}", wrong.raw_os_error()),
        },
        // The same in one call, where `list` makes calls until one of them has nothing more.
        "names" => match open(path, libc::O_RDONLY | libc::O_DIRECTORY) {
            Ok(dir) => {
                let mut all = [0u8; 4096];
                let size = unsafe { libc::syscall(libc::SYS_getdents64, dir, all.as_mut_ptr(), all.len()) };
                close(dir);
                let (mut names, mut at) = (Vec::new(), 0);
                while (at as libc::c_long) < size {
                    // The inode, the offset, the length of this entry, its kind, and the name with a zero at its end.
                    let name = all[at + 19..].split(|byte| *byte == 0).next().unwrap_or_default();
                    names.push(String::from_utf8_lossy(name).into_owned());
                    at += usize::from(u16::from_ne_bytes([all[at + 16], all[at + 17]]));
                }
                names.retain(|name| name != "." && name != "..");
                names.sort();
                names.join(",")
            }
            Err(error) => error,
        },
        "may" => word(unsafe { libc::access(text(path).as_ptr(), libc::W_OK) }),
        "write" => open(path, libc::O_WRONLY | libc::O_CREAT | libc::O_TRUNC).map_or_else(
            |error| error,
            |file| {
                put(file, other);
                close(file);
                "ok".to_owned()
            },
        ),
        "append" => open(path, libc::O_WRONLY | libc::O_APPEND).map_or_else(
            |error| error,
            |file| {
                put(file, other);
                close(file);
                "ok".to_owned()
            },
        ),
        "new" => open(path, libc::O_WRONLY | libc::O_CREAT | libc::O_EXCL).map_or_else(
            |error| error,
            |file| {
                close(file);
                "ok".to_owned()
            },
        ),
        // Opens it and keeps it open, to write to it later. No call of that stops.
        // The same with one that takes it away and one that puts another one there.
        "swarm" => {
            std::thread::scope(|all| {
                for which in 0..8 {
                    all.spawn(move || {
                        for turn in 0..100 {
                            let other = format!("{path}.{which}");
                            let at = if turn % 3 == 2 { &other } else { path };
                            if let Ok(file) = open(at, libc::O_RDWR | libc::O_CREAT) {
                                unsafe { libc::write(file, b"mine".as_ptr().cast(), 4) };
                                close(file);
                            }
                            match turn % 3 {
                                0 => unsafe {
                                    libc::utimensat(libc::AT_FDCWD, text(path).as_ptr(), std::ptr::null(), 0)
                                },
                                1 => unsafe { libc::unlink(text(path).as_ptr()) },
                                _ => unsafe { libc::rename(text(&other).as_ptr(), text(path).as_ptr()) },
                            };
                        }
                    });
                }
            });
            "ok".to_owned()
        }
        // Eight threads that write to one file and give it a new time, as commands do that share a cache. Half of them do that by
        // another name of the file, where it has one, and half of them give the time by a descriptor.
        "crowd" => {
            std::thread::scope(|all| {
                for which in 0..8 {
                    all.spawn(move || {
                        let path = if which % 2 == 1 && !other.is_empty() { other } else { path };
                        for _ in 0..100 {
                            if let Ok(file) = open(path, libc::O_RDWR | libc::O_CREAT) {
                                unsafe { libc::write(file, b"mine".as_ptr().cast(), 4) };
                                close(file);
                            }
                            if which < 4 {
                                unsafe { libc::utimensat(libc::AT_FDCWD, text(path).as_ptr(), std::ptr::null(), 0) };
                            } else if let Ok(file) = open(path, libc::O_RDONLY) {
                                unsafe { libc::futimens(file, std::ptr::null()) };
                                close(file);
                            }
                        }
                    });
                }
            });
            "ok".to_owned()
        }
        // One thread that gives the file a new time every 50 ms, and one that looks at it all the time.
        "slowly" => {
            match open(path, libc::O_RDWR | libc::O_CREAT) {
                Ok(file) => close(file),
                Err(error) => return error,
            }
            std::thread::scope(|all| {
                let gives = all.spawn(|| {
                    for _ in 0..20 {
                        std::thread::sleep(std::time::Duration::from_millis(50));
                        unsafe { libc::utimensat(libc::AT_FDCWD, text(path).as_ptr(), std::ptr::null(), 0) };
                    }
                });
                while !gives.is_finished() {
                    look(path, 0);
                }
            });
            "ok".to_owned()
        }
        // A new time for the file, by a descriptor that is not for writing.
        "touch" => match open(path, libc::O_RDONLY) {
            Ok(file) => {
                let said = word(unsafe { libc::futimens(file, std::ptr::null()) });
                close(file);
                said
            }
            Err(error) => error,
        },
        "hold" => match open(path, libc::O_WRONLY) {
            Ok(file) => {
                held.to_write.replace(file).into_iter().for_each(close);
                "ok".to_owned()
            }
            Err(error) => error,
        },
        "cut" | "put" => match held.to_write {
            Some(file) => {
                unsafe {
                    libc::ftruncate(file, 0);
                    libc::lseek(file, 0, libc::SEEK_SET);
                }
                put(file, path);
                "ok".to_owned()
            }
            None => "none".to_owned(),
        },
        "pid" => std::process::id().to_string(),
        "remove" => word(unsafe { libc::unlink(text(path).as_ptr()) }),
        "rmdir" => word(unsafe { libc::rmdir(text(path).as_ptr()) }),
        "mkdir" => word(unsafe { libc::mkdir(text(path).as_ptr(), 0o755) }),
        "rename" => word(unsafe { libc::rename(text(path).as_ptr(), text(other).as_ptr()) }),
        "symlink" => word(unsafe { libc::symlink(text(path).as_ptr(), text(other).as_ptr()) }),
        "link" => word(unsafe { libc::link(text(path).as_ptr(), text(other).as_ptr()) }),
        "chmod" => word(unsafe {
            libc::chmod(text(other).as_ptr(), u32::from_str_radix(path, 8).expect("a mode") as libc::mode_t)
        }),
        "cd" => word(unsafe { libc::chdir(text(path).as_ptr()) }),
        // A process that is left running writes there after a while, and later puts back what the third word says.
        "later" => match unsafe { libc::fork() } {
            0 => {
                for content in ["1", other] {
                    std::thread::sleep(std::time::Duration::from_millis(60));
                    let _ = std::fs::write(path, content);
                }
                unsafe { libc::_exit(0) }
            }
            -1 => error(),
            _ => "ok".to_owned(),
        },
        "sleep" => {
            std::thread::sleep(std::time::Duration::from_millis(path.parse().expect("a number")));
            "ok".to_owned()
        }
        other => panic!("nobody knows the order {other}"),
    }
}

/// A process that does orders.
struct Unit {
    process: libc::pid_t,
    to: File,
    from: File,
}

impl Unit {
    /// Starts one in this directory. It is only forked, which is much faster than another program.
    fn start(dir: &str) -> Self {
        let pipe = || {
            let mut ends = [0; 2];
            assert_eq!(unsafe { libc::pipe2(ends.as_mut_ptr(), libc::O_CLOEXEC) }, 0);
            ends.map(|end| unsafe { File::from_raw_fd(end) })
        };
        let ([orders, to], [from, answers]) = (pipe(), pipe());
        match unsafe { libc::fork() } {
            0 => {
                drop((to, from));
                std::env::set_current_dir(dir).expect("the directory");
                work(orders, answers);
                unsafe { libc::_exit(0) }
            }
            process => {
                let mut one = Self { process, to, from };
                // The files of a case can change once all are in their places.
                assert_eq!(one.hear(), "ready");
                one
            }
        }
    }

    fn send(&mut self, order: &str) {
        self.to.write_all(format!("{order}\n").as_bytes()).expect("it takes it");
    }

    fn hear(&mut self) -> String {
        line(&mut self.from).expect("its answer")
    }

    fn end(self) {
        drop(self.to);
        unsafe { libc::waitpid(self.process, std::ptr::null_mut(), 0) };
    }
}

/// The next line, byte by byte: nobody holds more of it than that.
fn line(from: &mut File) -> Option<String> {
    let mut said = Vec::new();
    let mut byte = [0u8; 1];
    while from.read(&mut byte).is_ok_and(|size| size == 1) {
        if byte[0] == b'\n' {
            return Some(String::from_utf8(said).expect("a text"));
        }
        said.push(byte[0]);
    }
    None
}

fn work(mut orders: File, mut answers: File) {
    let mut held = Open::default();
    answers.write_all(b"ready\n").expect("somebody hears it");
    while let Some(order) = line(&mut orders) {
        let said = does(&order, &mut held);
        answers.write_all(format!("{said}\n").as_bytes()).expect("somebody hears it");
    }
}

/// The second one has the pipes of the first one open too, so it goes first: the first one ends once nobody has them.
fn end([a, b]: [Unit; 2]) {
    b.end();
    a.end();
}

fn main() {
    let mut both: Option<[Unit; 2]> = None;
    for line in std::io::stdin().lock().lines() {
        let line = line.expect("an order");
        let (who, orders) = line.split_once(' ').expect("whose order it is");
        if who == "in" {
            both.take().into_iter().for_each(end);
            both = Some(["a", "b"].map(|_| Unit::start(orders)));
        }
        let [a, b] = both.as_mut().expect("a directory first");
        let said = match who {
            "in" => "ok".to_owned(),
            "go" => {
                a.send(orders);
                "ok".to_owned()
            }
            "hear" => a.hear(),
            "a" => {
                a.send(orders);
                a.hear()
            }
            "b" => {
                b.send(orders);
                b.hear()
            }
            "both" => {
                let (one, two) = orders.split_once('|').expect("two orders");
                a.send(one);
                b.send(two);
                format!("{}|{}", a.hear(), b.hear())
            }
            who => panic!("nobody is {who}"),
        };
        println!("{said}");
        std::io::stdout().flush().expect("the answer");
    }
    both.into_iter().for_each(end);
}
