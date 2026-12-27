package delivery

var headStoredAtWriterRead = "with stored as (" + headStoredAtQuery + ") select * from stored"

var sharedHeadRepoQuery = "select repo from (" + headStoredAtWriterRead + ") heads limit 1"

// SharedHeadRepo runs a distinct registered statement built from another read.
func SharedHeadRepo() string { return sharedHeadRepoQuery }

// CallSharedHeadRepo calls the registered owner.
func CallSharedHeadRepo() string { return SharedHeadRepo() }

// CallSharedHeadRepoLocalAlias calls a local alias of the registered owner.
func CallSharedHeadRepoLocalAlias() string {
	read := SharedHeadRepo
	return read()
}

var sharedHeadRepoOwnerAlias = SharedHeadRepo

// CallSharedHeadRepoGlobalAlias calls a package alias of the registered owner.
func CallSharedHeadRepoGlobalAlias() string { return sharedHeadRepoOwnerAlias() }

func sharedHeadRepoOwnerHelper() string { return SharedHeadRepo() }

// CallSharedHeadRepoHelper calls the registered owner through a helper.
func CallSharedHeadRepoHelper() string { return sharedHeadRepoOwnerHelper() }

// OrdinaryCanonicalWrapper calls the canonical owner, which remains valid.
func OrdinaryCanonicalWrapper() string { return storedAtRead(HeadAnswers{}) }

// ShortcutSharedHeadRepo bypasses the registered owner.
func ShortcutSharedHeadRepo() string { // want `^headsreads: ShortcutSharedHeadRepo runs sharedHeadRepoQuery, the one statement of the read sharedHeadRepoQuery, and not through SharedHeadRepo:` `^headsreads: ShortcutSharedHeadRepo runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return sharedHeadRepoQuery
}

// LocalAliasSharedHeadRepo bypasses the owner through a local statement alias.
func LocalAliasSharedHeadRepo() string { // want `^headsreads: LocalAliasSharedHeadRepo runs sharedHeadRepoQuery, the one statement of the read sharedHeadRepoQuery, and not through SharedHeadRepo:` `^headsreads: LocalAliasSharedHeadRepo runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	statement := sharedHeadRepoQuery
	return statement
}

var sharedHeadRepoStatementAlias = sharedHeadRepoQuery

// GlobalAliasSharedHeadRepo bypasses the owner through a package statement alias.
func GlobalAliasSharedHeadRepo() string { // want `^headsreads: GlobalAliasSharedHeadRepo runs sharedHeadRepoQuery, the one statement of the read sharedHeadRepoQuery, and not through SharedHeadRepo:` `^headsreads: GlobalAliasSharedHeadRepo runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return sharedHeadRepoStatementAlias
}

func sharedHeadRepoStatementHelper() string { return sharedHeadRepoQuery }

// HelperSharedHeadRepo bypasses the owner through a statement helper.
func HelperSharedHeadRepo() string { // want `^headsreads: HelperSharedHeadRepo runs sharedHeadRepoQuery, the one statement of the read sharedHeadRepoQuery, and not through SharedHeadRepo:` `^headsreads: HelperSharedHeadRepo runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return sharedHeadRepoStatementHelper()
}

var directCompositionQuery = "select repo from (" + headStoredAtWriterRead + ") direct_heads"

// CompositionDirect also reaches the underlying statement on a separate path.
func CompositionDirect() string { // want `^headsreads: CompositionDirect runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return directCompositionQuery + headStoredAtQuery
}

var localAliasCompositionQuery = "select repo from (" + headStoredAtWriterRead + ") local_heads"

// CompositionLocalAlias also reaches a local alias of the underlying statement.
func CompositionLocalAlias() string { // want `^headsreads: CompositionLocalAlias runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	statement := headStoredAtQuery
	return localAliasCompositionQuery + statement
}

var globalAliasCompositionQuery = "select repo from (" + headStoredAtWriterRead + ") global_heads"
var storedAtStatementAlias = headStoredAtQuery

