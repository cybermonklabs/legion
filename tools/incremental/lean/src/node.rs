//! A module that a build needs, with its imports.

/// An import of a module that was found.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Edge {
    /// The module, by its place in the list of all that a build needs.
    pub node: usize,
    /// `import all`.
    pub all: bool,
    /// `public import`.
    pub public: bool,
    /// `meta import`.
    pub meta: bool,
}

/// Why no compile of a module can begin.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Stops {
    /// Its header can not be read, and why.
    Header(String),
    /// It imports modules that a library takes for its own, and that have no file.
    Lost(Vec<String>),
    /// It imports a module that is nowhere.
    Nobody(String),
    /// It imports itself by way of these modules, the first one at the end again.
    Circle(Vec<String>),
}

/// A module.
#[derive(Clone, Debug, Default)]
pub struct Node {
    /// Its name.
    pub name: String,
    /// Its place among the modules of the project, or none for a module of the toolchain.
    pub module: Option<usize>,
    /// Whether it has the `module` header.
    pub is_module: bool,
    /// Its imports in the order of the source, with those that Lean adds.
    pub imports: Vec<Edge>,
    /// The SHA-256 of the source from which these are. Empty for a module of the toolchain.
    pub sha256: String,
    /// Whether its compile may have the option `usage.strict` (`Lake.Usage.mayBeStrict`).
    pub is_strict: bool,
    /// The size of that source.
    pub size: u64,
    /// Why it can not be compiled, such as an import that is not there.
    pub problem: Option<String>,
    /// The same for who says it as Lake does.
    pub stops: Option<Stops>,
}
