//! Keeps the recorder from opening what the work listens to.
//!
//! A program can have the kernel tell it of each open, read and close of a file (`inotify`, `fanotify`), by whomever. The recorder opens a
//! file too, to ask who writes to it and to read it, and the program would take that for somebody else's doing. So from such a call of the
//! work on, until no process of it is left, the recorder opens nothing there. What it does not know for that is a lost look
//! ([`crate::looks`]), and the record says so.
//!
//! A program that listens before its unit begins, or under another recorder, is not known here.

use crate::answer;
use crate::looks::{Lost, UNASKED, lose};
use crate::own::split;
use libc::*;
use std::collections::BTreeSet;
use std::sync::{Condvar, Mutex, MutexGuard};

/// What tells a program of an open, of a read, or of a close after which nothing is new.
pub const INOTIFY: u32 = IN_OPEN | IN_ACCESS | IN_CLOSE_NOWRITE;
/// The same for `fanotify`, also where it asks the program first and waits for what that says.
pub const FANOTIFY: u64 =
    FAN_OPEN | FAN_ACCESS | FAN_CLOSE_NOWRITE | FAN_OPEN_EXEC | FAN_OPEN_PERM | FAN_ACCESS_PERM | FAN_OPEN_EXEC_PERM;

/// The same for a directory (`fcntl(2)`, `F_NOTIFY`): `DN_ACCESS`, for which `libc` has no name.
pub const DIRECTORY: u64 = 1;

#[derive(Clone)]
enum Heard {
    /// This file, or this directory and what is in it. The kernel listens to a file and not to a name.
    At {
        number: Option<(dev_t, ino_t)>,
        path: Vec<u8>,
    },
    All,
}

struct State {
    /// The number of the next owner, and of the next pass.
    next: u64,
    /// What each owner's work listens to.
    heard: Vec<(u64, Heard)>,
    /// The passes that somebody has.
    inside: BTreeSet<u64>,
}

static STATE: Mutex<State> = Mutex::new(State { next: 0, heard: Vec::new(), inside: BTreeSet::new() });
static LEFT: Condvar = Condvar::new();

fn state() -> MutexGuard<'static, State> {
    STATE.lock().unwrap_or_else(|held| held.into_inner())
}

/// For as long as somebody has this, no call of the work that wants to listen goes on.
#[derive(Debug)]
pub struct Pass(u64);

impl Drop for Pass {
    fn drop(&mut self) {
        state().inside.remove(&self.0);
        LEFT.notify_all();
    }
}

/// Has to be there before the recorder opens something of the work, and until that is closed. Where the work listens there, it fails,
/// and that is a lost look for `what`.
pub fn pass(what: &'static str, path: &[u8]) -> Result<Pass, i32> {
    let (pass, heard) = {
        let mut state = state();
        let number = state.next;
        state.next += 1;
        state.inside.insert(number);
        (Pass(number), state.heard.clone())
    };
    if heard.is_empty() || answer::is_made_up(path) || !is_heard(path, &heard) {
        return Ok(pass);
    }
    lose(Lost { what, path: path.to_vec(), error: UNASKED });
    Err(UNASKED)
}

fn is_heard(path: &[u8], heard: &[(u64, Heard)]) -> bool {
    let path = end(path);
    let dir = split(&path).0;
    let numbers = [number(&path), number(dir)];
    heard.iter().any(|(_, heard)| match heard {
        Heard::All => true,
        Heard::At { number, path: at } => number.is_some() && numbers.contains(number) || *at == path || at == dir,
    })
}

fn number(path: &[u8]) -> Option<(dev_t, ino_t)> {
    answer::stat(path, true).ok().map(|there| (there.st_dev, there.st_ino))
}

/// The path itself, or where it leads if a link is there. The kernel tells who listens to a directory of what has its name there.
fn end(path: &[u8]) -> Vec<u8> {
    let mut at = path.to_vec();
    for _ in 0..40 {
        let Ok(to) = answer::read_link(&at) else { break };
        at = if to.starts_with(b"/") { to } else { [split(&at).0, b"/", &to].concat() };
    }
    at
}