// CompositionGlobalAlias also reaches a package alias of the underlying statement.
func CompositionGlobalAlias() string { // want `^headsreads: CompositionGlobalAlias runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return globalAliasCompositionQuery + storedAtStatementAlias
}

var helperCompositionQuery = "select repo from (" + headStoredAtWriterRead + ") helper_heads"

func storedAtStatementHelper() string { return headStoredAtQuery }

// CompositionHelper also reaches the underlying statement through a helper.
func CompositionHelper() string { // want `^headsreads: CompositionHelper runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return helperCompositionQuery + storedAtStatementHelper()
}

var functionAliasCompositionQuery = "select repo from (" + headStoredAtWriterRead + ") function_heads"
var storedAtFunctionAlias = storedAtStatementHelper

// CompositionFunctionAlias also reaches an alias of the underlying statement's helper.
func CompositionFunctionAlias() string { // want `^headsreads: CompositionFunctionAlias runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return functionAliasCompositionQuery + storedAtFunctionAlias()
}

var registeredStatementAlias = headStoredAtWriterRead

// RegisteredStatementAlias registers a re-export, not a distinct composition.
func RegisteredStatementAlias() string { // want `^headsreads: RegisteredStatementAlias runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return registeredStatementAlias
}

var registeredParenthesizedAlias = (headStoredAtWriterRead)

// RegisteredParenthesizedAlias registers a parenthesized re-export.
func RegisteredParenthesizedAlias() string { // want `^headsreads: RegisteredParenthesizedAlias runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return registeredParenthesizedAlias
}

var registeredFunctionAlias = storedAtStatementHelper

// RegisteredFunctionAlias registers an alias of a function returning the underlying statement.
func RegisteredFunctionAlias() string { // want `^headsreads: RegisteredFunctionAlias runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return registeredFunctionAlias()
}

var registeredFunctionCallAlias = storedAtStatementHelper()

// RegisteredFunctionCallAlias registers a function's unmodified result.
func RegisteredFunctionCallAlias() string { // want `^headsreads: RegisteredFunctionCallAlias runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return registeredFunctionCallAlias
}

var registeredEmptyComposition = headStoredAtQuery + ""

// RegisteredEmptyComposition adds no SQL to the underlying statement.
func RegisteredEmptyComposition() string { // want `^headsreads: RegisteredEmptyComposition runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return registeredEmptyComposition
}

var registeredWhitespaceComposition = " \n\t" + headStoredAtQuery

// RegisteredWhitespaceComposition changes no SQL beyond its whitespace.
func RegisteredWhitespaceComposition() string { // want `^headsreads: RegisteredWhitespaceComposition runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return registeredWhitespaceComposition
}

var registeredCommentComposition = "/* select /* nested with */ comment */ -- select\n" + headStoredAtWriterRead

// RegisteredCommentComposition adds only SQL comments to the underlying statement.
func RegisteredCommentComposition() string { // want `^headsreads: RegisteredCommentComposition runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return registeredCommentComposition
}

var registeredCarriageReturnComment = "--\r/*\nselect */ " + headStoredAtQuery

func RegisteredCarriageReturnComment() string { // want `^headsreads: RegisteredCarriageReturnComment runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return registeredCarriageReturnComment
}

var registeredLineFeedComment = "--\n/*\nselect */ " + headStoredAtQuery

func RegisteredLineFeedComment() string { // want `^headsreads: RegisteredLineFeedComment runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return registeredLineFeedComment
}

var carriageReturnComposition = "--\r/* select /* nested with */ comment */ select head from (" + headStoredAtWriterRead + ") carriage_heads"

func CarriageReturnComposition() string { return carriageReturnComposition }

var verticalTabComposition = "\vselect head from (" + headStoredAtWriterRead + ") vertical_heads"

func VerticalTabComposition() string { return verticalTabComposition }

var registeredTerminatedComposition = headStoredAtWriterRead + ";\n"

