//! The Lean plug-in of the engine: it decides with Lean's short records (`.qkeys`, `.qcontrib`) which modules of a Lake
//! project compile again, and compiles them as `lake build` does.

pub mod check;
pub mod compile;
pub mod contrib;
pub mod dec;
mod digests;
pub mod door;
pub mod graph;
pub mod heads;
pub mod hold;
mod imports;
pub mod kept;
pub mod keys;
pub mod lists;
pub mod native;
pub mod opens;
pub mod plug;
pub mod project;
pub mod reach;
pub mod rule;
pub mod taken;
pub mod toolchain;