/// What the work of one recorder listens to.
pub struct Opens(u64);

impl Opens {
    pub fn new() -> Self {
        let mut state = state();
        state.next += 1;
        Self(state.next - 1)
    }

    /// The work is about to listen to what is at this path. Comes back once nobody here has it open, so that it does not hear of that.
    pub fn are_heard_at(&self, path: &[u8]) {
        let path = end(path);
        self.hears(Heard::At { number: number(&path), path });
    }

    /// The same for all that there is.
    pub fn are_heard(&self) {
        self.hears(Heard::All);
    }

    fn hears(&self, what: Heard) {
        let mut state = state();
        state.heard.push((self.0, what));
        let before = state.next;
        while state.inside.first().is_some_and(|first| *first < before) {
            state = LEFT.wait(state).unwrap_or_else(|held| held.into_inner());
        }
    }

    /// No process of the work is left.
    pub fn is_over(&self) {
        state().heard.retain(|(whose, _)| *whose != self.0);
    }
}

impl Drop for Opens {
    fn drop(&mut self) {
        self.is_over();
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::looks::{BYTES, Listens};
    use std::os::unix::ffi::OsStrExt;
    use std::os::unix::fs::symlink;
    use std::sync::mpsc::channel;
    use std::time::Duration;

    #[test]
    fn what_the_work_listens_to_is_opened_by_none_of_its_names() {
        let root = std::env::temp_dir().join(format!("observer-opens-{}", std::process::id()));
        for dir in ["one/below", "other"] {
            std::fs::create_dir_all(root.join(dir)).unwrap();
        }
        for file in ["one/it", "one/below/it", "other/it", "other/file", "other/beside"] {
            std::fs::write(root.join(file), file).unwrap();
        }
        symlink("../one/it", root.join("other/link")).unwrap();
        symlink("one", root.join("way")).unwrap();
        std::fs::hard_link(root.join("other/file"), root.join("other/second")).unwrap();
        let opens = Opens::new();
        let refused = || {
            let all = ["one", "one/it", "one/below", "one/below/it", "way/it", "other/link", "other", "other/it"];
            let all = all.iter().chain(&["other/file", "other/second", "other/beside"]);
            all.copied()
                .filter(|at| {
                    let (listens, path) = (Listens::new(), root.join(at));
                    let is_refused = pass(BYTES, path.as_os_str().as_bytes()).is_err();
                    assert_eq!(listens.heard().len(), usize::from(is_refused), "{at}");
                    is_refused
                })
                .collect::<Vec<_>>()
        };
        assert_eq!(refused(), <[&str; 0]>::default());
        // A directory: itself and what is in it, by whatever name, and nothing below that.
        opens.are_heard_at(root.join("way").as_os_str().as_bytes());
        assert_eq!(refused(), ["one", "one/it", "one/below", "way/it", "other/link"]);
        opens.is_over();
        // A file with two names.
        opens.are_heard_at(root.join("other/file").as_os_str().as_bytes());
        assert_eq!(refused(), ["other/file", "other/second"]);
        drop(opens);
        assert_eq!(refused(), <[&str; 0]>::default());
        std::fs::remove_dir_all(&root).unwrap();
    }

    /// Another thread of the recorder can have the file open at that moment, and its close would be heard.
    #[test]
    fn who_wants_to_listen_waits_until_what_is_open_is_closed() {
        let (before, opens) = (pass(BYTES, b"/nowhere/one").unwrap(), Opens::new());
        let (say, said) = channel();
        std::thread::scope(|scope| {
            scope.spawn(|| {
                opens.are_heard_at(b"/nowhere/one");
                say.send(()).unwrap();
            });
            assert!(said.recv_timeout(Duration::from_millis(100)).is_err(), "it goes on beside an open file");
            assert!(pass(BYTES, b"/nowhere/one").is_err(), "one that comes later does not go before it");
            drop(before);
            assert_eq!(said.recv_timeout(Duration::from_secs(20)), Ok(()));
        });
    }
}