// RegisteredTerminatedComposition adds only a statement terminator.
func RegisteredTerminatedComposition() string { // want `^headsreads: RegisteredTerminatedComposition runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return registeredTerminatedComposition
}

var registeredSplitComment = "/*" + "select" + "*/" + headStoredAtWriterRead

func RegisteredSplitComment() string { // want `^headsreads: RegisteredSplitComment runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return registeredSplitComment
}

var registeredCommentSuffix = headStoredAtWriterRead + " /* " + "select" + " */"

func RegisteredCommentSuffix() string { // want `^headsreads: RegisteredCommentSuffix runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return registeredCommentSuffix
}

var registeredCalledComposition = "select repo from (" + storedAtStatementHelper() + ") heads"

func RegisteredCalledComposition() string { // want `^headsreads: RegisteredCalledComposition runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return registeredCalledComposition
}

var missingCompositionQuery = "select repo from (" + headStoredAtWriterRead + ") missing_heads"

// MissingComposition has no registered statement boundary.
func MissingComposition() string { // want `^headsreads: MissingComposition runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return missingCompositionQuery
}

var staleCompositionQuery = "select repo from (" + headStoredAtWriterRead + ") stale_heads"

// StaleComposition does not reach its registered statement.
func StaleComposition() string { // want `^headsreads: StaleComposition does not run staleCompositionQuery, the one statement of the read staleCompositionQuery$`
	return "select unrelated"
}

// ShortcutStaleComposition reaches the statement its registered owner does not run.
func ShortcutStaleComposition() string { // want `^headsreads: ShortcutStaleComposition runs staleCompositionQuery, the one statement of the read staleCompositionQuery, and not through StaleComposition:` `^headsreads: ShortcutStaleComposition runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return staleCompositionQuery
}

const delegatedCanonicalQuery = "select head from pull_request_heads where delegated = $1"

var delegatedDerivedQuery = "select repo from (" + delegatedCanonicalQuery + ") delegated_heads limit 1"

func DelegatedDerived() string { return delegatedDerivedQuery }

func DelegatedCanonical() string { // want `^headsreads: DelegatedCanonical does not run delegatedCanonicalQuery, the one statement of the read DelegatedCanonical$`
	return DelegatedDerived()
}

const indirectAliasCanonicalQuery = "select head from pull_request_heads where alias_owner = $1"

var indirectAliasDerivedQuery = "select head from (" + indirectAliasCanonicalQuery + ") alias_heads"
var indirectAliasStatement = indirectAliasDerivedQuery

func indirectAliasOwner() string { // want `^headsreads: indirectAliasOwner reaches its composed statement indirectAliasDerivedQuery indirectly, so it cannot own that composition\. Refer to the statement directly, with no indirect path$`
	return indirectAliasStatement
}

func IndirectAliasCanonical() string { return indirectAliasOwner() }

const indirectHelperCanonicalQuery = "select head from pull_request_heads where helper_owner = $1"

var indirectHelperDerivedQuery = "select head from (" + indirectHelperCanonicalQuery + ") helper_heads"

func indirectHelperStatement() string { return indirectHelperDerivedQuery }

func indirectHelperOwner() string { // want `^headsreads: indirectHelperOwner reaches its composed statement indirectHelperDerivedQuery indirectly, so it cannot own that composition\. Refer to the statement directly, with no indirect path$`
	return indirectHelperStatement()
}

func IndirectHelperCanonical() string { return indirectHelperOwner() }

const mixedOwnerCanonicalQuery = "select head from pull_request_heads where mixed_owner = $1"

var mixedOwnerDerivedQuery = "select head from (" + mixedOwnerCanonicalQuery + ") mixed_heads"
var mixedOwnerStatement = mixedOwnerDerivedQuery

func mixedCompositionOwner() string { // want `^headsreads: mixedCompositionOwner reaches its composed statement mixedOwnerDerivedQuery indirectly, so it cannot own that composition\. Refer to the statement directly, with no indirect path$`
	return mixedOwnerDerivedQuery + mixedOwnerStatement
}

func MixedOwnerCanonical() string { return mixedCompositionOwner() }

