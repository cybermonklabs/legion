//! What the engine says beside its answers: a note for the person who runs it, such as a file of records that it does not
//! use. The program writes each note to its error output. A host that shows a person what it says in a way of its own gives
//! that way ([`tell_by`]), so that a note passes what the host does to each line before a person reads it: a note can hold
//! a path, and a path can hold any byte.

use crate::out;
use std::sync::OnceLock;

/// The way that the host gave.
static BY: OnceLock<fn(&str)> = OnceLock::new();

/// Says `text` in the way that the host gave, else on the error output.
pub fn tell(text: &str) {
    match BY.get() {
        Some(by) => by(text),
        None => out::warn(text),
    }
}

/// Says each note in this way from now on. The first way given stays.
pub fn tell_by(by: fn(&str)) {
    let _ = BY.set(by);
}
