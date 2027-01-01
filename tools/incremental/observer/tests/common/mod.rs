//! What the tests of the recorder share. Each test program uses a part of it.
#![allow(dead_code)]

use observer::{Ask, Fact, Got, Seen, Settings, Watched, Way, answer};
use std::ffi::OsString;
use std::io::{BufRead, BufReader, Write};
use std::net::SocketAddr;
use std::os::fd::{AsRawFd, FromRawFd};
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::sync::atomic::{AtomicU32, AtomicUsize, Ordering::Relaxed};

/// A test that Bazel starts has a pipe as its standard input. A work that is not `piped` is born with the descriptors of the
/// test, and an inherited pipe is a gap in each record, as it should be. So each test program reads from `/dev/null` before
/// its first test, wherever it runs.
#[used]
#[unsafe(link_section = ".init_array")]
static NO_INPUT: extern "C" fn() = {
    extern "C" fn no_input() {
        let null = unsafe { libc::open(c"/dev/null".as_ptr(), libc::O_RDONLY) };
        if null > 0 {
            unsafe { libc::dup2(null, 0) };
            unsafe { libc::close(null) };
        }
    }
    no_input
};

/// The file of a program of this package, by what its `CARGO_BIN_EXE_` says. Cargo says the whole path. Bazel says one from where the
/// test starts, and a link is there.
pub fn program(at: &str) -> &'static str {
    std::fs::canonicalize(at).expect(at).into_os_string().into_string().expect(at).leak()
}

/// A directory of its own for one test, which goes away with it.
pub struct Scratch {
    pub at: PathBuf,
}

/// The first bytes of a file, mapped for reading and writing. The file itself is closed.
pub struct Map(*mut u8);

impl Map {
    /// Gives it once a change of these bytes leaves the time of the file as it is: the first one after it is mapped moves that.
    pub fn new(path: &Path) -> Self {
        let map = Self::only_read(path);
        map.put(b'0');
        std::thread::sleep(std::time::Duration::from_millis(60));
        map
    }

    /// The same without a change: the bytes are only read.
    pub fn only_read(path: &Path) -> Self {
        use std::os::fd::AsRawFd;
        let file = std::fs::File::options().read(true).write(true).open(path).unwrap();
        let rights = libc::PROT_READ | libc::PROT_WRITE;
        let at = unsafe { libc::mmap(std::ptr::null_mut(), 1, rights, libc::MAP_SHARED, file.as_raw_fd(), 0) };
        assert_ne!(at, libc::MAP_FAILED);
        unsafe { at.cast::<u8>().read_volatile() };
        Self(at.cast())
    }

    pub fn put(&self, letter: u8) {
        unsafe { self.0.write_volatile(letter) };
    }
}

impl Drop for Map {
    fn drop(&mut self) {
        unsafe { libc::munmap(self.0.cast(), 1) };
    }
}

/// The time of the last change of a file.
pub fn time(path: &Path) -> (i64, i64) {
    use std::os::unix::fs::MetadataExt;
    let there = std::fs::metadata(path).unwrap();
    (there.ctime(), there.ctime_nsec())
}

impl Scratch {
    /// A new one, named after the test.
    pub fn new(name: &str) -> Self {
        Self::below(&std::env::temp_dir(), name)
    }

    /// One in the memory of the machine, for what changes through a [`Map`]. On a disk the kernel can write the page back at any
    /// moment, and the next change moves the time of the file then.
    pub fn in_memory(name: &str) -> Self {
        let memory = Path::new("/dev/shm");
        if memory.is_dir() { Self::below(memory, name) } else { Self::new(name) }
    }