var privateCanonicalColumns, storedAtRead = "head", HeadStoredAt

var privateCanonicalQuery = "select " + privateCanonicalColumns + " from pull_request_heads where private_owner = $1"

func privateCanonicalStatement() string { return privateCanonicalQuery }

func privateCanonicalOwner() string { return privateCanonicalStatement() }

func CallPrivateCanonicalOwner() string { return privateCanonicalOwner() }

const privateAliasCanonicalQuery = "select head from pull_request_heads where private_alias = $1"

var privateAliasQuery = privateAliasCanonicalQuery

func privateAliasOwner() string { return privateAliasQuery }

func PrivateAliasCanonical() string { return privateAliasOwner() }

const privateDerivedCanonicalQuery = "select head from pull_request_heads where private_derived = $1"

var privateDerivedQuery = "select head from (" + privateDerivedCanonicalQuery + ") private_heads"

func privateDerivedOwner() string { return privateDerivedQuery }

func CallPrivateDerivedOwner() string { return privateDerivedOwner() }

func PrivateDerivedCanonical() string { // want `^headsreads: PrivateDerivedCanonical does not run privateDerivedCanonicalQuery, the one statement of the read PrivateDerivedCanonical$`
	return privateDerivedOwner()
}

var pairedVarDerivedQuery, pairedVarOtherDerivedQuery = "select head from (" + headStoredAtWriterRead + ") paired_var_heads",
	"select repo from (" + headStoredAtWriterRead + ") paired_var_other_heads"

func PairedVarDerived() string { return pairedVarDerivedQuery }

func PairedVarOtherDerived() string { return pairedVarOtherDerivedQuery }

const pairedConstColumns, pairedConstCanonicalQuery = "head", "select head from pull_request_heads where paired_const = $1"

var pairedConstPrivateQuery = "select " + pairedConstColumns + " from pull_request_heads where paired_const_private = $1"

func pairedConstPrivateStatement() string { return pairedConstPrivateQuery }

func pairedConstPrivateOwner() string { return pairedConstPrivateStatement() }

func CallPairedConstPrivate() string { return pairedConstPrivateOwner() }

func PairedConstCanonical() string { return pairedConstCanonicalQuery }

const pairedConstDerivedQuery, pairedConstOtherDerivedQuery = "select head from (" + pairedConstCanonicalQuery + ") paired_const_heads",
	"select head from (" + pairedConstCanonicalQuery + ") paired_const_other_heads"

func PairedConstDerived() string { return pairedConstDerivedQuery }

func PairedConstOtherDerived() string { return pairedConstOtherDerivedQuery }

const inheritedCanonicalQuery = "select head from pull_request_heads where inherited_const = $1"

const (
	inheritedTemplateQuery, inheritedTemplateColumns = "select head from (" + inheritedCanonicalQuery + ") inherited_heads", "head"
	inheritedDerivedQuery, inheritedColumns
	inheritedBypassQuery, inheritedBypassColumns
	inheritedResetTemplate = "head"
	inheritedResetColumns
)

func InheritedCanonical() string { return inheritedCanonicalQuery }

func InheritedDerived() string { return inheritedDerivedQuery }

func InheritedConstColumns() string { return inheritedColumns }

func InheritedResetColumns() string { return inheritedResetColumns }

func InheritedConstBypass() string { // want `^headsreads: InheritedConstBypass runs inheritedCanonicalQuery, the one statement of the read InheritedCanonical, and not through InheritedCanonical:`
	return inheritedBypassQuery
}

const unpairedCanonicalQuery = "select head from pull_request_heads where unpaired = $1"

func unpairedStatements() (string, string) { return unpairedCanonicalQuery, "head" }

var unpairedQuery, unpairedColumns = unpairedStatements()

func UnpairedCanonical() string { return unpairedCanonicalQuery }

func UnpairedStatementBypass() string { // want `^headsreads: UnpairedStatementBypass runs unpairedCanonicalQuery, the one statement of the read UnpairedCanonical, and not through UnpairedCanonical:`
	return unpairedQuery
}

