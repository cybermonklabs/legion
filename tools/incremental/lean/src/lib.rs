//! The Lean plug-in of the engine: it decides with Lean's short records (`.qkeys`, `.qcontrib`) which modules of a Lake
//! project compile again.

pub mod contrib;
pub mod dec;
pub mod keys;
pub mod lists;
pub mod node;
pub mod rule;
