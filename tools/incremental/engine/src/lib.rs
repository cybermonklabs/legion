//! Runs a piece of work again only when something it used changed.
//!
//! The engine knows no language. A plug-in, which is a program that speaks [`message`], tells it which units of work there
//! are, runs them, and answers the questions that only the plug-in understands.

/// The commit from which this program was built, with `+dirty` where its tree differed from it, or `unknown` (`build.rs`).
pub const COMMIT: &str = env!("INCREMENTAL_BUILT_COMMIT");

pub mod ability;
pub mod accept;
mod alone;
pub mod apart;
pub mod aside;
pub mod away;
pub mod back;
pub mod clock;
pub mod decide;
pub mod drive;
pub mod engine;
pub mod facts;
pub mod file;
pub mod foreseen;
pub mod hidden;
pub mod hold;
pub mod host;
pub mod kit;
pub mod left;
mod links;
pub mod makers;
pub mod mark;
pub mod memory;
pub mod message;
pub mod out;
pub mod place;
pub mod plan;
pub mod plugin;
pub mod profile;
pub mod races;
pub mod reads;
pub mod reason;
pub mod say;
pub mod start;
pub mod stays;
pub mod store;
pub mod today;
pub mod views;
pub mod world;

use std::fmt;

/// Why the engine stopped.
#[derive(Debug)]
pub struct Error {
    what: String,
    early: Option<Box<Early>>,
}

/// Why a run ended whose results may come from what a unit of the same run made anew after it was read.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Early {
    /// The unit that made it, or `None` where another run did, or somebody while this one waited for another run.
    pub unit: Option<String>,
    /// What was read before, as a path in the root where it is one.
    pub read: String,
    /// The units whose outputs the run had put back. A run that goes on from this one finds them in their places.
    pub restored: Vec<String>,
}

impl fmt::Display for Early {
    fn fmt(&self, to: &mut fmt::Formatter) -> fmt::Result {
        match &self.unit {
            Some(unit) => write!(to, "{unit} made {} anew after the load of the project had read it", self.read),
            None => write!(to, "{} was made anew after the load of the project had read it", self.read),
        }
    }
}

/// What the engine's own functions give.
pub type Result<T> = std::result::Result<T, Error>;

impl Error {
    /// An error that says this.
    pub fn new(what: impl Into<String>) -> Self {
        Self { what: what.into(), early: None }
    }

    /// The error of a run that read something too early. Another run repairs that.
    pub fn read_too_early(early: Early) -> Self {
        let what = format!("{early}. Run again: this run may have used the old one");
        Self { what, early: Some(Box::new(early)) }
    }

    /// What was read too early, where it is one of [`Error::read_too_early`].
    pub fn early(&self) -> Option<&Early> {
        self.early.as_deref()
    }
}

impl fmt::Display for Error {
    fn fmt(&self, to: &mut fmt::Formatter) -> fmt::Result {
        to.write_str(&self.what)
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
        self.map_err(|error| Error::new(format!("{what}: {error}")))
    }
}
