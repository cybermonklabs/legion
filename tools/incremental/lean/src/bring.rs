//! `leanplug bring`: what `lake env lean FILE` needs before it starts. Where `LAKE_REMOTE_EXEC_LAZY=1` leaves the files of the modules
//! on the build service, the modules that `FILE` imports are not here. Lake brings those of its own builds, by its traces, and knows
//! nothing of the results of this program.
//!
//! It builds nothing and decides nothing, as with Lake: each module has the files of its newest result of this checkout, also where
//! its source changed since then.

use crate::graph::Graph;
use crate::plug::Compiler as _;
use crate::project::Project;
use crate::service::Service;
use incremental::store::{Record, Store};
use incremental::{On as _, Result};
use std::collections::HashSet;
use std::path::{Path, PathBuf};
use std::rc::Rc;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Mutex, PoisonError};

/// For how many modules files come at once.
const AT_ONCE: usize = 64;

/// Where the programs, the results and the project are.
pub struct Places {
    /// The program `lakeside`.
    pub lakeside: PathBuf,
    /// The program `farside`.
    pub farside: PathBuf,
    /// The results.
    pub store: PathBuf,
    /// What saves time in the next run.
    pub cache: PathBuf,
    /// The project.
    pub root: PathBuf,
}

/// The newest result of the unit that a build of this checkout made or took.
fn newest<'s>(store: &'s Store, unit: &str, root: &str) -> Option<&'s Rc<Record>> {
    let records = store.records(unit);
    records.iter().find(|record| record.maker.by.get("root").is_some_and(|by| by == root)).or_else(|| records.first())
}

/// Brings the files of all modules that these sources import, where they are not here. Says how many came, and why one did not.
pub fn for_sources(places: &Places, sources: &[PathBuf]) -> Result<(usize, Vec<String>)> {
    let root = places.root.canonicalize().on(places.root.display())?;
    let sources: Vec<PathBuf> =
        sources.iter().map(|source| source.canonicalize().on(source.display())).collect::<Result<_>>()?;
    let opening = Service::open(&places.farside, &root)?;
    let mut project = Project::load(&places.lakeside, &root, &places.cache)?;
    let paths: Vec<&Path> = sources.iter().map(PathBuf::as_path).collect();
    // Lean says itself what is wrong with a source that it can not read.
    let imports = project.headers(&paths)?.into_iter().flatten().flat_map(|header| header.imports);
    let mut targets: Vec<String> =
        imports.map(|import| import.module).filter(|name| project.module(name).is_some()).collect();
    targets.sort();
    targets.dedup();
    if targets.is_empty() {
        return Ok((0, Vec::new()));
    }
    project.targets = targets;
    let graph = Graph::find(&project, &places.cache)?;
    let service = opening.answered(HashSet::new())?;
    project.compiles_elsewhere(service.runtime(), service.launcher_sha256(), service.tools());
    let store = Store::open(&places.store)?;
    project.knows_from(store.objects());
    let by = root.display().to_string();
    let mut units: Vec<&str> = Vec::new();
    for node in graph.nodes.iter().filter(|node| node.module.is_some()) {
        project.known.result(&node.name, newest(&store, &node.name, &by).map(Rc::as_ref));
        units.push(&node.name);
    }
    drop(store);
    let (next, came, failed) = (AtomicUsize::new(0), AtomicUsize::new(0), Mutex::new(Vec::new()));
    let brings = || {
        while let Some(unit) = units.get(next.fetch_add(1, Ordering::Relaxed)) {
            let why = match service.bring(&project, &graph, unit) {
                Ok(Ok(count)) => {
                    came.fetch_add(count, Ordering::Relaxed);
                    continue;
                }
                Ok(Err(why)) => why,
                Err(error) => error.to_string(),
            };
            failed.lock().unwrap_or_else(PoisonError::into_inner).push(why);
        }
    };
    std::thread::scope(|scope| {
        for _ in 1..AT_ONCE.min(units.len()) {
            if std::thread::Builder::new().spawn_scoped(scope, brings).is_err() {
                break;
            }
        }
        brings();
    });
    let mut failed = failed.into_inner().unwrap_or_else(PoisonError::into_inner);
    failed.sort();
    Ok((came.into_inner(), failed))
}
