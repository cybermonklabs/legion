//! What a run leaves below the cache for the next one, so that this can begin before Lake has loaded the project: the answer of
//! `lakeside`, and the SHA-256 of the source of each module, by which the file of headers says what it imported.
//!
//! It is a guess and nothing more. Before anything that stays, the run compares all of it with what Lake and Lean say now
//! ([`crate::plug::Guess`]), so a file that is damaged or old costs time and can not keep anything wrongly.

use crate::door;
use crate::graph::{Graph, Sources};
use crate::hold;
use crate::project::Project;
use incremental::Result;
use std::collections::HashMap;
use std::fmt::Write as _;
use std::path::{Path, PathBuf};

/// The first line of the file. It is another one with each change of what stands below it.
const FORMAT: &str = "leanplug kept 1\n";

fn place(cache: &Path) -> PathBuf {
    cache.join("kept")
}

/// The project at `root` and its modules as the last run left them, with the sources as they are now. `None` where there was
/// none, or where it can not serve.
pub fn guess(root: &Path, cache: &Path, sources: &Sources) -> Option<(Project, Graph)> {
    let text = std::fs::read_to_string(place(cache)).ok()?;
    let rest = text.strip_prefix(FORMAT)?;
    let (said, rows) = rest.split_at(rest.find('\n')? + 1);
    let project = Project::kept(said.to_owned(), root, &cache.canonicalize().ok()?)?;
    let before: HashMap<&str, &str> = rows.lines().filter_map(|line| line.split_once('\t')).collect();
    let graph = Graph::guess(&project, cache, sources, &before)?;
    Some((project, graph))
}

/// Keeps this project for the next run. What can not be written costs that run time, and nothing else.
pub fn keep(project: &Project, graph: &Graph, cache: &Path) -> Result<()> {
    graph.keep_headers()?;
    let mut text = format!("{FORMAT}{}", project.said());
    for node in graph.nodes.iter().filter(|node| node.module.is_some() && !node.sha256.is_empty()) {
        let _ = writeln!(text, "{}\t{}", node.name, node.sha256);
    }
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
