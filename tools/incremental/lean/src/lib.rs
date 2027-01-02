//! The Lean plug-in of the engine: it decides with Lean's short records (`.qkeys`, `.qcontrib`) which modules of a Lake
//! project compile again, and compiles them as `lake build` does.

#[cfg(test)]
#[path = "../../observer/tests/common/refused_threads.rs"]
#[allow(dead_code)]
mod refused_threads;

pub mod bring;
pub mod check;
pub mod compile;
pub mod contrib;
pub mod dec;
pub mod decisions;
mod digests;
pub mod ended;
pub mod front;
pub mod graph;
pub mod heads;
pub mod hold;
pub mod keys;
mod known;
pub mod lists;
mod lock;
pub mod native;
pub mod node;
pub mod opens;
pub mod plug;
pub mod project;
pub mod reach;
pub mod rule;
pub mod service;
pub mod taken;
pub mod toolchain;
