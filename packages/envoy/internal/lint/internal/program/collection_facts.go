package program

// StorageRootKind identifies declaration-relative collection storage.
type StorageRootKind uint8

const (
	RootParameter StorageRootKind = iota + 1
	RootReceiver
	RootResult
	RootPackageVar
	RootFresh
	RootCallResult
	RootUnknown
)

// StorageRoot names a declaration slot, package variable or bounded syntax site.
type StorageRoot struct {
	Kind StorageRootKind
	Slot int
	Site int
	Name string
}

// StorageStep is a field, element, dereference or interface-box projection.
type StorageStep struct {
	Kind  string
	Name  string
	Field string
}

// StoragePath is a finite projection from a declaration-relative root.
type StoragePath struct {
	Root  StorageRoot
	Steps []StorageStep
}

// StorageActionKind distinguishes observation, mutation and alias transfer.
type StorageActionKind uint8

const (
	StorageRead StorageActionKind = iota + 1
	StorageWrite
	StorageReturn
	StorageRetain
	StorageInvoke
	StorageEscape
)

// StorageAction records one backing-storage operation or alias transfer.
type StorageAction struct {
	Kind                         StorageActionKind
	From, To                     StoragePath
	Site                         int
	Reason                       string
	SourceFile, SourcePath, Code string
	Target                       int
}

// StorageBinding maps caller storage to a declaration operand or a selected result.
type StorageBinding struct{ From, To StoragePath }

// ProofCondition identifies a structural context callback exclusion.
type ProofCondition struct {
	Key      string
	Setter   Ref
	Function Ref
	Site     int
	Code     string
}

// ProofDependency retains a supplier's declaration identity and syntax digest.
type ProofDependency struct {
	Declaration Ref
	Code        string
	Kind        string
}

// EffectUnknown records a storage operation for which no closed fact exists.
type EffectUnknown struct {
	Path   StoragePath
	Site   int
	Reason string
}

// StorageCall records declaration-slot bindings and selected result destinations.
type StorageCall struct {
	Callee            Ref
	Site              int
	Bindings, Results []StorageBinding
	Arguments         []StorageArgument
	Conditions        []ProofCondition
	Callbacks         []StorageCallback
	FuncStorage       []StoragePath
	Interface, Method int
	StoredKey         string
	Dynamic           bool
}

// StorageArgument preserves exact builtin types, including boxed composite elements.
type StorageArgument struct {
	Slot     int
	To       StoragePath
	Types    []string
	Complete bool
	Paths    []StoragePath
}

// CollectionEffect is a source-derived finite storage graph for one declaration.
type CollectionEffect struct {
	Function       Ref
	Code           string
	At             Pos
	Complete       bool
	Actions        []StorageAction
	Calls          []StorageCall
	Dependencies   []ProofDependency
	Conditions     []ProofCondition
	Unknown        []EffectUnknown
	Values         []StorageValue
	CallbackValues []CollectionCallbackValue
}

// CollectionObligation binds an actual storage root to its complete caller graph.
type CollectionObligation struct {
	Function Ref
	Storage  StoragePath
	Result   int
	Role     string
	Modeled  []StoragePath
}

// CollectionHook identifies a module configuration hook and its enclosing code.
type CollectionHook struct {
	Kind     string
	Function Ref
	Site     int
	Code     string
	At       Pos
}

// StorageValue keeps the exact concrete alternatives boxed at a storage path.
type StorageValue struct {
	Path     StoragePath
	Sources  []StoragePath
	Concrete string
	Type     string
	Types    []string
	Complete bool
}

// StorageCallback identifies a checked function value passed to an external call.
type StorageCallback struct {
	Slot     int
	Function Ref
	Storage  []StoragePath
}