func UnpairedSiblingBypass() string { // want `^headsreads: UnpairedSiblingBypass runs unpairedCanonicalQuery, the one statement of the read UnpairedCanonical, and not through UnpairedCanonical:`
	return unpairedColumns
}

const mixedFieldCanonicalQuery = "select head from pull_request_heads where mixed_field = $1"

var mixedFieldDerivedQuery = "select head from (" + mixedFieldCanonicalQuery + ") mixed_field_heads"

type readHolder struct{ selected headsStatement }

var configured = readHolder{selected: headsStatement{writer: mixedFieldDerivedQuery}}
var unconfigured = readHolder{selected: headsStatement{}}

func mixedFieldOwner(direct bool) string { // want `^headsreads: mixedFieldOwner reaches its composed statement mixedFieldDerivedQuery indirectly, so it cannot own that composition\. Refer to the statement directly, with no indirect path$`
	if direct {
		return mixedFieldDerivedQuery
	}
	return configured.selected.query(HeadAnswers{})
}

func MixedFieldCanonical() string { return mixedFieldOwner(true) }

const reverseMixedFieldCanonicalQuery = "select head from pull_request_heads where reverse_mixed_field = $1"

var reverseMixedFieldDerivedQuery = "select head from (" + reverseMixedFieldCanonicalQuery + ") reverse_mixed_field_heads"

type reverseReadHolder struct{ reverseSelected headsStatement }

var reverseUnconfigured = reverseReadHolder{reverseSelected: headsStatement{}}
var reverseConfigured = reverseReadHolder{reverseSelected: headsStatement{writer: reverseMixedFieldDerivedQuery}}

func reverseMixedFieldOwner(direct bool) string { // want `^headsreads: reverseMixedFieldOwner reaches its composed statement reverseMixedFieldDerivedQuery indirectly, so it cannot own that composition\. Refer to the statement directly, with no indirect path$`
	if direct {
		return reverseMixedFieldDerivedQuery
	}
	return reverseConfigured.reverseSelected.query(HeadAnswers{})
}

func ReverseMixedFieldCanonical() string { return reverseMixedFieldOwner(true) }

const underlyingFieldCanonicalQuery = "select head from pull_request_heads where underlying_field = $1"

var underlyingFieldDerivedQuery = "select head from (" + underlyingFieldCanonicalQuery + ") underlying_field_heads"

type underlyingReadHolder struct{ underlyingSelected headsStatement }

var underlyingConfigured = underlyingReadHolder{underlyingSelected: headsStatement{writer: underlyingFieldCanonicalQuery}}
var underlyingUnconfigured = underlyingReadHolder{underlyingSelected: headsStatement{}}

func UnderlyingFieldCanonical() string { return underlyingFieldCanonicalQuery }

func UnderlyingFieldOwner(direct bool) string { // want `^headsreads: UnderlyingFieldOwner runs underlyingFieldCanonicalQuery, the one statement of the read UnderlyingFieldCanonical, and not through UnderlyingFieldCanonical:`
	if direct {
		return underlyingFieldDerivedQuery
	}
	return underlyingConfigured.underlyingSelected.query(HeadAnswers{})
}

const reverseUnderlyingFieldCanonicalQuery = "select head from pull_request_heads where reverse_underlying_field = $1"

var reverseUnderlyingFieldDerivedQuery = "select head from (" + reverseUnderlyingFieldCanonicalQuery + ") reverse_underlying_field_heads"

type reverseUnderlyingReadHolder struct{ reverseUnderlyingSelected headsStatement }

var reverseUnderlyingUnconfigured = reverseUnderlyingReadHolder{reverseUnderlyingSelected: headsStatement{}}
var reverseUnderlyingConfigured = reverseUnderlyingReadHolder{reverseUnderlyingSelected: headsStatement{writer: reverseUnderlyingFieldCanonicalQuery}}

func ReverseUnderlyingFieldCanonical() string { return reverseUnderlyingFieldCanonicalQuery }

