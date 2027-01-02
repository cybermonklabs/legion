//! A step that a build service runs, by the request that Lake sends for it (`Lake.NativeAction.request`). Its file stays there, and its
//! record says which it is ([`THERE`]). The service runs it in a directory with its inputs and nothing else, and its tools are of the
//! image that the request names. So its record is the command and the digests of these inputs, and no recorder has to see it.

use super::{Linked, Made, Step, VERSION, object_files, on};
use crate::compile::THERE;
use crate::known::From;
use crate::project::{Lib, Project, sha256};
use incremental::message::{Answer, Asked, Output, Question};
use incremental::{Error, Result};
use serde_json::{Value, json};
use std::collections::BTreeMap;
use std::path::{Path, PathBuf};

/// What the service needs for a step beside its inputs.
pub(crate) struct Action {
    /// What it makes, as Lake names it (`Lake.NativeKind`).
    kind: &'static str,
    /// The name of its file there.
    name: String,
    /// The names of its inputs there, in their order.
    inputs: Vec<String>,
    /// The arguments of its library.
    args: Vec<String>,
}

/// A file that a step gets.
pub(crate) struct Given {
    /// The unit that made it.
    pub need: String,
    /// Its digest as the service names it.
    pub digest: String,
    /// Where it is here, if it did not stay there.
    here: Option<PathBuf>,
    /// The question of the step's record that it answers.
    pub asked: Asked,
}

/// The name there of a shared library (`Lake.remoteModulePluginPath`, `Lake.remoteLibraryPath`).
pub(crate) fn library(libs: &[Lib], file: &Path) -> String {
    match libs.iter().find(|lib| lib.native.shared_file == file) {
        Some(lib) => format!("native/{}/library/lib{}.so", lib.package_there, lib.native.lib_name),
        None => {
            let lib = libs.iter().find(|lib| file.parent() == Some(&lib.lib_dir));
            let name = file.file_name().unwrap_or_default().to_string_lossy();
            format!("native/{}/module/{name}", lib.map_or("", |lib| &lib.package_there))
        }
    }
}

/// The name there of a file that a module's C code is in or is made into (`Lake.remoteIrPath`).
fn of_code(project: &Project, module: usize, ending: &str) -> String {
    let module = &project.modules[module];
    format!("ir/{}/{}.{ending}", project.lib(module).package_there, module.path)
}

pub(crate) fn action(project: &Project, step: &Step) -> Result<Action> {
    let lib = &project.libs[step.lib].native;
    if let (Made::Object, Some(module)) = (step.made, step.module) {
        let args = lib.weak_leanc_args.iter().chain(&lib.leanc_args).cloned();
        return Ok(Action {
            kind: "cCompile",
            name: of_code(project, module, "c.o.export"),
            inputs: vec![of_code(project, module, "c")],
            args: args.chain(["-DLEAN_EXPORTING".to_owned()]).collect(),
        });
    }
    let object = |need: &String| {
        let module = need.strip_suffix(":c.o").and_then(|name| project.module(name));
        let module = module.ok_or_else(|| Error::new(format!("{} links {need}, which is no object", step.name)))?;
        Ok(of_code(project, module, "c.o.export"))
    };
    Ok(Action {
        kind: if step.made == Made::ModuleLib { "linkShared" } else { "linkSharedLibrary" },
        name: library(&project.libs, &step.output),
        inputs: step.needs.iter().take(step.inputs.len()).map(object).collect::<Result<_>>()?,
        args: lib.link_args.clone(),
    })
}

/// The identity of a step there ([`super::identity`]): `tools` is what its request holds for every step.
pub(super) fn identity(project: &Project, step: &Step, tools: &str) -> Result<String> {
    let Action { kind, name, inputs, args } = action(project, step)?;
    // Which file stayed there was no text of the record in earlier versions, and no build reads what they wrote.
    let of = json!([VERSION, "its record says what stayed there", step.name, kind, tools, name, inputs, args]);
    Ok(sha256(of.to_string().as_bytes()))
}

