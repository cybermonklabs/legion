//! What an error of a look means. Each look of the recorder at what is at a path, at the bytes, the names or the target there, and at what
//! the kernel says in `/proc`, goes through [`look`].
//!
//! "It is not there" and "nobody may" are answers: the work gets the same. That the recorder could not look is none. It can be out of
//! descriptors or of memory, the disk can fail, and its path can be too long where the work gave a shorter one from its own directory. Many
//! looks only decide how something is noted, and there each error is a no. So whoever makes the look need not think of it: what was lost is
//! noted here, and the record that rests on it says so.

use libc::*;
use std::cell::RefCell;
use std::sync::atomic::{AtomicU64, Ordering::SeqCst};

/// What a look asks for, in the words of the gap that a lost one is.
pub const PLACE: &str = "what is at it";
pub const BYTES: &str = "what it holds";
pub const NAMES: &str = "the names in it";
pub const TARGET: &str = "where it leads";
pub const PROCESS: &str = "what the kernel says of a process";

/// The error of a look that the recorder did not make, since the work would have heard of it ([`crate::opens`]). The kernel has none of
/// this number.
pub const UNASKED: i32 = 4096;

/// A look that gave no answer.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Lost {
    pub what: &'static str,
    pub path: Vec<u8>,
    pub error: i32,
}

impl Lost {
    /// Whether the recorder itself lacks something. Then it can have missed more than this look, for others too.
    pub fn is_own_lack(&self) -> bool {
        matches!(self.error, EMFILE | ENFILE | ENOMEM)
    }

    /// In words, without the path.
    pub fn says(&self) -> String {
        if self.error == UNASKED {
            return format!("the work hears of each open there, so the recorder did not look at {}", self.what);
        }
        format!("error {} and no answer when the recorder looked at {}", self.error, self.what)
    }
}

/// Looks, and gives what the kernel said. An error that is no answer is noted for whoever listens on this thread ([`Listens`]).
pub fn look<T>(what: &'static str, path: &[u8], mut does: impl FnMut() -> std::io::Result<T>) -> Result<T, i32> {
    let mut error = EINTR;
    // A signal can end a look on some file systems, such as one of the network.
    for _ in 0..100 {
        #[cfg(test)]
        if let Some(planted) = tests::planted(what, path) {
            error = planted;
            break;
        }
        match does() {
            Ok(found) => return Ok(found),
            Err(said) => error = said.raw_os_error().unwrap_or(EIO),
        }
        if error != EINTR {
            break;
        }
    }
    let is_answer = match error {
        ENOENT | ENOTDIR | EACCES | EPERM | ESRCH => true,
        EINVAL => what == TARGET,                 // it is no link
        EISDIR | ENXIO | ENODEV => what == BYTES, // a directory, a socket, or a device that is not there
        _ => false,
    };
    if !is_answer {
        lose(Lost { what, path: path.to_vec(), error });
    }
    Err(error)
}

thread_local! {
    static LOST: RefCell<Option<Vec<Lost>>> = const { RefCell::new(None) };
}

/// How many looks were lost where nobody listened.
static UNHEARD: AtomicU64 = AtomicU64::new(0);

/// See [`UNHEARD`]. Nobody knows what rested on them, so no record is whole that ends after one.
pub fn unheard() -> u64 {
    UNHEARD.load(SeqCst)
}

/// Notes a lost look, also one that another thread made for this one.
pub fn lose(lost: Lost) {
    LOST.with_borrow_mut(|all| match all {
        Some(all) => all.push(lost),
        // These are of the path alone, and whoever asked for its content had no answer.
        None if matches!(lost.error, ELOOP | ENAMETOOLONG) => {}
        None => drop(UNHEARD.fetch_add(1, SeqCst)),
    });
}

/// While this is there, what looks on this thread lose is kept for [`Listens::heard`].
pub struct Listens(Option<Vec<Lost>>);

impl Listens {
    pub fn new() -> Self {
        Self(LOST.replace(Some(Vec::new())))
    }

    /// What was lost since the last time.
    pub fn heard(&self) -> Vec<Lost> {
        LOST.with_borrow_mut(|all| all.as_mut().map(std::mem::take).unwrap_or_default())
    }
}

impl Drop for Listens {
    fn drop(&mut self) {
        let rest = LOST.replace(self.0.take());
        rest.into_iter().flatten().for_each(lose);
    }
}

#[cfg(test)]
pub mod tests {
    use super::*;
    use std::sync::{Mutex, MutexGuard};