func ReverseUnderlyingFieldOwner(direct bool) string { // want `^headsreads: ReverseUnderlyingFieldOwner runs reverseUnderlyingFieldCanonicalQuery, the one statement of the read ReverseUnderlyingFieldCanonical, and not through ReverseUnderlyingFieldCanonical:`
	if direct {
		return reverseUnderlyingFieldDerivedQuery
	}
	return reverseUnderlyingConfigured.reverseUnderlyingSelected.query(HeadAnswers{})
}

const privatePlainCanonicalQuery = "select head from pull_request_heads where private_plain = $1"

func privatePlainCanonicalOwner() string { return privatePlainCanonicalQuery }

func CallPrivatePlainCanonicalOwner() string { return privatePlainCanonicalOwner() }

const omittedOwnerCanonicalQuery = "select head from pull_request_heads where omitted_owner = $1"

const omittedOwnerDerivedQuery = "select head from (" + omittedOwnerCanonicalQuery + ") omitted_owner_heads"

const (
	omittedOwnerRawTemplate = omittedOwnerCanonicalQuery
	omittedOwnerRaw
)

func OmittedOwnerCanonical() string { return omittedOwnerCanonicalQuery }

func OmittedOwnerComposition(raw bool) string { // want `^headsreads: OmittedOwnerComposition runs omittedOwnerCanonicalQuery, the one statement of the read OmittedOwnerCanonical, and not through OmittedOwnerCanonical:`
	if raw {
		return omittedOwnerRaw
	}
	return omittedOwnerDerivedQuery
}

type blankSlot struct{ blankPick headsStatement }

var blankSlots = []blankSlot{blankSlot{blankPick: headsStatement{}}}

var _, blankReady = copy(blankSlots, []blankSlot{blankSlot{blankPick: headsStatement{writer: headStoredAtQuery}}}), true

func BlankInitializerBypass() string { // want `^headsreads: BlankInitializerBypass runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return blankSlots[0].blankPick.query(HeadAnswers{})
}

var blankStringStatements, _ = []string{""}, copy(blankStringStatements, []string{headStoredAtQuery})

func BlankStringSiblingBypass() string { // want `^headsreads: BlankStringSiblingBypass runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return blankStringStatements[0]
}

var blankUnmentioned, blankSecondStatements, _ = "head", []string{""}, copy(blankSecondStatements, []string{pairedConstCanonicalQuery})

func BlankSecondSiblingBypass() string { // want `^headsreads: BlankSecondSiblingBypass runs pairedConstCanonicalQuery, the one statement of the read PairedConstCanonical, and not through PairedConstCanonical:`
	return blankSecondStatements[0]
}

func BlankUnmentionedSibling() string { return blankUnmentioned }

var _, blankSiblingCanonicalQuery = headStoredAtQuery, "select head from pull_request_heads where blank_sibling = $1"

func blankSiblingCanonicalOwner() string {
	_ = blankReady
	return blankSiblingCanonicalQuery
}

func CallBlankSiblingCanonicalOwner() string { return blankSiblingCanonicalOwner() }

type elidedBlankSlot struct{ elidedBlankPick headsStatement }

var elidedBlankSlots = []elidedBlankSlot{{elidedBlankPick: headsStatement{}}}

var _, elidedBlankReady = copy(elidedBlankSlots, []elidedBlankSlot{{elidedBlankPick: headsStatement{writer: headStoredAtQuery}}}), true

func ElidedBlankInitializerBypass() string { // want `^headsreads: ElidedBlankInitializerBypass runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return elidedBlankSlots[0].elidedBlankPick.query(HeadAnswers{})
}

func ElidedBlankSiblingBypass() string { // want `^headsreads: ElidedBlankSiblingBypass runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	if !elidedBlankReady {
		return ""
	}
	return elidedBlankSlots[0].elidedBlankPick.query(HeadAnswers{})
}

var _, elidedBlankSiblingCanonicalQuery = headStoredAtQuery, "select head from pull_request_heads where elided_blank_sibling = $1"