/// The digest of a module's C code as the service names it, and the question on which that rests.
pub(crate) fn code(project: &Project, module: usize) -> Result<(String, Question)> {
    let (c, _) = object_files(project, module);
    let module = &project.modules[module];
    let of = |part: &str| Question::Output(module.name.clone(), part.to_owned());
    // On the build service: the C code of the result that the build knows, whatever lies here ([`crate::known`]).
    if project.is_elsewhere {
        let (digest, from) = project.known.digest(&module.name, "c", &c)?;
        return Ok((digest, of(if from == From::Stayed { THERE } else { "c" })));
    }
    let digest = project.digests.of(&c).map_err(|error| on(&c, error))?;
    let size = c.metadata().map_err(|error| on(&c, error))?.len();
    Ok((format!("{digest}/{size}"), of("c")))
}

/// The digest of the file of the native step `unit`, as the service names it, from the result that the build knows of the step
/// ([`crate::known`]), whatever lies at `file`.
pub(crate) fn known(project: &Project, unit: &str, file: &Path) -> Result<String> {
    let part = project.steps_there.get(unit).map_or("so", |step| step.made.names().0);
    Ok(project.known.digest(unit, part, file)?.0)
}

/// What a run asks of the native file of the step `unit` that it gets from the service: what the record of the result that it gets
/// the file of says of it ([`known`]).
pub(crate) fn asked(project: &Project, unit: &str) -> Result<Asked> {
    let none = || Error::new(format!("this build knows no file of {unit} on the build service"));
    let text = project.known.stayed_text_of(unit).ok_or_else(none)?;
    Ok(Asked::Got(Question::Output(unit.to_owned(), THERE.to_owned()), Answer::Found(text)))
}

/// The files that a step gets, as they are now.
pub(crate) fn given(project: &Project, step: &Step) -> Result<Vec<Given>> {
    if let (Made::Object, Some(module)) = (step.made, step.module) {
        let (digest, rests_on) = code(project, module)?;
        let need = project.modules[module].name.clone();
        // What goes by its path is the store's object, with the same bytes. Where the store has none, the service has to.
        let is_here = matches!(&rests_on, Question::Output(_, part) if part == "c");
        let here = is_here.then(|| project.known.file(&digest, true)).flatten();
        let asked = Asked::Got(Question::Own("code".to_owned(), need.clone()), Answer::Found(digest.clone()));
        return Ok(vec![Given { need, digest, here, asked }]);
    }
    let object = |(need, file): (&String, &PathBuf)| {
        Ok(Given { need: need.clone(), digest: known(project, need, file)?, here: None, asked: asked(project, need)? })
    };
    step.needs.iter().zip(&step.inputs).map(object).collect()
}

/// The request for a step, without the inputs that `is_in` leaves out.
pub(crate) fn request(
    project: &Project,
    step: &Step,
    given: &[Given],
    is_in: impl Fn(&Given) -> bool,
    is_new: bool,
) -> Result<Value> {
    let Action { kind, name, inputs, args } = action(project, step)?;
    let inputs = inputs.iter().zip(given).filter(|(_, of)| is_in(of));
    let inputs: Vec<Value> = inputs.map(|(name, of)| json!([name, [of.digest, of.here]])).collect();
    Ok(json!({"kind": kind, "target": step.name, "name": name, "args": args, "inputs": inputs, "is_new": is_new}))
}

/// What the record of a step says whose file stays on the service. One that lies at its place here is of another result, and goes.
pub(crate) fn takes(project: &Project, step: &Step, digest: &str) -> Result<Linked> {
    if step.output.symlink_metadata().is_ok() {
        // No other build writes here until the engine lets the step go ([`crate::lock`]).
        project.locks.wait(&crate::lock::of_native(project, &step.output))?;
        match std::fs::remove_file(&step.output) {
            Err(error) if error.kind() != std::io::ErrorKind::NotFound => return Err(on(&step.output, error)),
            _ => {}
        }
    }
    let text = crate::known::stayed_text([(step.made.names().0, digest)]);
    Ok(Linked { outputs: BTreeMap::from([(THERE.to_owned(), Output::Text(text))]), ..Linked::default() })
}