    fn below(dir: &Path, name: &str) -> Self {
        let at = dir.join(format!("observer-{name}-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&at);
        std::fs::create_dir_all(&at).expect("the scratch directory");
        Self { at: at.canonicalize().expect("the scratch directory") }
    }

    /// Writes a file below it.
    pub fn write(&self, name: &str, what: &str) -> PathBuf {
        let at = self.at.join(name);
        if let Some(dir) = at.parent() {
            std::fs::create_dir_all(dir).expect("a directory");
        }
        std::fs::write(&at, what).expect("a file");
        // The other tests of this process start programs meanwhile, and until such a one has its own program it holds all
        // that is open here, this file too. The recorder reads a file that somebody can write to each time.
        let begin = std::time::Instant::now();
        while matches!(answer::hash(at.as_os_str().as_encoded_bytes()), Ok((_, true))) && begin.elapsed().as_secs() < 10
        {
            std::thread::sleep(std::time::Duration::from_millis(1));
        }
        at
    }
}

/// Runs this test once for each number below `count`, each in a program of its own and all of them at once. Gives such a program its
/// number, and `None` to the one that started them, once all have passed.
pub fn each_alone(test: &str, count: usize) -> Option<usize> {
    const WHICH: &str = "OBSERVER_TEST_WHICH";
    if let Ok(which) = std::env::var(WHICH) {
        return Some(which.parse().expect("a number"));
    }
    let start = |which: usize| {
        let mut one = Command::new(std::env::current_exe().unwrap());
        one.args(["--exact", test]).env(WHICH, which.to_string());
        one.stdout(Stdio::piped()).stderr(Stdio::piped()).spawn().unwrap()
    };
    let all: Vec<_> = (0..count).map(start).collect();
    let ends: Vec<_> = all.into_iter().map(|one| one.wait_with_output().unwrap()).collect();
    for end in ends {
        let said = String::from_utf8_lossy(&end.stdout);
        assert!(end.status.success() && said.contains("1 passed"), "{said}");
    }
    None
}

/// Does this with each of these, so many at a time.
pub fn side_by_side<T: Sync>(at_once: usize, all: &[T], does: impl Fn(&T) + Sync) {
    let next = AtomicUsize::new(0);
    std::thread::scope(|scope| {
        for _ in 0..at_once {
            scope.spawn(|| {
                while let Some(one) = all.get(next.fetch_add(1, Relaxed)) {
                    does(one);
                }
            });
        }
    });
}

/// Does this with a table of descriptors of its own. The other tests of this process start programs meanwhile, and until such a
/// one has its own program it holds all that is open here, so that a port which was given back is still taken.
pub fn apart<T: Send>(does: impl FnOnce() -> T + Send) -> T {
    let alone = || {
        assert_eq!(unsafe { libc::unshare(libc::CLONE_FILES) }, 0, "a table of its own");
        does()
    };
    std::thread::scope(|scope| scope.spawn(alone).join()).unwrap_or_else(|failed| std::panic::resume_unwind(failed))
}

/// Whether nobody has this port. The standard library asks with `SO_REUSEADDR`, and is given a port that the kernel still keeps for a
/// connection that has ended.
pub fn is_free(port: &u16) -> bool {
    let at = libc::sockaddr_in {
        sin_family: libc::AF_INET as libc::sa_family_t,
        sin_port: port.to_be(),
        sin_addr: libc::in_addr { s_addr: libc::INADDR_ANY },
        sin_zero: [0; 8],
    };
    let one = unsafe { libc::socket(libc::AF_INET, libc::SOCK_STREAM | libc::SOCK_CLOEXEC, 0) };
    assert!(one >= 0, "a socket: {}", std::io::Error::last_os_error());
    let one = unsafe { std::os::fd::OwnedFd::from_raw_fd(one) };
    unsafe { libc::bind(one.as_raw_fd(), (&raw const at).cast(), size_of_val(&at) as libc::socklen_t) == 0 }
}

/// An address that nobody has, and that nobody is given: the kernel picks ports from above these, for the other tests too.
pub fn free() -> SocketAddr {
    static NEXT: AtomicU32 = AtomicU32::new(0);
    let next = |_| 10_000 + (std::process::id() % 256 * 64 + NEXT.fetch_add(1, Relaxed)) % 20_000;
    let port = apart(|| (0..1000).map(next).map(|port| port as u16).find(is_free).expect("a free port"));
    ([127, 0, 0, 1], port).into()
}

impl Drop for Scratch {
    fn drop(&mut self) {
        let _ = std::fs::remove_dir_all(&self.at);
    }
}

/// The settings for a test: this root, and nothing else said.
pub fn settings(root: &Path) -> Settings {
    Settings { root: root.to_owned(), way: Way::Either, ..Settings::default() }
}

/// Runs a shell line under the recorder and gives what the whole process used.
pub fn run(root: &Path, settings: &Settings, line: &str) -> (i32, Seen) {
    let command = [OsString::from("/bin/sh"), OsString::from("-c"), OsString::from(line)];
    let mut env = vec![("PATH".to_owned(), OsString::from("/usr/bin:/bin"))];
    if let Some(mark) = &settings.mark {
        env.push((observer::MARK.to_owned(), mark.clone().into_os_string()));
    }
    let mut watched = observer::start(&command, root, &env, settings, false).expect("the work starts");
    let ended = watched.wait().expect("the work ends");
    (ended, watched.whole(&[]))
}

/// Starts a program that takes a line of standard input for each unit and writes one back.
pub struct Worker {
    pub watched: Watched,
    to: std::fs::File,
    from: BufReader<std::fs::File>,
}

impl Worker {
    /// Starts it with these settings.
    pub fn start(command: &[&str], root: &Path, settings: &Settings) -> Self {
        let command: Vec<OsString> = command.iter().map(OsString::from).collect();
        let mut env = vec![("PATH".to_owned(), OsString::from("/usr/bin:/bin"))];
        if let Some(mark) = &settings.mark {
            env.push((observer::MARK.to_owned(), mark.clone().into_os_string()));
        }
        let mut watched = observer::start(&command, root, &env, settings, true).expect("the worker starts");
        let (to, from) = watched.pipes().expect("its pipes");
        Self { watched, to, from: BufReader::new(from) }
    }

    /// Sends it a line and waits for the line that it writes back.
    pub fn ask(&mut self, line: &str) -> String {
        writeln!(self.to, "{line}").expect("the worker takes it");
        self.to.flush().expect("the worker takes it");
        let mut said = String::new();
        self.from.read_line(&mut said).expect("the worker answers");
        said.trim_end().to_owned()
    }

    /// Sends it a line, and waits for nothing.
    pub fn says(&mut self, line: &str) {
        writeln!(self.to, "{line}").and_then(|()| self.to.flush()).expect("the worker takes it");
    }

    /// Waits for the next line that it writes.
    pub fn hear(&mut self) -> String {
        let mut said = String::new();
        self.from.read_line(&mut said).expect("the worker says something");
        said.trim_end().to_owned()
    }

    /// As [`Worker::ask`], for a worker that may end instead of answering. `None` where it said nothing more.
    pub fn ask_or_end(&mut self, line: &str) -> Option<String> {
        if writeln!(self.to, "{line}").and_then(|()| self.to.flush()).is_err() {
            return None;
        }
        let mut said = String::new();
        match self.from.read_line(&mut said) {
            Ok(0) | Err(_) => None,
            Ok(_) => Some(said.trim_end().to_owned()),
        }
    }

    /// Lets it end and waits for it.
    pub fn end(mut self) -> i32 {
        drop(self.to);
        self.watched.wait().expect("the worker ends")
    }
}

/// Whether these facts hold this question about this path.
pub fn asked(facts: &[Fact], ask: &Ask) -> Option<Got> {
    facts.iter().find(|(one, _)| one == ask).map(|(_, got)| got.clone())
}

/// The questions about files in these facts, by their path.
pub fn files(facts: &[Fact]) -> Vec<String> {
    let mut found: Vec<String> = facts
        .iter()
        .filter_map(|(ask, _)| match ask {
            Ask::File(path) => Some(path.clone()),
            _ => None,
        })
        .collect();
    found.sort();
    found
}

/// The shared lists of one process, by their names, as the engine keeps them: each comes once, and units name them.
#[derive(Default)]
pub struct Lists(std::collections::HashMap<String, Vec<Fact>>);

impl Lists {
    /// Everything that counts for a unit: its own span, and every shared list that it names, this time or earlier.
    pub fn all(&mut self, seen: &Seen) -> Vec<Fact> {
        for (name, facts) in &seen.shared {
            assert!(self.0.insert(name.clone(), facts.clone()).is_none(), "two shared lists have the name {name}");
        }
        let named =
            seen.names.iter().flat_map(|name| self.0.get(name).expect("a list that came before").iter().cloned());
        seen.asked.iter().cloned().chain(named).collect()
    }
}

/// Everything that counts for the only unit of a process.
pub fn all(seen: &Seen) -> Vec<Fact> {
    Lists::default().all(seen)
}

/// Copies a program that is started right after. Another process does it: what a test beside this one starts has all that this
/// process has open until its own program runs, and no program can start while somebody has it open for writing.
pub fn copy_program(from: impl AsRef<std::ffi::OsStr>, to: &Path) {
    assert!(std::process::Command::new("cp").arg(from).arg(to).status().unwrap().success(), "{}", to.display());
}