    /// Looks that fail with an error that a test planted: what they ask for, the path and the error. Each test has paths of its own.
    static PLANTED: Mutex<Vec<(&str, Vec<u8>, i32)>> = Mutex::new(Vec::new());

    /// Below these directories every read of a file is refused, whatever its rights say, as a rule of the kernel beside them does it.
    pub static REFUSED_BELOW: Mutex<Vec<Vec<u8>>> = Mutex::new(Vec::new());

    /// What a test lets happen right before a look at a path, once.
    type Meanwhile = (Vec<u8>, Box<dyn FnOnce() + Send>);
    static MEANWHILE: Mutex<Vec<Meanwhile>> = Mutex::new(Vec::new());

    pub fn meanwhile(path: &[u8], what: Box<dyn FnOnce() + Send>) {
        MEANWHILE.lock().unwrap_or_else(|held| held.into_inner()).push((path.to_vec(), what));
    }

    /// Takes back what did not come.
    pub fn no_more(path: &[u8]) {
        MEANWHILE.lock().unwrap_or_else(|held| held.into_inner()).retain(|(at, _)| at != path);
    }

    pub fn planted(what: &str, path: &[u8]) -> Option<i32> {
        let comes = {
            let mut all = MEANWHILE.lock().unwrap_or_else(|held| held.into_inner());
            all.iter().position(|(at, _)| at == path).map(|number| all.remove(number).1)
        };
        comes.into_iter().for_each(|comes| comes());
        let refused = REFUSED_BELOW.lock().unwrap_or_else(|held| held.into_inner());
        if what == BYTES && refused.iter().any(|dir| path.starts_with(dir)) {
            return Some(EACCES);
        }
        let all = PLANTED.lock().unwrap_or_else(|held| held.into_inner());
        all.iter().find(|(one, at, _)| *one == what && at == path).map(|(.., error)| *error)
    }

    /// What nobody hears of counts for every record of this process ([`UNHEARD`]). So a test that plants such looks, and one that asks whether
    /// a record is whole while it runs, have this one after the other.
    pub fn alone() -> MutexGuard<'static, ()> {
        static ALONE: Mutex<()> = Mutex::new(());
        ALONE.lock().unwrap_or_else(|held| held.into_inner())
    }

    /// Lets each such look fail until [`unplant`].
    pub fn plant(what: &'static str, path: &[u8], error: i32) {
        PLANTED.lock().unwrap_or_else(|held| held.into_inner()).push((what, path.to_vec(), error));
    }

    pub fn unplant(path: &[u8]) {
        PLANTED.lock().unwrap_or_else(|held| held.into_inner()).retain(|(_, at, _)| at != path);
    }

    #[test]
    fn what_is_not_there_is_an_answer_and_what_nobody_could_look_at_is_lost() {
        let says = |error: i32| {
            let listens = Listens::new();
            let mut times = 0;
            let found = look(PLACE, b"/of/this/test", || {
                times += 1;
                Err::<(), _>(std::io::Error::from_raw_os_error(error))
            });
            assert_eq!(found, Err(error));
            assert_eq!(times, if error == EINTR { 100 } else { 1 }, "{error}");
            listens.heard().iter().map(|lost| lost.error).collect::<Vec<_>>()
        };
        for error in [ENOENT, ENOTDIR, EACCES, EPERM, ESRCH] {
            assert_eq!(says(error), [], "{error}");
        }
        for error in [EMFILE, ENFILE, ENOMEM, EIO, ESTALE, EINTR, ENOTCONN, ELOOP, ENAMETOOLONG, EINVAL] {
            assert_eq!(says(error), [error]);
        }
    }

    #[test]
    fn a_signal_that_ends_a_look_once_ends_none() {
        let listens = Listens::new();
        let mut times = 0;
        let found = look(BYTES, b"/of/this/test", || {
            times += 1;
            if times < 3 { Err(std::io::Error::from_raw_os_error(EINTR)) } else { Ok(times) }
        });
        assert_eq!((found, listens.heard()), (Ok(3), Vec::new()));
    }

    #[test]
    fn who_listens_within_somebody_who_listens_leaves_him_his_own() {
        let one = |error| Lost { what: PLACE, path: Vec::new(), error };
        let outer = Listens::new();
        lose(one(EIO));
        {
            let inner = Listens::new();
            lose(one(EMFILE));
            assert_eq!(inner.heard(), [one(EMFILE)]);
            lose(one(ESTALE)); // nobody asks for it, so it goes to the outer one
        }
        assert_eq!(outer.heard(), [one(EIO), one(ESTALE)]);
    }
}
