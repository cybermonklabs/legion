//! The files of tests/ that read a file of another package, as modules of one test program of Bazel (BUILD.bazel). Cargo builds each
//! as a program of its own, so the recorder's forms find `common` at the root of the program, and here too.

#[path = "../common/mod.rs"]
mod common;
#[path = "../forms.rs"]
mod forms;
#[path = "../rule.rs"]
mod rule;
