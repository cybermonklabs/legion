//! What the tests of the recorder share. Each test program uses a part of it.
#![allow(dead_code)]

use observer::{Ask, Fact, Got, Seen, Settings, Watched, Way, answer};
use std::ffi::OsString;
use std::io::{BufRead, BufReader, Write};
use std::net::{SocketAddr, TcpListener};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU32, Ordering::Relaxed};

/// A directory of its own for one test, which goes away with it.
pub struct Scratch {
    pub at: PathBuf,
}

impl Scratch {
    /// A new one, named after the test.
    pub fn new(name: &str) -> Self {
        let at = std::env::temp_dir().join(format!("observer-{name}-{}", std::process::id()));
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
        // that is open here, this file too. The recorder rightly takes no answer from a file that somebody can write to.
        let begin = std::time::Instant::now();
        while answer::hash(at.as_os_str().as_encoded_bytes()) == Err(libc::EBUSY) && begin.elapsed().as_secs() < 10 {
            std::thread::sleep(std::time::Duration::from_millis(1));
        }
        at
    }
}

/// The states of all sockets that have this port, as the kernel lists them.
fn at_port(port: u16) -> Vec<String> {
    let ends = format!(":{port:04X}");
    let mut states = Vec::new();
    for table in ["tcp", "tcp6", "udp", "udp6"] {
        let rows = std::fs::read_to_string(format!("/proc/self/net/{table}")).unwrap_or_default();
        let words = rows.lines().skip(1).map(|row| row.split_whitespace().collect::<Vec<_>>());
        states.extend(words.filter(|words| words[1].ends_with(&ends)).map(|words| words[3].to_owned()));
    }
    states
}

/// An address that nobody has, and that nobody is given: the kernel picks ports from above these, for the other tests too.
///
/// It only looks. A socket that takes the port and lets it go can be there still when this returns: a child that another test
/// has just started holds all that was open here until it has its own program.
pub fn free() -> SocketAddr {
    static NEXT: AtomicU32 = AtomicU32::new(0);
    let next = |_| 10_000 + (std::process::id() % 256 * 64 + NEXT.fetch_add(1, Relaxed)) % 20_000;
    let port = (0..1000).map(next).map(|port| port as u16).find(|port| at_port(*port).is_empty()).expect("a free port");
    ([127, 0, 0, 1], port).into()
}

/// Lets a server go, and waits until no child that another test has just started holds it.
pub fn close(server: TcpListener) {
    const LISTENS: &str = "0A";
    let port = server.local_addr().expect("its address").port();
    drop(server);
    let begin = std::time::Instant::now();
    while at_port(port).iter().any(|state| state == LISTENS) && begin.elapsed().as_secs() < 10 {
        std::thread::sleep(std::time::Duration::from_millis(1));
    }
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