func elidedBlankSiblingCanonicalOwner() string {
	_ = elidedBlankReady
	_ = genericView
	return elidedBlankSiblingCanonicalQuery
}

func CallElidedBlankSiblingCanonicalOwner() string { return elidedBlankSiblingCanonicalOwner() }

type elidedCleanSlot struct{ elidedCleanPick headsStatement }

var elidedCleanSlots = []elidedCleanSlot{{elidedCleanPick: headsStatement{}}}

func ElidedBlankInitializerClean() string {
	return elidedCleanSlots[0].elidedCleanPick.query(HeadAnswers{})
}

type elidedMapSlot struct{ elidedMapPick headsStatement }

var elidedMapSlots = map[string]*elidedMapSlot{"head": {elidedMapPick: headsStatement{}}}

var _ = func() bool {
	elidedMapSlots = map[string]*elidedMapSlot{"head": {elidedMapPick: headsStatement{writer: headStoredAtQuery}}}
	return true
}()

func ElidedMapPointerBypass() string { // want `^headsreads: ElidedMapPointerBypass runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return elidedMapSlots["head"].elidedMapPick.query(HeadAnswers{})
}

type genericSlot[T any] struct{ genericPick headsStatement }

var genericSaved genericSlot[int]

var genericView, _ = &genericSaved, func() bool {
	genericSaved = genericSlot[int]{genericPick: headsStatement{writer: headStoredAtQuery}}
	return true
}()

func GenericBlankInitializerBypass() string { // want `^headsreads: GenericBlankInitializerBypass runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return genericSaved.genericPick.query(HeadAnswers{})
}

type pairedGenericSlot[T, U any] struct{ pairedGenericPick headsStatement }

var pairedGenericSlots = []pairedGenericSlot[int, string]{{pairedGenericPick: headsStatement{}}}

var _, pairedGenericReady = copy(pairedGenericSlots, []pairedGenericSlot[int, string]{{pairedGenericPick: headsStatement{writer: headStoredAtQuery}}}), true

func GenericElidedBlankInitializerBypass() string { // want `^headsreads: GenericElidedBlankInitializerBypass runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return pairedGenericSlots[0].pairedGenericPick.query(HeadAnswers{})
}

const blankClosureCanonicalQuery = "select head from pull_request_heads where blank_closure = $1"

var blankClosureDerivedQuery = "select head from (" + blankClosureCanonicalQuery + ") blank_closure_heads"

type blankClosureReadHolder struct{ blankClosureSelected headsStatement }

var blankClosureConfigured blankClosureReadHolder

var blankClosureUnconfigured, _ = blankClosureReadHolder{
	blankClosureSelected: headsStatement{},
}, func() bool {
	blankClosureConfigured = blankClosureReadHolder{
		blankClosureSelected: headsStatement{writer: blankClosureCanonicalQuery},
	}
	return true
}()

func BlankClosureCanonical() string { return blankClosureCanonicalQuery }

func BlankClosureOwner(direct bool) string { // want `^headsreads: BlankClosureOwner runs blankClosureCanonicalQuery, the one statement of the read BlankClosureCanonical, and not through BlankClosureCanonical:`
	if direct {
		return blankClosureDerivedQuery
	}
	return blankClosureConfigured.blankClosureSelected.query(HeadAnswers{})
}

const (
	omittedPlainTemplateQuery = "select head from pull_request_heads where omitted_plain = $1"
	omittedPlainCanonicalQuery
)

func omittedPlainCanonicalOwner() string { return omittedPlainCanonicalQuery }

func CallOmittedPlainCanonicalOwner() string { return omittedPlainCanonicalOwner() }

var pairedFirstReference, pairedSecondReference = headStoredAtQuery, pairedConstCanonicalQuery

func PairedVarSecondSiblingBypass() string { // want `^headsreads: PairedVarSecondSiblingBypass runs pairedConstCanonicalQuery, the one statement of the read PairedConstCanonical, and not through PairedConstCanonical:`
	return pairedSecondReference
}

