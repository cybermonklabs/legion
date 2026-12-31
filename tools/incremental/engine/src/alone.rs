//! A word for the person who waits while nothing runs and the engine still computes. What it does then can be one long call, so
//! another thread waits for the time to be over, and says once in a run how many units ended and what the engine is doing.
//!
//! That thread is there only while nothing runs: a plug-in in this process may start its units with a `fork(2)`.

use std::sync::mpsc::{RecvTimeoutError, Sender, channel};
use std::sync::{Arc, Mutex, PoisonError};
use std::thread::JoinHandle;
use std::time::Duration;

/// For how long the engine computes alone before it says so, where nobody names another time.
const LONG: Duration = Duration::from_secs(10);

/// The word of a run.
#[derive(Debug)]
pub(crate) struct Alone {
    long: Duration,
    /// What the engine is doing, for a person: it goes on after "the engine".
    does: Arc<Mutex<&'static str>>,
    /// The thread that says it, which ends once the other end of this channel is gone, and tells whether it said something.
    /// `None` while something runs.
    says: Option<(Sender<()>, JoinHandle<bool>)>,
    is_said: bool,
}

impl Default for Alone {
    fn default() -> Self {
        Self { long: LONG, does: Arc::default(), says: None, is_said: false }
    }
}

impl Alone {
    /// Says it after this time.
    pub(crate) fn after(&mut self, long: Duration) {
        self.long = long;
    }

    /// Nothing runs from now on, so many units have ended, and the engine does this.
    pub(crate) fn begin(&mut self, ended: usize, does: &'static str) {
        self.does(does);
        if self.is_said || self.says.is_some() {
            return;
        }
        let ((over, is_over), long, does) = (channel(), self.long, self.does.clone());
        let say = move || {
            let is_long = is_over.recv_timeout(long) == Err(RecvTimeoutError::Timeout);
            if is_long {
                let does = *does.lock().unwrap_or_else(PoisonError::into_inner);
                crate::aside::tell(&word(long, ended, does));
            }
            is_long
        };
        // Without the thread the run does the same and says nothing.
        let says = std::thread::Builder::new().name("alone".to_owned()).spawn(say);
        self.says = says.ok().map(|says| (over, says));
    }

    /// What the engine does from now on.
    pub(crate) fn does(&self, does: &'static str) {
        *self.does.lock().unwrap_or_else(PoisonError::into_inner) = does;
    }

    /// Something runs again, here or in another run for which this one waits.
    pub(crate) fn pause(&mut self) {
        if let Some((over, says)) = self.says.take() {
            drop(over);
            self.is_said |= says.join().unwrap_or(true);
        }
    }

    /// The run is over. The next one has a word of its own.
    pub(crate) fn end(&mut self) {
        self.pause();
        self.is_said = false;
    }
}

fn word(long: Duration, ended: usize, does: &str) -> String {
    let units = if ended == 1 { "unit has" } else { "units have" };
    format!("nothing has run for {} s: {ended} {units} ended, and the engine {does}", long.as_secs())
}
