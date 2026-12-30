//! The door of this plug-in to all that stays: what it writes itself, and each line for the user. It is shut while a run rests
//! on a guess ([`crate::kept`]), as the store of the engine is, so that a run which has to begin once more has done nothing.
//!
//! What runs a unit needs no door of its own: the engine starts one only after its own gate ([`incremental::engine::Engine::pass`]).
//! `tests/writers.rs` lists all that writes, with what stands before it.

use incremental::{Error, Result};
use std::fmt::Display;
use std::sync::atomic::{AtomicBool, Ordering};

static IS_SHUT: AtomicBool = AtomicBool::new(false);

/// From now on this run rests on a guess.
pub fn shut() {
    IS_SHUT.store(true, Ordering::SeqCst);
}

/// The guess holds, or the run begins once more without it.
pub fn open() {
    IS_SHUT.store(false, Ordering::SeqCst);
}

/// Has to come before each write. While the door is shut it gives the error of a run that has to begin once more.
pub fn pass() -> Result<()> {
    if IS_SHUT.load(Ordering::SeqCst) {
        return Err(Error::guessed_wrong("the plug-in was to write something before it was known what the project is"));
    }
    Ok(())
}

/// A line for the user, on standard error.
pub fn tell(line: impl Display) -> Result<()> {
    pass()?;
    eprintln!("{line}");
    Ok(())
}
