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
pub mod message;
pub mod place;
pub mod plan;
pub mod plugin;
pub mod profile;
pub mod reads;
pub mod start;
pub mod store;
pub mod today;
pub mod world;

use std::fmt;

/// Why the engine stopped.
#[derive(Debug)]
pub struct Error {
    what: String,
    /// Whether a run ended because a unit made something anew that was read before it ([`Error::read_too_early`]).
    is_early: bool,
}

/// What the engine's own functions give.
pub type Result<T> = std::result::Result<T, Error>;

impl Error {
    /// An error that says this.
    pub fn new(what: impl Into<String>) -> Self {
        Self { what: what.into(), is_early: false }
    }

    /// The error of a run whose results may come from what a unit of the same run made anew after it was read. Another run
    /// repairs that.
    pub fn read_too_early(what: impl Into<String>) -> Self {
        Self { what: what.into(), is_early: true }
    }

    /// Whether it is one of [`Error::read_too_early`].
    pub fn is_early(&self) -> bool {
        self.is_early
    }
}

impl fmt::Display for Error {
    fn fmt(&self, to: &mut fmt::Formatter) -> fmt::Result {
        to.write_str(&self.what)
    }
}

impl std::error::Error for Error {}

/// Says on what an operation failed.
pub(crate) trait On<T> {
    fn on(self, what: impl fmt::Display) -> Result<T>;
}

impl<T, E: fmt::Display> On<T> for std::result::Result<T, E> {
    fn on(self, what: impl fmt::Display) -> Result<T> {
        self.map_err(|error| Error::new(format!("{what}: {error}")))
    }
}
