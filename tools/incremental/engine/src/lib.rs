//! Runs a piece of work again only when something it used changed.
//!
//! The engine knows no language. A plug-in, which is a program that speaks [`message`], tells it which units of work there
//! are, runs them, and answers the questions that only the plug-in understands.

pub mod clock;
pub mod decide;
pub mod drive;
pub mod engine;
pub mod facts;
pub mod file;
pub mod host;
pub mod kit;
pub mod load;
pub mod makers;
pub mod message;
pub mod place;
pub mod plan;
pub mod plugin;
pub mod profile;
pub mod reads;
pub mod say;
pub mod start;
pub mod store;
pub mod today;
pub mod views;
pub mod world;

use std::fmt;

/// Why the engine stopped.
#[derive(Debug)]
pub struct Error(String);

/// What the engine's own functions give.
pub type Result<T> = std::result::Result<T, Error>;

impl Error {
    /// An error that says this.
    pub fn new(what: impl Into<String>) -> Self {
        Self(what.into())
    }
}

impl fmt::Display for Error {
    fn fmt(&self, to: &mut fmt::Formatter) -> fmt::Result {
        to.write_str(&self.0)
    }
}

impl std::error::Error for Error {}

/// Says on what an operation failed.
pub trait On<T> {
    /// The same, or an error that begins with `what`.
    fn on(self, what: impl fmt::Display) -> Result<T>;
}

impl<T, E: fmt::Display> On<T> for std::result::Result<T, E> {
    fn on(self, what: impl fmt::Display) -> Result<T> {
        self.map_err(|error| Error(format!("{what}: {error}")))
    }
}
