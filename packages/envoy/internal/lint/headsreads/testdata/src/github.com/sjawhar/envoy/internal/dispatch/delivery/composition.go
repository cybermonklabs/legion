package delivery

var sharedHeadRepoQuery = "select repo from pull_request_heads where shared = $1 limit 1"

func SharedHeadRepo() string { return sharedHeadRepoQuery }

func CallSharedHeadRepo() string { return SharedHeadRepo() }

func CallSharedHeadRepoLocalAlias() string {
	read := SharedHeadRepo
	return read()
}

var sharedHeadRepoOwnerAlias = SharedHeadRepo

func CallSharedHeadRepoGlobalAlias() string { return sharedHeadRepoOwnerAlias() }

func sharedHeadRepoOwnerHelper() string { return SharedHeadRepo() }

func CallSharedHeadRepoHelper() string { return sharedHeadRepoOwnerHelper() }

func OrdinaryCanonicalWrapper() string { return storedAtRead(HeadAnswers{}) }

func ShortcutSharedHeadRepo() string { // want `^headsreads: ShortcutSharedHeadRepo runs sharedHeadRepoQuery, the one statement of the read sharedHeadRepoQuery, and not through SharedHeadRepo:`
	return sharedHeadRepoQuery
}

func LocalAliasSharedHeadRepo() string { // want `^headsreads: LocalAliasSharedHeadRepo runs sharedHeadRepoQuery, the one statement of the read sharedHeadRepoQuery, and not through SharedHeadRepo:`
	statement := sharedHeadRepoQuery
	return statement
}

var sharedHeadRepoStatementAlias = sharedHeadRepoQuery

func GlobalAliasSharedHeadRepo() string { // want `^headsreads: GlobalAliasSharedHeadRepo runs sharedHeadRepoQuery, the one statement of the read sharedHeadRepoQuery, and not through SharedHeadRepo:`
	return sharedHeadRepoStatementAlias
}

func sharedHeadRepoStatementHelper() string { return sharedHeadRepoQuery }

func HelperSharedHeadRepo() string { // want `^headsreads: HelperSharedHeadRepo runs sharedHeadRepoQuery, the one statement of the read sharedHeadRepoQuery, and not through SharedHeadRepo:`
	return sharedHeadRepoStatementHelper()
}

func storedAtStatementHelper() string { return headStoredAtQuery }

var storedAtFunctionAlias = storedAtStatementHelper

func FunctionAliasStatementBypass() string { // want `^headsreads: FunctionAliasStatementBypass runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return storedAtFunctionAlias()
}

var storedAtCallAlias = storedAtStatementHelper()

func FunctionCallStatementBypass() string { // want `^headsreads: FunctionCallStatementBypass runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return storedAtCallAlias
}

const pairHeadsQuery = "select head from pull_request_heads where pair_issue = $1"

var pairSharedQuery = "with attributed as (" + pairHeadsQuery + ") select h.* from attributed h where h.head_sha = $2"

type pairReader struct{ pairRead headsStatement }

func newPairReader() *pairReader {
	return &pairReader{pairRead: headsStatement{writer: pairHeadsQuery}}
}

func (r *pairReader) PairHeads(shared bool) string {
	if shared {
		return pairSharedQuery
	}
	return r.pairRead.query(HeadAnswers{})
}

func SharedPairRepo() string { return newPairReader().PairHeads(true) }

const blockStart = "/*"

var registeredCarriageReturnComment = "--\r" + blockStart + "\nselect */ " + headStoredAtQuery

func RegisteredCarriageReturnComment() string { // want `^headsreads: RegisteredCarriageReturnComment runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return registeredCarriageReturnComment
}

var registeredWhitespaceComposition, _ = "select " + "1", func() bool {
	registeredWhitespaceComposition = headStoredAtQuery
	return true
}()

func RegisteredWhitespaceComposition() string { // want `^headsreads: RegisteredWhitespaceComposition runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return registeredWhitespaceComposition
}

var missingCompositionQuery = "select repo from (" + headStoredAtQuery + ") missing_heads"

func MissingComposition() string { // want `^headsreads: MissingComposition runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return missingCompositionQuery
}

var staleCompositionQuery = "select repo from pull_request_heads where stale = $1"

func StaleComposition() string { // want `^headsreads: StaleComposition does not run staleCompositionQuery, the one statement of the read staleCompositionQuery$`
	return "select unrelated"
}

func ShortcutStaleComposition() string { // want `^headsreads: ShortcutStaleComposition runs staleCompositionQuery, the one statement of the read staleCompositionQuery, and not through StaleComposition:`
	return staleCompositionQuery
}

var privateCanonicalColumns, storedAtRead = "head", HeadStoredAt

var privateCanonicalQuery = "select " + privateCanonicalColumns + " from pull_request_heads where private_owner = $1"

func privateCanonicalStatement() string { return privateCanonicalQuery }

func privateCanonicalOwner() string { return privateCanonicalStatement() }

func CallPrivateCanonicalOwner() string { return privateCanonicalOwner() }

var pairedVarFirstQuery, pairedVarSecondQuery = "select head from pull_request_heads where paired_var_first = $1",
	"select repo from pull_request_heads where paired_var_second = $1"

func PairedVarFirst() string { return pairedVarFirstQuery }

func PairedVarSecond() string { return pairedVarSecondQuery }

const pairedConstColumns, pairedConstCanonicalQuery = "head", "select head from pull_request_heads where paired_const = $1"

var pairedConstPrivateQuery = "select " + pairedConstColumns + " from pull_request_heads where paired_const_private = $1"

func pairedConstPrivateStatement() string { return pairedConstPrivateQuery }

func pairedConstPrivateOwner() string { return pairedConstPrivateStatement() }

