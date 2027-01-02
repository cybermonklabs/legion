//! Takes the files that another build of the project made, in place of a compile. With it a test decides in seconds what a build
//! of a day decided.

use crate::compile::{Compiled, Files, left_in, output_of};
use crate::graph::Graph;
use crate::plug::Compiler;
use crate::project::{Lib, Project};
use incremental::{Error, On, Result};
use std::collections::BTreeMap;
use std::path::PathBuf;
use std::time::Instant;

/// The build whose files are taken.
pub struct Taken {
    /// The root of its project, with every file at the path that it has in this one.
    pub from: PathBuf,
}

/// The files of a module that others or people read.
const PARTS: [&str; 8] = ["olean", "ilean", "c", "olean.server", "olean.private", "ir.sig", "ir", "qcontrib"];

impl Compiler for Taken {
    fn refuses(&self, _: &Lib) -> Option<String> {
        None
    }

    fn loads(&self) -> bool {
        false
    }

    fn compile(&self, project: &Project, graph: &Graph, node: usize) -> Result<Compiled> {
        let begun = Instant::now();
        let name = &graph.nodes[node].name;
        let module =
            graph.nodes[node].module.ok_or_else(|| Error::new(format!("{name} is no module of the project")))?;
        let module = &project.modules[module];
        let lib = project.lib(module);
        let files = Files::of(lib, module);
        let theirs = |file: &PathBuf| self.from.join(project.name(file));
        let (mut outputs, mut left, mut placed) = (BTreeMap::new(), BTreeMap::new(), Vec::new());
        // No other build writes here until the engine lets the module go ([`crate::lock`]). What an earlier result left goes
        // first, as for a compile.
        project.locks.wait(&crate::lock::of_module(lib, &module.name))?;
        crate::compile::clear_for(lib, module, &[])?;
        for part in PARTS {
            let file = files.part(part);
            let from = theirs(&file);
            let _ = std::fs::remove_file(&file);
            if !from.exists() {
                continue;
            }
            std::fs::create_dir_all(file.parent().expect("it is in a directory")).on(file.display())?;
            left.insert(part.to_owned(), left_in(&from).on(from.display())?);
            std::fs::copy(&from, &file).on(from.display())?;
            outputs.insert(part.to_owned(), output_of(project, lib, part, &file)?);
            placed.push(file);
        }
        let failed = (!outputs.contains_key("qcontrib")).then(|| "the other build has no record of it".to_owned());
        incremental::clock::settle(&placed);
        Ok(Compiled {
            failed,
            log: None,
            outputs,
            left,
            asked: Vec::new(),
            touched: Vec::new(),
            wrote_unsaid: false,
            keys: std::fs::read(theirs(&files.part("qkeys"))).ok(),
            missing: Vec::new(),
            took_ms: u64::try_from(begun.elapsed().as_millis()).unwrap_or(u64::MAX),
            again: None,
        })
    }
}
