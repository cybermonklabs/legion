//! What a run leaves below the cache for the next one, so that this can begin before Lake has loaded the project: the answer of
//! `lakeside`.
//!
//! It is a guess and nothing more. Before anything that stays, the run compares all of it with what Lake and Lean say now
//! ([`crate::plug::Guess`]), so a file that is damaged or old costs time and can not keep anything wrongly.

use crate::door;
use crate::graph::{Graph, Sources};
use crate::hold;
use crate::project::Project;
use incremental::Result;
use std::path::{Path, PathBuf};

/// The first line of the file. It is another one with each change of what stands below it.
const FORMAT: &str = "leanplug kept 2\n";

fn place(cache: &Path) -> PathBuf {
    cache.join("kept")
}

/// The project at `root` and its modules as the last run left them, with the sources as they are now. `None` where there was
/// none, or where it can not serve.
pub fn guess(root: &Path, cache: &Path, sources: &Sources) -> Option<(Project, Graph)> {
    let text = std::fs::read_to_string(place(cache)).ok()?;
    let said = text.strip_prefix(FORMAT)?;
    let project = Project::kept(said.to_owned(), root, &cache.canonicalize().ok()?)?;
    let graph = Graph::guess(&project, cache, sources)?;
    Some((project, graph))
}

/// Keeps this project for the next run. What can not be written costs that run time, and nothing else.
pub fn keep(project: &Project, graph: &Graph, cache: &Path) -> Result<()> {
    graph.keep_headers()?;
    let text = format!("{FORMAT}{}", project.said());
    let file = place(cache);
    if std::fs::read_to_string(&file).is_ok_and(|then| then == text) {
        return Ok(());
    }
    replace(&file, &text)
}

/// Puts a file with this text in place at once. Where that fails, the one from before stays.
pub(crate) fn replace(file: &Path, text: &str) -> Result<()> {
    door::pass()?;
    let new = file.with_extension(format!("{}.new", std::process::id()));
    let written = std::fs::write(&new, text);
    hold::at(&format!("{} is written", file.file_name().unwrap_or_default().display()));
    if written.and_then(|()| std::fs::rename(&new, file)).is_err() {
        let _ = std::fs::remove_file(&new);
    }
    Ok(())
}