func CallPairedConstPrivate() string { return pairedConstPrivateOwner() }

func PairedConstCanonical() string { return pairedConstCanonicalQuery }

const pairedConstFirstQuery, pairedConstSecondQuery = "select head from pull_request_heads where paired_const_first = $1",
	"select head from pull_request_heads where paired_const_second = $1"

func PairedConstFirst() string { return pairedConstFirstQuery }

func PairedConstSecond() string { return pairedConstSecondQuery }

const inheritedCanonicalQuery = "select head from pull_request_heads where inherited_const = $1"

const (
	inheritedTemplateQuery, inheritedTemplateColumns = inheritedCanonicalQuery, "head"
	inheritedBypassQuery, inheritedColumns
	inheritedResetTemplate = "head"
	inheritedResetColumns
)

func InheritedCanonical() string { return inheritedCanonicalQuery }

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

const underlyingFieldCanonicalQuery = "select head from pull_request_heads where underlying_field = $1"

type underlyingReadHolder struct{ underlyingSelected headsStatement }

var underlyingConfigured = underlyingReadHolder{underlyingSelected: headsStatement{writer: underlyingFieldCanonicalQuery}}
var underlyingUnconfigured = underlyingReadHolder{underlyingSelected: headsStatement{}}

func UnderlyingFieldCanonical() string { return underlyingFieldCanonicalQuery }

func UnderlyingFieldBypass() string { // want `^headsreads: UnderlyingFieldBypass runs underlyingFieldCanonicalQuery, the one statement of the read UnderlyingFieldCanonical, and not through UnderlyingFieldCanonical:`
	return underlyingConfigured.underlyingSelected.query(HeadAnswers{})
}

const reverseUnderlyingFieldCanonicalQuery = "select head from pull_request_heads where reverse_underlying_field = $1"

type reverseUnderlyingReadHolder struct{ reverseUnderlyingSelected headsStatement }

var reverseUnderlyingUnconfigured = reverseUnderlyingReadHolder{reverseUnderlyingSelected: headsStatement{}}
var reverseUnderlyingConfigured = reverseUnderlyingReadHolder{reverseUnderlyingSelected: headsStatement{writer: reverseUnderlyingFieldCanonicalQuery}}

func ReverseUnderlyingFieldCanonical() string { return reverseUnderlyingFieldCanonicalQuery }

func ReverseUnderlyingFieldBypass() string { // want `^headsreads: ReverseUnderlyingFieldBypass runs reverseUnderlyingFieldCanonicalQuery, the one statement of the read ReverseUnderlyingFieldCanonical, and not through ReverseUnderlyingFieldCanonical:`
	return reverseUnderlyingConfigured.reverseUnderlyingSelected.query(HeadAnswers{})
}

const privatePlainCanonicalQuery = "select head from pull_request_heads where private_plain = $1"

func privatePlainCanonicalOwner() string { return privatePlainCanonicalQuery }

func CallPrivatePlainCanonicalOwner() string { return privatePlainCanonicalOwner() }

const omittedOwnerCanonicalQuery = "select head from pull_request_heads where omitted_owner = $1"

const (
	omittedOwnerRawTemplate = omittedOwnerCanonicalQuery
	omittedOwnerRaw
)

func OmittedOwnerCanonical() string { return omittedOwnerCanonicalQuery }

func OmittedOwnerBypass() string { // want `^headsreads: OmittedOwnerBypass runs omittedOwnerCanonicalQuery, the one statement of the read OmittedOwnerCanonical, and not through OmittedOwnerCanonical:`
	return omittedOwnerRaw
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

func BlankClosureBypass() string { // want `^headsreads: BlankClosureBypass runs blankClosureCanonicalQuery, the one statement of the read BlankClosureCanonical, and not through BlankClosureCanonical:`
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

const storedReassemblyRelation = `pull_request_heads (repo, checked_at) as not materialized (
	select repo, checked_at from public.pull_request_heads)`

const storedReassemblyWith = "with recursive " + storedReassemblyRelation + "\n"

const storedReassemblyQuery = "select repo, checked_at from pull_request_heads where repo = $1"

const storedReassemblyWriterRead = storedReassemblyWith + storedReassemblyQuery

func StoredReassembly() string { return storedReassemblyWriterRead }

var registeredStoredInnerQuery = "with stored as (select $$) select $$) " + storedReassemblyQuery

func RegisteredStoredInnerQuery() string { // want `^headsreads: RegisteredStoredInnerQuery runs storedReassemblyQuery, the one statement of the read StoredReassembly, and not through StoredReassembly:`
	return registeredStoredInnerQuery
}

type aliasSlot struct{ aliasPick headsStatement }

type aliasBatch []aliasSlot

var elidedAliasSlots = make([]aliasSlot, 1)

var _, elidedAliasSelected, aliasUnmentioned = copy(elidedAliasSlots, aliasBatch{{aliasPick: headsStatement{writer: headStoredAtQuery}}}), elidedAliasSlots, "head"

func AliasBypass() string { // want `^headsreads: AliasBypass runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return elidedAliasSelected[0].aliasPick.query(HeadAnswers{})
}

func AliasUnmentionedSibling() string { return aliasUnmentioned }

type namedMapSlot struct{ namedMapPick headsStatement }

type namedMapBatch map[string]*namedMapSlot

var namedMapSlots namedMapBatch

var _ = func() bool {
	namedMapSlots = namedMapBatch{"head": {namedMapPick: headsStatement{writer: headStoredAtQuery}}}
	return true
}()

func NamedMapBypass() string { // want `^headsreads: NamedMapBypass runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt:`
	return namedMapSlots["head"].namedMapPick.query(HeadAnswers{})
}