const pairedConstFirstReference, pairedConstSecondReference = headStoredAtQuery, pairedConstCanonicalQuery

func PairedConstSecondSiblingBypass() string { // want `^headsreads: PairedConstSecondSiblingBypass runs pairedConstCanonicalQuery, the one statement of the read PairedConstCanonical, and not through PairedConstCanonical:`
	return pairedConstSecondReference
}

const mixedInheritedCanonicalQuery = "select head from pull_request_heads where mixed_inherited = $1"

const mixedInheritedDerivedQuery = "select head from (" + mixedInheritedCanonicalQuery + ") mixed_inherited_heads"

const (
	mixedInheritedTemplate = mixedInheritedDerivedQuery
	mixedInheritedStatement
)

func mixedInheritedOwner() string { // want `^headsreads: mixedInheritedOwner reaches its composed statement mixedInheritedDerivedQuery indirectly, so it cannot own that composition\. Refer to the statement directly, with no indirect path$`
	return mixedInheritedDerivedQuery + mixedInheritedStatement
}

func MixedInheritedCanonical() string { return mixedInheritedOwner() }

const storedReassemblyRelation = `pull_request_heads (repo, checked_at) as not materialized (
	select repo, checked_at from public.pull_request_heads)`

const storedReassemblyWith = "with recursive " + storedReassemblyRelation + "\n"

const storedReassemblyQuery = "select repo, checked_at from pull_request_heads where repo = $1"

const storedReassemblyWriterRead = storedReassemblyWith + storedReassemblyQuery

func StoredReassembly() string { return storedReassemblyWriterRead }

var registeredStoredReassembly = "with recursive " + storedReassemblyRelation + "\n" + storedReassemblyQuery

func RegisteredStoredReassembly() string { // want `^headsreads: RegisteredStoredReassembly runs storedReassemblyQuery, the one statement of the read StoredReassembly, and not through StoredReassembly:`
	return registeredStoredReassembly
}

var storedReassemblyOuterQuery = "select repo from (" + storedReassemblyWriterRead + ") reassembled_heads limit 1"

func StoredReassemblyOuter() string { return storedReassemblyOuterQuery }

var storedReassemblyCTEQuery = "with attributed as (" + storedReassemblyWriterRead + ") /* select /* nested table */ values */ select repo from attributed limit 1"

func StoredReassemblyCTE() string { return storedReassemblyCTEQuery }

var storedReassemblyValuesQuery = "with stored as (" + storedReassemblyWriterRead + ") values (1)"

func StoredReassemblyValues() string { return storedReassemblyValuesQuery }

var storedReassemblyTableQuery = "with stored as (" + storedReassemblyWriterRead + ") table stored"

func StoredReassemblyTable() string { return storedReassemblyTableQuery }

var registeredStoredComment = "with stored as (" + storedReassemblyWriterRead + ") /* select /* nested values */ table */ " + storedReassemblyQuery

func RegisteredStoredComment() string { // want `^headsreads: RegisteredStoredComment runs storedReassemblyQuery, the one statement of the read StoredReassembly, and not through StoredReassembly:`
	return registeredStoredComment
}

var registeredStoredInnerQuery = "with stored as (select repo from public.pull_request_heads) " + storedReassemblyQuery

func RegisteredStoredInnerQuery() string { // want `^headsreads: RegisteredStoredInnerQuery runs storedReassemblyQuery, the one statement of the read StoredReassembly, and not through StoredReassembly:`
	return registeredStoredInnerQuery
}

type aliasSlot struct{ aliasPick headsStatement }

var elidedAliasSlots = make([]aliasSlot, 1)

var _, elidedAliasSelected = copy(elidedAliasSlots, []aliasSlot{{aliasPick: headsStatement{writer: headStoredAtQuery}}}), elidedAliasSlots

func AliasBypass() string { // want `^headsreads: AliasBypass runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return elidedAliasSelected[0].aliasPick.query(HeadAnswers{})
}
