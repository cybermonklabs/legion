package store

import (
	"encoding/json"
	"slices"
	"strings"
)

type applyLayoutReview struct {
	source     string
	metadata   string
	parsed     string
	columns    string
	calls      string
	operations string
	types      string
	ordered    string
	namedRows  map[int]string
	review     string
}

const applyLayoutNodeFamilies = `AGGREF ALIAS ARRAYEXPR ARRAYCOERCEEXPR BOOLEANTEST BOOLEXPR CASEEXPR CASETESTEXPR CASEWHEN COALESCEEXPR COERCETODOMAIN COERCETODOMAINVALUE COERCEVIAIO COLLATEEXPR COMMONTABLEEXPR CONST CONVERTROWTYPEEXPR DISTINCTEXPR FIELDSELECT FIELDSTORE FROMEXPR FUNCEXPR GROUPINGFUNC JOINEXPR MINMAXEXPR NAMEDARGEXPR NULLIFEXPR NULLTEST OPEXPR PARAM PARTITIONBOUNDSPEC PARTITIONRANGEDATUM QUERY RANGETBLENTRY RANGETBLFUNCTION RANGETBLREF RELABELTYPE ROWCOMPAREEXPR ROWEXPR RTEPERMISSIONINFO SCALARARRAYOPEXPR SETOPERATIONSTMT SORTGROUPCLAUSE SQLVALUEFUNCTION SUBLINK SUBSCRIPTINGREF TARGETENTRY VAR WINDOWCLAUSE WINDOWFUNC WITHCHECKOPTION`

var applyLayoutReviews = applyLayoutReviewedRoutines()

type applyLayoutImplementation struct {
	source    string
	execution string
	effect    string
	review    string
}

var applyLayoutImplementations = applyLayoutReviewedImplementations()

func applyLayoutReviewedRoutines() map[string]applyLayoutReview {
	metadata := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(applyLayoutMetadataHashes), "\n") {
		fields := strings.Fields(line)
		metadata[fields[0]] = fields[1]
	}
	result := map[string]applyLayoutReview{}
	for _, line := range strings.Split(strings.TrimSpace(applyLayoutIdentities), "\n") {
		fields := strings.Fields(line)
		signature := fields[0]
		review, ok := applyLayoutEffects[signature]
		if !ok {
			review, ok = applyLayoutEffects[signature[:strings.IndexByte(signature, '(')]]
		}
		if !ok {
			panic("missing reviewed routine effect: " + signature)
		}
		review.source = fields[1]
		review.metadata = metadata[fields[2]]
		result[signature] = review
	}
	return result
}

func applyLayoutReviewedImplementations() map[string]applyLayoutImplementation {
	result := map[string]applyLayoutImplementation{}
	for _, data := range []string{applyLayoutScalarIdentities, applyLayoutPolymorphicIdentities, applyLayoutSupportIdentities, applyLayoutSupplementalIdentities} {
		for _, line := range strings.Split(strings.TrimSpace(data), "\n") {
			fields := strings.Split(line, "\t")
			for _, group := range applyLayoutImplementationGroups {
				if !slices.Contains(strings.Fields(group.symbols), fields[1]) {
					continue
				}
				result[fields[0]] = applyLayoutImplementation{fields[3], fields[4], group.effect, group.review}
				break
			}
		}
	}
	return result
}

var applyLayoutColumns = func() map[string]string {
	result := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(applyLayoutColumnIdentities)+"\n"+strings.TrimSpace(applyLayoutAdditionalColumnIdentities), "\n") {
		fields := strings.Split(line, "\t")
		collation := fields[2]
		if collation == "-" {
			collation = ""
		}
		result[fields[0]] = fields[1] + "\t" + collation
	}
	result["public.ci_workflow_runs.run_started_at"] = "pg_catalog.timestamptz/-1\t"
	result["public.ci_commit_statuses.last_message_at"] = "pg_catalog.timestamptz/-1\t"
	return result
}()

const applyLayoutAdditionalColumnIdentities = `
public.ask_block_refs.block_id	pg_catalog.text/-1	pg_catalog.default
public.ask_block_refs.from_node	pg_catalog.text/-1	pg_catalog.default
public.ask_block_refs.kind	pg_catalog.text/-1	pg_catalog.default
public.ask_blocks.block_id	pg_catalog.text/-1	pg_catalog.default
public.block_refs.kind	pg_catalog.text/-1	pg_catalog.default
public.block_refs.node_address	pg_catalog.text/-1	pg_catalog.default
public.block_refs.node_kind	pg_catalog.text/-1	pg_catalog.default
public.block_refs.to_types	pg_catalog._text/-1	pg_catalog.default
public.comment_block_refs.block_id	pg_catalog.text/-1	pg_catalog.default
public.comment_block_refs.from_node	pg_catalog.text/-1	pg_catalog.default
public.comment_block_refs.kind	pg_catalog.text/-1	pg_catalog.default
public.comment_blocks.block_id	pg_catalog.text/-1	pg_catalog.default
public.document_blocks.node_address	pg_catalog.text/-1	pg_catalog.default
public.document_blocks.node_kind	pg_catalog.text/-1	pg_catalog.default
public.issues.title_lexemes	pg_catalog._text/-1	pg_catalog.default
public.message_block_refs.block_id	pg_catalog.text/-1	pg_catalog.default
public.message_block_refs.from_node	pg_catalog.text/-1	pg_catalog.default
public.message_block_refs.kind	pg_catalog.text/-1	pg_catalog.default
public.message_blocks.block_id	pg_catalog.text/-1	pg_catalog.default
public.pull_request_heads.read_via	pg_catalog.text/-1	pg_catalog.default
public.refs.kind	pg_catalog.text/-1	pg_catalog.default
`

const applyLayoutSupplementalIdentities = `
pg_catalog.btarraycmp(pg_catalog.anyarray,pg_catalog.anyarray)	btarraycmp	internal	aecb30f2a81d63b0f77abb4237961965fe5ecf554a1f21b701269212ac3c3554	3b245224b7970c45b5a8e9388ec1e59665cb02b395460562ac88b23479ff9504	backend/utils/adt/arrayfuncs.c:4007
pg_catalog.generate_series(pg_catalog.int4,pg_catalog.int4)	generate_series_int4	internal	b92558be3995fe579c0ca87ffaacbfb38fa67c374f37282f36ad127854c64193	474d0e051aa31206772749957a861b90150df625a748abb793e8235f40425e3e	backend/utils/adt/int.c:1532
pg_catalog.ltrim(pg_catalog.bytea,pg_catalog.bytea)	bytealtrim	internal	0940fdf84ad1b0299d54f835d6c574248517f717b3927dac1b8b48576eb983e7	8e5b9f491ea18291c039b546b11ff461359294a57a026e84d39bbe82c0e31a1e	backend/utils/adt/oracle_compat.c:665
pg_catalog.jsonb_path_exists_opr(pg_catalog.jsonb,pg_catalog.jsonpath)	jsonb_path_exists_opr	internal	778fc319ec0fff2355b79edc48a005f12351a36b17b54378e2dc1299f47495a0	e1180da22c1da2d51f27f5eb6c32db3b65e4b78d1f2638428be3846392c72e8f	backend/utils/adt/jsonpath_exec.c:442
pg_catalog.jsonb_path_match_opr(pg_catalog.jsonb,pg_catalog.jsonpath)	jsonb_path_match_opr	internal	ba0475ff4861f965cab160de5c7044d641d2c02944e8f4facd9b34506692f679	e1180da22c1da2d51f27f5eb6c32db3b65e4b78d1f2638428be3846392c72e8f	backend/utils/adt/jsonpath_exec.c:512
pg_catalog.domain_in(pg_catalog.cstring,pg_catalog.oid,pg_catalog.int4)	domain_in	internal	6854ba0bf3ab78db2e7d79d87c75624911e68ed9b28e5fc1353c6ade7500f7a3	16e2cb3d1bb948c9768793a27c4f51e3a8766b8392e1e75e72295ca1b69a3c48	backend/utils/adt/domains.c:227
pg_catalog.domain_recv(pg_catalog.internal,pg_catalog.oid,pg_catalog.int4)	domain_recv	internal	4ca95eba978328a5d7f40d24cdf7abb9bcf38c07f6989bec30a542c9ee8200ed	ccd6698634aa5ecf2de9f0838c11ba36e669b783ab14ca2c3bbc8abf82815d20	backend/utils/adt/domains.c:287
pg_catalog.textrecv(pg_catalog.internal)	textrecv	internal	a80fbe8085eb78444f0bbe2773f792612c317f045d39eb9450af8c68fe9eb9be	dbd97b86587bda26eff61494ed64db1d8070a9d68e8ac74ccb6736456e5c6bd6	backend/utils/adt/varlena.c:610
pg_catalog.textsend(pg_catalog.text)	textsend	internal	be4001b74209d1bec5ae58d6c5758b9f3a6451af6298e8fe2e26290907be0904	f969daeab770316b8809e3ed035f1db5fe02e4f09e17b47d7b53c881493231ca	backend/utils/adt/varlena.c:628
pg_catalog.record_eq(pg_catalog.record,pg_catalog.record)	record_eq	internal	399bbe0fa149c78304d2cb685e76aab99c7cf4686d0ab7e29e6f5dd408d497c5	b700d252a67f51d901b53739b1630d067f11677b7d80d8ed13e13eb6b0f7e63e	backend/utils/adt/rowtypes.c:1067
pg_catalog.record_ne(pg_catalog.record,pg_catalog.record)	record_ne	internal	e681c89ea61c1dee9205649c82538f2f234010b6a3855d062bc0dc586c1a2846	b700d252a67f51d901b53739b1630d067f11677b7d80d8ed13e13eb6b0f7e63e	backend/utils/adt/rowtypes.c:1283
pg_catalog.uuid_recv(pg_catalog.internal)	uuid_recv	internal	5bdc29174a808c4e951802fd715ebcf47ae98e74e262c39f90adb3bc1d78d190	07ccc2029d8a5ea94b330c6336e5dcda7872358e567e3b7eff5c232088e1e7e6	backend/utils/adt/uuid.c:198
pg_catalog.uuid_send(pg_catalog.uuid)	uuid_send	internal	30393eee3961149c9077582429f631319c1517baf8e0b0c33400f17e73dfba76	a9b9d3342a423b40b82ffd56f6c348fa85123d7443443ddd4cefc7486e885e89	backend/utils/adt/uuid.c:209
pg_catalog.timestamptz_in(pg_catalog.cstring,pg_catalog.oid,pg_catalog.int4)	timestamptz_in	internal	e5f1ac6e7bee790f3d21c3259e7cd59720d074c0611fda56813597b87241ca7d	db73f759fe99eff76ed7ba08d8a5155c8e4794b9de3bec44ce27e6755641ed9f	backend/utils/adt/timestamp.c:418
pg_catalog.timestamptz_out(pg_catalog.timestamptz)	timestamptz_out	internal	ced96992abc8227812d76098c440c84e4347309999a92fd34744e3637f8907fb	e6d2fa08c803c2bf3ce21cf625cbcf93cf887f998203a4fda73ae8d527d62691	backend/utils/adt/timestamp.c:776
pg_catalog.timestamptz_recv(pg_catalog.internal,pg_catalog.oid,pg_catalog.int4)	timestamptz_recv	internal	732325163841ee8cc53bae02498d99613497651aed66b63858a24cd343be11fd	a4543378fcda768249764be94272af8c08f6601ffc59e6064ee0fdd974785a83	backend/utils/adt/timestamp.c:804
pg_catalog.timestamptz_send(pg_catalog.timestamptz)	timestamptz_send	internal	48b2293c91575c7570b970571a3f85682cdeef29e0d24a5b0f69d76622ce5ad7	24d8f97fb52ef84608fc9c6946d8ff90e1ec8d8dae4d055bbd697f7e868cb73d	backend/utils/adt/timestamp.c:838
pg_catalog.timestamp_in(pg_catalog.cstring,pg_catalog.oid,pg_catalog.int4)	timestamp_in	internal	16722c77a0fec92b7895b88d6dfc471f552d972f917dfae2c5fb06ddb5e67a86	f39c448e14179bd10b3cc7c48dca1c1fbbe1dfb8d38ab5c34f5ff7741290dbc4	backend/utils/adt/timestamp.c:166
pg_catalog.timestamp_out(pg_catalog.timestamp)	timestamp_out	internal	7f63155cb74eabe9e991a06c72389d73c6bced23a735d55e54c3f08d29a85e78	1eed368af82a1a66b9fcc5b2f4c658c64e0a4266d0c4f408111c932a3a4e3c73	backend/utils/adt/timestamp.c:234
pg_catalog.timestamp_recv(pg_catalog.internal,pg_catalog.oid,pg_catalog.int4)	timestamp_recv	internal	a30c842d76c073b0c32000be1df1887b341eebd3d9c570068ffdb287c88ca243	597ccbef7ae35e6349839a704685c49ddf25be625cda61bb334d471ff8092df3	backend/utils/adt/timestamp.c:260
pg_catalog.timestamp_send(pg_catalog.timestamp)	timestamp_send	internal	8b34da3cf4035e338b8d184921d2350190087295424e8b234b1f85f779c1c676	2c93ed5955898aeed3ed92534774ab02806d610ef57088fcb190e32d75d77537	backend/utils/adt/timestamp.c:293
`

var applyLayoutCallCandidates = func() map[string]map[string]string {
	result := map[string]map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(applyLayoutCallIdentities), "\n") {
		name, data, _ := strings.Cut(line, "\t")
		var populations map[string][]struct {
			Signature string `json:"signature"`
			Source    string `json:"source_sha256"`
			Execution string `json:"execution_identity_sha256"`
		}
		if err := json.Unmarshal([]byte(data), &populations); err != nil {
			panic(err)
		}
		candidates := map[string]string{}
		for _, population := range populations {
			for _, identity := range population {
				candidates[identity.Signature] = identity.Source + "/" + identity.Execution
			}
		}
		result[name] = candidates
	}
	return result
}()

var applyLayoutTriggerBindings = func() map[string][]string {
	result := map[string][]string{}
	for _, line := range strings.Split(strings.TrimSpace(applyLayoutTriggerIdentities), "\n") {
		signature, data, _ := strings.Cut(line, "\t")
		var triggers []json.RawMessage
		if err := json.Unmarshal([]byte(data), &triggers); err != nil {
			panic(err)
		}
		for _, trigger := range triggers {
			result[signature] = append(result[signature], string(trigger))
		}
	}
	return result
}()

var applyLayoutIndexBindings = func() map[string]string {
	result := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(applyLayoutIndexIdentities), "\n") {
		name, text, _ := strings.Cut(line, "\t")
		var binding applyLayoutObject
		decoder := json.NewDecoder(strings.NewReader(text))
		decoder.UseNumber()
		if err := decoder.Decode(&binding); err != nil {
			panic(err)
		}
		for _, key := range []string{"procedures", "operators"} {
			rows := binding[key].([]any)
			slices.SortFunc(rows, func(a, b any) int {
				return strings.Compare(applyLayoutJSON(a), applyLayoutJSON(b))
			})
		}
		result[name] = applyLayoutJSON(binding)
	}
	return result
}()

const applyLayoutIndexIdentities = `
public.timestamptz_ops	{"class":"public.timestamptz_ops","default":true,"family":"public.timestamptz_ops/gin","handler":"pg_catalog.ginhandler(pg_catalog.internal)","input":"pg_catalog.timestamptz","key":null,"method":"gin","operators":[{"left":"pg_catalog.timestamptz","operator":"pg_catalog.<","procedure":"pg_catalog.timestamptz_lt(pg_catalog.timestamptz,pg_catalog.timestamptz)","purpose":"s","right":"pg_catalog.timestamptz","sort_family":null,"strategy":1},{"left":"pg_catalog.timestamptz","operator":"pg_catalog.<=","procedure":"pg_catalog.timestamptz_le(pg_catalog.timestamptz,pg_catalog.timestamptz)","purpose":"s","right":"pg_catalog.timestamptz","sort_family":null,"strategy":2},{"left":"pg_catalog.timestamptz","operator":"pg_catalog.=","procedure":"pg_catalog.timestamptz_eq(pg_catalog.timestamptz,pg_catalog.timestamptz)","purpose":"s","right":"pg_catalog.timestamptz","sort_family":null,"strategy":3},{"left":"pg_catalog.timestamptz","operator":"pg_catalog.>=","procedure":"pg_catalog.timestamptz_ge(pg_catalog.timestamptz,pg_catalog.timestamptz)","purpose":"s","right":"pg_catalog.timestamptz","sort_family":null,"strategy":4},{"left":"pg_catalog.timestamptz","operator":"pg_catalog.>","procedure":"pg_catalog.timestamptz_gt(pg_catalog.timestamptz,pg_catalog.timestamptz)","purpose":"s","right":"pg_catalog.timestamptz","sort_family":null,"strategy":5}],"procedures":[{"left":"pg_catalog.timestamptz","procedure":"pg_catalog.timestamptz_cmp(pg_catalog.timestamptz,pg_catalog.timestamptz)","right":"pg_catalog.timestamptz","slot":1},{"left":"pg_catalog.timestamptz","procedure":"public.gin_extract_value_timestamptz(pg_catalog.timestamptz,pg_catalog.internal)","right":"pg_catalog.timestamptz","slot":2},{"left":"pg_catalog.timestamptz","procedure":"public.gin_extract_query_timestamptz(pg_catalog.timestamptz,pg_catalog.internal,pg_catalog.int2,pg_catalog.internal,pg_catalog.internal)","right":"pg_catalog.timestamptz","slot":3},{"left":"pg_catalog.timestamptz","procedure":"public.gin_btree_consistent(pg_catalog.internal,pg_catalog.int2,pg_catalog.anyelement,pg_catalog.int4,pg_catalog.internal,pg_catalog.internal)","right":"pg_catalog.timestamptz","slot":4},{"left":"pg_catalog.timestamptz","procedure":"public.gin_compare_prefix_timestamptz(pg_catalog.timestamptz,pg_catalog.timestamptz,pg_catalog.int2,pg_catalog.internal)","right":"pg_catalog.timestamptz","slot":5}]}
public.vector_cosine_ops	{"class":"public.vector_cosine_ops","default":false,"family":"public.vector_cosine_ops/hnsw","handler":"public.hnswhandler(pg_catalog.internal)","input":"public.vector","key":null,"method":"hnsw","operators":[{"left":"public.vector","operator":"public.<=>","procedure":"public.cosine_distance(public.vector,public.vector)","purpose":"o","right":"public.vector","sort_family":"pg_catalog.float_ops/btree","strategy":1}],"procedures":[{"left":"public.vector","procedure":"public.vector_negative_inner_product(public.vector,public.vector)","right":"public.vector","slot":1},{"left":"public.vector","procedure":"public.vector_norm(public.vector)","right":"public.vector","slot":2}]}
`

const applyLayoutHandlerIdentities = `
pg_catalog.ginhandler(pg_catalog.internal)	18f8eabea8d0c49b91d62d6924c59e33df5598336395dd9931053dc83e92e7cc	0bf23bd31bea2cf361d1c56e54d1b15410f527b8aa6c9195a4d32ab44948fb32
public.hnswhandler(pg_catalog.internal)	9e612a2f6d1c316d6e2aad72941e86b9178e90f851136b5c75122706c8292807	4773920c81615a43e2bbf62210b57e940a199693b33bf93bfdee2256f51fb59b
`

var applyLayoutImplementationGroups = []struct {
	symbols string
	effect  string
	review  string
}{
	{
		symbols: `booleq boolne boollt boolle boolgt boolge boolin boolout booltext booland_statefunc boolor_statefunc
			int2eq int2ne int2lt int2le int2gt int2ge int4eq int4ne int4lt int4le int4gt int4ge
			int24eq int24ne int24lt int24le int24gt int24ge int42eq int42ne int42lt int42le int42gt int42ge
			int8eq int8ne int8lt int8le int8gt int8ge int84eq int84ne int84lt int84le int84gt int84ge
			int48eq int48ne int48lt int48le int48gt int48ge int4pl int4mi int4mul int4div int8pl int8mi int8mul int8div
			int84mi int84 int48 i4toi2 i4tod int4inc int8inc int8inc_any int8dec int8dec_any int2_sum int4_sum
			int4_avg_accum int4_avg_accum_inv int2int4_sum int4larger int4smaller int8larger int8smaller
			int2in int2out int4in int4out int8in int8out generate_series_int4`,
		effect: "scalar",
		review: "PostgreSQL REL_18_7 bool.c, int.c, int8.c, float.c and numeric.c: fixed scalar arithmetic/comparison/I/O and integer-array aggregate state; count does not inspect its any argument.",
	},
	{
		symbols: `texteq textne text_lt text_le text_gt text_ge textcat textlike textnlike textregexeq textregexne
			textregexsubstr textregexreplace textregexreplace_noopt textregexreplace_extended
			textregexreplace_extended_no_flags textregexreplace_extended_no_n regexp_match regexp_match_no_flags
			regexp_matches regexp_matches_no_flags text_substr text_substr_no_len textpos split_part replace_text
			text_left text_right textlen textoctetlen repeat lower upper btrim btrim1 ltrim ltrim1 rtrim rtrim1 translate ascii
			byteaoctetlen bytea_substr bytea_substr_no_len byteaGetByte byteacat byteaeq byteane pg_convert_from pg_convert_to
			binary_encode binary_decode md5_text md5_bytea sha256_bytea hashtext hashtextextended
			string_agg_transfn string_agg_finalfn string_agg_combine string_agg_serialize string_agg_deserialize
			text_larger text_smaller textin textout textsend textrecv namein nameout byteain byteaout text_to_array text_to_array_null bytealtrim`,
		effect: "scalar",
		review: "PostgreSQL REL_18_7 varlena.c, regexp.c, like.c, oracle_compat.c, encode.c, mbutils.c, cryptohashfuncs.c and hashfunc.c: fixed text/bytea values, encoding/locale metadata, text arrays or StringInfo aggregate state; never application row descriptors.",
	},
	{
		symbols: `oideq oidne oidlt oidle oidgt oidge oidlarger oidsmaller oidin oidout xidin xidout xid8in xid8out
			regtypein regtypeout regtyperecv regtypesend to_regtype to_regtypemod pg_num_nulls pg_num_nonnulls`,
		effect: "identity",
		review: "PostgreSQL REL_18_7 oid.c, xid.c, regproc.c and misc.c: numeric identity/name lookup or null bitmap; regtype names acquire identity, not ordered row fields.",
	},
	{
		symbols: `record_in record_recv array_in array_recv domain_in domain_recv pg_input_is_valid pg_input_error_info query_to_xml`,
		effect:  "acquire",
		review:  "PostgreSQL REL_18_7 rowtypes.c, arrayfuncs.c, misc.c and xml.c: OID/type-name/SQL-text input can obtain arbitrary composite descriptors; all differing layouts remain ordered.",
	},
	{
		symbols: `record_eq record_ne`,
		effect:  "record-equality",
		review:  "PostgreSQL REL_18_7 rowtypes.c:1067-1286: corresponding non-dropped fields use their actual equality operators. Comparing two rows of the same concrete type is invariant to a common field permutation; every field implementation remains necessary.",
	},
	{
		symbols: `record_out record_send array_out array_send row_to_json row_to_json_pretty json_populate_record jsonb_populate_record`,
		effect:  "typed-io",
		review:  "PostgreSQL REL_18_7 rowtypes.c, arrayfuncs.c, json.c and jsonfuncs.c: actual record/array argument or result types retain ordered interfaces; nested field/element I/O is followed separately.",
	},
	{
		symbols: `array_unnest array_append array_cat array_fill array_length array_cardinality array_position array_position_start
			array_eq array_ne array_lt array_le array_gt array_ge arraycontained arraycontains arrayoverlap
			array_to_text array_to_text_null array_agg_transfn array_agg_finalfn array_agg_combine array_agg_serialize
			array_agg_deserialize array_subscript_handler raw_array_subscript_handler hash_array hash_array_extended btarraycmp`,
		effect: "array",
		review: "PostgreSQL REL_18_7 arrayfuncs.c, array_userfuncs.c, arraysubs.c: dimensions/copy/iteration plus actual element equality/order/hash/output; supported only with separately accounted element implementations.",
	},
	{
		symbols: `to_jsonb jsonb_build_object jsonb_build_object_noargs jsonb_build_array jsonb_build_array_noargs
			jsonb_agg_transfn jsonb_agg_finalfn jsonb_object_agg_transfn jsonb_object_agg_finalfn`,
		effect: "jsonb",
		review: "PostgreSQL REL_18_7 jsonb.c: composite_to_jsonb emits named JSONB keys; nested scalar field output/cast implementations remain necessary. No permission for record text or JSON spelling.",
	},
	{
		symbols: `json_build_object json_build_object_noargs text_concat_ws text_format text_format_nv`,
		effect:  "typed-io",
		review:  "PostgreSQL REL_18_7 json.c and varlena.c: actual values use type output; composite text/JSON serialization retains order and scalar outputs are followed.",
	},
	{
		symbols: `json_in json_out jsonb_in jsonb_out jsonb_typeof json_typeof jsonb_array_length jsonb_array_elements
			jsonb_array_elements_text jsonb_each jsonb_object_keys jsonb_object_field jsonb_object_field_text
			jsonb_array_element jsonb_array_element_text jsonb_extract_path jsonb_extract_path_text jsonb_concat
			jsonb_delete jsonb_delete_idx jsonb_delete_array jsonb_set jsonb_eq jsonb_ne jsonb_lt jsonb_le jsonb_gt jsonb_ge
			jsonb_contains jsonb_contained jsonb_exists jsonb_exists_any jsonb_exists_all jsonb_path_exists
			jsonb_path_query_array jsonb_path_exists_opr jsonb_path_match_opr jsonb_subscript_handler jsonb_cmp`,
		effect: "scalar",
		review: "PostgreSQL REL_18_7 json.c/jsonb.c/jsonfuncs.c/jsonb_op.c/jsonpath_exec.c/jsonbsubs.c: fixed JSON/JSONB datum and text/numeric paths, not SQL or type-name evaluation.",
	},
	{
		symbols: `window_row_number window_lag window_lag_with_offset window_lag_with_offset_and_default`,
		effect:  "window",
		review:  "PostgreSQL REL_18_7 windowfuncs.c: row position or existing argument datum; partition/order implementations are assessed from stored clauses.",
	},
	{
		symbols: `timestamp_eq timestamp_ne timestamp_lt timestamp_le timestamp_gt timestamp_ge timestamp_cmp
			timestamp_larger timestamp_smaller timestamptz_pl_interval timestamptz_mi_interval now clock_timestamp
			timestamp_in timestamp_out timestamp_recv timestamp_send timestamptz_in timestamptz_out timestamptz_recv timestamptz_send make_interval`,
		effect: "scalar",
		review: "PostgreSQL REL_18_7 timestamp.c: fixed timestamp/interval numeric representations and timezone metadata; no composite type interpretation.",
	},
	{
		symbols: `uuid_eq uuid_in uuid_out uuid_recv uuid_send gen_random_uuid pg_current_xact_id pg_xact_status nextval_oid
			PG_char_to_encoding PG_encoding_to_char current_database show_config_by_name show_config_by_name_missing_ok
			set_config_by_name pg_notify pg_advisory_xact_lock_int8 pg_advisory_xact_lock_int4
			pg_advisory_xact_lock_shared_int8 pg_advisory_xact_lock_shared_int4 pg_try_advisory_xact_lock_int8
			pg_try_advisory_xact_lock_int4 pg_try_advisory_xact_lock_shared_int8 pg_try_advisory_xact_lock_shared_int4
			pg_database_collation_actual_version`,
		effect: "scalar",
		review: "PostgreSQL REL_18_7 uuid.c/xid8funcs.c/sequence.c/mbutils.c/misc.c/guc_funcs.c/async.c/lockfuncs.c/dbcommands.c: fixed UUID bytes, transaction/sequence/lock identity, named settings, notifications or fixed database catalogs; no application composite descriptor.",
	},
	{
		symbols: `to_tsvector to_tsvector_byid tsvector_setweight tsvector_to_array tsvector_concat ts_match_vq ts_match_qv`,
		effect:  "scalar",
		review:  "PostgreSQL REL_18_7 to_tsany.c and tsvector_op.c: scalar text lexemes/tsvector/tsquery, with text-search catalog callbacks assessed separately.",
	},
	{
		symbols: `ginarrayextract ginqueryarrayextract ginarrayconsistent ginarraytriconsistent`,
		effect:  "array",
		review:  "PostgreSQL REL_18_7 ginarrayproc.c: deconstructs actual array elements and combines GIN check bits; actual element comparisons are separately assessed.",
	},
	{
		symbols: `halfvec halfvec_subvector vector_to_halfvec halfvec_eq vector_eq vector_negative_inner_product
			vector_norm cosine_distance vector_in vector_out vector_typmod_in vector_recv vector_send
			halfvec_in halfvec_out halfvec_typmod_in halfvec_recv halfvec_send vector`,
		effect: "vector",
		review: "pgvector 0.8.7 commit f37c13f68b57d2c3472b2214fbcff699d6d34876 halfvec.c/vector.c and numeric helpers: fixed dimensions/numeric elements only; exact type shapes/package/library/symbol and relevant family rows are required.",
	},
	{
		symbols: `gin_extract_value_timestamptz gin_extract_query_timestamptz gin_btree_consistent gin_compare_prefix_timestamptz`,
		effect:  "gin-timestamp",
		review:  "PostgreSQL REL_18_7 contrib/btree_gin.c fixed timestamptz GIN specialization: scalar timestamp_cmp callback and GIN check bits; exact five support/operator family rows and actual named key are required.",
	},
}

var applyLayoutEffects = map[string]applyLayoutReview{
	"public.artifact_deletions_question_revisions":                      {columns: "public.artifact_deletions:artifact_id", calls: "question_document_bump", review: "Named OLD/NEW artifact identity; revision helper receives UUID."},
	"public.artifact_review_carried_version":                            {columns: "public.artifact_reviews:artifact_id,version,state,actor,reason,event_seq,created_at,id", calls: "artifact_review_named_version min", review: "Recursive explicit version/reason projections and scalar minimum; no whole-row result."},
	"public.artifact_review_content_sha256_insert":                      {columns: "public.artifact_reviews:artifact_id,version,content_sha256,content_sha256_source", calls: "artifact_version_text_sha256", review: "Named trigger fields and scalar content digest."},
	"public.artifact_review_content_sha256_update":                      {columns: "public.artifact_reviews:artifact_id,version,content_sha256,content_sha256_source", calls: "artifact_version_text_sha256", review: "Named OLD/NEW fields and scalar content digest."},
	"public.artifact_review_named_version":                              {calls: "regexp_match", review: "Regex captures and integer conversion of text; version argument is scalar."},
	"public.artifact_reviews_carries_version":                           {columns: "public.artifact_reviews:artifact_id,version,state,actor,reason,carries_version", calls: "artifact_review_carried_version", review: "Named trigger projection into reviewed scalar recursion."},
	"public.artifact_reviews_event_seq":                                 {columns: "public.artifact_reviews:id,artifact_id,version,state,event_seq;public.artifacts:id,issue_key;public.events:issue_key,seq,type,payload,created_at,artifact_id", calls: "artifact_reviews_own_row now to_jsonb", review: "Named event/review fields and scalar JSONB values; candidate records come from explicit projections."},
	"public.artifact_reviews_own_row":                                   {calls: "pg_current_xact_id pg_xact_status", review: "Transaction-ID arithmetic/status only."},
	"public.artifact_version_search":                                    {review: "Returns its tsvector argument unchanged."},
	"public.artifact_version_text":                                      {columns: "public.artifact_versions:id,artifact_id,number,markdown;public.artifact_version_forms:version_id,text_form,delta_base,delta,text_sha256,text_length", calls: "array_append array_length convert_from convert_to jsonb_array_elements jsonb_array_length jsonb_typeof octet_length sha256 string_agg substring trunc unnest", review: "Explicit named delta projections; bytea/text reconstruction and integrity verification; arrays contain scalars."},
	"public.artifact_version_text_sha256":                               {columns: "public.artifact_versions:id,artifact_id,number,markdown;public.artifact_version_forms:version_id,text_form,text_sha256", calls: "convert_to encode sha256", review: "Named stored digest or scalar byte digest."},
	"public.artifact_versions_document_search":                          {columns: "public.document_search:artifact_id,number,created_at,search;public.artifact_versions:artifact_id,number,created_at,search", review: "Explicit named trigger-to-table projection."},
	"public.artifact_versions_file_text":                                {columns: "public.artifacts:id,kind,session_id;public.file_text:artifact_id,number,state,text,owed_at,claimed_at,failures;public.artifact_versions:id,artifact_id,number", calls: "now", review: "Explicit named keys and scalar queue fields."},
	"public.artifact_versions_issues_search":                            {columns: "public.artifact_versions:id,artifact_id,number,markdown;public.artifacts:id,issue_key,is_primary;public.issues:key,title,search;public.artifact_version_forms:version_id,text_form", calls: "issue_embedding_spec issue_search_vector", review: "Named artifact/issue projections; scalar search helpers."},
	"public.artifact_versions_question_revisions":                       {columns: "public.artifact_versions:artifact_id,number", calls: "question_document_bump question_version_bump", review: "Named trigger keys into scalar revision helpers."},
	"public.artifact_versions_search":                                   {columns: "public.artifact_versions:markdown,search", calls: "search_document_text search_vector", review: "Named text and tsvector trigger fields."},
	"public.artifact_versions_version_count":                            {columns: "public.artifact_versions:artifact_id;public.artifacts:id;public.artifact_version_counts:artifact_id,version_count", calls: "count", review: "Transition rows counted/grouped by explicit artifact identity."},
	"public.artifacts_question_revisions":                               {columns: "public.artifacts:id,issue_key,is_primary", calls: "question_document_bump question_owner_bump", review: "Named trigger identity fields."},
	"public.artifacts_ref_key":                                          {columns: "public.artifacts:issue_key,slug,project_key,ref_key,session_id", review: "Constructs scalar reference key from named fields."},
	"public.artifacts_scope_marks":                                      {columns: "public.artifacts:id,issue_key,is_primary,ref_key", calls: "comment_list_mark_document", review: "Named scalar trigger keys."},
	"public.ask_search_suffix":                                          {calls: "concat_ws jsonb_array_elements jsonb_array_elements_text jsonb_typeof string_agg", review: "JSONB scalar traversal and text aggregation; no composite argument."},
	"public.asks_approved_review_identity_readable":                     {calls: "jsonb_typeof pg_input_is_valid", types: "pg_catalog.uuid pg_catalog.int4 pg_catalog.timestamptz", review: "Input validation targets only the fixed UUID, integer and timestamp-with-time-zone scalar types."},
	"public.asks_default_approval_requested_version":                    {columns: "public.asks:kind,approval", calls: "jsonb_set", review: "Named JSONB approval mutation."},
	"public.asks_normalize_approval_documents":                          {columns: "public.asks:kind,approval", calls: "jsonb_build_array jsonb_build_object jsonb_set", review: "Named JSONB/scalar approval fields."},
	"public.asks_normalize_approved_carries_version":                    {columns: "public.artifact_reviews:artifact_id,version,state,actor,created_at,carries_version;public.asks:kind,approval", calls: "asks_approved_review_identity_readable count jsonb_set jsonb_typeof min to_jsonb", review: "Named scalar review projections and JSONB values; no record text conversion."},
	"public.asks_question_revisions":                                    {columns: "public.asks:issue_key,anchor,artifact_id,block_artifact_id", calls: "pg_input_is_valid question_document_bump question_owner_bump", types: "pg_catalog.uuid", review: "Named JSONB/UUID keys; input validation target is fixed UUID."},
	"public.asks_scope_marks":                                           {columns: "public.asks:id,issue_key,anchor,artifact_id,block_artifact_id", calls: "comment_list_mark_below", review: "Named fields and UUID array."},
	"public.asks_search":                                                {columns: "public.asks:question,options,answer,search", calls: "ask_search_suffix search_text search_vector", review: "Named text/JSONB search fields."},
	"public.asks_search_term_queue":                                     {columns: "public.search_term_queue:kind,issue_key,artifact_id,item_id,old_search;public.asks:id,issue_key,artifact_id,block_artifact_id,search", review: "Explicit named queue projection."},
	"public.asks_written_version":                                       {columns: "public.artifact_versions:artifact_id,number;public.asks:artifact_id,kind,approval,written_version", calls: "jsonb_typeof max", review: "Named scalar version maximum and fixed integer JSON value conversion."},
	"public.attribution_database_refusal":                               {columns: "pg_catalog.pg_database:datname,encoding,datlocprovider,datcollate,datctype,datlocale", calls: "current_database format lower pg_char_to_encoding pg_encoding_to_char to_jsonb upper", review: "Fixed catalog row, JSONB named keys and scalar database/locale values; no application row descriptor."},
	"public.attribution_keys":                                           {parsed: "607df243175eef4c46969167b154d96da7161489b92b17545a64f7d8b567a503", calls: "array_agg array_to_string convert_from convert_to ltrim min octet_length regexp_matches row_number strpos substr substring sum translate unnest", review: "Parsed text/array parameters only; explicit scalar return fields. Issues/messages tokens are string literals, not relations."},
	"public.attribution_reading":                                        {columns: "pg_catalog.pg_proc:oid,proisstrict,prosrc,prosqlbody,proconfig", calls: "attribution_keys current_setting md5 pull_request_texts_keys regexp_replace", review: "Hashes exact attribution_keys parsed definition/strictness/config and pull_request_texts_keys source/config; both identities are necessary."},
	"public.backlink_ask_of_part":                                       {calls: "split_part substr", review: "LIKE and scalar text slicing only."},
	"public.backlink_count_epochs_rise":                                 {columns: "public.backlink_count_epochs:epoch", review: "Named scalar epoch update."},
	"public.backlink_counts_guard":                                      {calls: "current_setting lower", review: "Setting comparison and exception only; trigger relation has no field access."},
	"public.backlink_mark_artifacts":                                    {columns: "public.artifacts:id,ref_key", calls: "array_agg backlink_mark_pending", review: "Transition aliases projected to text key arrays."},
	"public.backlink_mark_ask_block_refs":                               {columns: "public.ask_block_refs:ask_id,block_id,from_node,kind,to_kind,to_id", calls: "array_agg backlink_mark_links", review: "Named transition reference tuples, including every EXCEPT ALL operand, projected to scalar arrays."},
	"public.backlink_mark_ask_blocks":                                   {columns: "public.ask_blocks:ask_id,block_id,node_id,position", calls: "array_agg array_fill backlink_mark_links backlink_mark_pending cardinality", review: "Explicit named transition columns and scalar text arrays."},
	"public.backlink_mark_block_refs":                                   {columns: "public.block_refs:artifact_id,from_node,kind,node_address,node_kind,to_kind,to_id,to_types", calls: "array_agg backlink_mark_links", review: "Named transition reference tuples, including every EXCEPT ALL operand, projected to scalar arrays."},
	"public.backlink_mark_comment_block_refs":                           {columns: "public.comment_block_refs:comment_id,block_id,from_node,kind,to_kind,to_id", calls: "array_agg backlink_mark_links", review: "Named transition reference tuples, including every EXCEPT ALL operand."},
	"public.backlink_mark_comment_blocks":                               {columns: "public.comment_blocks:comment_id,block_id,position", calls: "array_agg backlink_mark_pending", review: "Named transition scalar keys."},
	"public.backlink_mark_document_blocks":                              {columns: "public.document_blocks:node_id,type", calls: "array_agg backlink_mark_pending", review: "Named transition node/type keys."},
	"public.backlink_mark_graph_nodes":                                  {columns: "public.graph_nodes:kind,id", calls: "backlink_mark_pending", review: "Named OLD/NEW identity only."},
	"public.backlink_mark_graph_tuples":                                 {columns: "public.graph_tuples:kind,to_kind,to_id", calls: "backlink_mark_links backlink_mark_pending", review: "Named scalar graph endpoints."},
	"public.backlink_mark_links":                                        {columns: "public.ask_blocks:ask_id,node_id;public.backlink_marks:target_kind,target_id;public.backlink_pending:kind,key", calls: "backlink_ask_of_part pg_notify unnest", review: "Scalar text arrays and explicit named key writes."},
	"public.backlink_mark_message_block_refs":                           {columns: "public.message_block_refs:message_id,block_id,from_node,kind,to_kind,to_id", calls: "array_agg backlink_mark_links", review: "Named transition reference tuples, including every EXCEPT ALL operand."},
	"public.backlink_mark_message_blocks":                               {columns: "public.message_blocks:message_id,block_id,position", calls: "array_agg backlink_mark_pending", review: "Named transition scalar key projection."},
	"public.backlink_mark_pending":                                      {columns: "public.backlink_pending:kind,key", calls: "pg_notify unnest", review: "Scalar text keys and notifications."},
	"public.backlink_mark_refs":                                         {columns: "public.refs:from_kind,from_id,to_kind,to_id,kind", calls: "array_agg backlink_mark_links", review: "Named transition endpoint fields and kind filter."},
	"public.backlink_mark_truncate":                                     {calls: "backlink_mark_pending", review: "Queues a fixed everything marker, no row fields."},
	"public.block_grammar_owe":                                          {columns: "public.block_grammar_owed:kind,id,enqueued_at;public.asks:id;public.comments:id;public.messages:id", calls: "now", review: "Trigger argument and named scalar identity."},
	"public.block_id_key":                                               {calls: "decode replace sha256", review: "Text/bytea digest key only."},
	"public.block_moved_to":                                             {columns: "public.graph_nodes:kind,id,state;public.graph_tuples:from_kind,from_id,kind,to_kind,to_id,asserted,at,seq", calls: "moved_to_reach strpos", review: "Named graph keys, explicit recursive projection."},
	"public.block_pointer_targets":                                      {columns: "public.document_blocks:node_id,type;public.graph_nodes:kind,id,state,attributes;public.graph_tuples:from_kind,from_id,kind,to_kind,to_id,asserted,seq", calls: "jsonb_array_elements_text", review: "Explicit named graph projections and JSONB arrays; attributes tokens denote a column."},
	"public.block_ref_listed":                                           {columns: "public.document_blocks:node_id,type", review: "Named t.node_id and t.type must remain columns; text array equality only."},
	"public.block_schema_changed":                                       {calls: "pg_notify", review: "Fixed notification only."},
	"public.broker_revocations_notify":                                  {calls: "pg_notify", review: "Fixed notification only."},
	"public.check_states_head_holders":                                  {columns: "public.pull_request_heads:repo,number,issue_key", calls: "check_states_link_holders lower", review: "Named scalar repo/issue keys."},
	"public.check_states_issue_repo":                                    {columns: "public.issues:key,project_key,parent_key,repo;public.projects:key,default_repo", calls: "bool_or max", review: "Recursive explicit key/repo projections and scalar aggregates."},
	"public.check_states_link_holders":                                  {columns: "public.issue_external_links:issue_key,url", calls: "check_states_issue_repo check_states_repo_spellings lower unnest", review: "Text array and named link values."},
	"public.check_states_notify_unstamped_publication":                  {columns: "public.check_state_sets:issue_key,verification_serial;public.check_state_serials:issue_key,verification_serial", calls: "pg_notify", review: "Named scalar serial keys."},
	"public.check_states_owe":                                           {columns: "public.check_states_owed:issue_key", calls: "pg_notify", review: "Named scalar key insertion."},
	"public.check_states_owe_check_block":                               {columns: "public.artifacts:id,issue_key,slug,role;public.document_blocks:artifact_id", calls: "check_states_owe", review: "Named artifact/issue fields."},
	"public.check_states_owe_ci_attesters":                              {columns: "public.check_results:issue_key,check_issue_key,ci_absent", calls: "check_states_owe unnest", review: "Text array and named issue keys."},
	"public.check_states_owe_ci_role_holders":                           {columns: "public.issue_role_session_holders:issue_key,session,role,claim,works_step,recorded_at", calls: "cardinality check_states_owe_ci_attesters clock_timestamp merge_window_dispatch_rows", review: "Named transition join keys and every field of the distinctness comparison."},
	"public.check_states_owe_commit":                                    {columns: "public.pull_request_former_heads:repo,number,head_sha;public.pull_request_heads:repo,number,head_sha,read_via,state", calls: "check_states_owe_pull_request check_states_repo_spellings lower", review: "Named commit/repo fields and scalar helpers."},
	"public.check_states_owe_external_link":                             {columns: "public.issue_external_links:issue_key,url", calls: "check_states_owe unnest", review: "Named OLD/NEW issue keys."},
	"public.check_states_owe_former_head":                               {columns: "public.pull_request_former_heads:repo,number", calls: "check_states_owe_pull_request", review: "Named OLD/NEW repo/number."},
	"public.check_states_owe_head":                                      {columns: "public.pull_request_heads:repo,number,state,issue_key", calls: "check_states_head_holders check_states_owe check_states_repo_spellings lower unnest", review: "Named scalar head keys."},
	"public.check_states_owe_issue_tree":                                {columns: "public.issues:key,project_key,parent_key,repo;public.issue_external_links:issue_key,url;public.pull_request_heads:issue_key,state", calls: "check_states_owe", review: "Explicit recursive scalar key projection."},
	"public.check_states_owe_project":                                   {columns: "public.projects:key;public.issues:key,project_key;public.issue_external_links:issue_key,url;public.pull_request_heads:issue_key,state", calls: "check_states_owe", review: "Named scalar issue/repo keys."},
	"public.check_states_owe_project_approval_requirement":              {columns: "public.issues:key,project_key;public.issue_external_links:issue_key,url;public.pull_request_heads:issue_key,state;public.check_state_sets:issue_key;public.check_state_serials:issue_key,serial,basis_owed;public.projects:key", calls: "check_states_owe pg_current_xact_id", review: "Named scalar keys and transaction ID."},
	"public.check_states_owe_pull_request":                              {columns: "public.pull_request_heads:repo,number,state,issue_key", calls: "check_states_link_holders check_states_owe check_states_repo_spellings lower", review: "Explicit named head key projection."},
	"public.check_states_owe_reparented_approval":                       {columns: "public.check_state_serials:issue_key,serial,parent_verification_owed;public.issues:key", calls: "pg_current_xact_id pg_notify", review: "Named scalar serial mutation."},
	"public.check_states_owe_result":                                    {columns: "public.check_results:check_issue_key", calls: "check_states_owe", review: "Named scalar trigger issue key."},
	"public.check_states_owe_retraction":                                {columns: "public.check_results:id,check_issue_key;public.check_result_retractions:result_id", calls: "check_states_owe", review: "Named scalar result keys."},
	"public.check_states_owe_verification_approval":                     {columns: "public.artifacts:id,issue_key,slug,role;public.check_state_serials:issue_key,serial,basis_owed;public.artifact_reviews:artifact_id", calls: "check_states_owe pg_current_xact_id", review: "Named artifact key and scalar serial fields."},
	"public.check_states_owed_notify_later":                             {calls: "pg_notify", review: "Fixed notification only."},
	"public.check_states_rekey_former_heads":                            {columns: "public.pull_request_heads:repo,number,head_sha,event_at,closed_at,opened_at,state;public.pull_request_former_heads:repo,number,head_sha,event_at,left_at", review: "Explicit named head/time projection."},
	"public.check_states_repo_spellings":                                {calls: "lower", review: "Text spellings array only."},
	"public.ci_check_map_heads_owe":                                     {columns: "public.pull_request_heads:repo,number,state,read_via;public.ci_check_map_heads:repo", calls: "check_states_owe_pull_request lower", review: "Both UNION arms project named scalar repo and number keys, selected by named repo, read_via and state; the helper receives those scalars."},
	"public.ci_evidence_repository_id":                                  {columns: "public.ci_check_runs:repository_id,repo,head_sha", calls: "lower", review: "Named scalar repository lookup."},
	"public.ci_suite_current":                                           {columns: "public.ci_check_runs:check_run_id,check_suite_id,started_at,completed_at,listed_attempt,stub;public.ci_workflow_jobs:job_id,run_attempt;public.ci_workflow_runs:run_attempt,check_suite_id,run_started_at,stub", calls: "array_agg max", review: "Explicit scalar CI projections and arrays."},
	"public.ci_suite_newest_attempt":                                    {columns: "public.ci_workflow_runs:run_attempt,check_suite_id,stub", calls: "max", review: "Named scalar maximum."},
	"public.ci_suite_short":                                             {columns: "public.ci_check_runs:check_run_id,check_suite_id,listed_attempt,stub;public.ci_workflow_jobs:job_id,run_attempt", calls: "ci_suite_newest_attempt count", review: "Explicit scalar CI projection and counts."},
	"public.ci_window_evidence_current":                                 {columns: "public.ci_commit_statuses:repo,head_sha,last_message_at;public.ci_event_positions:durable,worker,stream_epoch;public.ci_receipt_uncovered:repo,head_sha", calls: "ci_window_evidence_stamp lower", review: "Named scalar evidence keys and JSONB fields."},
	"public.ci_window_evidence_stamp":                                   {columns: "public.ci_event_gaps:gap_to;public.ci_lane_controls:generation;public.ci_head_evidence:repo,head_sha,generation", calls: "ci_evidence_repository_id lower max", review: "Named scalar evidence versions."},
	"public.comment_list_mark":                                          {columns: "public.comment_watermarks:issue_key,artifact_id,seq;public.comment_list_marks:issue_key,artifact_id,comment_id,seq", calls: "max", review: "Explicit named mark/sequence values."},
	"public.comment_list_mark_below":                                    {columns: "public.comments:id,reply_to,ask_id,replies_to_block", calls: "comment_list_mark_scope comment_quoted_item", review: "Recursive explicit UUID projections."},
	"public.comment_list_mark_document":                                 {columns: "public.asks:id,issue_key,anchor,artifact_id,block_artifact_id;public.comments:id,issue_key,anchor,reply_to,artifact_id;public.messages:id,issue_key", calls: "comment_list_mark_below comment_list_mark_scope", review: "Named document/issue UUID projection."},
	"public.comment_list_mark_scope":                                    {columns: "public.comments:id,issue_key,reply_to,artifact_id,replies_to_block", calls: "comment_list_mark comment_quoted_item", review: "Explicit named scalar record fields."},
	"public.comment_list_marks_guard":                                   {columns: "public.comment_list_marks:issue_key,artifact_id,comment_id,seq", review: "Named OLD/NEW immutability checks."},
	"public.comment_quoted_item":                                        {calls: "split_part", review: "Text prefix and UUID parsing only."},
	"public.comment_side_table_watermark":                               {columns: "public.comments:id,issue_key,artifact_id;public.comment_deliveries:comment_id;public.comment_mentions:comment_id", calls: "comment_list_mark", review: "Named scalar record/trigger fields."},
	"public.comment_watermark_bump":                                     {columns: "public.comment_watermarks:issue_key,artifact_id,seq", review: "Explicit named scalar watermark mutation."},
	"public.comment_watermarks_guard":                                   {columns: "public.comment_watermarks:issue_key,artifact_id,seq", review: "Named OLD/NEW key checks."},
	"public.comments_question_revisions":                                {columns: "public.comments:issue_key,artifact_id", calls: "question_owner_bump", review: "Named trigger issue/document keys."},
	"public.comments_scope_marks":                                       {columns: "public.comments:id,issue_key,anchor,reply_to,ask_id,artifact_id", calls: "comment_list_mark_below", review: "Named trigger fields and UUID arrays."},
	"public.comments_search":                                            {columns: "public.comments:body,search", calls: "search_text search_vector", review: "Named text/tsvector fields."},
	"public.comments_search_term_queue":                                 {columns: "public.search_term_queue:kind,issue_key,artifact_id,item_id,old_search;public.comments:id,issue_key,artifact_id,search", review: "Named scalar queue projection."},
	"public.comments_watermark":                                         {columns: "public.comments:id,issue_key,artifact_id", calls: "comment_list_mark", review: "Named trigger watermark keys."},
	"public.comments_written_version":                                   {columns: "public.artifact_versions:artifact_id,number;public.comments:artifact_id,written_version", calls: "max", review: "Named scalar version maximum."},
	"public.dashboard_builds_last_live":                                 {columns: "public.dashboard_builds:build,last_live_at;public.server_processes:dashboard_build", calls: "now", review: "Named transition build key."},
	"public.decisions_documents":                                        {columns: "public.artifact_retirements:artifact_id,updates_through,versions_through;public.artifact_versions:artifact_id,number;public.artifacts:id,issue_key,slug,kind,ref_key,role;public.doc_checkpoints:artifact_id,ceiling;public.doc_updates:artifact_id,version,content_changed", review: "Explicit named document result projection."},
	"public.delivery_change_log":                                        {columns: "public.delivery_changes:kind,run_kind,repo,ref,t_old,t_new", calls: "pg_advisory_xact_lock pg_notify", review: "Scalar parameters into named change columns."},
	"public.delivery_change_log_pending":                                {columns: "public.delivery_changes_pending:id,kind,run_kind,repo,ref,t_old,t_new", calls: "pg_notify", review: "Explicit named pending fields; delivery_changes is only a notification channel string."},
	"public.delivery_changes_drain":                                     {columns: "public.delivery_changes:kind,run_kind,repo,ref,t_old,t_new;public.delivery_changes_pending:id,kind,run_kind,repo,ref,t_old,t_new", calls: "pg_advisory_xact_lock pg_notify", review: "Explicit named pending record projection."},
	"public.delivery_forget_title_only_keys":                            {columns: "public.delivery_pull_requests:attribution_title_only_keys", review: "Clears named array field."},
	"public.delivery_intents_notify":                                    {calls: "pg_notify", review: "Fixed notification only."},
	"public.delivery_pull_requests_changed":                             {columns: "public.delivery_pull_requests:repo,number,merged_at,updated_at,attribution_checked_at,facts_refused_at,attribution_tried_at,attribution_gone_since,attribution_retry_after", calls: "delivery_change_log to_jsonb", review: "Whole OLD/NEW converted to JSONB named object for equality/key removal; scalar named queue keys."},
	"public.delivery_rank_advance_issue":                                {columns: "public.delivery_rank_issue_revisions:issue_key,revision", review: "Named scalar revision increment."},
	"public.delivery_rank_advance_project":                              {columns: "public.delivery_rank_project_revisions:project_key,revision", review: "Named scalar revision increment."},
	"public.delivery_rank_issue_revision":                               {columns: "public.issues:key", calls: "delivery_rank_advance_issue", review: "Named issue key."},
	"public.delivery_rank_link_revision":                                {columns: "public.issue_links:issue_key,kind,target_key", calls: "delivery_rank_advance_issue", review: "Named link endpoints."},
	"public.delivery_rank_setting_revision":                             {columns: "public.project_rank_orders:project_key,rank_order", calls: "delivery_rank_advance_project", review: "Named project/rank fields."},
	"public.delivery_rank_visibility_revision":                          {columns: "public.projects:key", calls: "delivery_rank_advance_project", review: "Named project key."},
	"public.delivery_run_jobs_changed":                                  {columns: "public.delivery_runs:repo,run_id,kind,head_commit_at,started_at;public.delivery_run_jobs:repo,run_id,started_at", calls: "delivery_change_log to_jsonb", review: "Named run lookup; whole trigger rows only JSONB named equality."},
	"public.delivery_runs_changed":                                      {columns: "public.delivery_runs:repo,run_id,kind,head_commit_at,started_at,jobs_complete,jobs_final_attempt,jobs_final_digest", calls: "delivery_change_log to_jsonb", review: "Whole OLD/NEW only JSONB named equality; scalar change keys."},
	"public.delivery_session_groups_changed":                            {columns: "public.delivery_session_groups:updated_at", calls: "delivery_change_log to_jsonb", review: "Whole OLD/NEW only JSONB named equality."},
	"public.delivery_settings_changed":                                  {columns: "public.delivery_settings:last_event_at,last_reconcile_at,last_error,updated_at", calls: "delivery_change_log json_build_object left pg_notify to_jsonb", review: "Whole row only JSONB named equality; JSON text object receives scalars."},
	"public.document_block_versions_owe":                                {columns: "public.document_block_versions:artifact_id,version,windows_owed_at;public.artifact_versions:artifact_id", calls: "now", review: "Named scalar document/version keys."},
	"public.document_blocks_owe_asks_added":                             {columns: "public.asks:id,artifact_id,kind,block_id,block_artifact_id;public.refs_forms_owed:kind,id,enqueued_at;public.document_blocks:artifact_id,block_id,type", calls: "block_id_key now", review: "Named transition block projection."},
	"public.document_blocks_owe_asks_gone":                              {columns: "public.asks:id,artifact_id,kind,block_id,block_artifact_id;public.refs_forms_owed:kind,id,enqueued_at;public.document_blocks:artifact_id,block_id,type", calls: "block_id_key now", review: "Named transition block projection."},
	"public.document_blocks_owe_asks_moved":                             {columns: "public.asks:id,artifact_id,kind,block_id,block_artifact_id;public.refs_forms_owed:kind,id,enqueued_at;public.document_blocks:artifact_id,block_id,type", calls: "block_id_key now", review: "Named OLD/NEW block projection."},
	"public.document_blocks_question_revisions":                         {columns: "public.document_blocks:artifact_id", calls: "question_document_bump", review: "Named document identity."},
	"public.document_edit_notices_notify":                               {calls: "pg_notify", review: "Fixed notification only."},
	"public.document_search_items_queue":                                {columns: "public.search_items_queue:kind,item_id;public.document_search:artifact_id", review: "Named document scalar queue key."},
	"public.document_search_term_queue":                                 {columns: "public.search_term_queue:kind,artifact_id,old_search;public.document_search:artifact_id,search", review: "Named scalar queue projection."},
	"public.embeddings_enqueue":                                         {columns: "public.embeddings:kind,id,text_snapshot,content_hash,attempt_count,confirmed_failures,next_attempt_at,dead,pending_since,dead_model,project_key", calls: "convert_to embeddings_owner_project_key encode now pg_notify sha256", review: "Named scalar queue/content fields."},
	"public.embeddings_enqueue_issue":                                   {columns: "public.issues:key,title", calls: "embeddings_enqueue issue_embedding_spec issue_embedding_text", review: "Named text source projection."},
	"public.embeddings_enqueue_issue_spec":                              {columns: "public.artifact_versions:artifact_id,number;public.artifacts:id,issue_key,is_primary;public.issues:key,title", calls: "embeddings_enqueue issue_embedding_spec issue_embedding_text", review: "Named issue/artifact projections."},
	"public.embeddings_enqueue_window":                                  {columns: "public.embeddings:kind,id,text_snapshot,content_hash,attempt_count,confirmed_failures,next_attempt_at,dead,pending_since,dead_model,covers,project_key", calls: "convert_to embeddings_owner_project_key encode now pg_notify sha256", review: "Named scalar queue fields and text covers array."},
	"public.embeddings_label_project_key":                               {columns: "public.embeddings:kind,id,project_key", calls: "embeddings_owner_project_key", review: "Named scalar embedding keys."},
	"public.embeddings_owner_project_key":                               {columns: "public.artifacts:id,project_key;public.asks:id,issue_key,artifact_id,block_artifact_id;public.comments:id,issue_key,artifact_id;public.issues:key,project_key;public.messages:id,issue_key", calls: "split_part", review: "Named owner keys and text/UUID conversion; LEFT JOIN is syntax, not a routine call."},
	"public.embeddings_write_counts_append":                             {columns: "public.embeddings_write_counts:class,n;public.embeddings:embedding,kind,id", calls: "count pg_column_toast_chunk_id", operations: "vector-equality", types: "public.vector", review: "Named transition fields derive from Go-installed runtime triggers on embeddings; the migration catalog has no invocation. Vector equality and toast identity are scalar operations."},
	"public.events_issue_sessions_deleted":                              {columns: "public.events:issue_key,actor", calls: "recompute_issue_session", review: "Named issue and JSONB actor keys."},
	"public.events_issue_sessions_inserted":                             {columns: "public.issue_sessions:issue_key,session_id,first_at;public.events:issue_key,actor,created_at", review: "Named event/session queue projection."},
	"public.events_issue_sessions_truncated":                            {columns: "public.issue_sessions:", review: "TRUNCATE only, no row-value inspection."},
	"public.events_issue_sessions_updated":                              {columns: "public.events:issue_key,actor", calls: "recompute_issue_session", review: "Named OLD/NEW issue and actor."},
	"public.events_notify":                                              {calls: "pg_notify", review: "Fixed notification only."},
	"public.events_session_title":                                       {columns: "public.session_titles:session_id,title,titled_at;public.events:actor,created_at", calls: "priority_members_lock_shared", review: "Named JSONB actor/text fields."},
	"public.github_rate_limits_write":                                   {columns: "public.github_rate_limits:until,shared_until,shared_until_writes,revision", calls: "nextval", review: "Named scalar counters and fixed sequence."},
	"public.github_read_attempts_notify":                                {columns: "public.github_read_attempts:read", calls: "pg_notify", review: "Named scalar read identifier notification."},
	"public.graph_nodes_question_revisions":                             {columns: "public.artifacts:id,ref_key;public.asks:id,issue_key,anchor,artifact_id,block_artifact_id;public.comments:id,issue_key,artifact_id;public.messages:id,issue_key;public.graph_nodes:kind,id", calls: "array_length pg_input_is_valid question_document_bump question_owner_bump", types: "pg_catalog.uuid", review: "Explicit named record projections; input validation targets fixed UUID."},
	"public.graph_nodes_scope_marks":                                    {columns: "public.artifacts:id,issue_key,is_primary,ref_key;public.graph_nodes:kind,id", calls: "comment_list_mark_below comment_list_mark_document comment_list_mark_scope pg_input_is_valid", types: "pg_catalog.uuid", review: "Named graph/artifact keys; fixed UUID input."},
	"public.graph_tuples_question_revisions":                            {columns: "public.document_blocks:artifact_id,node_kind,node_address;public.graph_tuples:from_kind,from_id", calls: "question_document_bump", review: "Named graph endpoint/document projection."},
	"public.issue_components_issue_resolved":                            {columns: "public.issue_components:issue_key", calls: "issue_resolved_recompute", review: "Named OLD/NEW issue keys."},
	"public.issue_embedding_spec":                                       {columns: "public.artifact_versions:artifact_id,number,markdown;public.artifacts:id,issue_key,is_primary", review: "Explicit scalar artifact/version text projection."},
	"public.issue_embedding_text":                                       {review: "Text arguments combined without row access."},
	"public.issue_facts_changed":                                        {columns: "public.issue_facts:project_key,issue_key,closed_at,updated_at,repo;public.issue_filings:issue_key,project_key,filed_at", calls: "delivery_change_log_pending to_jsonb", review: "Whole OLD/NEW only JSONB named equality; scalar named log projection."},
	"public.issue_filings_changed":                                      {columns: "public.issue_filings:issue_key,project_key,filed_at", calls: "delivery_change_log_pending to_jsonb", review: "Whole OLD/NEW only JSONB named equality."},
	"public.issue_resolved_recompute":                                   {columns: "public.issue_components:issue_key;public.issues:key,project_key,parent_key,priority,repo;public.issue_resolved:issue_key,repo,repo_too_deep,priority,priority_source,component_owner", calls: "array_agg bool_or cardinality current_setting max priority_members_lock", review: "Recursive explicit scalar projections and named writes; priority_members is mentioned only in comments and LEFT JOIN is syntax."},
	"public.issue_search_vector":                                        {calls: "left length regexp_replace search_document_text search_text search_vector setweight to_tsvector", review: "Scalar text/tsvector operations only."},
	"public.issues_issue_resolved":                                      {columns: "public.issues:key", calls: "issue_resolved_recompute", review: "Named issue key."},
	"public.issues_open_notify":                                         {columns: "public.issues:key", calls: "pg_notify", review: "Named scalar issue notification."},
	"public.issues_priority_members_delete":                             {columns: "public.priority_members:issue_key;public.issues:key", calls: "priority_members_trigger_lock", review: "Named issue key deletion."},
	"public.issues_priority_members_fields":                             {columns: "public.priority_members:issue_key,project_key,status,closed_at,claimed;public.issues:key,project_key,status,closed_at,claimed_by", calls: "priority_members_trigger_lock", review: "Named trigger-to-members scalar projection."},
	"public.issues_priority_members_pair":                               {columns: "public.priority_members:issue_key,last_seq,last_event_at,last_event_at_seq;public.issues:key,last_seq,last_event_at,last_event_at_seq", calls: "priority_members_trigger_lock", review: "Named sequence/time projection."},
	"public.issues_priority_members_rank":                               {columns: "public.priority_members:issue_key,rank;public.issues:key,rank", calls: "priority_members_trigger_lock", review: "Named rank projection."},
	"public.issues_priority_members_recompute":                          {columns: "public.issues:key", calls: "priority_members_recompute", review: "Named scalar issue key."},
	"public.issues_search":                                              {columns: "public.issues:key,title,search,title_lexemes", calls: "issue_embedding_spec issue_search_vector title_lexemes", review: "Named scalar search source and named text-array assignment."},
	"public.issues_search_items_queue":                                  {columns: "public.search_items_queue:kind,item_id;public.issues:key", review: "Named scalar queue key."},
	"public.issues_search_term_queue":                                   {columns: "public.search_term_queue:kind,issue_key,old_search;public.issues:key,search", review: "Named scalar queue fields."},
	"public.item_blocks_owe":                                            {columns: "public.ask_block_state:ask_id,owed_at,windows_owed_at;public.comment_block_state:comment_id,owed_at,windows_owed_at;public.message_block_state:message_id,owed_at,windows_owed_at;public.asks:id;public.comments:id;public.messages:id", calls: "now", review: "Finite trigger-argument branches select named UUID fields."},
	"public.legion_observations_current":                                {columns: "public.legion_current:project,issue_key,field,value,observed_at,changed_at;public.legion_observations:project,issue_key,field,value,observed_at,changed_at", calls: "lag", review: "Named transition values and scalar lag; LEFT JOIN and the comment word every are not calls."},
	"public.meaning_vectors_embedding_clear_stmt":                       {columns: "public.meaning_vectors:project_key,kind,id;public.embeddings:kind,id,model,embedding,project_key", calls: "current_setting hashtextextended meaning_vectors_owner pg_advisory_xact_lock_shared split_part", review: "Named transition projection, null checks and scalar owner keys."},
	"public.meaning_vectors_embedding_delete_stmt":                      {columns: "public.embeddings:kind,id,model,embedding,project_key;public.meaning_vectors:project_key,kind,id;public.meaning_vectors_owner_repairs:kind,owner_id", calls: "current_setting hashtextextended meaning_vectors_owner pg_advisory_xact_lock_shared split_part", review: "Named transition/owner projections, null checks and scalar keys."},
	"public.meaning_vectors_embedding_insert":                           {columns: "public.embeddings:kind,id,project_key", calls: "meaning_vectors_sync", review: "Named scalar embedding keys."},
	"public.meaning_vectors_embedding_truncate":                         {columns: "public.meaning_vectors:", review: "TRUNCATE only, no row inspection."},
	"public.meaning_vectors_embedding_update":                           {columns: "public.embeddings:kind,id,project_key", calls: "meaning_vectors_sync", review: "Named OLD/NEW owner keys."},
	"public.meaning_vectors_fill_batch":                                 {columns: "public.embeddings:kind,id,model,embedding;public.meaning_vectors:project_key,kind,id,owner_id,author_kind,model,embedding;public.meaning_vectors_fill:singleton,kind,id,done,paused", calls: "array_agg array_length array_position count current_setting hashtextextended meaning_vectors_owner pg_try_advisory_xact_lock split_part unnest", operations: "halfvec-equality vector-halfvec-cast halfvec-self-cast", types: "public.vector public.halfvec", review: "Copies the fixed fill table row into its matching row variable, then reads named fields; embedding values use reviewed vector-to-halfvec conversion and halfvec equality."},
	"public.meaning_vectors_fill_progress":                              {columns: "public.meaning_vectors_fill:progress_at", calls: "clock_timestamp", review: "Named scalar timestamp update."},
	"public.meaning_vectors_owner":                                      {columns: "public.artifacts:id,issue_key,kind,created_by,project_key;public.asks:id,issue_key,author,artifact_id,kind,block_artifact_id;public.comments:id,issue_key,author,artifact_id,deleted_at;public.issues:key,project_key,created_by;public.messages:id,issue_key,author,deleted_at", calls: "split_part", review: "Explicit named owner/author projection."},
	"public.meaning_vectors_owner_changed":                              {columns: "public.artifacts:id,project_key;public.asks:id,issue_key,artifact_id,block_artifact_id;public.comments:id,issue_key,artifact_id,deleted_at;public.issues:key,project_key;public.messages:id,issue_key,deleted_at", calls: "meaning_vectors_queue_owner_if_source meaning_vectors_sync_owner", review: "Finite trigger-table branches access named keys and deletion timestamps."},
	"public.meaning_vectors_partition_name":                             {calls: "lower", review: "Text replacement/lowercase only."},
	"public.meaning_vectors_queue_owner_if_source":                      {columns: "public.embeddings:kind,id,embedding,model;public.meaning_vectors_owner_repairs:kind,owner_id", calls: "split_part", review: "Named scalar owner queue keys and explicit embedding/model null checks."},
	"public.meaning_vectors_repair_owner":                               {columns: "public.embeddings:kind,id,model,embedding;public.meaning_vectors:project_key,kind,id,owner_id,author_kind,model,embedding", calls: "array_agg meaning_vectors_owner split_part unnest", operations: "halfvec-equality vector-halfvec-cast halfvec-self-cast", types: "public.vector public.halfvec", review: "The reviewed OUT-field record from meaning_vectors_owner is read by name; explicit embedding projections use reviewed halfvec conversion and equality."},
	"public.meaning_vectors_sync":                                       {columns: "public.embeddings:kind,id,model,embedding;public.meaning_vectors:project_key,kind,id,owner_id,author_kind,model,embedding", calls: "current_setting hashtextextended meaning_vectors_owner meaning_vectors_sync_owner pg_advisory_xact_lock_shared split_part", operations: "halfvec-equality vector-halfvec-cast halfvec-self-cast", types: "public.vector public.halfvec", review: "Named vector/owner projections; fixed halfvec conversion/equality."},
	"public.meaning_vectors_sync_owner":                                 {columns: "public.meaning_vectors_owner_repairs:kind,owner_id", review: "Named owner queue insertion."},
	"public.merge_bot_claim_candidates":                                 {columns: "public.issue_external_links:issue_key,url;public.merge_bot_pull_request_claims:repo,number,body_issue_key", calls: "check_states_issue_repo lower pg_input_is_valid regexp_match", types: "pg_catalog.int4", review: "Explicit scalar claim projections; fixed integer input target."},
	"public.merge_bot_claimed_heads":                                    {columns: "public.pull_request_heads:repo,number,head_sha,head_ref,state,issue_key,url,event_at,checked_at;public.pull_request_link_reads:repo,number", calls: "lower merge_bot_claim_candidates merge_bot_claimed_issue merge_bot_linked_issue pull_request_head_in_repo unnest", review: "Passes the ordinary table row h of pull_request_heads, not a positional record, to merge_bot_claimed_issue, whose reviewed input reads it by field name; every other head use is a named scalar."},
	"public.merge_bot_claimed_issue":                                    {columns: "public.merge_bot_pull_request_claims:repo,number,head_sha,updated_at,body_issue_key;public.pull_request_heads:event_at,head_sha,number,repo,url", calls: "check_states_issue_repo lower merge_bot_linked_issue", namedRows: map[int]string{0: "public.pull_request_heads"}, review: "Selects p_head's url, repo, number, head_sha and event_at by field name only. Their values reach text equality and lower, integer equality, timestamptz IS NOT DISTINCT FROM and the text-argument merge_bot_linked_issue; check_states_issue_repo receives a claim's text key; the outer COALESCE and the CASE choose a text result; the inner COALESCE chooses a boolean. No operation reads field position, storage or TOAST form."},
	"public.merge_bot_index_staging_prefixes":                           {columns: "public.merge_bot_staging_prefixes:repo,prefix_key,staging,prefix_length,is_whole;public.merge_bot_stagings:repo,id,members,sha", calls: "generate_series jsonb_agg jsonb_array_elements jsonb_array_length jsonb_build_array", review: "Named JSONB/scalar staging projection."},
	"public.merge_bot_linked_issue":                                     {columns: "public.issue_external_links:issue_key,url", calls: "lower", review: "Named scalar issue/link projection."},
	"public.merge_bot_mark_notice_told":                                 {columns: "public.merge_bot_stagings:repo,id,members,verdict,told_members;public.merge_bot_staging_left:repo,staging,number,head,told_at;public.merge_bot_tells:repo,number,head,staging,told_at", calls: "array_append jsonb_array_elements", review: "Named scalar/JSONB staging member projection."},
	"public.merge_window_design_gate_rows":                              {columns: "public.design_gate_changes:id,issue,changed_at", calls: "merge_window_dispatch_rows", review: "Named scalar gate projection."},
	"public.merge_window_dispatch_rows":                                 {columns: "public.merge_window_dispatch_changes:issue,kind,source_id,changed_at;public.merge_window_repositories:", calls: "unnest", review: "Text keys and named queue writes; repository existence only."},
	"public.merge_window_event_rows":                                    {columns: "public.merge_window_repositories:;public.merge_window_dispatch_changes:repo,number,kind,source_id,changed_at;public.events:id,issue_key,type,payload,created_at", calls: "merge_window_dispatch_rows", review: "Named scalar/JSONB event projections; repository relation existence only."},
	"public.merge_window_group_rows":                                    {columns: "public.merge_window_events:repo,number,head,kind,source,source_id,event_at;public.merge_bot_stagings:repo,id,members,started_at,ended_at", calls: "jsonb_array_elements", review: "Named staging JSONB/scalar projection."},
	"public.merge_window_issue_pulls(pg_catalog.text)":                  {columns: "public.issue_external_links:issue_key,url;public.merge_window_repositories:repo;public.pull_request_heads:repo,number,head_sha,state,issue_key", calls: "lower", review: "Single-argument overload projects named scalar head fields only."},
	"public.merge_window_issue_pulls(pg_catalog.text,pg_catalog._text)": {columns: "public.merge_window_repositories:repo;public.pull_request_heads:repo,number,head_sha,state,checked_at;public.pull_request_link_reads:repo,number", calls: "lower merge_bot_claim_candidates merge_bot_claimed_issue merge_window_issue_pulls", review: "Passes the ordinary table row h of pull_request_heads, not a positional record, to merge_bot_claimed_issue, whose reviewed input reads it by field name; every other head use is a named scalar."},
	"public.merge_window_journal_claimed_dispatch_changes":              {columns: "public.merge_window_repositories:repo;public.pull_request_heads:repo,number,head_sha,state;public.merge_window_dispatch_changes:issue,repo,number,kind,source_id,changed_at;public.merge_window_events:repo,number,head,kind,source,source_id,event_at", calls: "lower merge_window_issue_pulls unnest", review: "Named scalar journal projections; the two-argument merge_window_issue_pulls receives text and a text array and returns named scalars."},
	"public.merge_window_journal_dispatch_changes":                      {calls: "merge_window_journal_claimed_dispatch_changes", review: "Passes an empty text array to the reviewed journal helper; no table row."},
	"public.merge_window_notify":                                        {calls: "pg_notify", review: "Transition relation existence/fixed notification only, no positional row data."},
	"public.merge_window_workflow_rows":                                 {columns: "public.workflow_nodes:kind,id,attributes", calls: "array_append cardinality check_states_owe_ci_attesters clock_timestamp merge_window_dispatch_rows", review: "Named JSONB workflow fields and scalar arrays."},
	"public.messages_scope_marks":                                       {columns: "public.messages:id,issue_key", calls: "comment_list_mark_below", review: "Named message/issue keys."},
	"public.messages_search":                                            {columns: "public.messages:body,search", calls: "search_text search_vector", review: "Named text search fields."},
	"public.messages_search_items_queue":                                {columns: "public.search_items_queue:kind,item_id;public.messages:id,issue_key", calls: "question_owner_bump", review: "Named scalar queue keys."},
	"public.messages_search_term_queue":                                 {columns: "public.search_term_queue:kind,issue_key,item_id,old_search;public.messages:id,issue_key,search", review: "Named scalar queue projection."},
	"public.moved_to_reach":                                             {columns: "public.asks:id;public.document_blocks:node_id;public.graph_tuples:seq,from_kind,from_id,kind,to_kind,to_id,at,asserted", review: "Recursive explicit scalar graph endpoint projection."},
	"public.owner_lock":                                                 {calls: "hashtext pg_advisory_xact_lock pg_advisory_xact_lock_shared pg_try_advisory_xact_lock unnest", review: "Text keys, numeric budgets and advisory locks; no layout lookup."},
	"public.owner_lock_fleet":                                           {calls: "owner_lock_fleet_read pg_try_advisory_xact_lock_shared", review: "Scalar budgets and lock identity."},
	"public.owner_lock_fleet_read":                                      {columns: "public.owner_lock_legacy_mark:seen_at;public.server_processes:heartbeat_at,owner_lock_protocol", calls: "make_interval now", review: "Named timestamp/protocol scalars."},
	"public.owner_lock_legacy_arrival":                                  {calls: "format", review: "Formats an exception from the trigger table name; floor occurs only in error text."},
	"public.owner_lock_legacy_registration":                             {calls: "format", review: "Formats an exception from the trigger table name; floor occurs only in error text."},
	"public.people_signin_epoch_advance":                                {columns: "public.people:signin_epoch", review: "Named scalar epoch mutation."},
	"public.priority_members_lock":                                      {calls: "hashtext pg_advisory_xact_lock", review: "Fixed text lock identity."},
	"public.priority_members_lock_shared":                               {calls: "current_setting hashtext pg_advisory_xact_lock_shared priority_members_lock", review: "Fixed setting and advisory-lock identities."},
	"public.priority_members_mark_exclusive":                            {calls: "set_config", review: "Fixed setting mutation only."},
	"public.priority_members_recompute":                                 {columns: "public.issues:key,project_key,status,parent_key,created_at,closed_at,last_seq,rank,claimed_by,last_event_at,last_event_at_seq;public.priority_tuples:seq,from_kind,from_id,kind,to_kind,to_id,asserted;public.priority_members:priority_id,issue_key,own,inherited,project_key,status,closed_at,claimed,last_seq,last_event_at,last_event_at_seq,rank,created_at", calls: "array_agg bool_or cardinality priority_members_trigger_lock unnest", review: "Recursive explicit scalar projections and named writes; every is a comment word, not a call."},
	"public.priority_members_trigger_lock":                              {calls: "current_setting priority_members_lock priority_members_lock_shared", review: "Scalar isolation settings and advisory-lock helpers; priority_members occurs only in error text."},
	"public.priority_tuples_priority_members_recompute":                 {columns: "public.priority_tuples:from_id,to_id", calls: "priority_members_recompute", review: "Named scalar endpoints."},
	"public.project_access_question_revisions":                          {columns: "public.project_access:project_key", calls: "question_project_bump", review: "Named project key."},
	"public.projects_owner_from_default":                                {columns: "public.projects:default_assignee,owner", review: "Named owner/default assignment."},
	"public.projects_owner_kept":                                        {columns: "public.projects:key,owner", calls: "format", review: "Named text owner invariant."},
	"public.projects_question_revisions":                                {columns: "public.projects:key", calls: "question_project_bump", review: "Named project key."},
	"public.projects_session_projects_swept":                            {columns: "public.session_projects:project_key;public.projects:key", review: "Named project key deletion."},
	"public.pull_request_event_window_checks_cause":                     {columns: "public.pull_request_window_facts:repo,number,unread_causes;public.pull_request_event_window_checks:repo,number,head_sha", review: "Named scalar/JSONB keys."},
	"public.pull_request_former_heads_close":                            {columns: "public.pull_request_former_heads:repo,number;public.pull_request_heads:repo,number,state", calls: "check_states_repo_spellings lower", review: "Named scalar repo/head keys."},
	"public.pull_request_head_in_repo":                                  {columns: "public.merge_window_repositories:repo;public.pull_request_window_facts:repo,number,cross_repository;public.merge_bot_pull_request_claims:repo,number,head_in_repo", calls: "lower", review: "Named scalar repository membership."},
	"public.pull_request_heads_ci_record_expiry":                        {columns: "public.pull_request_heads:ci_record_expires_at", review: "Named scalar timestamp update."},
	"public.pull_request_heads_ci_version":                              {columns: "public.pull_request_heads:head_sha,state,ci_read_sha,opened_at,ci_head_version,ci_read_version", review: "Named scalar CI version fields."},
	"public.pull_request_heads_closed_at":                               {columns: "public.pull_request_heads:event_at,closed_at", calls: "now", review: "Named timestamp fields."},
	"public.pull_request_heads_moves_to":                                {calls: "lower regexp_match", review: "Text/regex scalar arguments only."},
	"public.pull_request_heads_older_read":                              {columns: "public.pull_request_reads_owed:repo,number,reason,owed_at,revision;public.pull_request_heads:repo,number,head_sha,head_ref,base_ref,state,title,url,event_at,github_read_at,github_read_order", review: "Named scalar head comparison and queue keys."},
	"public.pull_request_heads_unread_write":                            {columns: "public.pull_request_reads_owed:repo,number,reason,owed_at,revision;public.pull_request_heads:repo,number,head_sha,head_ref,base_ref,state,title,url,event_at,github_read_at,checked_at,attribution_rule", review: "Named scalar head fields and explicit checked_at reset."},
	"public.pull_request_moves_owe":                                     {columns: "public.pull_request_moves_owed:repo,number,revision;public.pull_request_heads:repo,number", review: "Named repo/number queue keys."},
	"public.pull_request_texts_keys":                                    {columns: "public.pull_request_texts:repo,head_ref,title,body,commit_messages,title_keys,cited_issues,branch_keys,commit_keys,body_trailer_keys,commit_trailer_keys,reading", calls: "attribution_keys attribution_reading", review: "Explicit named OUT-field projection; cycle requires both exact attribution identities."},
	"public.pull_request_window_checks_cause":                           {columns: "public.pull_request_window_facts:repo,number,unread_causes;public.pull_request_window_checks:repo,number,head_sha", review: "Named scalar/JSONB head fields."},
	"public.pull_request_window_checks_version":                         {columns: "public.pull_request_window_checks:version;public.pull_request_event_window_checks:version", calls: "nextval", review: "Named version and fixed sequence."},
	"public.pull_request_window_unread_causes":                          {columns: "public.pull_request_window_facts:unread,unread_causes", calls: "jsonb_object_keys", review: "Named JSONB keys to text array."},
	"public.question_document_bump":                                     {columns: "public.question_document_revisions:artifact_id,weight,xid", calls: "pg_current_xact_id sum", review: "Named scalar revision/transaction IDs; system ctid/xmin only numeric identity."},
	"public.question_owner_bump":                                        {columns: "public.question_owner_revisions:issue_key,artifact_id,weight,xid", calls: "pg_current_xact_id sum", review: "Named scalar revision/transaction IDs."},
	"public.question_project_bump":                                      {columns: "public.question_project_revisions:project_key,weight,xid", calls: "pg_current_xact_id sum", review: "Named scalar revision/transaction IDs."},
	"public.question_version_bump":                                      {columns: "public.question_version_revisions:artifact_id,number,weight,xid", calls: "pg_current_xact_id sum", review: "Named scalar revision/transaction IDs."},
	"public.recompute_issue_session":                                    {columns: "public.events:issue_key,actor,created_at;public.issue_sessions:issue_key,session_id,first_at", calls: "min", review: "Named scalar session/time projection."},
	"public.record_project_made_private":                                {columns: "public.projects:key;public.route_roster_session_projects:id,projects;public.session_reached_projects:session_id,project_key", calls: "jsonb_each jsonb_typeof", review: "Named project/JSONB scalar membership."},
	"public.refs_decisions_forms_owe_inserted_ask_block_refs":           {columns: "public.refs_decisions_forms_owed:kind,id;public.ask_block_refs:ask_id,to_kind,to_id", review: "Named transition endpoints."},
	"public.refs_decisions_forms_owe_inserted_block_refs":               {columns: "public.refs_decisions_forms_owed:kind,id;public.block_refs:artifact_id,to_kind,to_id", review: "Named transition endpoints."},
	"public.refs_decisions_forms_owe_inserted_comment_block_refs":       {columns: "public.refs_decisions_forms_owed:kind,id;public.comment_block_refs:comment_id,to_kind,to_id", review: "Named transition endpoints."},
	"public.refs_decisions_forms_owe_inserted_message_block_refs":       {columns: "public.messages:id,issue_key;public.refs_decisions_forms_owed:kind,id;public.message_block_refs:message_id,to_kind,to_id", review: "Named transition endpoints."},
	"public.refs_decisions_forms_relay":                                 {columns: "public.artifacts:id;public.asks:id;public.comments:id;public.messages:id,issue_key;public.refs_decisions_forms_owed:kind,id;public.refs_forms_owed:kind,id", review: "Named transition keys and scalar relay."},
	"public.refs_excerpts_owed_notify":                                  {calls: "pg_notify", review: "Fixed notification only."},
	"public.refs_forms_owe":                                             {columns: "public.refs_forms_owed:kind,id,enqueued_at;public.asks:id;public.comments:id;public.messages:id", calls: "now", review: "Finite trigger relation branches use named IDs."},
	"public.refs_forms_owe_deleted":                                     {columns: "public.refs_forms_owed:kind,id;public.refs:from_kind,from_id", review: "Named transition endpoints."},
	"public.refs_forms_owe_deleted_ask_block_refs":                      {columns: "public.asks:id;public.refs_forms_owed:kind,id;public.ask_block_refs:ask_id", review: "Named transition endpoint/key projection."},
	"public.refs_forms_owe_deleted_block_refs":                          {columns: "public.artifacts:id;public.refs_forms_owed:kind,id;public.block_refs:artifact_id", review: "Named transition document projection."},
	"public.refs_forms_owe_deleted_comment_block_refs":                  {columns: "public.comments:id;public.refs_forms_owed:kind,id;public.comment_block_refs:comment_id", review: "Named transition comment projection."},
	"public.refs_forms_owe_deleted_message_block_refs":                  {columns: "public.messages:id,issue_key;public.refs_forms_owed:kind,id;public.message_block_refs:message_id", review: "Named transition message projection."},
	"public.refs_forms_owe_version":                                     {columns: "public.artifact_versions:artifact_id;public.refs_forms_owed:kind,id,enqueued_at", calls: "now", review: "Named document identity queue."},
	"public.refs_grammar_owe":                                           {columns: "public.refs_grammar_owed:kind,id,enqueued_at;public.asks:id;public.comments:id;public.messages:id", calls: "now", review: "Finite trigger relation branches use named IDs."},
	"public.refs_grammar_owe_ask_scope":                                 {columns: "public.refs_grammar_owed:kind,id,enqueued_at;public.asks:block_artifact_id", calls: "now", review: "Named ask scope keys."},
	"public.refs_grammar_owe_version":                                   {columns: "public.refs_grammar_owed:kind,id,enqueued_at;public.artifact_versions:artifact_id", calls: "now unnest", review: "Named document identity and text array."},
	"public.refs_one_source_relay":                                      {columns: "public.artifacts:id;public.asks:id;public.comments:id;public.messages:id,issue_key;public.refs_one_source_owed:kind,id;public.refs_forms_owed:kind,id", review: "Named transition keys and scalar relay."},
	"public.refs_result_forms_relay":                                    {columns: "public.artifacts:id;public.asks:id;public.comments:id;public.messages:id,issue_key;public.refs_result_forms_owed:kind,id;public.refs_forms_owed:kind,id", review: "Named transition keys and scalar relay."},
	"public.refs_store_forms_relay":                                     {columns: "public.artifacts:id;public.asks:id;public.comments:id;public.messages:id,issue_key;public.refs_store_forms_owed:kind,id;public.refs_forms_owed:kind,id", review: "Named transition keys and scalar relay."},
	"public.request_keys_wire_answer":                                   {columns: "public.request_keys:status,headers,response", calls: "array_append array_to_string btrim convert_from convert_to json_typeof jsonb_array_elements_text jsonb_build_array jsonb_build_object lower string_to_array unnest", review: "Named bytea/JSON/JSONB/text header fields; byte spelling intentionally preserved, no composite encoding."},
	"public.role_holders_mirror":                                        {columns: "public.issue_role_session_holders:issue_key,role,session,claim,works_step,recorded_at,daemon_proven;public.issue_role_holders:issue_key,role,session,recorded_at", calls: "current_setting", review: "Named scalar trigger-to-holder projection."},
	"public.search_condition_words":                                     {columns: "public.search_items:kind,search", calls: "clock_timestamp", review: "Named tsquery/tsvector search and timestamp limit."},
	"public.search_coverage_artifact_versions_refresh":                  {columns: "public.artifacts:id,issue_key,is_primary;public.artifact_versions:artifact_id", calls: "search_coverage_issue_refresh", review: "Named artifact/issue key projection."},
	"public.search_coverage_artifacts_refresh":                          {columns: "public.artifacts:issue_key,is_primary", calls: "search_coverage_issue_refresh", review: "Named issue key."},
	"public.search_coverage_count_embeddings":                           {columns: "public.search_coverage_deltas:kind,model,matched,dead,items;public.embeddings:kind,id,text_snapshot,content_hash,embedded_hash,model,embedding,dead,pending_since", calls: "count search_coverage_issue_refresh sum", review: "Named transition null checks, text/hash equality, counts and timestamps; embedding values are never compared or serialized."},
	"public.search_coverage_count_rows":                                 {columns: "public.search_coverage_deltas:kind,model,matched,dead,items", calls: "count", review: "Transition relation row count only, no field order observation."},
	"public.search_coverage_issue_classes":                              {columns: "public.search_coverage_deltas:kind,model,matched,dead,items;public.search_coverage_issues:has_text,matched,model,dead", review: "Named scalar class projection."},
	"public.search_coverage_issue_inputs":                               {calls: "extract", review: "Scalar timestamp/xid/text fingerprint, no row input."},
	"public.search_coverage_issue_refresh":                              {columns: "public.artifact_versions:id,artifact_id,number;public.artifacts:id,issue_key,is_primary;public.embedding_issue_sources:key,source;public.embeddings:kind,id,content_hash,embedded_hash,model,embedding,dead,pending_since;public.issues:key,title,created_at;public.search_coverage_issues:key,has_text,matched,model,dead,waited_since,inputs", calls: "ascii convert_to encode issue_embedding_spec issue_embedding_text now search_coverage_issue_inputs sha256", review: "Explicit named scalar coverage record projection; LEFT JOIN is syntax."},
	"public.search_coverage_issues_refresh":                             {columns: "public.issues:key", calls: "search_coverage_issue_refresh", review: "Named OLD/NEW issue keys."},
	"public.search_coverage_truncated":                                  {columns: "public.issues:key;public.search_coverage_counts:kind,items;public.search_coverage_deltas:kind;public.search_coverage_issues:", calls: "search_coverage_issue_refresh", review: "Finite trigger-table-name branches reset named scalar counts or delete rows; source-table names are branch strings, not reads."},
	"public.search_document_text":                                       {calls: "regexp_replace search_text", review: "Text regex replacement and exact reviewed text callee."},
	"public.search_items_bm25_config":                                   {review: "Returns fixed regconfig identity, no table layout."},
	"public.search_items_bm25_fieldnorm":                                {calls: "max unnest", review: "Integer-array/scalar term lengths only."},
	"public.search_items_bm25_fingerprint":                              {columns: "pg_catalog.pg_database:oid,datname,datctype;pg_catalog.pg_namespace:oid,nspname;pg_catalog.pg_extension:oid,extname,extversion;pg_catalog.pg_ts_dict:oid,dictname,dictnamespace,dicttemplate,dictinitoption;pg_catalog.pg_ts_parser:oid,prsname,prsnamespace;pg_catalog.pg_ts_config:oid,cfgname,cfgnamespace,cfgparser;pg_catalog.pg_ts_config_map:mapcfg,maptokentype,mapseqno,mapdict;pg_catalog.pg_ts_template:oid,tmplname,tmplnamespace", calls: "current_database current_setting jsonb_agg jsonb_build_array md5 pg_database_collation_actual_version", review: "Named fixed catalog text-search identities; database OID is not a rowtype OID."},
	"public.search_items_bm25_min_bytes":                                {review: "Returns fixed scalar integer."},
	"public.search_items_bm25_terms_of":                                 {calls: "array_agg array_append array_length convert_from convert_to get_byte octet_length search_items_bm25_config search_items_bm25_fieldnorm substring sum to_tsvector unnest", review: "Scalar text/tsvector parsing and integer/text arrays; count is an output alias and length is an OUT parameter, not a call."},
	"public.search_items_bm25_terms_write":                              {columns: "public.search_items_bm25_terms:kind,id,lexemes,counts,length,stamp;public.search_items:kind,id,text", calls: "octet_length search_items_bm25_config search_items_bm25_fingerprint search_items_bm25_min_bytes search_items_bm25_terms_of", review: "Explicit named term record projection and scalar helpers."},
	"public.search_items_queue_by_id":                                   {columns: "public.search_items_queue:kind,item_id;public.artifacts:id;public.asks:id;public.comments:id", review: "Trigger argument and named scalar IDs."},
	"public.search_items_queue_notify":                                  {calls: "pg_notify", review: "Transition row existence and fixed notification."},
	"public.search_text":                                                {calls: "regexp_replace", review: "Exact scalar text regex replacement."},
	"public.search_vector":                                              {calls: "left length regexp_replace to_tsvector", review: "Scalar text/tsvector processing only."},
	"public.server_build_announcements_notify":                          {calls: "pg_notify", review: "Transition row existence and fixed notification."},
	"public.server_processes_membership_notify":                         {calls: "pg_notify", review: "Transition row existence and fixed notification."},
	"public.session_clause_visible":                                     {parsed: "aff8bfe6da7b6857a4429a789332766153d48f7ebb92013b44ca65201176f069", columns: "public.projects:key,visibility;public.route_roster_session_projects:id,projects;public.session_projects:session_id,project_key", review: "Parsed named scalar membership predicates and JSONB viewer fields."},
	"public.session_content_visible":                                    {parsed: "d253b0c08c30c5c7876d07aff530ba95bd8c20f8b9362e4518cbe3c0bade11db", columns: "public.access_group_members:group_name,person;public.people:email,member_kind;public.project_access:project_key,principal_kind,principal;public.projects:key,owner,visibility;public.route_roster:id,expires_at;public.route_roster_session_projects:id,projects;public.session_owners:session_id,login;public.session_projects:session_id,project_key;public.session_projects_filled:;public.session_reached_projects:session_id,project_key", calls: "jsonb_array_length now", review: "Parsed named scalar membership predicates and JSONB viewer fields."},
	"public.sync_route_roster_session_projects":                         {columns: "public.projects:key,visibility;public.route_roster_session_projects:id,projects;public.session_reached_projects:session_id,project_key;public.route_roster:id,sessions", calls: "jsonb_array_elements jsonb_array_elements_text jsonb_object_agg jsonb_typeof", review: "Named JSONB/scalar roster projection."},
	"public.task_progress_owe":                                          {columns: "public.artifact_versions:artifact_id,number;public.artifacts:id,issue_key,is_primary;public.issues:key,tasks_version;public.issue_task_progress_rules:issue_key,counted_version;public.task_progress_owed:issue_key", calls: "pg_notify", review: "Named task/version queue keys."},
	"public.title_lexemes":                                              {calls: "search_text search_vector tsvector_to_array", review: "Scalar text/tsvector to text array."},
	"public.user_agent_thread_dismissed_clear":                          {columns: "public.messages:id,author,in_reply_to;public.user_agent_thread_dismissed:message_id", review: "Named UUID/JSONB message fields."},
	"public.user_threads_ask":                                           {columns: "public.asks:id,issue_key,author,answer,created_at,artifact_id", calls: "user_threads_record", review: "Named ask fields to scalar thread arguments."},
	"public.user_threads_comment":                                       {columns: "public.comments:id,issue_key,author,reply_to,created_at,ask_id,artifact_id", calls: "user_threads_record", review: "Named comment fields to scalar thread arguments."},
	"public.user_threads_login":                                         {calls: "btrim lower", review: "Scalar text normalization."},
	"public.user_threads_message":                                       {columns: "public.messages:id,issue_key,author,created_at,in_reply_to", calls: "user_threads_record", review: "Named message fields to scalar thread arguments."},
	"public.user_threads_record":                                        {columns: "public.artifacts:id,project_key;public.issues:key,project_key;public.user_threads:login,thread_id,kind,project_key,issue_key,artifact_id,read_through,replied_at,last_reply_id,dismissed_at,version", calls: "user_threads_login", review: "Explicit named scalar thread-state writes."},
}

const applyLayoutIdentities = `
public.artifact_deletions_question_revisions()	cc971061d0fe4511e69020e7e7ae57cbab17cb0adf42ddec0c66b871814462c4	95	plpgsql	pg_catalog.trigger
public.artifact_review_carried_version(pg_catalog.uuid,pg_catalog.int4,pg_catalog.text,pg_catalog.jsonb,pg_catalog.text)	39677ea22df3c045a269476fbb8d55454445a64329cf8a948bf975666f1cbb5a	78	sql	pg_catalog.int4
public.artifact_review_content_sha256_insert()	5533a886a187b9a56e750217be819a3b546899fdf1b8a90ecac73c9509394f88	95	plpgsql	pg_catalog.trigger
public.artifact_review_content_sha256_update()	317886057e9604a8cbc8bb756bc4de54975a05c20e969f93fefcbb4112ce06c7	95	plpgsql	pg_catalog.trigger
public.artifact_review_named_version(pg_catalog.int4,pg_catalog.text)	655075da2af737fd73895c2702d742e0ca30bed1034bae014769e55565c32935	79	sql	pg_catalog.int4
public.artifact_reviews_carries_version()	e8fffed4473645c67bc64a75f49ca7c507a62da529d2df12d480aa8f59d668a3	95	plpgsql	pg_catalog.trigger
public.artifact_reviews_event_seq()	dfbfa1394fbd184a66e7709c1626872bb11d06410172c6b51bbf545411003e98	95	plpgsql	pg_catalog.trigger
public.artifact_reviews_own_row(pg_catalog.xid)	cf2f21bf5ca16fb0f468a8147addbc6930f0c2697f9cc063ca9645f1c516c74f	80	plpgsql	pg_catalog.bool
public.artifact_version_search(pg_catalog.tsvector)	c7cec0535f0c97dd227f1c12cfea6f078155618678cb49bd9992c4d50c6fbd43	70	sql	pg_catalog.tsvector
public.artifact_version_text(pg_catalog.uuid,pg_catalog.int4)	8ab64fba12d8063b38ff048f4d312eae8708ec3899027392f64d362303df5304	37	plpgsql	pg_catalog.text
public.artifact_version_text_sha256(pg_catalog.uuid,pg_catalog.int4)	fbdd78cb3352f219985e08304986602540539d1e111ea2e8847de00a9ab14d69	16	sql	pg_catalog.text
public.artifact_versions_document_search()	80efa28df58b31a085105c2d2e900c4e20e4686bd45cd77b55834c9205d6b0b1	95	plpgsql	pg_catalog.trigger
public.artifact_versions_file_text()	a90e724c7753593befee60564cfce424783a8cec7bdb6a0034b55f056ae41527	95	plpgsql	pg_catalog.trigger
public.artifact_versions_issues_search()	c7d7b62f31ef1a498a640b544a5a401cd62f93f6354d1577f2e19b1e202268a0	95	plpgsql	pg_catalog.trigger
public.artifact_versions_question_revisions()	f19472c99a624c68132fa7a283236beec27aec002cefc16b36d44d52fdc41c58	95	plpgsql	pg_catalog.trigger
public.artifact_versions_search()	46e79fba496d81f7cdfed7645e7cc145573095f57e8aacf07154e6fb6213b2e4	95	plpgsql	pg_catalog.trigger
public.artifact_versions_version_count()	a99a088f73845626189639ae50a7babb248fed3624b14b925a866cb9878c6424	95	plpgsql	pg_catalog.trigger
public.artifacts_question_revisions()	6955d0b9847f464d68faa5d71bdce990a3872c807f36378e9da24d3f0453a69f	95	plpgsql	pg_catalog.trigger
public.artifacts_ref_key()	cb481da1b26256f275a78db802127896a1b575c3921072bd50d0710875466ec9	95	plpgsql	pg_catalog.trigger
public.artifacts_scope_marks()	d7d608bd2771e4be19e9888af99e6ad059183567b045c15d0b65a4e7fda2c2d5	95	plpgsql	pg_catalog.trigger
public.ask_search_suffix(pg_catalog.jsonb,pg_catalog.jsonb)	b22c946d6c4658a480cf2fb27070b6d9cd359cc5a208a2bae1811d1ef8eeaf44	36	sql	pg_catalog.text
public.asks_approved_review_identity_readable(pg_catalog.jsonb)	06ec54276fa104d2a915916b599d688787faf96562c8b52cafc324df68f9fb1a	15	sql	pg_catalog.bool
public.asks_default_approval_requested_version()	29bdc01ba36678746fd9330747a081d4c9aad487f00a41e7142bd46dc445a605	95	plpgsql	pg_catalog.trigger
public.asks_normalize_approval_documents()	98915c41c28b5af605657b19fc6b069e7bad8892eeec17fa0bfbf157d4f776f6	95	plpgsql	pg_catalog.trigger
public.asks_normalize_approved_carries_version()	fc5396bc5f7c44aab2c98bdd46ad970053aed3ee6acb59edd81b3a777d499aaa	95	plpgsql	pg_catalog.trigger
public.asks_question_revisions()	5ea639bfec5e14a29b25096c8958282520e817ca3c8c0e998bc47d708d4ed6c7	95	plpgsql	pg_catalog.trigger
public.asks_scope_marks()	e3d274d1fa1af4224c72e176dbd8d6e5b1cb06e699362fb630a1e0c2b0b932c2	95	plpgsql	pg_catalog.trigger
public.asks_search()	00488df8ea2a83790a612d7b35e288dbc6c3a807e3b08aeca58945b137bf222f	95	plpgsql	pg_catalog.trigger
public.asks_search_term_queue()	25ac7772e79b4a47c115c40ff3514a5946bcf59b80145b64530d1c63c24c36ac	95	plpgsql	pg_catalog.trigger
public.asks_written_version()	1b1f7b5ad897b695bfe612c7f15f8a01d5c9b5a05925b60d3966b4c43dde1d52	95	plpgsql	pg_catalog.trigger
public.attribution_database_refusal()	9ad311513e21d9179e44ce3daff6c805d21801af3b60bde9ae34a90071e31abd	93	plpgsql	pg_catalog.text
public.attribution_keys(pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog._text)	e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855	9	sql	pg_catalog.record
public.attribution_reading()	4e837a5029d85054f716af1330012e47e1477b69fe7c127decd81452b807f22d	92	sql	pg_catalog.text
public.backlink_ask_of_part(pg_catalog.text)	93e32746a4b129a1617f9b1218b8744692afd552e689644d43b9d19bb0f7abe9	35	sql	pg_catalog.text
public.backlink_count_epochs_rise()	7be3f94b62e5b7327b748100a5252a2ddfdb264b6cde328384432e4f97f174bb	95	plpgsql	pg_catalog.trigger
public.backlink_counts_guard()	0d212c93d533a04b04db61593a7fa46759751fbdd22fa2de2279ecbfa7d16f26	95	plpgsql	pg_catalog.trigger
public.backlink_mark_artifacts()	c077dbbd8684dbcf8b1ea7306806d5250788c8868c102810eeed2fa409782392	95	plpgsql	pg_catalog.trigger
public.backlink_mark_ask_block_refs()	7de7a24f01b413bd591b80c44de4ddc379e5500a2875cbc6f034f1229f916219	95	plpgsql	pg_catalog.trigger
public.backlink_mark_ask_blocks()	008f7253a8bd95fde2d6827e353e554e4057998661a5bcf5f68a10335bebd0cd	95	plpgsql	pg_catalog.trigger
public.backlink_mark_block_refs()	7007f485e884e2b9c0cc3de2672d5af0571121f6d3191dc75a82ff71e0b96193	95	plpgsql	pg_catalog.trigger
public.backlink_mark_comment_block_refs()	7f87149db78fcb024eece39df0984a2670872be7b579337a5b5eb33aa70a2134	95	plpgsql	pg_catalog.trigger
public.backlink_mark_comment_blocks()	9a533867adef626892f082a96e778db53097595444806792ebc72c4cb281b5d1	95	plpgsql	pg_catalog.trigger
public.backlink_mark_document_blocks()	b6ca689b221c073f09736b739df618f540dd1d2f40349ad4eff5e56c8820308c	95	plpgsql	pg_catalog.trigger
public.backlink_mark_graph_nodes()	4a35336f22521150d37f5785209aa6772bd52f52c38ab9d60cc8aa6b8880a77f	95	plpgsql	pg_catalog.trigger
public.backlink_mark_graph_tuples()	0c5564fb9efe124ef0c042353cc5eebcf73c6da45dc76f0657d7424c1d8711bc	95	plpgsql	pg_catalog.trigger
public.backlink_mark_links(pg_catalog._text,pg_catalog._text)	83feda8628ea522986df97418f311ed125664eeba05891a91403cb652f61dc95	59	plpgsql	pg_catalog.void
public.backlink_mark_message_block_refs()	a15ef53df47f7ca7925bcc3f27838bb0d77f9f0218507432a93f61c5c292291a	95	plpgsql	pg_catalog.trigger
public.backlink_mark_message_blocks()	568cca26704c26b0586fbbce560ded99c9d0a1ca6bcb8a274e64497e876f0b6e	95	plpgsql	pg_catalog.trigger
public.backlink_mark_pending(pg_catalog.text,pg_catalog._text)	9aff46b1054d71512b74be529c7e1660563c4fa71f5beaca87d03e384d1c78f8	54	plpgsql	pg_catalog.void
public.backlink_mark_refs()	3179d5cb9d1a51ed88fd4a9f2e6a62c963c3bd84908877e57ac6bacfa6712fd6	95	plpgsql	pg_catalog.trigger
public.backlink_mark_truncate()	a120ffcc3ca77e6ece391256a1c2ba7cb17c9a3e9a5c15c873df8d9e690991a0	95	plpgsql	pg_catalog.trigger
public.block_grammar_owe()	55f08aab19737a18350799c1deedeaeffdc3abed376bf57c5b87dd9fe9a35aeb	95	plpgsql	pg_catalog.trigger
public.block_id_key(pg_catalog.text)	af0a42f01a0e9aabe999d86f724c1c33e3e8cdbf07da714b13e97f474a9bb460	27	sql	pg_catalog.bytea
public.block_moved_to(pg_catalog.text)	875e8611d0dd93aee609a51924f83ba536ea42c3365591bcd6b27147a123f223	14	plpgsql	pg_catalog.text
public.block_pointer_targets(pg_catalog.text,pg_catalog.text)	274bb31fbe77b6964aa2dc4833e11fc0c6903e11ac9e19a12696136da004575e	25	sql	pg_catalog._text
public.block_ref_listed(pg_catalog._text,pg_catalog.text)	36213f6e2edb98ba3917ef37cc75a9e9a057b42c695df6d7646f84069bc45954	89	sql	pg_catalog.bool
public.block_schema_changed()	0b1500afc96f232969ab2913515a1bf2f7d2c555c5483a908bfcf809c08547ce	95	plpgsql	pg_catalog.trigger
public.broker_revocations_notify()	b33784401c8de35a02a08f08165dcdb90a4eb702689950017ba54a737ccc329b	95	plpgsql	pg_catalog.trigger
public.check_states_head_holders(pg_catalog._text,pg_catalog.int4,pg_catalog.bool)	5c67d6467cf7ccfdf02bfba8f3b14e9b55eb96e671976e4eb894a057b1692002	72	sql	pg_catalog.text
public.check_states_issue_repo(pg_catalog.text)	9f5f4b822837f4a217b57ae63740f9c61372fbb31d632c301a642399bf5956ae	5	sql	pg_catalog.record
public.check_states_link_holders(pg_catalog._text,pg_catalog.int4)	e0a6c96cdbb58f1ce370e0eb6fa65639f5cd9fe5d3a83c62ccd7517fe97d16f0	73	sql	pg_catalog.text
public.check_states_notify_unstamped_publication()	e4754729068dd4b1c40b706d0eaf2d7deb6920dd9e1df2d6424c0d1df2b6b9c8	95	plpgsql	pg_catalog.trigger
public.check_states_owe(pg_catalog.text)	4e4fb7a697b68f4b3986eb895b92572b378ed0946cc7cf3278598d6e00defb77	43	plpgsql	pg_catalog.void
public.check_states_owe_check_block()	7fa36b215c57439ccf69cdc1e86c87933e9ebd92d63bf483e11d5c02332934dd	95	plpgsql	pg_catalog.trigger
public.check_states_owe_ci_attesters(pg_catalog._text)	3f0a207d02c595cd063ac31f14edb3a92253bb51eec7c1486f198ab271f808d6	61	plpgsql	pg_catalog._text
public.check_states_owe_ci_role_holders()	c1af56c31ab865cb416d250d6ec42cd1fa5f41424c43fbd9b5061458bc1a7916	95	plpgsql	pg_catalog.trigger
public.check_states_owe_commit(pg_catalog.text,pg_catalog.text)	809b57d6044c52c6c2683685727df9b951794dcc8709180e862b46930e91b9c3	65	plpgsql	pg_catalog.void
public.check_states_owe_external_link()	09bcb2dbe5ba880b065424ecf1e67cb174f0e43ea557ed385143fc76f212ff47	95	plpgsql	pg_catalog.trigger
public.check_states_owe_former_head()	7dcc2f1cc5b85c8598eb49abfcc33e9f62580ef3d3db6f48b06401c89ed2104b	95	plpgsql	pg_catalog.trigger
public.check_states_owe_head()	d00cccc7e5ae5f3614858d5be5b4320c072bf8689d89456365aa7bdf05ea17d3	95	plpgsql	pg_catalog.trigger
public.check_states_owe_issue_tree()	66a030419eaa9c4cbffd537b0443a92ad2b3d751ecaeb16be586fb095a8b3fd8	95	plpgsql	pg_catalog.trigger
public.check_states_owe_project()	dc39188e55704b88caa419831550bae4770ccdf347d1a3fed91de84e1ec1697b	95	plpgsql	pg_catalog.trigger
public.check_states_owe_project_approval_requirement()	7b51d5e7aa07e736536b034d4fb4ab44c4824bdc44d6754ab5b9ba18f362a6fa	95	plpgsql	pg_catalog.trigger
public.check_states_owe_pull_request(pg_catalog.text,pg_catalog.int4)	415831557a2d12513a5c6eca760cdc2ff78b45bfcf94a339549e34d5e606bffe	63	plpgsql	pg_catalog.void
public.check_states_owe_reparented_approval()	b782c8453010aa84470585962cc16b018d3d60886fca832d64f30c786589f1b6	95	plpgsql	pg_catalog.trigger
public.check_states_owe_result()	b7de41836f35d48e9dcf3899307927539f6f3c2bd536217df223510674f4b660	95	plpgsql	pg_catalog.trigger
public.check_states_owe_retraction()	d72e5fa0dbea0dea2b9513eb20ebdc995a3e08a69c23a676ab7a98de3f1f21e7	95	plpgsql	pg_catalog.trigger
public.check_states_owe_verification_approval()	00e521be2e60910427b992319135a0ae79bd89a2809102f5918a0ceffb141799	95	plpgsql	pg_catalog.trigger
public.check_states_owed_notify_later()	c4c4b9c7d71320cd7cab80b4ac9182a01b79636b1f38c67729b3b4f7f4ccd01f	95	plpgsql	pg_catalog.trigger
public.check_states_rekey_former_heads(pg_catalog.text,pg_catalog.text,pg_catalog.int4)	c7cdfa9e79b8bc08c0de52ec6aa04d61f9d51792b4fe0d2b71f64fd1f2c4f649	60	plpgsql	pg_catalog.void
public.check_states_repo_spellings(pg_catalog.text)	fa562e0f5089db19086024ecd088596e7959f6f0349743eae36f22efebffad1d	66	plpgsql	pg_catalog._text
public.ci_check_map_heads_owe()	ea5ad35582417af1992e91808db5b383bfbe5a7457f4c027449765a931390d03	95	plpgsql	pg_catalog.trigger
public.ci_evidence_repository_id(pg_catalog.text)	0874d3026d1309f2ddc38287f874457907cfa58a300d06947ec166b61f56d157	67	sql	pg_catalog.int8
public.ci_suite_current(pg_catalog.int8,pg_catalog.timestamptz,pg_catalog.int2)	4c997c319ede2807a9eb41334a6d7073cb542c2ca838a1aac26086cedc4b98dc	85	sql	pg_catalog.bool
public.ci_suite_newest_attempt(pg_catalog.int8)	652866f7d327078ed5f899053a97b00a06d98d916a78afd723bb287c7bde45e1	86	sql	pg_catalog.int4
public.ci_suite_short(pg_catalog.int8,pg_catalog.int4)	c20bdacaed19f28436a0dd3922c1d2d155ad5d14d298af5951349cfc4faeb66c	84	sql	pg_catalog.bool
public.ci_window_evidence_current(pg_catalog.text,pg_catalog.text,pg_catalog.jsonb)	92e56ae3b5f6d19c6a50b588a48077be119a13cf0bacc9decec42b0dd0808776	62	sql	pg_catalog.bool
public.ci_window_evidence_stamp(pg_catalog.text,pg_catalog.text)	57432db54b38db375a4edce05e3ae41fbe988233f4e614bdeced50939d5b4bf9	8	sql	pg_catalog.record
public.comment_list_mark(pg_catalog.text,pg_catalog.uuid,pg_catalog.uuid)	4798b5cf3dd8e5913e4845baf2c92580912ff6a6587e9e7283e67ad170890dd0	33	plpgsql	pg_catalog.void
public.comment_list_mark_below(pg_catalog._uuid)	1bb69a2d2a541b5e573af9e01c319c2dd2a7105099f1138adb19290785fc1f26	28	plpgsql	pg_catalog.void
public.comment_list_mark_document(pg_catalog.uuid,pg_catalog.text)	e2235a8b104e66df10a8687887c94e15a287e51dc1a1508be83f470bc9d413cd	24	plpgsql	pg_catalog.void
public.comment_list_mark_scope(pg_catalog._uuid)	977f8f5d921c91ea934f7eb280a08a0bd4d34589c9232af8a662cea9c9e25df0	81	plpgsql	pg_catalog.void
public.comment_list_marks_guard()	e28e75443bce5e63cb770bd937d8320693bae51e8e0c50afefa7f3cd636a43f6	95	plpgsql	pg_catalog.trigger
public.comment_quoted_item(pg_catalog.text)	e50b66eaa2e3d83eaf6a3984e9bf4188911fb051f511b8f19b808a8b6c47cce3	76	plpgsql	pg_catalog.uuid
public.comment_side_table_watermark()	a9a70b48a8a9b446b38c260476ff289afac6310310d6bbe71fff3484ef713c73	95	plpgsql	pg_catalog.trigger
public.comment_watermark_bump(pg_catalog.text,pg_catalog.uuid)	45330216ba35b3d78f6c6b30792864b43ab56c6a171fba601bc5c7b3271e585f	21	plpgsql	pg_catalog.void
public.comment_watermarks_guard()	8c575edd9689ebc8c537c44da86c63e65fc88afd85d6f1c19bd13dd43ffd732c	95	plpgsql	pg_catalog.trigger
public.comments_question_revisions()	68fe8568c9d1cf0a6300314a27063f1b079b111425d35cee07a19eab956e4e3a	95	plpgsql	pg_catalog.trigger
public.comments_scope_marks()	4dcddf111463ea10188cdb52eca5f22ae234c12d1823a6779d6120a5552ca669	95	plpgsql	pg_catalog.trigger
public.comments_search()	3c4dd75fb3c6f93f3ccf56ba099a0fe667b096008f0f560834962fbffd8dbbbc	95	plpgsql	pg_catalog.trigger
public.comments_search_term_queue()	315fa1d4d9d3f9bdb7fc910aeadd08cc3bd727339326590e590d2182fd00bbe9	95	plpgsql	pg_catalog.trigger
public.comments_watermark()	e8813cde8a14a88dd04cd9d03af074e5c142492d5454e715abe8281a42b414de	95	plpgsql	pg_catalog.trigger
public.comments_written_version()	ea57505fe208b0a81fc0bd7a392e2cb708ac527a6121e32b7d0ccc721eea9903	95	plpgsql	pg_catalog.trigger
public.dashboard_builds_last_live()	c081c46cd56aa1548b91847db2b19b11edc0be9d9f76a5f417ec38598e52b024	95	plpgsql	pg_catalog.trigger
public.decisions_documents()	56c4b491484f82f91144ad12cd9f8b21aab978e030380caf0d797b2beb123af2	13	sql	pg_catalog.record
public.delivery_change_log(pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.timestamptz,pg_catalog.timestamptz)	2cfe2c743347cfd8d0333a3fbbc42f804afad666e72b61c6caa692688adde820	58	plpgsql	pg_catalog.void
public.delivery_change_log_pending(pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.timestamptz,pg_catalog.timestamptz)	b8032e549588591e7beb5985d41cf71b2c3d6dc7d198a309948fd3eb58530657	57	plpgsql	pg_catalog.int8
public.delivery_changes_drain(pg_catalog.int4)	e5f7a15ac53b834c337c13903a6d8f1fed78d093fcbf7d94ee6151e3789248c6	39	plpgsql	pg_catalog.int8
public.delivery_forget_title_only_keys()	3a3cbefd88d5630a3a5b3a5ceef410c7d2a09e852249971f9223657ca77425b2	95	plpgsql	pg_catalog.trigger
public.delivery_intents_notify()	82d2c9747993a5c7c2c4aff106ff47396242f50059516c9b2e5cd02d43857994	95	plpgsql	pg_catalog.trigger
public.delivery_pull_requests_changed()	cb95fe946c142cdafb5a99de58002803cad396d47e1654cef4127c94c72ef39d	95	plpgsql	pg_catalog.trigger
public.delivery_rank_advance_issue(pg_catalog.text)	4fbf365825b3b9a1c9622ca016b39d02ca0711d3cc61d0a4170cdd3c3626d611	29	sql	pg_catalog.void
public.delivery_rank_advance_project(pg_catalog.text)	319122278334ec430b30fbedfbe720b8e8ce35eae279f6f1f674168f0536adc7	29	sql	pg_catalog.void
public.delivery_rank_issue_revision()	0eadc4d8f6e64508fa674a6ac5aa8262f63ac0832ca992cf4b3aa4ed6fc87277	95	plpgsql	pg_catalog.trigger
public.delivery_rank_link_revision()	3b806cf7f7dfc4bbced424c3e680db77dce9f84fcfafaf1dfa9be1ee15cb0151	95	plpgsql	pg_catalog.trigger
public.delivery_rank_setting_revision()	e322201529b0d5c1bdd63d9196db1221dd4a2a3743ed73b0efc918c80a20fab0	95	plpgsql	pg_catalog.trigger
public.delivery_rank_visibility_revision()	813363380777320a69c4a29f1240195d026c4b07cfe575ffb637eaebe4ede0f7	95	plpgsql	pg_catalog.trigger
public.delivery_run_jobs_changed()	a32be96210e09b0cadcb22d8f42db495752b33daef0b3e7bd32fde7773ddc005	95	plpgsql	pg_catalog.trigger
public.delivery_runs_changed()	3581c1e14045eca6d6dd86f6c5f18776b6356c288c4f2700c0f8d74f4654d241	95	plpgsql	pg_catalog.trigger
public.delivery_session_groups_changed()	605a859e0ddb3a676530eaabb1970f801640d5f6942b30fbaabd8e867a7433e3	95	plpgsql	pg_catalog.trigger
public.delivery_settings_changed()	4d7233d4d6f7ac0bfd6ce94fd62820665a473766ecc36ca1eb349aaa086e244d	95	plpgsql	pg_catalog.trigger
public.document_block_versions_owe()	2f4046d1d2e6b9fd4f5fd0e1c38eed4d7e93c16718345a2bd472627550a4f044	95	plpgsql	pg_catalog.trigger
public.document_blocks_owe_asks_added()	0b68066323efa99fd5b97b0e780d538e93f468aee881a436b9942de75011e3fe	95	plpgsql	pg_catalog.trigger
public.document_blocks_owe_asks_gone()	1d497d815178d7fa1f9328e8a98991e8083e1065310a4326d3b7b583aeab7aef	95	plpgsql	pg_catalog.trigger
public.document_blocks_owe_asks_moved()	0d47b95cfed5ebcd23e3a3d71364b448b53aa958f28e187b92a99a1cd6c5b665	95	plpgsql	pg_catalog.trigger
public.document_blocks_question_revisions()	cc971061d0fe4511e69020e7e7ae57cbab17cb0adf42ddec0c66b871814462c4	95	plpgsql	pg_catalog.trigger
public.document_edit_notices_notify()	5fb46c57609d2fb4c257f977fa739bbdbe10c211fa4447f455c0c92bc9720f3c	95	plpgsql	pg_catalog.trigger
public.document_search_items_queue()	f4af68fbcc4fd76af8727c80933438fb43bf8d14cf012214c83368ca87accc37	95	plpgsql	pg_catalog.trigger
public.document_search_term_queue()	5763d41dcbfe3868378e08df664f242932ce2e19a40f78d5dd903103bfb3fe82	95	plpgsql	pg_catalog.trigger
public.embeddings_enqueue(pg_catalog.text,pg_catalog.text,pg_catalog.text)	ea24728c27e36a55f0b359c87464f42175f71ffa192cec111ae60a82c6a2303d	52	plpgsql	pg_catalog.void
public.embeddings_enqueue_issue()	97f24e39c7c85d290153234038cac325fc4c9fad05597774122a6c368dda9bd1	95	plpgsql	pg_catalog.trigger
public.embeddings_enqueue_issue_spec()	9f8058cb7826dc3dc89deda83b4fb3944ac8037c5ead763557198bf14e71ebde	95	plpgsql	pg_catalog.trigger
public.embeddings_enqueue_window(pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog._text)	30fae59e139f5b78198fa699d9c0f832a8886f8ff84d826f2f2ac2d49374e7e0	51	plpgsql	pg_catalog.void
public.embeddings_label_project_key()	730d67a5619e15f8a338fa404ec8f04d3357b77e283a906957e212a6ff6855dd	95	plpgsql	pg_catalog.trigger
public.embeddings_owner_project_key(pg_catalog.text,pg_catalog.text)	56a857228009b42414439d71a1e91e51dc18e909bce7c34d031243cd7b830359	53	plpgsql	pg_catalog.text
public.embeddings_write_counts_append()	bc193ad1159ff1cbeb80d422a37062fd8b6ed43ca94c484238d5ebe02b46638c	95	plpgsql	pg_catalog.trigger
public.events_issue_sessions_deleted()	d053d2d8d352a6753a4877187ebd1828853d57e2d3e37d9932b6082f2bd83f01	95	plpgsql	pg_catalog.trigger
public.events_issue_sessions_inserted()	1fbe4ae505b27b58e0d4356ad13ce3d574b7b2116f195740f5d463d77a1ab648	95	plpgsql	pg_catalog.trigger
public.events_issue_sessions_truncated()	0ba87a4962dc90109d0fbaff21dcd1264a4e4244ce5e25c75f15a3b27c2f4835	95	plpgsql	pg_catalog.trigger
public.events_issue_sessions_updated()	e2e550d78feb1f33213baf42d786c5db49b833ac61efeb34cf72ba61ab0c3c02	95	plpgsql	pg_catalog.trigger
public.events_notify()	e330505e538aeb3d721ba3bded3ddb9f93e8888ecea3021aa5c943df162ce9f7	95	plpgsql	pg_catalog.trigger
public.events_session_title()	dd14a65e620a5230d18edb4a17a3ba3404d9fde70ab5bd972aa10f807f801553	95	plpgsql	pg_catalog.trigger
public.github_rate_limits_write()	923261c7b1524f3190068542f20a230155da512cbb1d762a03b5b94f0413894d	95	plpgsql	pg_catalog.trigger
public.github_read_attempts_notify()	66ad14a11213bf2e9d33875e1e791c8662b2fdc2c17d21449f3e9eb5aa3a0177	95	plpgsql	pg_catalog.trigger
public.graph_nodes_question_revisions()	2573ed89fbd99f066ef3ad2397154774656d4bdfd4f7227e24fca3761faf2cd1	95	plpgsql	pg_catalog.trigger
public.graph_nodes_scope_marks()	9b30546dda59b6af7202d3900094ef02a32811453b55274b774221968b373cac	95	plpgsql	pg_catalog.trigger
public.graph_tuples_question_revisions()	1e431d43f141cb6bfaee5ccb795f7f2a069d7b0f70c1f3541c5fc518eadbd5dd	95	plpgsql	pg_catalog.trigger
public.issue_components_issue_resolved()	c972f04289e9395feb1ca3fc063f2f1bdb67bc487f468cbe0ca72ca23bfbdf36	95	plpgsql	pg_catalog.trigger
public.issue_embedding_spec(pg_catalog.text)	92dd6bb201151339807f292c7eb3780c5ad417e3bb0d62eccdc45b3d946c1a64	45	sql	pg_catalog.text
public.issue_embedding_text(pg_catalog.text,pg_catalog.text)	39b8a7d714a0330249f17d2510660561bb605d69c157b1345fe83a7d1a49b0d0	87	sql	pg_catalog.text
public.issue_facts_changed()	c28c7edf32fd1fdd38a2b8d8da6dd0ce8103d652564f0e4cbbce2134b10c26fe	95	plpgsql	pg_catalog.trigger
public.issue_filings_changed()	21d9a9f75527a7dbec80d22741cb580e3f907a98cfe34c01bac7f50ef01c9a2b	95	plpgsql	pg_catalog.trigger
public.issue_resolved_recompute(pg_catalog._text,pg_catalog.bool)	50d16da0ba3b4bebf58b29b3f5c87260ee101021358e3dfbfecc5733774f6a88	68	plpgsql	pg_catalog.void
public.issue_search_vector(pg_catalog.text,pg_catalog.text,pg_catalog.text)	8954dc62dc16dc5163ec4b9f992ffd29755a4ae29f72d28156ea83bbf81fbfb1	47	plpgsql	pg_catalog.tsvector
public.issues_issue_resolved()	a61dcdc7d7f4913f327912f6181eb664c886f5db1913913ed56ae157b8d5cd78	95	plpgsql	pg_catalog.trigger
public.issues_open_notify()	d1e6d834e5d35b1a513019c99b5faed68b7ca9d2c2940bc4e1c381710e9fa83a	95	plpgsql	pg_catalog.trigger
public.issues_priority_members_delete()	36a20f882b9ac6acea3e5a4e092478a7300d2a7f6b901e83e90c5232338d8072	95	plpgsql	pg_catalog.trigger
public.issues_priority_members_fields()	9eb76cac9bdbab48b389d4ca6a2fb6799991a9c11059cf4e3ac1f4788fbbd8d4	95	plpgsql	pg_catalog.trigger
public.issues_priority_members_pair()	906f195c152c728d4c671300f5e6e6b37091ca37c636f4dfef8339a2a3452282	95	plpgsql	pg_catalog.trigger
public.issues_priority_members_rank()	9dba81c7cf7b06dbb13be6b7eebad7cd3aa8f134c90b4649f25ebde75fd2cc73	95	plpgsql	pg_catalog.trigger
public.issues_priority_members_recompute()	baaad35652c7970b352cc84b28bdfae7a9b944ddf55d886a6aaa154ab29b0685	95	plpgsql	pg_catalog.trigger
public.issues_search()	112ad88308da5d1f030e90aae7a2161aec1d1d85757b0357e5745bb017777de2	95	plpgsql	pg_catalog.trigger
public.issues_search_items_queue()	22c6b1135d4ae30823c0ba64ea4819961382209c6d60aac47bece0e68a223e50	95	plpgsql	pg_catalog.trigger
public.issues_search_term_queue()	9c61c0999672d60efd9c212b77a842cbb4c8ebfae42806298aed730473bca96b	95	plpgsql	pg_catalog.trigger
public.item_blocks_owe()	c7d6212ea6ea39a05c3159c07110789af83e7e4132d6b1a7101cad240eab29cf	95	plpgsql	pg_catalog.trigger
public.legion_observations_current()	97feac3ba6c1e2f1b0edae6fbe9ebae493ff0074069834a84b6850cb298035cf	95	plpgsql	pg_catalog.trigger
public.meaning_vectors_embedding_clear_stmt()	755e40566dd3c1c7eaa618cb000ed7d77d160a6ca3977ea5a298a538cd108282	90	plpgsql	pg_catalog.trigger
public.meaning_vectors_embedding_delete_stmt()	b455bcb0289fe6e9043747c79012df4ffa2dcb540c824e5d5a4a72f69488dba8	90	plpgsql	pg_catalog.trigger
public.meaning_vectors_embedding_insert()	3aeef67784d67e6d9871fb8ea1708f9737371efbb3488251e8656d2f161c7ad5	95	plpgsql	pg_catalog.trigger
public.meaning_vectors_embedding_truncate()	1304815bc75b897324439ed85e9c6697d6a5a16d1c8b05a8867f4df1024c9c31	95	plpgsql	pg_catalog.trigger
public.meaning_vectors_embedding_update()	2d5ab91ceb779732320c9952c43c868dd519f69f337bcad084c543998c0f6c71	95	plpgsql	pg_catalog.trigger
public.meaning_vectors_fill_batch(pg_catalog.int4)	a98f3b1722fdbdfa4e5d1032f88f7f9dbd573ef8c0c5d9c5f36ad394442513a2	0	plpgsql	pg_catalog.record
public.meaning_vectors_fill_progress()	6031c14b10748538c6830bb1b6e615e98171d0e7da7f85082aff6fbd89fb687e	95	plpgsql	pg_catalog.trigger
public.meaning_vectors_owner(pg_catalog.text,pg_catalog.text)	648004ddcfede58d2114d6f1c526a0b3f93e3ac83f3fb04998e1f53a698e6c0c	10	sql	pg_catalog.record
public.meaning_vectors_owner_changed()	ba17c1e7bad52e41a44e54bce3d67dd35279294d79cd171ea3c37fdc879ea005	95	plpgsql	pg_catalog.trigger
public.meaning_vectors_partition_name(pg_catalog.text)	3d6674603d8405bad2ec3777bc38e91e36301e0a402c7cde9448ff6e036963b1	49	sql	pg_catalog.text
public.meaning_vectors_queue_owner_if_source(pg_catalog.text,pg_catalog.text)	54de3c3681485869471d15ee58811be5865d248f529e47f2c135d50d6b45bb2d	56	sql	pg_catalog.void
public.meaning_vectors_repair_owner(pg_catalog.text,pg_catalog.text)	fae94398320484a6236958dcbe2634ce4a8fee39ee94f06bd99d86ae1f9ce9c0	55	plpgsql	pg_catalog.void
public.meaning_vectors_sync(pg_catalog.text,pg_catalog.text,pg_catalog.text)	74b13e476ca0dc07cddec2e557274b53a8612d2d351cdcb3e089584d7aa9f5e1	50	plpgsql	pg_catalog.void
public.meaning_vectors_sync_owner(pg_catalog.text,pg_catalog.text)	48587a2450c8f346bf4efab55c25129c253c625057d624260057a9346a5650e1	56	sql	pg_catalog.void
public.merge_bot_claim_candidates(pg_catalog.text)	d2eac9ee6b02c51af62ccd6b4532e88295859e70dc7dcff88f77f2f7e1b75c94	7	sql	pg_catalog.record
public.merge_bot_claimed_heads(pg_catalog.text,pg_catalog.text,pg_catalog._int4,pg_catalog.int4)	e39606c7a0f579f26f7065c12ca0cfe471ab15d03bd4151c6861d4171427d86b	4	sql	pg_catalog.record
public.merge_bot_claimed_issue(public.pull_request_heads,pg_catalog.timestamptz)	5ae9800680708e6f7b1e76c4886e3d51d2247746f5af3666162451d7eb06eda1	42	sql	pg_catalog.text
public.merge_bot_index_staging_prefixes()	4e5cb82821db56abf9e24893c6baf655b131634985d99cd19fbf6543cb443ca6	95	plpgsql	pg_catalog.trigger
public.merge_bot_linked_issue(pg_catalog.text)	93119961563a8951d4529e0578c560a022763b6626aaefd3d3df3386c34fe943	75	sql	pg_catalog.text
public.merge_bot_mark_notice_told()	77dcda91ea1b05f699edd4cafa46f2585240e5f374757a67a95caae95559a006	95	plpgsql	pg_catalog.trigger
public.merge_window_design_gate_rows()	a5918c72efe794726062e8d661bbe2bd30f4b6ebdb1c6581c783bcd6f67ef462	95	plpgsql	pg_catalog.trigger
public.merge_window_dispatch_rows(pg_catalog._text,pg_catalog.text,pg_catalog.text,pg_catalog.timestamptz)	45854263c159706eec88af4b0aab8dc91b86ea601c9cf7c4c484193aa9045946	46	sql	pg_catalog.void
public.merge_window_event_rows()	db06b49caf73ce7f17f2424b3685c8b64aa6a39128a93a216035c049e5b7b7c0	95	plpgsql	pg_catalog.trigger
public.merge_window_group_rows()	48ebb3ef02bf74223c999226f82d5a885fb12f2a929e45f557968f1a7916ea1d	95	plpgsql	pg_catalog.trigger
public.merge_window_issue_pulls(pg_catalog.text)	b87f35ea984c54dc8f3caa7f90e73a00feda8e7748d5a46635ce1dda3b4a7f8c	6	sql	pg_catalog.record
public.merge_window_issue_pulls(pg_catalog.text,pg_catalog._text)	cc86d7467512c436030fd6e0eb46f91c80189f7e14b65d390e04471b909b05bf	2	sql	pg_catalog.record
public.merge_window_journal_claimed_dispatch_changes(pg_catalog._text)	752be51a21c3dff7840da7fe804ed571a86a4aa966ccb5d9c4f446abeb1e43c3	40	sql	pg_catalog.void
public.merge_window_journal_dispatch_changes()	185fbca6e9ea9a71bcf1252cc6116f1f83bfc6c4373cb129bd15d15fe749e610	99	sql	pg_catalog.void
public.merge_window_notify()	f1e409ec61b7f6e09fa70336f48723efea7a92d6c2c39f52ebf96fa5736afb9e	95	plpgsql	pg_catalog.trigger
public.merge_window_workflow_rows()	5a8f1510a6118dba454677291953db646b2ea9e65a592dc1abeccf2ec8d49c9a	95	plpgsql	pg_catalog.trigger
public.messages_scope_marks()	dc9690d4e56dfd8a838a6d6149804bb4c337239d683c980840f8b9ab5e9b5a4e	95	plpgsql	pg_catalog.trigger
public.messages_search()	3c4dd75fb3c6f93f3ccf56ba099a0fe667b096008f0f560834962fbffd8dbbbc	95	plpgsql	pg_catalog.trigger
public.messages_search_items_queue()	95c2c21bf3545a01db2b8ae6dd0a7325f5c209ed123cb05ee1d86bfb04c1546e	95	plpgsql	pg_catalog.trigger
public.messages_search_term_queue()	52fe631d0b8f5851835be16612e8c6b044d35aeffe4d4c6f28af981edcd7020d	95	plpgsql	pg_catalog.trigger
public.moved_to_reach(pg_catalog.text)	5c04edbbdf0a6cf7908d13460911b5fb3af327d6ba219fa811ec69f4e38d08ec	11	plpgsql	pg_catalog.record
public.owner_lock(pg_catalog.text,pg_catalog.int4,pg_catalog._text,pg_catalog.float8,pg_catalog.float8)	e74423953bb303b267d25f69ba7bbb8a92faff08362505251c346ee59b3ff3b6	3	plpgsql	pg_catalog.record
public.owner_lock_fleet(pg_catalog.float8,pg_catalog.float8)	5972733d846b002d3424fda93b46b9fd79dd5107ee53e48ddd4d3c65a4de2a4e	30	plpgsql	pg_catalog.bool
public.owner_lock_fleet_read(pg_catalog.float8,pg_catalog.float8)	d9cd94d16ed872881548b0141a4deecd7cdf52f635abee103ff87a46ce0a820b	31	sql	pg_catalog.bool
public.owner_lock_legacy_arrival()	5a6e0f667ef56f06fbb7820ae9a58fc25b66de8e3b3de0403d8eb920f33e61ad	95	plpgsql	pg_catalog.trigger
public.owner_lock_legacy_registration()	5a6e0f667ef56f06fbb7820ae9a58fc25b66de8e3b3de0403d8eb920f33e61ad	95	plpgsql	pg_catalog.trigger
public.people_signin_epoch_advance()	cd3994ca8d9045814ae410bfd1881c5b4432632f1a4df15bf48bc5636e18d3e4	95	plpgsql	pg_catalog.trigger
public.priority_members_lock()	c7936aecf957d51b9184e68fa580df48e20ecf41339ce355de94adc0313a43b1	96	plpgsql	pg_catalog.void
public.priority_members_lock_shared()	e1793ffc79a48f66bfbed07aa2f351ada04039b2b9bb2499330909e96c0e6fa3	96	plpgsql	pg_catalog.void
public.priority_members_mark_exclusive()	7c636d4c4e687d1ea832707da27868dcb4b6a8a368532869b102bfc8d7aed750	95	plpgsql	pg_catalog.trigger
public.priority_members_recompute(pg_catalog._text,pg_catalog.text,pg_catalog.bool)	81719d6e073762dae610dd700398e96540af732ef859ac6516400908ed76e78d	69	plpgsql	pg_catalog.void
public.priority_members_trigger_lock(pg_catalog.text,pg_catalog.bool)	2037bea3761b8706a2de107d7526909baf8df959bb4dfc0af5ea05635f2f5f85	41	plpgsql	pg_catalog.void
public.priority_tuples_priority_members_recompute()	ab624177ef4ddaa3f25475002592435b9b71a35fdfa2587d4ada94e68f7e8c78	95	plpgsql	pg_catalog.trigger
public.project_access_question_revisions()	32a68d459c42ed3380f4a312b6d2dfb75bfc6d1bcccfc1c7ef1868657dbb7e6c	95	plpgsql	pg_catalog.trigger
public.projects_owner_from_default()	ec026fa9be8db95c4dc9f7629157dc21f2daafcf1dbfcca3e83450542caa32aa	95	plpgsql	pg_catalog.trigger
public.projects_owner_kept()	0064ffe41c6e6c1091842eb2e6d74900478e9dd2993d4249c56cd872bb88444b	95	plpgsql	pg_catalog.trigger
public.projects_question_revisions()	4947647471aaceb513527b5be5d59893a261df9f64f3926b5af6556f423b994f	95	plpgsql	pg_catalog.trigger
public.projects_session_projects_swept()	b78ec9c514764ba32dfffdb8d6fce1660ddcc50ae8bb85a4659606745c97f0ad	95	plpgsql	pg_catalog.trigger
public.pull_request_event_window_checks_cause()	2872f657540d9dce6c78405ff84c1c8a8d23e90d3219a39d37accc15046b619b	95	plpgsql	pg_catalog.trigger
public.pull_request_former_heads_close()	271042ba519449d0cf09e4247ec6719bc45c1c87124f7787000d8f2fbafd9e57	95	plpgsql	pg_catalog.trigger
public.pull_request_head_in_repo(pg_catalog.text,pg_catalog.int4)	c0675cc9a350d7bb67b6498f38ea53824e8f7f66ec15ad7c3a25a53c30b0d7d2	64	sql	pg_catalog.bool
public.pull_request_heads_ci_record_expiry()	1475fe1bdaa08e20c909529e7767643f3b13c869a89e41af90b6df7bf17bce90	95	plpgsql	pg_catalog.trigger
public.pull_request_heads_ci_version()	c2ea19a352798188b76bf568c7ac0d3b84480e8d225d65059b8bbbefcd44286e	95	plpgsql	pg_catalog.trigger
public.pull_request_heads_closed_at()	79ee4e53e807a2c753e6831788ec115bc84c1e1e7108037b283d7797df74bd64	95	plpgsql	pg_catalog.trigger
public.pull_request_heads_moves_to(pg_catalog.text,pg_catalog.int4,pg_catalog.text,pg_catalog.text)	7196888a46a4ef4b616c383a4f9c98661dfffe6a74669b789c1f9875b3ade740	77	sql	pg_catalog.text
public.pull_request_heads_older_read()	edb201c483ca43cf7d23a1527d44c2e9320a829d16cf5fbad14ec490cd176c51	95	plpgsql	pg_catalog.trigger
public.pull_request_heads_unread_write()	159d116d1ab73053942a22a01acf300884ce4d8e404e0781e73cf43b7ef77405	95	plpgsql	pg_catalog.trigger
public.pull_request_moves_owe()	66ddf63e6537c35192a243e1ff7e8eeb4c3c18a9d06b85730a996f078e146d63	95	plpgsql	pg_catalog.trigger
public.pull_request_texts_keys()	0245c3d6964a7c672264a9b6fe642d5f417848d50a481924b8f251fa7975ffbe	91	plpgsql	pg_catalog.trigger
public.pull_request_window_checks_cause()	9504543f9ec803148a006d0e190a35f4558a4a7bba3332b8d419f3bfe47766f0	95	plpgsql	pg_catalog.trigger
public.pull_request_window_checks_version()	f702741e822416f9c597c151462a68eced9ab173d0459a5200c63c85a1ff53d4	95	plpgsql	pg_catalog.trigger
public.pull_request_window_unread_causes()	0007b506682fa4bb62ad221eceaad8c2b4297a7a566282411fa963f21207af53	95	plpgsql	pg_catalog.trigger
public.question_document_bump(pg_catalog.uuid)	0428a6d0c3b6c4c49da7a64b895b35a2c6fd1837386c352d84e41702b399a8b6	19	plpgsql	pg_catalog.void
public.question_owner_bump(pg_catalog.text,pg_catalog.uuid)	b8d0efe6c12d26c380b573280187cafd9929e774aaacbda3c0aa85c497647549	20	plpgsql	pg_catalog.void
public.question_project_bump(pg_catalog.text)	df355c7de68680980027b8842ef458b103983c584a72d23747281bfb51a28a8e	22	plpgsql	pg_catalog.void
public.question_version_bump(pg_catalog.uuid,pg_catalog.int4)	ee3d3743ec36b73992be9bdf7f55e464a8b01e0c76c8a5655696e499598968d4	18	plpgsql	pg_catalog.void
public.recompute_issue_session(pg_catalog.text,pg_catalog.text)	8f2ed31158e076b1091d93929cbfec3f17b4dc0d67eb3c0a07728d17e5b0af01	44	plpgsql	pg_catalog.void
public.record_project_made_private()	47ea2771c0e55a9eb3149635e50b5c172e1ae689083351c6b1fc92aece180457	95	plpgsql	pg_catalog.trigger
public.refs_decisions_forms_owe_inserted_ask_block_refs()	57332e40139f52dc689cb86334ae3f001f8bfb1f103a8571acebfc12e64cb2ad	95	plpgsql	pg_catalog.trigger
public.refs_decisions_forms_owe_inserted_block_refs()	4dbad04c95b6db914e0d144b6f977134dad4ed9f337d3b309708af08ab790ba7	95	plpgsql	pg_catalog.trigger
public.refs_decisions_forms_owe_inserted_comment_block_refs()	a30c1df164b465799793efcba17f7da932b9ebe14d7e7c7a5d584da6e575d97e	95	plpgsql	pg_catalog.trigger
public.refs_decisions_forms_owe_inserted_message_block_refs()	eb4ffe8eb70296b87c027cad9435f82dc6b99d7b72cf74b72e5fd25389af2cd8	95	plpgsql	pg_catalog.trigger
public.refs_decisions_forms_relay()	d4360737256ff4efaa78e70681a77aa639c17dfa2165f52146747fced236543a	95	plpgsql	pg_catalog.trigger
public.refs_excerpts_owed_notify()	82a77d0061df55abaa81e89656b7ac00b4c1e994441fcbfe40398ff7539c9409	95	plpgsql	pg_catalog.trigger
public.refs_forms_owe()	65fd67c34a33b1c6ae29e24ad31bb900746271e5f257fd24c731111e6911daae	95	plpgsql	pg_catalog.trigger
public.refs_forms_owe_deleted()	97111b8da7f588bf653b200ed7059a47263b8bd737e4a1192622786d6e625a42	95	plpgsql	pg_catalog.trigger
public.refs_forms_owe_deleted_ask_block_refs()	f25aa9cf4eb8aeb2b1b391eadedfafcbaafdb7c0b6ad9c859efcaab0f2756fc5	95	plpgsql	pg_catalog.trigger
public.refs_forms_owe_deleted_block_refs()	b982bb1ae24e612a86fa6a03b757b4f2d4e14364eb9051971338b39a8b8a93d4	95	plpgsql	pg_catalog.trigger
public.refs_forms_owe_deleted_comment_block_refs()	5c4f739854c4715e1f0a4d22bab6c68cae12a2a2c47885770fa0b9ef6f708aad	95	plpgsql	pg_catalog.trigger
public.refs_forms_owe_deleted_message_block_refs()	201dc1190b2798464b3c35c8e210b42708c93679710c5d666b4409ebee4500f9	95	plpgsql	pg_catalog.trigger
public.refs_forms_owe_version()	08cc73a5abe847c6a2525ade853c28376411af49a849705bfbf65e63396bcef2	95	plpgsql	pg_catalog.trigger
public.refs_grammar_owe()	d54b3b5f87d3f905f573fe0b7b7548c6710d3de143d816be2ba5affe5bd88b7c	95	plpgsql	pg_catalog.trigger
public.refs_grammar_owe_ask_scope()	9ea52809e020286e01a4d337d1b517cf5fab06a22a73d9ec1938664025b5c7e0	95	plpgsql	pg_catalog.trigger
public.refs_grammar_owe_version()	b166379ba07f0682db5db53ec63385a79d75f02a156e0c5c263f5d508262f187	95	plpgsql	pg_catalog.trigger
public.refs_one_source_relay()	1618147e8b0d755d67f8a36892db2b89792ec665fae70d3c1d48a94c29233879	95	plpgsql	pg_catalog.trigger
public.refs_result_forms_relay()	8a0dc623394d376e4d879535497212dfefb7b9a7d42b904445a82e1d72a84414	95	plpgsql	pg_catalog.trigger
public.refs_store_forms_relay()	0f23d3aaddd3268dc789269f71f6f8f94feda669048dee0c2226ed157abefcc6	95	plpgsql	pg_catalog.trigger
public.request_keys_wire_answer()	0fca432beac9716f2b089794925882cc3bc52787bc0904b7f08576a1820f8351	95	plpgsql	pg_catalog.trigger
public.role_holders_mirror()	31e7e81d9a7080e8a2a5d627754818d86280a57aa3c1f02984b7ff866d7dcbff	95	plpgsql	pg_catalog.trigger
public.search_condition_words(pg_catalog.tsquery,pg_catalog.int4,pg_catalog.interval)	e2978dc68c170576b19f06f20c48e52eba0927b55f6040a26c7e1d7eb378c172	12	plpgsql	pg_catalog.record
public.search_coverage_artifact_versions_refresh()	bc845554682a65233e6f8b06c5bc254ab010d21498beced64d63e6d66540fafd	95	plpgsql	pg_catalog.trigger
public.search_coverage_artifacts_refresh()	9131380f6eea6c291805a82ec59a26897691236ad96c89d78203c29731cf79f5	95	plpgsql	pg_catalog.trigger
public.search_coverage_count_embeddings()	aafdd4d490b17ecd3ced534fdeb343d90c5fcf0fdf8c4efbfeec368e67e1351b	95	plpgsql	pg_catalog.trigger
public.search_coverage_count_rows()	5946728644fee84310f0084a44749ab27b2d964c6ba7492d6133387cdd5d2793	95	plpgsql	pg_catalog.trigger
public.search_coverage_issue_classes()	3a600d6ce12d1b0046cf5633cb71f3435f56013e388c780cb5bac285a1e9bb89	95	plpgsql	pg_catalog.trigger
public.search_coverage_issue_inputs(pg_catalog.text,pg_catalog.timestamptz,pg_catalog.text,pg_catalog.xid)	3897dd84defb9d8aabaafdc752dda25f5aa2678f22d3756cfec227220cb3e771	71	sql	pg_catalog.text
public.search_coverage_issue_refresh(pg_catalog.text)	2c6dc8634f5f964f8bc3377f7be95d444943c8b1c3b5b7003151796ae1270cfa	48	plpgsql	pg_catalog.void
public.search_coverage_issues_refresh()	eaf86f4b3275ffe529ac2328f565b19633b0141cb18d622428068c0a75c658ec	95	plpgsql	pg_catalog.trigger
public.search_coverage_truncated()	02ef060b7782642c57206afb34e0e90369a44feae319fabf392236d2f8057762	95	plpgsql	pg_catalog.trigger
public.search_document_text(pg_catalog.text)	6bfe2ca4c520158d2277087c61a03eceb294045f31cb9f1733c07a296ad07250	34	sql	pg_catalog.text
public.search_items_bm25_config()	1a7d2b4970fb8f26caf4ebe37dd67cdd6a81e8ec20d168297cd8936d2b15de25	98	sql	pg_catalog.regconfig
public.search_items_bm25_fieldnorm(pg_catalog.int4)	b8784f7121dbf358ae1221fe0cae72b70d7fa603a3d0a9ff55706b67dcec7e82	32	sql	pg_catalog.int4
public.search_items_bm25_fingerprint(pg_catalog.regconfig)	415686c2425984668d41762a5901b04ec862ea471c3d6a87ef03380385772ecf	23	sql	pg_catalog.text
public.search_items_bm25_min_bytes()	34efc5e1d84a93fd419ec58a799ee425757af1b57a2c927658bc3c3f67dd5958	97	sql	pg_catalog.int4
public.search_items_bm25_terms_of(pg_catalog.text)	c29332dd58ae511d46a2fb5b6ada6dc9efe598c93afcabd2c2eefbb7a42c65eb	1	plpgsql	pg_catalog.record
public.search_items_bm25_terms_write()	992305031f2188f719b18018eeb5eaff9099d5b9d4ca60eb67df676a72560f31	94	plpgsql	pg_catalog.trigger
public.search_items_queue_by_id()	e57959550b20a69cea62c7b0f858a2327ba542542995d5c264ef6b4efefbd8d4	95	plpgsql	pg_catalog.trigger
public.search_items_queue_notify()	408386a111dcdcdd36729bb57be8e6d52148129a06d617b8f76057aeeda7d2c2	95	plpgsql	pg_catalog.trigger
public.search_text(pg_catalog.text)	a945b1c642ab8faca2862b6ed1aefc55f54a6316a64306007cdca93c1db68386	17	sql	pg_catalog.text
public.search_vector(pg_catalog.text,pg_catalog.text)	a11ceaffb999f111aa4fcb97ced771a19c2f686816fcbd578862cad6567d9fb5	26	plpgsql	pg_catalog.tsvector
public.server_build_announcements_notify()	77530a4531ecd0948894affa952d9e2e06eb906f5e864fa21a63670fa7351583	95	plpgsql	pg_catalog.trigger
public.server_processes_membership_notify()	2b31eff450b94aa9f1413ef59c2b9ae6add50f7efecf9a5e6c350064afb533b1	95	plpgsql	pg_catalog.trigger
public.session_clause_visible(pg_catalog.text,pg_catalog.jsonb,pg_catalog.bool)	e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855	82	sql	pg_catalog.bool
public.session_content_visible(pg_catalog.text,pg_catalog.jsonb)	e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855	83	sql	pg_catalog.bool
public.sync_route_roster_session_projects()	5d39e24e36c347bcb898d54dc505121ddf4cf7d8ce59119a1dbc3747adc044de	95	plpgsql	pg_catalog.trigger
public.task_progress_owe()	4d181b08c3e616024eac1a1ce472967a0fef7e983c960eee0004d80e81b86902	95	plpgsql	pg_catalog.trigger
public.title_lexemes(pg_catalog.text)	d4b5bf12f1ba5a06b01f503df0796aa38f8510b0dcdbf8ef49aa2c869b278603	88	sql	pg_catalog._text
public.user_agent_thread_dismissed_clear()	3954acfe3ac5034885f285e9e882daea768b74ea9952a237412cc1e9c8587836	95	plpgsql	pg_catalog.trigger
public.user_threads_ask()	22a25ab03e65bbe0a256382820e25e2a119fcb6f006df014f3f17c60cf706e70	95	plpgsql	pg_catalog.trigger
public.user_threads_comment()	1ba1f0ff18f0e1afcacd94f8543aa078befced71b3787ccee4067823d3b324f3	95	plpgsql	pg_catalog.trigger
public.user_threads_login(pg_catalog.text)	9f34832e060042a174b6dd22c25e8f5f8c0b7f5c3104cbf09bce514ba839bbe9	38	sql	pg_catalog.text
public.user_threads_message()	a7ef7f5f79a13fa4f784afa2d7276e4fe654f28f2863a0d2ea34891cde89b237	95	plpgsql	pg_catalog.trigger
public.user_threads_record(pg_catalog.uuid,pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.timestamptz,pg_catalog.uuid,pg_catalog.bool,pg_catalog.text,pg_catalog.uuid)	8a049d53dea527588589b7b8685ba7455039f3eb88e166e2423039db839c1613	74	plpgsql	pg_catalog.void
`

const applyLayoutMetadataHashes = `
0	a6fdcd128d199c641a1412e52151e7ad6e537142f0008f6fd7ad77de10182660
1	d9f0940e393f246f32eefdb070e0a3a5b6488db725702469f50596bf089a617a
2	e06e52a7ad64f40c2c5665a57764273d1075587a8e36c6e336f5769c7adcebd8
3	d78709f198c280fde0335c16ff0c4182be25dbd8fe63893d8d4e2a6f318358d0
4	7e4f0ba47dc47baef11684bdc460e912e96125d126e2697a3eafedaf4d23630f
5	29ed09bb18f0862c3cb6dfef30e3cf4b8e6992215944a5145322195f1cc52640
6	0bc255c29c31c4f50f86ff71af2f32fee33744fdd685dd2383289dd89fcfdecf
7	d75c8a95f564b834b148abe124e2d0bc60c29c8783469e680721a9b21549023c
8	80307b31400693b6286490e7b9f4ea213daab709077c2b50d9cbec0a4381dc3e
9	8fe184378a03e857c02cf09c7ca2b3d18b255c8f917b05c6af4f757035d767e5
10	31c6ab2bbf899d202a0638f408722206ba4056f113d3270f7a7fa33893923306
11	7b0e100186ef850a6a9c2c886a7f56972eadfb9b8868e69b01baf1f199f192dc
12	5a729862cba9b68c56b66d8e422133b745f844bfd167650418a0e6859c179a97
13	9f3de6c70b83dba296873ee41793d6ccb02592d3a21d2f29e58f8b6083f866a3
14	4a77df3744cf7a20acd02a588531a415da422063514ad170e2d911ded0fbcc41
15	4b63ad162818419f63b6d7ac712877252e6f7380435345c9e140fe2baa56ed65
16	270835f36c47292906ce078eb30eb76200a67f0c275b60a5e7b710c2a42a4f08
17	abdb808d8b20aef22e8dff8fb235f217779ca47795b5a9702b9cbdad8a1a2eca
18	da3926fd6ab3aa43bc8c0a6fb1d99fb1515b4d294ad61b89215197411356138d
19	c7b0d6a7a73da3a6ab49d67269a681fb9a6a345b4cd28977f6b74342f2893579
20	17c4c2c9dc7515bc128a8efaa3328753f506194f7e93baa06fb8cd826850227d
21	195f8d6823a59f948999d1e2362233d7738fd17f7b82db90f7f0fa15ceef6a67
22	ec35620d1d14dbed13d928f0277c6ecda723967b731314246c2a96c147a221f4
23	d8ed2093e812c0c0d2e058aab75fe4fa51892772dea4b84de6388f074e1ee97f
24	e6099117be8238bcb3effd1ee403c80b6dd257cd3bd679de9ac01c59bdc04462
25	9004c14a49939c4e8028ac80c3bd9d4cf35d702ab62618ad28bfee0355d5b690
26	c68b98a68af730ea542c5c2e2b96308e208618bb1ad6264df51a9b8104a80fa6
27	709cc4907ed4ff436623df6115b55a03a275186e1a2bf2472e7a92dca4aa260f
28	d5b344ae821401bfcf67269ffd96f88c5eac0b9d5dfa3e9998a1f308befc9476
29	b60d442f1b139e802fb8fc48d2bb3a0aab5207a024a5c8990a9c582ad556fa43
30	6b8754a07c52c5f13f1bd4e44e9d0002592f52e04a08932989096bac14c7720a
31	567ea566c6e36c05ed00cde8bc8f69668e73fbf1959ee23990f2a0512185f86e
32	e2582c20b3ac5532c7bb784d622c66aed210605499fa97f51e35064fb7a7af04
33	24916b2a726337f329d9f27eb617103cbe06e0235a2f78f6d409667270b68dbc
34	51c91d9da7b075355dfe793a6947d3b39065a9af9cc5b299a308cbadd2de8733
35	692fb07347a66fa0da5221a56599910af98b4c640b77e712b33a374fcb6423b7
36	81443697ebbff21faad6308aef1f304ef7552dc9a11af01df6e575d895ef6242
37	0a8c2334d6515ef6e78c6b9c3984ae094e0e6ae6e4116f0936cf757c95d39543
38	4f50c937bbf9ac89c17bf4a001dc7774459f5911ed6f5b3eaa35f7172f2fa001
39	ce2485cc818a63130808f23c2f2cc55696b6020d8218c13d6d84ad490e52a916
40	fa4d23e119fab2527ada0ce432c7cfc3fad2a2f8eeb9168bf421f358ca5c6671
41	2028205aec0a99040003c6181f3a6284cb89674986c9caa84d542226798e47c6
42	dd4b28f1640e02928570f930b4d79825a644c1699de365b5ed710f68c88444bd
43	424c73a52995aafdf94a595e7d514662ce081fb196cc9bfa2a6cb17ef988c431
44	1acc7b52e4bd26fae53bf8f5d9751aa8682ed4fb54e5c813a1f57e3c87465fe3
45	09ff95c3d9e5cba9ebae2c6b32e5766b3ce4cd5ef3bde4d63c043238dd8a0137
46	99d9012bb56ee64f4f5c0b46ceaa83e08f2c0b78bde81199569bf382fc49469d
47	060f5f6f0f00fa1686853d3f731a47f147465fc09bd4fb357d87884724b4a8bc
48	aea40ae0646d2e3cb12c6f74af3281a14ca4d41e62ce02193e3a6766e766c3e7
49	faa06c0b2fb190f8ec0038bb6505722325973b8d2b7793aa5c97d8b1f3d28e6a
50	7211a3b8e0b09f913f665a03c00c7fbc11bbcbef0d838af10f3af03d4cf45f7b
51	31b20eedcf67c5a6fbf923dca7ec9182aa16640d2503042231982f035aed3442
52	c4c9c21aef3774393316f0b64ebd6283bebc9390c7373165f2aa5f978545021a
53	bde665a369f48ca0d65625a05bbe43295ab574b7a88d9b7d34e89f2f6074d3dc
54	a89b6d00d32ccf4e90ca9611ed16ee045c2f456ad786f57eebe6dc6239972c70
55	5f66b7bc03d734691b13f63f9e6eacc67e13f4ae40a10e65c36a3b2f6dd1bccc
56	e4bc9dc573c9c7a2302131aa7731a7f3e261e88959188ce6084f7bc2a46bc3c6
57	9afb57636b9e65108659c08276dd30827a2f5c27ebc43781cdc11186fce8742b
58	dfe73cf150db47186fb044232c7735e21e9ed320bd7dc7ed8fae4b8b08022055
59	036d16158ea85119003174068c8dadfb8ab1e0416b01723e448c123c1cc99705
60	2dc4bd10a2daa34188415b1d1af0414bc24c2b7a96a18d88aeb46c3ef6bc54b1
61	d2806b646798843921cd52ffded1301c4b609cbdebfb1ae810d04233a411308f
62	ce164ccebae6c342dac5eea93f827f717770cfb43cb325393db28bd064050f27
63	81d631afe1c0a538c6236aa316c80904045f5066472fac4a6ca390eabf3e8844
64	e9a1de377a3f6380fd1807eeab1fb6ed6ddce6cebb4c873aa46e5f84ccecbdb4
65	b43a2d3487dfc03570038a5990a3cdd9c7efca01c8e070ec70d3c63eb490fc80
66	210d359fefb2211995bc37534404a0815efe5396d85a814b507329fbfb45b30a
67	94f500d9a525b4ddfc8cf48b22c72d2393a05a2f07173eed7f9f5d5818850243
68	d2fcf1081a1961c48f8c0a415a04d1fe2c7067ca304d89dc08fbcc0e0c736441
69	a4fca61c5492eb8b705a1bcf09e4c755ed79a2ea82802a1ae2bc787137dcf70c
70	10d4eb6fb112616c38075e6d7c31406a890c11fa8bf2d99547c882ef0a3ad2a5
71	0dcabb94535c3488e176d1da785ada5f748ba5b938b332ab018d2f30f4c12b75
72	78fbdd1c6b1adefb7ae52ab8a7960eba62a30cb30ff4c8c39bef02eb5851fe2e
73	b8df67d64465c6c3bffc393b655143e113f550468c96932e6daf683fd3e45ae9
74	fa78db8186bf5eb40707dc29b73905c9138c78b1413bc8d570fa4714ff69043a
75	4e367608b5de7213945646b9f38edb4136bdd30e50c4feb2c6426a6f4c6d482b
76	cd32a5ed979b80fcd044d3b9f3294d32fb120bc618eb0570c53d2db869dcfc46
77	205bf8c4aafb3c16b78de0002f7d79b40761b665971b2988dd5deecce08495eb
78	6cec1c7a9c4f3ebd4472d6d073893590e1e6f5e48c6f1733b4b090704c25b437
79	5ff4b63eaa925c1b975efcec345d1abcc960675797a1d47ec2377aefb70e1080
80	787bd1bb1e82345f2d14cda8b08e651f67b2bf4ad10d97ad466ab7f14fe44db1
81	cd96895f34e389ac7fa9460200a9cbf6e8f50014d2f9a9f9b17306d566ed8306
82	ccdd8b927693d93be9299a214f93f3aa5b51e8f7a792ff41ff3f9839841fc209
83	66fa0ed5f54676f285a2d4ccab366fb25010a3caa39256e56958067319c7fbaa
84	2b5454df321445f75a2a95cac11bb6f85a09c7307bd60e156efa06bb4d35ab0b
85	8c213f17486965efda359a19d76583d11a12ffcc4db13aa63ca8b3dee5f37532
86	cd0c4c31452e3fa07137792060c5c5ded19ed76599879fc9cbe3658bc8a4e1d6
87	b717865026ab5b3cede02e80cef06ffab28ef0c2debdd42502394e4ef20b87f3
88	11dec3247c71f859edf65aabdb7832cb57087c66f00b8da2a71aa6f2402ebcbe
89	f79ce8d9614a6ddb60ff918b6ba1ee5fcf8ec111242564f3fb524bfc2e62f022
90	1edabb9ee97246c49a934eb67de1269d8393782610e8e2ed7c642652f21212da
91	395f89cbfaf38d9813d260748a1720e914e45b61f179ebd288aa779c14dc8557
92	e4bfe77d4ace5db1d6337f42d4a209da42b064d8cf1e76d68cb756794aed8a1f
93	a7dd176bfa3f4e887891c9b3db8af32d644cb43243e7bb9e5262d3765d7b2143
94	c976f809b38aa5547b204a2f92f58e358be7e43a1e1e42587ac59bdf70e9eac3
95	32afa5c43258fd039ef3f9b9262f4284290a8755b21bfc8e52ce7b7411dae753
96	dc26fbc88fbd0f28a55ddff7f723b751b119c692a7721d3474388a6d1f8967a4
97	573ca8f05a84185513dac44b4b0ef5502ae46050ef3565eb0d7d02a0aa8b6cfc
98	8d3b8eed85bc9f127e4809aa6f09d7f620272bb385db84396636939cea3ad402
99	028e55820551553949113145c2e6abf8b7a4c17d6aaa3948dbdfef37802745e4
`

const applyLayoutScalarIdentities = `
pg_catalog.boollt(pg_catalog.bool,pg_catalog.bool)	boollt	internal	323d6e50f331ed5c1e3273381d1992263ae4d2b1c841b6111a38eb7834c23048	5e350f0471e03a72723627f492a17161a53711106f4382aaa20832b35918e784	backend/utils/adt/bool.c:242
pg_catalog.boolgt(pg_catalog.bool,pg_catalog.bool)	boolgt	internal	db0864f72baef45b94ff2c36af09e43f793b2fc46a9a9d8d64ac22337d1117e0	5e350f0471e03a72723627f492a17161a53711106f4382aaa20832b35918e784	backend/utils/adt/bool.c:251
pg_catalog.booleq(pg_catalog.bool,pg_catalog.bool)	booleq	internal	924340e7611120124fc20eb29b7d49ad6eceb3f9702d6b7bca246a06eb23ddb7	5e350f0471e03a72723627f492a17161a53711106f4382aaa20832b35918e784	backend/utils/adt/bool.c:224
pg_catalog.int2eq(pg_catalog.int2,pg_catalog.int2)	int2eq	internal	bad2a98142cc499905030091e38adb4e8fe923190917eb2179be65acda7fe8a6	0452e9af45c8494970abd2f9b99faa315f3f74c404c9a0dbc5479c0d3c281a6d	backend/utils/adt/int.c:479
pg_catalog.int2lt(pg_catalog.int2,pg_catalog.int2)	int2lt	internal	85e0bab9af80964f58c200a0c92e06ecb00977a8377c09598f9311d9cb756623	0452e9af45c8494970abd2f9b99faa315f3f74c404c9a0dbc5479c0d3c281a6d	backend/utils/adt/int.c:497
pg_catalog.int4eq(pg_catalog.int4,pg_catalog.int4)	int4eq	internal	8ec922470926e10484722ef80b9fd67fc2ba2a6eda1db67e75032f0270446fe4	2c321fbe7bdfd8c94f9965f61b5b2e7bd274feef11ef7946649789ff58cc4de2	backend/utils/adt/int.c:425
pg_catalog.int4lt(pg_catalog.int4,pg_catalog.int4)	int4lt	internal	bffe703320f1252b82dbbb290591a5124a9e9b558fda450241e7764d7c31ce4e	2c321fbe7bdfd8c94f9965f61b5b2e7bd274feef11ef7946649789ff58cc4de2	backend/utils/adt/int.c:443
pg_catalog.texteq(pg_catalog.text,pg_catalog.text)	texteq	internal	b8fa8b2fd3bfc8a1cadb05d1f6ef7e54f8ad52249245f9dc1444899e1b4b4d55	74b7b330534f0ebcb43994ba550d5625952ab32da4b14bcce290deefc2aaf6de	backend/utils/adt/varlena.c:1739
pg_catalog.boolne(pg_catalog.bool,pg_catalog.bool)	boolne	internal	6196a6d8e7b6cc734b3e061a5828d9adcc059cd7c1c583616c548314f0319554	5e350f0471e03a72723627f492a17161a53711106f4382aaa20832b35918e784	backend/utils/adt/bool.c:233
pg_catalog.int4mul(pg_catalog.int4,pg_catalog.int4)	int4mul	internal	836c5562e2cd121001c6b27a947c90da79d3b86f6a0c09b4c196ee768e57e675	005a2eb03f6c108d5b1653c483fe7170b70ee2f7016d8f1569cb2537ea20e1f1	backend/utils/adt/int.c:848
pg_catalog.int4ne(pg_catalog.int4,pg_catalog.int4)	int4ne	internal	0089e38076843250cdf32b9887549fff7622ba552f22caf900874833605796ee	2c321fbe7bdfd8c94f9965f61b5b2e7bd274feef11ef7946649789ff58cc4de2	backend/utils/adt/int.c:434
pg_catalog.int2ne(pg_catalog.int2,pg_catalog.int2)	int2ne	internal	02af7d812730b7669ee6490f42cf9a0f5a774bdf0003c0224b4e13216c7253c3	0452e9af45c8494970abd2f9b99faa315f3f74c404c9a0dbc5479c0d3c281a6d	backend/utils/adt/int.c:488
pg_catalog.int2gt(pg_catalog.int2,pg_catalog.int2)	int2gt	internal	24ef83e02da29a28554771d291529e8b270bda68e8d71abbcbd4fa1751435b6d	0452e9af45c8494970abd2f9b99faa315f3f74c404c9a0dbc5479c0d3c281a6d	backend/utils/adt/int.c:515
pg_catalog.int4gt(pg_catalog.int4,pg_catalog.int4)	int4gt	internal	4a3afc979b10114b8e7c945e97d279d25231ee4794ae8e093c7658fd3160d907	2c321fbe7bdfd8c94f9965f61b5b2e7bd274feef11ef7946649789ff58cc4de2	backend/utils/adt/int.c:461
pg_catalog.int2le(pg_catalog.int2,pg_catalog.int2)	int2le	internal	52831c912c34623ba269a97aa0a3d50c11c38055718399306d9a6aae231d6126	0452e9af45c8494970abd2f9b99faa315f3f74c404c9a0dbc5479c0d3c281a6d	backend/utils/adt/int.c:506
pg_catalog.int4le(pg_catalog.int4,pg_catalog.int4)	int4le	internal	2e6d8ace01e1352f6d109dd1c5b9f2bba04d536eab93f685570be23807026041	2c321fbe7bdfd8c94f9965f61b5b2e7bd274feef11ef7946649789ff58cc4de2	backend/utils/adt/int.c:452
pg_catalog.int4ge(pg_catalog.int4,pg_catalog.int4)	int4ge	internal	e0133fc11d6baa6c54ac97c73147ebe9af606a4c96e0126dc7bda46e4982f04c	2c321fbe7bdfd8c94f9965f61b5b2e7bd274feef11ef7946649789ff58cc4de2	backend/utils/adt/int.c:470
pg_catalog.int2ge(pg_catalog.int2,pg_catalog.int2)	int2ge	internal	fc3445c0f877b9dfca340ce0a6ab946973ca005c6ed6cdf8674e981db52b0b84	0452e9af45c8494970abd2f9b99faa315f3f74c404c9a0dbc5479c0d3c281a6d	backend/utils/adt/int.c:524
pg_catalog.int4div(pg_catalog.int4,pg_catalog.int4)	int4div	internal	588b73651997b3f69a6a15b4ac9410cbbcb153da352d7f4df13f9b1f27d89439	005a2eb03f6c108d5b1653c483fe7170b70ee2f7016d8f1569cb2537ea20e1f1	backend/utils/adt/int.c:862
pg_catalog.textne(pg_catalog.text,pg_catalog.text)	textne	internal	96557333f4974d37459225e1fc17c40510461dd010fd544e1696d8c5182e68e6	74b7b330534f0ebcb43994ba550d5625952ab32da4b14bcce290deefc2aaf6de	backend/utils/adt/varlena.c:1794
pg_catalog.int24eq(pg_catalog.int2,pg_catalog.int4)	int24eq	internal	918570c82869b0c160760b73e383771cf6ca0fb288fd202677d55428a06706d4	51e283d85e0b2d14d5b32137b50fdbd70a40dfaf0a387e863255ed52b778fffc	backend/utils/adt/int.c:533
pg_catalog.int42eq(pg_catalog.int4,pg_catalog.int2)	int42eq	internal	862d31041d010c55577b22b3c18dc653ba7108dff14c02c67d0a085b25b0c06f	ae475bc511d8fe2440a29b57ff6f02feda626b201069161ca6888134f1ac39ff	backend/utils/adt/int.c:587
pg_catalog.int24lt(pg_catalog.int2,pg_catalog.int4)	int24lt	internal	10e83aeea25528f85c302de2c6b20248857df74549bda7e03827dca9c8803506	51e283d85e0b2d14d5b32137b50fdbd70a40dfaf0a387e863255ed52b778fffc	backend/utils/adt/int.c:551
pg_catalog.int42lt(pg_catalog.int4,pg_catalog.int2)	int42lt	internal	e1594c66c1c3dcca94e73397ca257371f773667d22b1764146f9d98c40a7ec88	ae475bc511d8fe2440a29b57ff6f02feda626b201069161ca6888134f1ac39ff	backend/utils/adt/int.c:605
pg_catalog.int24gt(pg_catalog.int2,pg_catalog.int4)	int24gt	internal	c4b3a9a7d24d9687ae9ecff99220016e3df6581274c0544097a426275b9a3ea5	51e283d85e0b2d14d5b32137b50fdbd70a40dfaf0a387e863255ed52b778fffc	backend/utils/adt/int.c:569
pg_catalog.int42gt(pg_catalog.int4,pg_catalog.int2)	int42gt	internal	c467db2860a7882a5e9bc5afbc64ba62b94dd52955d6a622870868df324b590c	ae475bc511d8fe2440a29b57ff6f02feda626b201069161ca6888134f1ac39ff	backend/utils/adt/int.c:623
pg_catalog.int24ne(pg_catalog.int2,pg_catalog.int4)	int24ne	internal	0966758674b5b876db1ca1937a0832d696043fac6dab7b2fd0b74c7abd816b8e	51e283d85e0b2d14d5b32137b50fdbd70a40dfaf0a387e863255ed52b778fffc	backend/utils/adt/int.c:542
pg_catalog.int42ne(pg_catalog.int4,pg_catalog.int2)	int42ne	internal	02f9dbdb30b01f03f765912a3bd740888a8ca6d4c0dc10646b88da7adea866b9	ae475bc511d8fe2440a29b57ff6f02feda626b201069161ca6888134f1ac39ff	backend/utils/adt/int.c:596
pg_catalog.int24le(pg_catalog.int2,pg_catalog.int4)	int24le	internal	c3e2892dc5a60837fb1df6603af21977bae848f9de602fec1eda8aa17c62d72c	51e283d85e0b2d14d5b32137b50fdbd70a40dfaf0a387e863255ed52b778fffc	backend/utils/adt/int.c:560
pg_catalog.int42le(pg_catalog.int4,pg_catalog.int2)	int42le	internal	81e3f5833a4b8cf47b06d09188fec8eb2cf33a6bdf0266ba2caf26168382c1d1	ae475bc511d8fe2440a29b57ff6f02feda626b201069161ca6888134f1ac39ff	backend/utils/adt/int.c:614
pg_catalog.int24ge(pg_catalog.int2,pg_catalog.int4)	int24ge	internal	1fef3f83644a7cf698d847e3d29ea601e4dac97778f85b5ff7d70b67e633297d	51e283d85e0b2d14d5b32137b50fdbd70a40dfaf0a387e863255ed52b778fffc	backend/utils/adt/int.c:578
pg_catalog.int42ge(pg_catalog.int4,pg_catalog.int2)	int42ge	internal	2dd7ecf35061dd885d5e3592b934eea9a82906bab23b2e4e51c1c92bd392c619	ae475bc511d8fe2440a29b57ff6f02feda626b201069161ca6888134f1ac39ff	backend/utils/adt/int.c:632
pg_catalog.int4pl(pg_catalog.int4,pg_catalog.int4)	int4pl	internal	fb30ab4c7a5a9909f977f30639636e83b123676da0a65481f71aacd1381dc673	005a2eb03f6c108d5b1653c483fe7170b70ee2f7016d8f1569cb2537ea20e1f1	backend/utils/adt/int.c:820
pg_catalog.int4mi(pg_catalog.int4,pg_catalog.int4)	int4mi	internal	6b757fc8ca099257d74f16f4ea9c0190fbc4cf4e4101a0ceebbbaf0ac4ac404c	005a2eb03f6c108d5b1653c483fe7170b70ee2f7016d8f1569cb2537ea20e1f1	backend/utils/adt/int.c:834
pg_catalog.int2(pg_catalog.int4)	i4toi2	internal	54beccc83618824cd5a121c26b8415d76e7c222590818bd73e7182aca7cc57f8	dd68f07769d42a84f356d282471dbbfa66b574a56945cbc9b1be5551e29bdcf4	backend/utils/adt/int.c:377
pg_catalog.float8(pg_catalog.int4)	i4tod	internal	33bc799cc5c902f89fd37547991e947961c106b60e824cc56137f878a96f6c92	ac6986870842a22de821aa31f667455649a1859b5eb664cf57ab91e4078b3c06	backend/utils/adt/float.c:1264
pg_catalog.hashtext(pg_catalog.text)	hashtext	internal	260a10a1bbab59741ef30dd22ab89e1427c986ce3f22d8fc4df3dc034898b50c	dbf6345e0c3944e8b2b268672ccd4df13c9119268e04dfe78d2da185870e2b83	backend/access/hash/hashfunc.c:270
pg_catalog.text(pg_catalog.bpchar)	rtrim1	internal	bd0a4f8f3ef653471e72e57b68519d4a0df485b78a390d8fdf4dceaa2fada8c6	b5da87b4cdae328570931e03c4b7799505b380c39057d61d13280a2b3db16977	-
pg_catalog.hashtextextended(pg_catalog.text,pg_catalog.int8)	hashtextextended	internal	328175c9145edcd28ada1392550e9ac3fe0d16d9d46a0ae166206ebff6d61c39	e1dbcb40875ed3cb813b7fdcf79297db80710ae46c6daba71d46e321ba0f3e99	backend/access/hash/hashfunc.c:325
pg_catalog.text_larger(pg_catalog.text,pg_catalog.text)	text_larger	internal	bbc19a6403540804931fc2913d18bd2e4a021838b0b1740960d758da78713c37	03505976d2006d7c1155ac4f6f7b7177c90b2c224cfea090fcf0a9b3a9353f7a	-
pg_catalog.text_smaller(pg_catalog.text,pg_catalog.text)	text_smaller	internal	a4b69870be2ce9926888c38fee40a10ea585d90b17da9382fffa7f924d67680e	03505976d2006d7c1155ac4f6f7b7177c90b2c224cfea090fcf0a9b3a9353f7a	-
pg_catalog.int8pl(pg_catalog.int8,pg_catalog.int8)	int8pl	internal	929245568b5619efdb18871261a11c6fc23dfa7c2231ba50062715b39e94f6b8	da755e33d91eb86cffce95457ec2bc02c6ccb7410d334733e957613c2ecea4b3	backend/utils/adt/int8.c:462
pg_catalog.int8mi(pg_catalog.int8,pg_catalog.int8)	int8mi	internal	bd36ac1dce6080a4cc5fa28cd5300f97d1f57dab693c516d85c5a14d4daf5014	da755e33d91eb86cffce95457ec2bc02c6ccb7410d334733e957613c2ecea4b3	backend/utils/adt/int8.c:476
pg_catalog.int8mul(pg_catalog.int8,pg_catalog.int8)	int8mul	internal	e8ac1921c9362332c715e4f1cca0c8bcaf879a68db604af8b795c52467da0e10	da755e33d91eb86cffce95457ec2bc02c6ccb7410d334733e957613c2ecea4b3	backend/utils/adt/int8.c:490
pg_catalog.int8div(pg_catalog.int8,pg_catalog.int8)	int8div	internal	d939b2d9ff54228bba77eef7a325e073fc7129881d79167258edf6720dd0ba91	da755e33d91eb86cffce95457ec2bc02c6ccb7410d334733e957613c2ecea4b3	backend/utils/adt/int8.c:504
pg_catalog.int8eq(pg_catalog.int8,pg_catalog.int8)	int8eq	internal	0c697b5be4013187c2164bfefded8d4414e68ae9b81b7f74c8b1cdab62570c89	2d3054f4a03e4b2f1d7440c48fe505de8516e38143409d02cc975df921a369ea	backend/utils/adt/int8.c:113
pg_catalog.int8ne(pg_catalog.int8,pg_catalog.int8)	int8ne	internal	1ff09b82704046e06e3d8a9c0839e80765ee7012f839f014607bd4ffbe9a138c	2d3054f4a03e4b2f1d7440c48fe505de8516e38143409d02cc975df921a369ea	backend/utils/adt/int8.c:122
pg_catalog.int8lt(pg_catalog.int8,pg_catalog.int8)	int8lt	internal	f9d016889fa21fb97eb82233d394c7710453f0cb6509c0c270a2bff5832ec38d	2d3054f4a03e4b2f1d7440c48fe505de8516e38143409d02cc975df921a369ea	backend/utils/adt/int8.c:131
pg_catalog.int8gt(pg_catalog.int8,pg_catalog.int8)	int8gt	internal	e2d50f81becea0b69b61f30eb000663ca12b9b4fc4d51fcdf1a49bcabff5c1d8	2d3054f4a03e4b2f1d7440c48fe505de8516e38143409d02cc975df921a369ea	backend/utils/adt/int8.c:140
pg_catalog.int8le(pg_catalog.int8,pg_catalog.int8)	int8le	internal	16100c745deb387128e362936e8145bf3fda44073a25e9b05c5b84d7751c37a1	2d3054f4a03e4b2f1d7440c48fe505de8516e38143409d02cc975df921a369ea	backend/utils/adt/int8.c:149
pg_catalog.int8ge(pg_catalog.int8,pg_catalog.int8)	int8ge	internal	2a4cbbb4cc69be0eca0bd373935ef8c109d4cd3878de9194ed8bae1a6dfccb44	2d3054f4a03e4b2f1d7440c48fe505de8516e38143409d02cc975df921a369ea	backend/utils/adt/int8.c:158
pg_catalog.int84eq(pg_catalog.int8,pg_catalog.int4)	int84eq	internal	1d5d607175cda177c2599d937fac9f2a0216a533c2ee4540a848c8971245f134	37e81fd5390f64fd611b98418e053c72fa88cc103a329902fc3d9f8148582365	backend/utils/adt/int8.c:170
pg_catalog.int84ne(pg_catalog.int8,pg_catalog.int4)	int84ne	internal	b5682311182b92e9a98c5fb7021f791daab869273e63b14a3f17687238257383	37e81fd5390f64fd611b98418e053c72fa88cc103a329902fc3d9f8148582365	backend/utils/adt/int8.c:179
pg_catalog.int84lt(pg_catalog.int8,pg_catalog.int4)	int84lt	internal	878fdfa8101032f18f43e68136d4f5187b7360f1bed5bc1345c6e6ce334bbd47	37e81fd5390f64fd611b98418e053c72fa88cc103a329902fc3d9f8148582365	backend/utils/adt/int8.c:188
pg_catalog.int84gt(pg_catalog.int8,pg_catalog.int4)	int84gt	internal	c4b6abbdc2d12bede20ccc70ce62be154827f1afb872ffd4a4fd3e33fc9aa1c6	37e81fd5390f64fd611b98418e053c72fa88cc103a329902fc3d9f8148582365	backend/utils/adt/int8.c:197
pg_catalog.int84le(pg_catalog.int8,pg_catalog.int4)	int84le	internal	bcba141263bc68ad34addb82f32529fba9a7cc0bbbf684415a815e538fed7ee6	37e81fd5390f64fd611b98418e053c72fa88cc103a329902fc3d9f8148582365	backend/utils/adt/int8.c:206
pg_catalog.int84ge(pg_catalog.int8,pg_catalog.int4)	int84ge	internal	a490c27ceae917a8209d1e9784beba35adf333543313ccee211b79ba01605231	37e81fd5390f64fd611b98418e053c72fa88cc103a329902fc3d9f8148582365	backend/utils/adt/int8.c:215
pg_catalog.int4(pg_catalog.int8)	int84	internal	d630c8e53f2a282ee4c8a83b436ee49774e4618db616cac3a23109ec054b5b13	f0062ed05c7976df1b97f67e88687be2f2a1390baf5fcdc7fcdc264fcf9adb4f	backend/utils/adt/int8.c:1279
pg_catalog.int8(pg_catalog.int4)	int48	internal	a236e70291bbd49533885aa8767d10703b6fe0fb36e7e7f0ed5c8ea8a99a7713	a82bd5a6ef70e8304170b75f7e35e6206928ba272288f2e94caa376577d0a47c	backend/utils/adt/int8.c:1271
pg_catalog.octet_length(pg_catalog.bytea)	byteaoctetlen	internal	cd56b9e0812bc1ff57743b7494cd31af253b923d43ebc98e7ce6a91b27069b1e	5dc61018ace3f72365bb5ff434549a1d57c24769cb3709ca480d534d25f48d8c	backend/utils/adt/varlena.c:3032
pg_catalog.get_byte(pg_catalog.bytea,pg_catalog.int4)	byteaGetByte	internal	7e21d8604d41192aa4948eb3b43f1aa1d9f15807bbb89cb002c7dfa74b83051c	abd2766f3b0d65c09dc7574f1328228b8c28e4f82fb8bcbcb0de89960c83fa38	backend/utils/adt/varlena.c:3319
pg_catalog.text_lt(pg_catalog.text,pg_catalog.text)	text_lt	internal	c77cf5b468957591badbdfb19c3e9e698a3d27f8ec13db9b1afe655bd3f1d2ff	74b7b330534f0ebcb43994ba550d5625952ab32da4b14bcce290deefc2aaf6de	backend/utils/adt/varlena.c:1843
pg_catalog.text_le(pg_catalog.text,pg_catalog.text)	text_le	internal	eee4427d53334e67b4fde12b4571ffffb9f6fffbf6599a9e8ac07a9b73a1e473	74b7b330534f0ebcb43994ba550d5625952ab32da4b14bcce290deefc2aaf6de	backend/utils/adt/varlena.c:1858
pg_catalog.text_gt(pg_catalog.text,pg_catalog.text)	text_gt	internal	a59358e83864ce4834387e53f5e161390391f2b635f51c150fe3dd5da2fa2061	74b7b330534f0ebcb43994ba550d5625952ab32da4b14bcce290deefc2aaf6de	backend/utils/adt/varlena.c:1873
pg_catalog.text_ge(pg_catalog.text,pg_catalog.text)	text_ge	internal	a4788e76d8e421db11f1c5148c4ce3fa010d68660db9a789f339a0ecf48a5a1d	74b7b330534f0ebcb43994ba550d5625952ab32da4b14bcce290deefc2aaf6de	backend/utils/adt/varlena.c:1888
pg_catalog.int4inc(pg_catalog.int4)	int4inc	internal	846deb240551bf6f7ba01e8ac7677e3a9fd9ccd8b7e3650d8d9dbdfb55472793	480628036a26a1b668bc208ceea94ddce2b22ef28a9fabed5a6a7f35e0da8fab	-
pg_catalog.int4larger(pg_catalog.int4,pg_catalog.int4)	int4larger	internal	7b7c1e13d122be91d88e892ab0874ec862da0274680301addb900cb3e6b0c747	005a2eb03f6c108d5b1653c483fe7170b70ee2f7016d8f1569cb2537ea20e1f1	-
pg_catalog.int4smaller(pg_catalog.int4,pg_catalog.int4)	int4smaller	internal	ec90b0843e8c53c4beba47f7dbec184ef6875d15c4a6565d8048dcd4b6cffdbd	005a2eb03f6c108d5b1653c483fe7170b70ee2f7016d8f1569cb2537ea20e1f1	-
pg_catalog.position(pg_catalog.text,pg_catalog.text)	textpos	internal	43a013fdf27c5941331f3b1b313227b430db8aa94b35a6ecf86c8400ce059c0d	7e001c3d9491e66465234b8a6570ae963445f4ad557071e442b328ddcf0a588f	-
pg_catalog.textlike(pg_catalog.text,pg_catalog.text)	textlike	internal	0e308ade73613b6ab7cd09663efc4e475b0701aa03c059fbea867cf21bf06bd8	f02e85929e191406fdf0b67a89083b89d1038c36ed909f4ffceb4927aa725525	backend/utils/adt/like.c:284
pg_catalog.textnlike(pg_catalog.text,pg_catalog.text)	textnlike	internal	57063fdc43998fdee33f30fabd832b4a81f5ca90804792ff7c205acf51f436ff	a0f073468df42cd93d0db095bff2445a0952dbb07d3ca27469dec3bea4821c34	backend/utils/adt/like.c:305
pg_catalog.int48eq(pg_catalog.int4,pg_catalog.int8)	int48eq	internal	bf0fb4e2ba8f6edf2df1661f495f6a11b193b7bfa77cc11cb97ab3da74c3a1fc	af31faebe1cf6445c39ef5451f92f6b0dd825b4c114224b12804ebdaa256634f	backend/utils/adt/int8.c:227
pg_catalog.int48ne(pg_catalog.int4,pg_catalog.int8)	int48ne	internal	b51565f70e6aef6225e8a064b8ce855a955b88bf1f1c69ad66c8c3674473c763	af31faebe1cf6445c39ef5451f92f6b0dd825b4c114224b12804ebdaa256634f	backend/utils/adt/int8.c:236
pg_catalog.int48lt(pg_catalog.int4,pg_catalog.int8)	int48lt	internal	fcbe7a48687131f771f736a1552ecb5703a7723e39e54a22efdee300bb473118	af31faebe1cf6445c39ef5451f92f6b0dd825b4c114224b12804ebdaa256634f	backend/utils/adt/int8.c:245
pg_catalog.int48gt(pg_catalog.int4,pg_catalog.int8)	int48gt	internal	bf49fee97f8479f3b99d59bb2517b4e223f6cd83da3c387cbbe02620b873df60	af31faebe1cf6445c39ef5451f92f6b0dd825b4c114224b12804ebdaa256634f	backend/utils/adt/int8.c:254
pg_catalog.int48le(pg_catalog.int4,pg_catalog.int8)	int48le	internal	85f8f5c6e387b8dc0733e8ca1c33d92f6067e1be6a37e78e1569300dcee068b9	af31faebe1cf6445c39ef5451f92f6b0dd825b4c114224b12804ebdaa256634f	backend/utils/adt/int8.c:263
pg_catalog.int48ge(pg_catalog.int4,pg_catalog.int8)	int48ge	internal	e0f14c1c3baa0e187dd6bab4ba6ada460835d573db767e554005b60d767ce567	af31faebe1cf6445c39ef5451f92f6b0dd825b4c114224b12804ebdaa256634f	backend/utils/adt/int8.c:272
pg_catalog.strpos(pg_catalog.text,pg_catalog.text)	textpos	internal	43a013fdf27c5941331f3b1b313227b430db8aa94b35a6ecf86c8400ce059c0d	7e001c3d9491e66465234b8a6570ae963445f4ad557071e442b328ddcf0a588f	backend/utils/adt/varlena.c:1204
pg_catalog.lower(pg_catalog.text)	lower	internal	8c6fb1e9e37a1aea1d308c785192e1a17d71cef08c7f50a68d2e0ab292b2e7f4	4a29950459a7f0ad7d2573a3ab03fb32aca57aa721d3cf3a42918ee3c044aba6	backend/utils/adt/oracle_compat.c:49
pg_catalog.upper(pg_catalog.text)	upper	internal	aee610558292023758a4229ddcf75f167c9904313a83cf795232ed7f7e2131c9	4a29950459a7f0ad7d2573a3ab03fb32aca57aa721d3cf3a42918ee3c044aba6	backend/utils/adt/oracle_compat.c:80
pg_catalog.ltrim(pg_catalog.text,pg_catalog.text)	ltrim	internal	a95e72b30e205d155bcaa8d3d858e0764a4305de971f5ba5cfffb8e71d46aa9f	18d564905efd457710d88e8271c2377d4b52d210ba47988b3cdc68e50815aa78	-
pg_catalog.rtrim(pg_catalog.text,pg_catalog.text)	rtrim	internal	87dd2179e837f593a2f1286e3d5c190b070fb9759fccd9454ddd2b1a2c6b8995	18d564905efd457710d88e8271c2377d4b52d210ba47988b3cdc68e50815aa78	-
pg_catalog.substr(pg_catalog.text,pg_catalog.int4,pg_catalog.int4)	text_substr	internal	23de11c19cf64b5115ac52ec58ad2a91e63963bcee9e947ef91168ab6f4ba778	f39d06a80d7fb83e7821e567d7ab52ed69b2543bd56580722f91ed17877e95bb	backend/utils/adt/varlena.c:864
pg_catalog.translate(pg_catalog.text,pg_catalog.text,pg_catalog.text)	translate	internal	7fd690e20d081646429b8b6a37835c428a6406013aa2499209837334ae3f1456	221db846b7eedbae9f8ee31e1842d2eb5a5af20b80757e86a0b2d8cee8d936ed	backend/utils/adt/oracle_compat.c:818
pg_catalog.ltrim(pg_catalog.text)	ltrim1	internal	8d88b57babcf5265ed84702ce136ccdb9458f7b4d74774003010c593511679fd	4a29950459a7f0ad7d2573a3ab03fb32aca57aa721d3cf3a42918ee3c044aba6	-
pg_catalog.rtrim(pg_catalog.text)	rtrim1	internal	bd0a4f8f3ef653471e72e57b68519d4a0df485b78a390d8fdf4dceaa2fada8c6	4a29950459a7f0ad7d2573a3ab03fb32aca57aa721d3cf3a42918ee3c044aba6	-
pg_catalog.substr(pg_catalog.text,pg_catalog.int4)	text_substr_no_len	internal	0f38a62016e8f73e63a463bd61b3d73bc5065a9db438f9ee4d449ca838d82e02	8d511e1eb7bf2275167d4e35afddec6ee409f4393708de40bc80c4e240e824eb	backend/utils/adt/varlena.c:878
pg_catalog.btrim(pg_catalog.text,pg_catalog.text)	btrim	internal	28ffe05f19359c2c561a9c9d623e662b1b4bfa9bbdffc1263a79b460a68de448	18d564905efd457710d88e8271c2377d4b52d210ba47988b3cdc68e50815aa78	backend/utils/adt/oracle_compat.c:359
pg_catalog.btrim(pg_catalog.text)	btrim1	internal	eec661e6a2d6f27702734cde296cfbd31231a3135b1348994721e43e456eff9d	4a29950459a7f0ad7d2573a3ab03fb32aca57aa721d3cf3a42918ee3c044aba6	backend/utils/adt/oracle_compat.c:379
pg_catalog.substring(pg_catalog.text,pg_catalog.int4,pg_catalog.int4)	text_substr	internal	23de11c19cf64b5115ac52ec58ad2a91e63963bcee9e947ef91168ab6f4ba778	f39d06a80d7fb83e7821e567d7ab52ed69b2543bd56580722f91ed17877e95bb	backend/utils/adt/varlena.c:864
pg_catalog.substring(pg_catalog.text,pg_catalog.int4)	text_substr_no_len	internal	0f38a62016e8f73e63a463bd61b3d73bc5065a9db438f9ee4d449ca838d82e02	8d511e1eb7bf2275167d4e35afddec6ee409f4393708de40bc80c4e240e824eb	backend/utils/adt/varlena.c:878
pg_catalog.int8inc(pg_catalog.int8)	int8inc	internal	78166c6c362a28a0a23e02cefb71da0b3d3728533246bcb63d751166aec595c0	71c1f0804ec9ee32c8769e5a8635825705e66a026a8b8765ec492f45fabae4cf	-
pg_catalog.int8larger(pg_catalog.int8,pg_catalog.int8)	int8larger	internal	c61a5f7846abd35328678fd46250395f0452000f20ac57085a2b5e35a3540a2e	da755e33d91eb86cffce95457ec2bc02c6ccb7410d334733e957613c2ecea4b3	-
pg_catalog.int8smaller(pg_catalog.int8,pg_catalog.int8)	int8smaller	internal	986a7b72de2714cdb5fe49602735e4d7dc0e05520f099173f3e82e6a45cee9bf	da755e33d91eb86cffce95457ec2bc02c6ccb7410d334733e957613c2ecea4b3	-
pg_catalog.textregexeq(pg_catalog.text,pg_catalog.text)	textregexeq	internal	08fdca37682c2aace904d5712453abbc336d3899b260998c93cce650a5140dc9	96586dbf3c6c6864049be201f05d38d4c3a86c847ee76b65ba05f2819913e9fe	backend/utils/adt/regexp.c:487
pg_catalog.textregexne(pg_catalog.text,pg_catalog.text)	textregexne	internal	27e9335aa3d9d4a7b63855b839027140cf241cafa261cd4b98ac4df07d1c3798	a0f073468df42cd93d0db095bff2445a0952dbb07d3ca27469dec3bea4821c34	backend/utils/adt/regexp.c:501
pg_catalog.textlen(pg_catalog.text)	textlen	internal	7fa8c48959d8fea01a53e2cefb705455632f8708ff621f3f87ae9c285dd1b846	dbf6345e0c3944e8b2b268672ccd4df13c9119268e04dfe78d2da185870e2b83	-
pg_catalog.textcat(pg_catalog.text,pg_catalog.text)	textcat	internal	d35daaf16afab2fcd109c92f1d28b00914a6cb225476125880b4aed13ec5be05	18d564905efd457710d88e8271c2377d4b52d210ba47988b3cdc68e50815aa78	backend/utils/adt/varlena.c:759
pg_catalog.length(pg_catalog.text)	textlen	internal	7fa8c48959d8fea01a53e2cefb705455632f8708ff621f3f87ae9c285dd1b846	dbf6345e0c3944e8b2b268672ccd4df13c9119268e04dfe78d2da185870e2b83	backend/utils/adt/varlena.c:702
pg_catalog.character_length(pg_catalog.text)	textlen	internal	7fa8c48959d8fea01a53e2cefb705455632f8708ff621f3f87ae9c285dd1b846	dbf6345e0c3944e8b2b268672ccd4df13c9119268e04dfe78d2da185870e2b83	-
pg_catalog.octet_length(pg_catalog.text)	textoctetlen	internal	4c1abfec51c6575dee20965f9a14957af6dba905c38723c57de511c4df134d82	dbf6345e0c3944e8b2b268672ccd4df13c9119268e04dfe78d2da185870e2b83	backend/utils/adt/varlena.c:740
pg_catalog.char_length(pg_catalog.text)	textlen	internal	7fa8c48959d8fea01a53e2cefb705455632f8708ff621f3f87ae9c285dd1b846	dbf6345e0c3944e8b2b268672ccd4df13c9119268e04dfe78d2da185870e2b83	backend/utils/adt/varlena.c:702
pg_catalog.like(pg_catalog.text,pg_catalog.text)	textlike	internal	0e308ade73613b6ab7cd09663efc4e475b0701aa03c059fbea867cf21bf06bd8	f02e85929e191406fdf0b67a89083b89d1038c36ed909f4ffceb4927aa725525	-
pg_catalog.notlike(pg_catalog.text,pg_catalog.text)	textnlike	internal	57063fdc43998fdee33f30fabd832b4a81f5ca90804792ff7c205acf51f436ff	a0f073468df42cd93d0db095bff2445a0952dbb07d3ca27469dec3bea4821c34	-
pg_catalog.ascii(pg_catalog.text)	ascii	internal	c543ece81605c7d202121c62080a0db4020fc2c75bfac35d101d7f3e93c93949	dbf6345e0c3944e8b2b268672ccd4df13c9119268e04dfe78d2da185870e2b83	backend/utils/adt/oracle_compat.c:950
pg_catalog.repeat(pg_catalog.text,pg_catalog.int4)	repeat	internal	25e2b6b106523880e27763084ffa6a0756335be0d7106022535365b9ad39b4b1	8d511e1eb7bf2275167d4e35afddec6ee409f4393708de40bc80c4e240e824eb	-
pg_catalog.bpcharlike(pg_catalog.bpchar,pg_catalog.text)	textlike	internal	0e308ade73613b6ab7cd09663efc4e475b0701aa03c059fbea867cf21bf06bd8	a43e92af683a112182a2b0d99ee3b4c752aa2b1bbf135bdcd7d83bde81f4fae9	-
pg_catalog.bpcharnlike(pg_catalog.bpchar,pg_catalog.text)	textnlike	internal	57063fdc43998fdee33f30fabd832b4a81f5ca90804792ff7c205acf51f436ff	bce6407aa9175a30e7c6983be275786f0667e7af34048022a941b7c80b57619d	-
pg_catalog.bpcharregexeq(pg_catalog.bpchar,pg_catalog.text)	textregexeq	internal	08fdca37682c2aace904d5712453abbc336d3899b260998c93cce650a5140dc9	c5332db4412c919281ff324a0f02f617c2a13d1fe19833b83b9514cea53c4acc	backend/utils/adt/regexp.c:487
pg_catalog.bpcharregexne(pg_catalog.bpchar,pg_catalog.text)	textregexne	internal	27e9335aa3d9d4a7b63855b839027140cf241cafa261cd4b98ac4df07d1c3798	bce6407aa9175a30e7c6983be275786f0667e7af34048022a941b7c80b57619d	backend/utils/adt/regexp.c:501
pg_catalog.boolle(pg_catalog.bool,pg_catalog.bool)	boolle	internal	05a0743177fd314317e7c5ecd5e2b3b5d7f903e844fdea057825ff9a7a5d57f3	5e350f0471e03a72723627f492a17161a53711106f4382aaa20832b35918e784	backend/utils/adt/bool.c:260
pg_catalog.boolge(pg_catalog.bool,pg_catalog.bool)	boolge	internal	6748e72765f0188c333fa65cf0207ad6d929c77a495f259efc1b3ac0623ab1ae	5e350f0471e03a72723627f492a17161a53711106f4382aaa20832b35918e784	backend/utils/adt/bool.c:269
pg_catalog.convert_from(pg_catalog.bytea,pg_catalog.name)	pg_convert_from	internal	3b639272f0c9b9f96d9a596fa2da7ee87a22a51085330134299fdc5ec2f7f0fa	b298cc6f7f79e4917a0dca9a90ba1b5a2519d4e705c5d13a426c33d772771883	backend/utils/mb/mbutils.c:535
pg_catalog.convert_to(pg_catalog.text,pg_catalog.name)	pg_convert_to	internal	af07fe48c5300d745a3f0b763f4f3be3c30f169a07a6cc6ad2ca643bf5527342	5c0cfd52b57ad535b33b2c30eebfa4a36bb5ac1932513ced2f683d92ffef175c	backend/utils/mb/mbutils.c:510
pg_catalog.int2_sum(pg_catalog.int8,pg_catalog.int2)	int2_sum	internal	2b12b68c8ab84657ec008b34baa9ca02039778f3f57244f665bac8e20db67a10	de634ebf0515dcdeed09faa18ab17f433c7bca202cb6821e03e2e10ee863bbf9	-
pg_catalog.int4_sum(pg_catalog.int8,pg_catalog.int4)	int4_sum	internal	3c74377a493d88129055fb2a17ac2a01aaeed79662cdc7ab643f0de0e1eecf55	7239da9de47bc7c36548b6eee401fd300f98ce8c490b80c241eef4dd366248a6	-
pg_catalog.encode(pg_catalog.bytea,pg_catalog.text)	binary_encode	internal	be713d6aeb8ec9087441696c491db9eaefd926c1309cab3448d0c28cb0fbdd7f	0bf331ef42e748b54d0072199654ed70876af90078f706ed017cac2b626dcb28	backend/utils/adt/encode.c:48
pg_catalog.decode(pg_catalog.text,pg_catalog.text)	binary_decode	internal	1108fc2f7a4d3cf0fdc2c44b698237edc5085e8a3c04802b0540625b146fc37c	9b61d265fcded9acf1f97bd8e8551fce88e4f4c36b5937a7fc4826cb165ff104	backend/utils/adt/encode.c:96
pg_catalog.byteaeq(pg_catalog.bytea,pg_catalog.bytea)	byteaeq	internal	69908e4944cc85888a5b2f8e56e2932fb62b32371ce6f3842ffe242fb145594a	1a4c415855cf8a22da983c62ab34ec7035605db855fe1d9b5d8143e84c80f2fa	backend/utils/adt/varlena.c:3925
pg_catalog.byteane(pg_catalog.bytea,pg_catalog.bytea)	byteane	internal	fba48c8d8c37a5301025e8c0c7425a38935751eb22cd6cb317c2c5d59fa16901	1a4c415855cf8a22da983c62ab34ec7035605db855fe1d9b5d8143e84c80f2fa	backend/utils/adt/varlena.c:3957
pg_catalog.length(pg_catalog.bytea)	byteaoctetlen	internal	cd56b9e0812bc1ff57743b7494cd31af253b923d43ebc98e7ce6a91b27069b1e	5dc61018ace3f72365bb5ff434549a1d57c24769cb3709ca480d534d25f48d8c	backend/utils/adt/varlena.c:3032
pg_catalog.byteacat(pg_catalog.bytea,pg_catalog.bytea)	byteacat	internal	73e78741266cb9afa6e6ea9454ba66ea0fa87b23a1839e499ef9332fb61ef0cf	8e5b9f491ea18291c039b546b11ff461359294a57a026e84d39bbe82c0e31a1e	backend/utils/adt/varlena.c:3048
pg_catalog.substring(pg_catalog.bytea,pg_catalog.int4,pg_catalog.int4)	bytea_substr	internal	782e6bf425f00999dd1eb125ad8c90049f3b439fae9a67215de27cc00b7f4a8b	fca1d1bca57365ea47464c73b307e3406e6d74fb638759e120fbeb10d63984e1	backend/utils/adt/varlena.c:3115
pg_catalog.substring(pg_catalog.bytea,pg_catalog.int4)	bytea_substr_no_len	internal	92d2f7e5ca469aefea399dfe0476c9bc548253807454037b737ad662c1effdf0	57b38b6eba5ede7e68e2bd993e29b2ab7ffdd96c54c77e20b3923e0e63e6ac9d	backend/utils/adt/varlena.c:3129
pg_catalog.substring(pg_catalog.text,pg_catalog.text)	textregexsubstr	internal	d33fffd751904d9f1a4930e0399abb0e8483417cb95ff19022a7277d58c3b583	18d564905efd457710d88e8271c2377d4b52d210ba47988b3cdc68e50815aa78	backend/utils/adt/regexp.c:583
pg_catalog.substr(pg_catalog.bytea,pg_catalog.int4,pg_catalog.int4)	bytea_substr	internal	782e6bf425f00999dd1eb125ad8c90049f3b439fae9a67215de27cc00b7f4a8b	fca1d1bca57365ea47464c73b307e3406e6d74fb638759e120fbeb10d63984e1	backend/utils/adt/varlena.c:3115
pg_catalog.substr(pg_catalog.bytea,pg_catalog.int4)	bytea_substr_no_len	internal	92d2f7e5ca469aefea399dfe0476c9bc548253807454037b737ad662c1effdf0	57b38b6eba5ede7e68e2bd993e29b2ab7ffdd96c54c77e20b3923e0e63e6ac9d	backend/utils/adt/varlena.c:3129
pg_catalog.replace(pg_catalog.text,pg_catalog.text,pg_catalog.text)	replace_text	internal	b7423d62177e73aa6cb89eb72bb00ea1802aee89c4b9213fc8aca26de9ef2d81	221db846b7eedbae9f8ee31e1842d2eb5a5af20b80757e86a0b2d8cee8d936ed	backend/utils/adt/varlena.c:4261
pg_catalog.split_part(pg_catalog.text,pg_catalog.text,pg_catalog.int4)	split_part	internal	09178820cd176090a9196a6f1f0bc225d0e450c00111dccf8a4b2e5fe709b013	049e0acd128f1db26d9cb7b4d24afd4c3433500bbef47185b0f616c64e15c6b3	backend/utils/adt/varlena.c:4633
pg_catalog.regexp_replace(pg_catalog.text,pg_catalog.text,pg_catalog.text)	textregexreplace_noopt	internal	8844bae87b8b04e0954ec784f1e2923fcff5dba8145dc56b97aeb3e78b9f209c	aac7d069e1fd27e21646712e937cbce2314a98b286f2b015e165b88aa19643f1	backend/utils/adt/regexp.c:642
pg_catalog.regexp_replace(pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.text)	textregexreplace	internal	114665b510e1260cf329075966bcf5a83bb8285b67b442a7adf066b175d708b4	aba8d478080730bdafd0ddb33765ea4299f26dec0d7015a4a1a475ec499a6e99	backend/utils/adt/regexp.c:658
pg_catalog.md5(pg_catalog.text)	md5_text	internal	9d14fdfdae2dca08fc56976f47ff8ce05d9b5dba940190faff6c3c132ac4ad2f	e7fcff17cdcfd435bbb1a2c9ffb5f9b876a327f0d423aaf09650072881098ded	backend/utils/adt/cryptohashfuncs.c:34
pg_catalog.md5(pg_catalog.bytea)	md5_bytea	internal	a85f5f064aad78b8df27d4abc15368575bd2e10e6263f1af0b20941c004182cf	c3855416b8f4b0651908543f48fe554b56f4a7a2780cdce07843ff4578ba5787	backend/utils/adt/cryptohashfuncs.c:59
pg_catalog.booland_statefunc(pg_catalog.bool,pg_catalog.bool)	booland_statefunc	internal	0dce9c8bd5e4287766aaba6549c61dd2c94a8d1880ac5c6d9a453142d5950365	9a7ad7a151058dc46125cf64c6daa6135ae83b98a365a5f092cb14f11d2df70c	-
pg_catalog.boolor_statefunc(pg_catalog.bool,pg_catalog.bool)	boolor_statefunc	internal	1bc5a031851115e7f3e22fd67a97b9d0ccfc0744f74608b4b7dffba9abda0bf1	9a7ad7a151058dc46125cf64c6daa6135ae83b98a365a5f092cb14f11d2df70c	-
pg_catalog.regexp_matches(pg_catalog.text,pg_catalog.text)	regexp_matches_no_flags	internal	3f377670f67a4fee2de0ebc99b03dc7bf9547bc7982d6694d97dec0e222beecb	e682024e0d5d1f8edb4545460501029c16b564cee21100ace47345c4b20ee1e3	-
pg_catalog.regexp_matches(pg_catalog.text,pg_catalog.text,pg_catalog.text)	regexp_matches	internal	e19f0a4c651c8a23a4f75daeb231d0d427140396be24f5e66ae9c64573cf1556	19b01159d225dbc1192878b91b239584650eb9585b67bc1c77fcd6b2eda067f5	backend/utils/adt/regexp.c:1413
pg_catalog.int8inc_any(pg_catalog.int8,pg_catalog.any)	int8inc_any	internal	d4263981ce0b74b2c0a21a4f1ec15a29938f97602e2fc5d918f70043dab8a2b8	3f2efc532b7638006f01901fea627bdc6e9883a843cc9d525073f0f818bf0c08	-
pg_catalog.left(pg_catalog.text,pg_catalog.int4)	text_left	internal	448d01f444e8210670fd01059c938511ab38b6de4da30440f34c481029472bbc	8d511e1eb7bf2275167d4e35afddec6ee409f4393708de40bc80c4e240e824eb	backend/utils/adt/varlena.c:5806
pg_catalog.right(pg_catalog.text,pg_catalog.int4)	text_right	internal	3e5e9e0e1046506a022d443cd7f1472b0359d1145fdb69985e369331f34e2e5d	8d511e1eb7bf2275167d4e35afddec6ee409f4393708de40bc80c4e240e824eb	-
pg_catalog.regexp_match(pg_catalog.text,pg_catalog.text)	regexp_match_no_flags	internal	1d0bfc00ece0f28d315bf093bf9f6577b5d9c6ff1dec61b068c55aa648ee63db	3a7fbb17ddb4679a24003e7e9d1c4af9e0a1d153c05d039617c366bb0d7d1601	backend/utils/adt/regexp.c:1403
pg_catalog.regexp_match(pg_catalog.text,pg_catalog.text,pg_catalog.text)	regexp_match	internal	978387405ac1079bf27c688adeb363bca0c2a128e1d791c93573f4e2e89f669d	0574f5b2aac40fa828c3db86eaba937ee42399d23416336178621a9472e5ce80	backend/utils/adt/regexp.c:1367
pg_catalog.sha256(pg_catalog.bytea)	sha256_bytea	internal	c1f5ee49e4f529d103f3cd9fbf9d575196208b278e388f4c196101c7587afc29	ec1c5c746bc1be4e3759f102114b3d892145d25b5b92dc5c7f0aca8da514877e	backend/utils/adt/cryptohashfuncs.c:148
pg_catalog.string_agg_transfn(pg_catalog.internal,pg_catalog.text,pg_catalog.text)	string_agg_transfn	internal	7e5695a67e8c538845c79c36c510a4527bbe88ffd9ec8b438ed8b2b4ce8ce0ae	93475e93efe8ded7e5ec1268eea8ae3f6c8645317a4109d0ed698136214e1bec	-
pg_catalog.string_agg_finalfn(pg_catalog.internal)	string_agg_finalfn	internal	da71d8327462c6bd65a7d5de59ac31adefc6b2ec89580c1e2a1480486ae706a5	d5c88c263966a750f3d36730b6cf00c967eb14c7085f41600b36f81bf60f1bb8	-
pg_catalog.int8dec(pg_catalog.int8)	int8dec	internal	f7cd73a0428dcf9f88ec41d51bcd57aacf2f0f9ec512667fedc7654c60e45538	71c1f0804ec9ee32c8769e5a8635825705e66a026a8b8765ec492f45fabae4cf	-
pg_catalog.int8dec_any(pg_catalog.int8,pg_catalog.any)	int8dec_any	internal	7df1ac1e9b2b4a63f94b8495d53f56afef818a15afb23068db4616e5f8c2852c	3f2efc532b7638006f01901fea627bdc6e9883a843cc9d525073f0f818bf0c08	-
pg_catalog.regexp_replace(pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.int4,pg_catalog.int4,pg_catalog.text)	textregexreplace_extended	internal	13dfa8ae5fcab3a78c103f7583947dd3f450a1415e82b7f0b5dd9d9b02308835	ab84fdfa01b925055c93c8992d66590e1be0bbe1a16388f2ffbaef93359560c4	backend/utils/adt/regexp.c:700
pg_catalog.regexp_replace(pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.int4,pg_catalog.int4)	textregexreplace_extended_no_flags	internal	05c6880e01435799d51633d14c26c68312a75157d39368ecdcab6c715c7afc56	afd0fd343c6c8cfc2467e65fe8c523cd2eafc9fd6470afc8ed7711f819ff11af	backend/utils/adt/regexp.c:752
pg_catalog.regexp_replace(pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.int4)	textregexreplace_extended_no_n	internal	ef496fa86ed19239a3b26e734e99cd5cef9ae00f174ab3d4785f7fe12e3e8367	2dd8a96d62fb9b1c6c73051d08cb762b7ce214301541078e2af28f6814893b5d	backend/utils/adt/regexp.c:745
pg_catalog.string_agg_combine(pg_catalog.internal,pg_catalog.internal)	string_agg_combine	internal	6434184503c912a291c03f504aa9d6d75497c28c3d6615de38fc637fd254b103	2c1b14d53f1371fc4df84ed090cb7b773ab6313049fd14f5db772e919b5d7548	-
pg_catalog.string_agg_serialize(pg_catalog.internal)	string_agg_serialize	internal	e353387ee074a024ad90857b149ead40685cdbc7aa12b836db6546ebaa084204	642ecd5578c72871b98e52b15ce699deb0524dde110ca120e0bb3482d1e95b36	-
pg_catalog.string_agg_deserialize(pg_catalog.bytea,pg_catalog.internal)	string_agg_deserialize	internal	d46404f9b2ceebc358881945ff63a0e077e756206b0477740a9111c989b935c3	742be95d48eddfd02e763572a303083b0b83bbe7e54b8fbf9eb2aca12ba6e36f	-
`

const applyLayoutPolymorphicIdentities = `
pg_catalog.byteaout(pg_catalog.bytea)	byteaout	internal	0b88eddd31e197ab03530d9dd1600a42a07e1d2dd94b7001666742f35b853d2a	79ffdd75f4ae4505da877365c73e4fb557b44f6f03224f55e3cf165c63920b7f	-
pg_catalog.namein(pg_catalog.cstring)	namein	internal	4224ec9e8e0344a010f54f48287ca4b896929bd7bfa56047c92c7ced71544e9f	64d31932acd3a166925dadd64b59590e2703af69c3317e1547ee470b76c175b3	-
pg_catalog.nameout(pg_catalog.name)	nameout	internal	a0e3d63e7b9ab4b6cd94eb56d1cccd1fb858d4da24d184fc6a1e2c40decabbc4	99dba2e6aff14f4620c23fea03470d18d4d1c6e11fd1544fe07286e3e476b1ee	-
pg_catalog.int2in(pg_catalog.cstring)	int2in	internal	d3a895d1f4316a7e5522fc7cf2399296aced8b306e064082c5aec5adc0b7d9ed	2db7f717beb2dbc48236f13e5236ab7e56d673343db47bfa993a04c51866c8b8	-
pg_catalog.int2out(pg_catalog.int2)	int2out	internal	815617ec17178be6871fc40f736a555955d37e2584e09066aee12907752dff58	496d316d2bf93d48cdca4269479f8770765ba719bb7939d3ab8777a33f22c590	-
pg_catalog.int4in(pg_catalog.cstring)	int4in	internal	22847e612949a149d1ab17a751adb24dd17e19985aacea85f55b69f5bc21b75c	0ae5b3cb01646feb123a2e2defc97edfd1f9f4b42848876149d5eee4befd5ffa	-
pg_catalog.int4out(pg_catalog.int4)	int4out	internal	4857f092ee1f75b34be8802cfea4ac9e7eb2104d5ac21eb86ac392dfc1c69e31	f74e74cee695ee8651f37599b4c6eca790f0b7cfb6fdebda6f45283ce35b5921	-
pg_catalog.textin(pg_catalog.cstring)	textin	internal	d5c4749aaccb566ec2c4dc3d3f76dc8a6ad9570655179289110f09dbbd158fcf	a8cd0b919f4166f2671899dd4df7caef9fe594aeebeab8e3d6449f06b6b85c4c	-
pg_catalog.textout(pg_catalog.text)	textout	internal	0c11527480620e7ca48ee5dadd835c141014bf6a5cc9f08369c37759b4801e3e	5ef52285eeb1a59ebbaa7b6b5b52c16e3c905d4d3221a44647eb652f1994b484	-
pg_catalog.xidin(pg_catalog.cstring)	xidin	internal	2f0ae9634e7253b457c0a20f5d44ed21c0e0fabcc44d4587af4d239138ca8beb	061a014fecbcaa75012ad105f1ef205c3b2a86d5abc09b85c8d57aea288d953c	-
pg_catalog.xidout(pg_catalog.xid)	xidout	internal	45534445d4b04848330bae8b08918aebf4166e32578fbf7bbdd898f9068f46e9	47b2c96b3c68f671058eca8ff2995001d286f97defb71a7efb37fc192e05ffd6	-
pg_catalog.oideq(pg_catalog.oid,pg_catalog.oid)	oideq	internal	4a86fcd1e1896ce8d9c12e81665927d80f1e8a72497113b9e3541c884ebeab84	f53a2e0fdd4562102ee42189aff8cf3715c8ad26824ee13cd33209e0d454f7d5	backend/utils/adt/oid.c:301
pg_catalog.oidne(pg_catalog.oid,pg_catalog.oid)	oidne	internal	161f384971f7d380f2cb7d5cd988fc436d7e30487ba60123febf3e7f3ded5cef	f53a2e0fdd4562102ee42189aff8cf3715c8ad26824ee13cd33209e0d454f7d5	backend/utils/adt/oid.c:310
pg_catalog.json_in(pg_catalog.cstring)	json_in	internal	4687acdadc1f5dee78b57b215717738bfc4a0bba272033de03688a7cf9575472	b2901b6c6f5d0f9decd741ef1764b2e5de71603e0563d57adaf2d8838efac9b0	-
pg_catalog.json_out(pg_catalog.json)	json_out	internal	e23f204d32a838b7e87115ade6f3e5015565ede2116f3fed3f2e6ff1ca297770	ee7310bc687a7f06f300323d68771f3289c38618ded7faaf0da9e044ebd2eb2c	-
pg_catalog.array_append(pg_catalog.anycompatiblearray,pg_catalog.anycompatible)	array_append	internal	3fa61334d48c29fd9cf52f74d146ce6ffb0bc32527209ca32d09fb7bff1eeee2	261074e77bcc765d33fb327e09e5e32e046fa53c530fc29a9d20ab589275601d	backend/utils/adt/array_userfuncs.c:140
pg_catalog.array_cat(pg_catalog.anycompatiblearray,pg_catalog.anycompatiblearray)	array_cat	internal	ffcb799adc99e1df09c648be8103ee86a0aaab770f614a963eb4fe28a24c373b	fdf455c38cd31d04ae7fb6e830a2ec6104421520f22394b934cdb0ef0baa8e0e	backend/utils/adt/array_userfuncs.c:317
pg_catalog.array_to_string(pg_catalog.anyarray,pg_catalog.text,pg_catalog.text)	array_to_text_null	internal	6399d51b97ececb98b134722bbd7bd945cbbf8cccd10fe587747299a192413db	9d209a28d93a67d2e6169526febda982322905cf1813795b3f870b9d3db8f634	backend/utils/adt/varlena.c:5050
pg_catalog.array_ne(pg_catalog.anyarray,pg_catalog.anyarray)	array_ne	internal	577078cf2a01ceb8a6409aea2fe3bdf607e70aa0615eee98c615890e6d85b350	7c7b3824a1bc837f259b4ca388e5cd316a44c92c06e0ab037ad585c1460b628d	backend/utils/adt/arrayfuncs.c:3977
pg_catalog.array_lt(pg_catalog.anyarray,pg_catalog.anyarray)	array_lt	internal	99709a9f8cd16026cea70932ed67e18fbb21aafedce7e86ce57fdbe2988d4fe8	7c7b3824a1bc837f259b4ca388e5cd316a44c92c06e0ab037ad585c1460b628d	backend/utils/adt/arrayfuncs.c:3983
pg_catalog.array_gt(pg_catalog.anyarray,pg_catalog.anyarray)	array_gt	internal	c2369aa6a6baa30afcc2a30c7c4b08a479bd950c8cd5e3b3d64430299ea54ae8	7c7b3824a1bc837f259b4ca388e5cd316a44c92c06e0ab037ad585c1460b628d	backend/utils/adt/arrayfuncs.c:3989
pg_catalog.array_le(pg_catalog.anyarray,pg_catalog.anyarray)	array_le	internal	a782766e92af12b1f333b9b3d70201b62c27c27bfead3408bca394d428e84854	7c7b3824a1bc837f259b4ca388e5cd316a44c92c06e0ab037ad585c1460b628d	backend/utils/adt/arrayfuncs.c:3995
pg_catalog.array_to_string(pg_catalog.anyarray,pg_catalog.text)	array_to_text	internal	6058f8274898f86d0ea477d73837b94e33974fc83d15686935b805b93f2411fd	8f3300c2b32a273744850755d598e382b5ed73e1f128f9c604449e3b3bf19d94	backend/utils/adt/varlena.c:5034
pg_catalog.array_ge(pg_catalog.anyarray,pg_catalog.anyarray)	array_ge	internal	aeedd3ff66ac7f831f119e67a16a5046b43de9cbd615829a31b1c3167a8f7aa3	7c7b3824a1bc837f259b4ca388e5cd316a44c92c06e0ab037ad585c1460b628d	backend/utils/adt/arrayfuncs.c:4001
pg_catalog.num_nulls(pg_catalog.any)	pg_num_nulls	internal	fb94ad2e8e70bf2060c9f8a9913f54bb57fe76ff30c89bfbdc8190feef75b814	1aabbb7821486bd72d33d96a156619296cca48c47af52cba3e17627d3e3066fa	backend/utils/adt/misc.c:162
pg_catalog.num_nonnulls(pg_catalog.any)	pg_num_nonnulls	internal	bfece09042c208d5bd8ff6a63219322a275ab5ac5436859444850c789f3b67ce	1aabbb7821486bd72d33d96a156619296cca48c47af52cba3e17627d3e3066fa	backend/utils/adt/misc.c:178
pg_catalog.int8in(pg_catalog.cstring)	int8in	internal	8822d77c072c315f5fa029db8b55f2231e944dec25dcba4e2de4a0209fc1fa12	ffdf391e926c88ade7b486182dc48545b798919dd100f5614aba752b8574480b	-
pg_catalog.int8out(pg_catalog.int8)	int8out	internal	62fe94b27bb0aadbf6c4d91e558230e3aa92462e8a0cb1f0e7bff03923d7309d	b00aeda43989fd36d8ba4fee2552fdf6d6f197109a052e1201f1e6fb67c4988f	-
pg_catalog.oidlt(pg_catalog.oid,pg_catalog.oid)	oidlt	internal	06d7fc6609313a87d1e07f69714edb15c496172506a8ba432b36993e093f99ec	f53a2e0fdd4562102ee42189aff8cf3715c8ad26824ee13cd33209e0d454f7d5	backend/utils/adt/oid.c:319
pg_catalog.oidle(pg_catalog.oid,pg_catalog.oid)	oidle	internal	0fe637d8dab8cbf19d52f841782b8b1e6da6380401b08812f95960564ea14c29	f53a2e0fdd4562102ee42189aff8cf3715c8ad26824ee13cd33209e0d454f7d5	backend/utils/adt/oid.c:328
pg_catalog.array_eq(pg_catalog.anyarray,pg_catalog.anyarray)	array_eq	internal	8357caa9a6df8ca3d6c4e05e6f32ec955c47cd82d8b49c6c90a7dd997d4faef1	7c7b3824a1bc837f259b4ca388e5cd316a44c92c06e0ab037ad585c1460b628d	backend/utils/adt/arrayfuncs.c:3848
pg_catalog.array_in(pg_catalog.cstring,pg_catalog.oid,pg_catalog.int4)	array_in	internal	11ce11dfb26b5de6acbfaf9fb609fcf406a865acb79e399ec618d2ec1a327a7b	1257b6192ab205971f10465ebf3160cc209af54d41d888c17191bf53630dd4e2	-
pg_catalog.array_out(pg_catalog.anyarray)	array_out	internal	1692571fd1da706b4e694e4cc1a3880d9f5aa91fc195367c58970c221777f682	a6bdf4157c617946538fe6a421c77896d849cd0570ddef85fe4507eadb8d7216	-
pg_catalog.array_fill(pg_catalog.anyelement,pg_catalog._int4)	array_fill	internal	079f882770dc71c12bc117db0c1bbee1f585cce9abe54574611433587d1e46aa	288c606cb4bf77a63e701840754a9faaf10942fe842da9cccf509490afed2786	backend/utils/adt/arrayfuncs.c:6074
pg_catalog.boolin(pg_catalog.cstring)	boolin	internal	49af934689fff99fbd0b12ef3ca58759e0cd9b0a635d249d4e987fa477fb4f87	f8fb97311dc4fa63c60e9428149709ab8d394119eccadc4f3d1f2d83b9e29e90	-
pg_catalog.boolout(pg_catalog.bool)	boolout	internal	ccc76723120c5af1f93054b9f01a0f54e0e12b36661d3d44206a1fd810d6ad0a	d4daed3bb63bc0a09ac3b3a6da215b350a0565ed1e05e543c54132268864966f	-
pg_catalog.byteain(pg_catalog.cstring)	byteain	internal	3849d5ed43ca94fb9aa0fddf9d5b1cb02a30df8eecf79e8446b5f531bb325644	b6f106802db58634db65ebbb88b7c57d077f308cbc84bc51166ffbbb158d9c58	-
pg_catalog.oidgt(pg_catalog.oid,pg_catalog.oid)	oidgt	internal	68764deacff515c4e68bc04a9047dc257250013201339804bd2f7130a417f063	f53a2e0fdd4562102ee42189aff8cf3715c8ad26824ee13cd33209e0d454f7d5	backend/utils/adt/oid.c:346
pg_catalog.oidge(pg_catalog.oid,pg_catalog.oid)	oidge	internal	65502e3d7e25c69d2c4d72f1f50526aa238b4405fd80ec937adf7d136cdab8b3	f53a2e0fdd4562102ee42189aff8cf3715c8ad26824ee13cd33209e0d454f7d5	backend/utils/adt/oid.c:337
pg_catalog.oidin(pg_catalog.cstring)	oidin	internal	224ad67e0e981dc9087629ceb0b5ef18b4c520ebe3355e80920581483741e85b	d213fa69703b863e039f00a3757788578ea8f205e5eaf7b5ea9881d575b7171c	-
pg_catalog.oidout(pg_catalog.oid)	oidout	internal	4f25d1d256e704fd073bd1e5e17927efa738e9f8b724bdd01035ddf7ad385771	f89bb8b8af690ec961dae940442059c192b1e787840539d9959c959533cfa8e5	-
pg_catalog.oidlarger(pg_catalog.oid,pg_catalog.oid)	oidlarger	internal	246a60bd1bc8076c0bf2d04ed2a3085e382dcc33fa68520ea73f6175664f89d4	f043e9dd39304e428b7fdd2924d06ed0285a77c95ea73bdbbc52ba1d9a520aa5	-
pg_catalog.oidsmaller(pg_catalog.oid,pg_catalog.oid)	oidsmaller	internal	d448195843a3fa5236d16f5232ebabb4ba17962546723664b3b0b0c332a4a9b7	f043e9dd39304e428b7fdd2924d06ed0285a77c95ea73bdbbc52ba1d9a520aa5	-
pg_catalog.array_length(pg_catalog.anyarray,pg_catalog.int4)	array_length	internal	675a66c152131d115a65429bac4ab35c780a4fea6a61cff754b41d64be32c7d1	42fcedfe442856ed5d38be2e96e44834d0d9157a8939a3fd5f9fcbdde3dd99b0	backend/utils/adt/arrayfuncs.c:1763
pg_catalog.regtypein(pg_catalog.cstring)	regtypein	internal	b47f80410b76e08de5b7569592a5b6c1f07b09971f75e96633f59308e44c0914	b37de5edbf7ac84b0a834c083917969ffb36321a26529782a7cd4ced12269d77	-
pg_catalog.regtypeout(pg_catalog.regtype)	regtypeout	internal	aebae46c0e84e503cc5bcc33d75f085dc10b0710e33a5320672a4c4e5ea2db97	0b422433ae91cc28c1ce48748faf0143d1fe823913f691ab62da6ad2d8eb85d8	-
pg_catalog.record_in(pg_catalog.cstring,pg_catalog.oid,pg_catalog.int4)	record_in	internal	3b1b6ffc10916ce5927a0961a588f0eb302f35adb98656768e0a60aeb65c6ae3	1b966248afa834e44d2220f11c1560b0247931c5af8689d6f02bf4ca551cbce9	-
pg_catalog.record_out(pg_catalog.record)	record_out	internal	4a97c6ae7ed33df14b9d41d1e7397de68aa1a066f4e8df5a230bfd7d5654b51f	b9d0d3e5084d72be59706d3d5d86e23ff2cec400e3d82a7be713c29070552ff8	-
pg_catalog.unnest(pg_catalog.anyarray)	array_unnest	internal	20d00a74a8e5c18a818d4f7dfdc14c06daecba7fdbe9ec61df7db6df568ccc56	2a38c7c3e18eccd00a5ed465874cdb3d35e0fe413df9269fa645e48bcf3bb6b7	backend/utils/adt/arrayfuncs.c:6295
pg_catalog.array_agg_transfn(pg_catalog.internal,pg_catalog.anynonarray)	array_agg_transfn	internal	49e23da9fa5c0f39d45ae4f18382f30ab9447d64ccb5a9fc0c0a36c613204aa4	784f1e72ea284e11f564a9695b0ea8bb64e4db239f9da31679c381e5b841c94b	-
pg_catalog.array_agg_finalfn(pg_catalog.internal,pg_catalog.anynonarray)	array_agg_finalfn	internal	105f22cc6b463d44b2de58e210d062218c2a1eaf3fcdec0efed61eb4a95a0371	c1510e151928facf0ee1d35c1b43cd79482fb3a474553466be3ca96009464327	-
pg_catalog.array_recv(pg_catalog.internal,pg_catalog.oid,pg_catalog.int4)	array_recv	internal	251cc8704a18d4e824936e9167a65f9474deda7120b49eaf34852aa2bb38bd1b	85e2a219964cc3551b0579383b956da23ed99cb4fa9e9438e4e904df9d869ed7	-
pg_catalog.array_send(pg_catalog.anyarray)	array_send	internal	2f451202848fd484dc404247db1e878894d314ea6409a5219b598e074af7b471	00a68966aba4c7b94414d1126089fdb233d086edaa2754ad1dc5be9280cbca02	-
pg_catalog.record_recv(pg_catalog.internal,pg_catalog.oid,pg_catalog.int4)	record_recv	internal	075b68f1325393333ba69522eb03851a394cfcf75e24724bb6317594f4cccb5b	18e51409c476076d346ce2a0ed3e23d49a5c75ca8db94711de3b4ae1266ac3db	-
pg_catalog.record_send(pg_catalog.record)	record_send	internal	ae9e94beccff2bc10afeddf18cce6205c18346c39398cd5159e27194cea94ddd	d73abec5e03cd89958f8377ac9d9b4b9ea8e5d15a4705923b63cdc9d8f19fcd3	-
pg_catalog.regtyperecv(pg_catalog.internal)	regtyperecv	internal	364a3b407a7b6dabae35f33539df09c3ed750ef481afe4203e4f4f9f1261982f	9c882bbd1ccecaaa76486e417ba0d80a5ea67b26e4682713929f218c8a326ccd	-
pg_catalog.regtypesend(pg_catalog.regtype)	regtypesend	internal	898a8f9f184319762fea486e641b6402c1b5aaa5e42c08e5d1c4c4b8f14bcd94	410048e1d62aa27cc3cc9996d280b7f6bc61bb87672e82d8e13883c0b5e2ad4a	-
pg_catalog.arrayoverlap(pg_catalog.anyarray,pg_catalog.anyarray)	arrayoverlap	internal	4665a6c71161ab26b89dd84339254e2f505d021edbb208fb3c9957be6f5a2fac	7c7b3824a1bc837f259b4ca388e5cd316a44c92c06e0ab037ad585c1460b628d	-
pg_catalog.arraycontains(pg_catalog.anyarray,pg_catalog.anyarray)	arraycontains	internal	c7543dd6635e57c390aab45b6caa70f1df36057ded6fca851e9ce80aadb7a9d8	7c7b3824a1bc837f259b4ca388e5cd316a44c92c06e0ab037ad585c1460b628d	-
pg_catalog.arraycontained(pg_catalog.anyarray,pg_catalog.anyarray)	arraycontained	internal	36a7cf0546263fe7fc05d831664d995dfa57d7b3f6b6eba0f8dc5cfc0bafb91f	7c7b3824a1bc837f259b4ca388e5cd316a44c92c06e0ab037ad585c1460b628d	backend/utils/adt/arrayfuncs.c:4594
pg_catalog.query_to_xml(pg_catalog.text,pg_catalog.bool,pg_catalog.bool,pg_catalog.text)	query_to_xml	internal	767eeeaca18f4ba7fab9ca7f932fa532f0160359cfb2a18d64688aefa525f6ec	de22484cc5771f86985e3a49f8db38ebdcb37d2b011b7d5baee2260775c02bd9	-
pg_catalog.uuid_in(pg_catalog.cstring)	uuid_in	internal	ddf3d52f0fbbc77edd4989f0e9fcc4d43e98ef17a4ec911408024e049405e7b1	be38947c3e65604f838f7ab636d95d28fe45fb1eec175bee8322a167c51f46bd	-
pg_catalog.uuid_out(pg_catalog.uuid)	uuid_out	internal	12a02f24298a254f481bb015f375240a462124acbd7df5eaa81f0756af240f65	d48f342794edb0dda543aeb843eaa7208f3716e2ca32be2575ef543a37237ac9	-
pg_catalog.text(pg_catalog.bool)	booltext	internal	028b8c6936a92ffa62eef0b1038344e9620ce00a5b1b918f51578e5687082235	6dd378a76920eef209b94eef620f97cfbaf3b6f89611cd60bdeba21447d0a3ad	-
pg_catalog.row_number()	window_row_number	internal	d40de5d9700f621e0ee7742bf761440d3fff17371a55ac2d505188706a1f5f2b	b3900f46edde992a998846add51a4189496b6cd66d411a1d97c99eda505a39e3	backend/utils/adt/windowfuncs.c:84
pg_catalog.lag(pg_catalog.anyelement)	window_lag	internal	a31713e86260f9e71831b44d0e6c02f27de8ee70674483baf54d72d4fda7dd27	3ffb34c51d722af900fb2afeddb7b485afdab14c87ba7596fdaeaa58a82cff41	backend/utils/adt/windowfuncs.c:580
pg_catalog.lag(pg_catalog.anyelement,pg_catalog.int4)	window_lag_with_offset	internal	1cc9ff91625651e7658c3395b5caedcc195e0f9eb8d8bbf09fcf31ff85be7dec	d41f274a78e64882ac31e66c38a1f3e45a8f2014a86aaa6426206700cdcf1cee	backend/utils/adt/windowfuncs.c:592
pg_catalog.lag(pg_catalog.anycompatible,pg_catalog.int4,pg_catalog.anycompatible)	window_lag_with_offset_and_default	internal	829e2371a8be280ea7ca2dfb14237539129568de00889bb372ad772c25d2758d	88b70c978f4f804222167e2ba627f60ea2a44d4f050a35cdcebbd26f8e291710	backend/utils/adt/windowfuncs.c:603
pg_catalog.row_to_json(pg_catalog.record)	row_to_json	internal	2ba17be7ed325ffc6bb1c8cbc123f8388652e406bbf3b51e5dfb41d0172eda51	bc0d7031b6a42579edb9c161dde43fa2eba1e093ecba6daf74da47cae4fbbf09	-
pg_catalog.row_to_json(pg_catalog.record,pg_catalog.bool)	row_to_json_pretty	internal	f126086653e866f57651d7d0c4b0f4c452e2d26bdfbd930cf2106376082f7bb5	024e840828b1f205e62396518490489917235a72ddda47104dd62924f516dc1e	-
pg_catalog.cardinality(pg_catalog.anyarray)	array_cardinality	internal	e873d0cfa6f2822fab2c575d97afcdf982b534803100450a0ab1af811a83a7e5	049295a7deb9b5cea032b9c2a4a566c5e418cefd49056317f443ac34677807f8	backend/utils/adt/arrayfuncs.c:1790
pg_catalog.json_build_object(pg_catalog.any)	json_build_object	internal	dd224956c78e358c02341a54877cb6351e51a6c0d23e35a5824b30ded5732dd7	6f8d85ca6217077dfd19b04ff7b2d6a3ac611955bd2008275ff2bb4efc384f3b	backend/utils/adt/json.c:1327
pg_catalog.json_build_object()	json_build_object_noargs	internal	0a0f180b52dfd3c3b26ce71d8d7defe79066f06243bededfc297cb8829a07b66	271d01f9ec53500b3bae27a6d8f464d12525aee1434be808f5c14da70a39d9e0	backend/utils/adt/json.c:1347
pg_catalog.jsonb_array_length(pg_catalog.jsonb)	jsonb_array_length	internal	1c187e3a5ac3ae360aa44c2d466b14cc120784e2a082723f1ef45ca9e923f6c2	c62a246c09d9421f265d70b832bd367b170bce58eb60182386acdc6c8e3aeb07	backend/utils/adt/jsonfuncs.c:1878
pg_catalog.jsonb_each(pg_catalog.jsonb)	jsonb_each	internal	4c54b035677e67f2b1ec65c32afecdf7efa2a2cd3ca4511a99957e144b0ca6d9	2c4271d862e1183539fd94df78ef1c8e20af6109d1aa01410fd91fb98e057239	backend/utils/adt/jsonfuncs.c:1956
pg_catalog.jsonb_populate_record(pg_catalog.anyelement,pg_catalog.jsonb)	jsonb_populate_record	internal	f0b7792a67e2d48d36ca6ab176369e939e15ee39cf77d8bb94ef0679f541c815	ba31324f54d800142efa18bd2f79c3c9c7760598ffeff7004c20c8c626f499c3	-
pg_catalog.jsonb_typeof(pg_catalog.jsonb)	jsonb_typeof	internal	1133a38b17f7488574d7173918602f1fb1b417275878110a39da195e3d098e63	634dd046e3daadae376c2ef758acdcd0170ef23516d5fa6def7cd0b9c0cd9a32	backend/utils/adt/jsonb.c:231
pg_catalog.jsonb_object_field_text(pg_catalog.jsonb,pg_catalog.text)	jsonb_object_field_text	internal	8b3bfe2db0f16b0aa36f2a9b533ef2167bb923087d58e05396c8b93adcf75682	96220be15f44321f88ae7d253c0d7df8811c1379960a8ef75c0fd4cad7f13199	backend/utils/adt/jsonfuncs.c:900
pg_catalog.jsonb_array_element(pg_catalog.jsonb,pg_catalog.int4)	jsonb_array_element	internal	aa88fea486037097568db3b629615a7c012e37243bc9cd4de9ef19c96fc68081	f02c46b99dc1aa1649650435b79583ccc98a0a19f7335a2285891ed6fe79bb49	backend/utils/adt/jsonfuncs.c:937
pg_catalog.jsonb_array_element_text(pg_catalog.jsonb,pg_catalog.int4)	jsonb_array_element_text	internal	a855d9a1f132694c5706833b53c71d7379e5b2b4682132af46f4d19a11d34e62	23665d860c9dc976909149a59ce4368ff079b0a63f071f06713ab63bf29752e0	backend/utils/adt/jsonfuncs.c:980
pg_catalog.jsonb_extract_path(pg_catalog.jsonb,pg_catalog._text)	jsonb_extract_path	internal	82dc84025bcdde9d2decda1f6601ea2ba0b6e9f5e30f2fa5d663dfeb7586565f	8e784055c0088682de3a97af65bb1d4bd8e03f044eb1168a4fd2cc121a4c26b7	-
pg_catalog.jsonb_array_elements(pg_catalog.jsonb)	jsonb_array_elements	internal	6f94a15251f3d2bbf5f330d494dd917e34e853e4520c27d4516d5c00dfad5afc	faa45294789c84570d90e5a6479bd306330292030006e71b6ae08d8610b8df30	backend/utils/adt/jsonfuncs.c:2208
pg_catalog.jsonb_agg_transfn(pg_catalog.internal,pg_catalog.anyelement)	jsonb_agg_transfn	internal	ed75ee85102a641eade5ad3d4e211d52c0620bc9389be49eb2aae86a30c053f0	79a8b449e1c0defc9e376387f13793a736185294eb22014b02f2647dc00d58f6	-
pg_catalog.jsonb_agg_finalfn(pg_catalog.internal)	jsonb_agg_finalfn	internal	592e82511e8357e2824068f4f9fa58a2c78c86b220973fb9232644de3e753999	0e6e151f48e1ce7344104b650b7f29985e2395b335c578496db000762b96a379	-
pg_catalog.jsonb_object_agg_transfn(pg_catalog.internal,pg_catalog.any,pg_catalog.any)	jsonb_object_agg_transfn	internal	25e7dbe50f5b9073ddf26d85e9754b7898c3d5c43a564a93dc0ca674a2cde085	ee76d745a2063c4d700bb2da46eb19bd2c33309a8d068e88e3d410d6c97262e5	-
pg_catalog.jsonb_object_agg_finalfn(pg_catalog.internal)	jsonb_object_agg_finalfn	internal	4f50fbdf787ec3ad929971129155449db65faade5b712cda1a77305cb2b624d3	0e6e151f48e1ce7344104b650b7f29985e2395b335c578496db000762b96a379	-
pg_catalog.jsonb_build_array(pg_catalog.any)	jsonb_build_array	internal	85d878f46c17d8c6bc8a3a5f31d1dee6cbb620e66ef3fbc2159b8839edae5339	f49f49fe6fd71b872d1bddb575952ff4a75f15a281a93a514d50170633404570	backend/utils/adt/jsonb.c:1248
pg_catalog.jsonb_build_array()	jsonb_build_array_noargs	internal	47d4cf9eb7741d2fa97b664d2a84c97d37531f870867b62614e2b6b44978c4c1	dec861f4fe255110ab2f70e421d8a81c879128730ddf404100b215ff9a6ac17f	backend/utils/adt/jsonb.c:1269
pg_catalog.jsonb_build_object(pg_catalog.any)	jsonb_build_object	internal	f88158c5e49171d16b355ea7fcc8717dbe2688ef6771b5fcf1e3169b261ad651	f49f49fe6fd71b872d1bddb575952ff4a75f15a281a93a514d50170633404570	backend/utils/adt/jsonb.c:1188
pg_catalog.jsonb_build_object()	jsonb_build_object_noargs	internal	9a4fb4de21ccb67ed4c7044d08726e294cc0bad57466d6ba5bd1e24ac700a4db	dec861f4fe255110ab2f70e421d8a81c879128730ddf404100b215ff9a6ac17f	backend/utils/adt/jsonb.c:1208
pg_catalog.array_position(pg_catalog.anycompatiblearray,pg_catalog.anycompatible)	array_position	internal	0092b109ee0b578f9f2af765d667339e7c080bf84acbead25160659901e17878	19f518b947a6b4b9a27a6de94707bb7047bd61305d069767d8d1b99097f961b4	backend/utils/adt/array_userfuncs.c:1317
pg_catalog.array_position(pg_catalog.anycompatiblearray,pg_catalog.anycompatible,pg_catalog.int4)	array_position_start	internal	d9fcdc2a46f7fefa9454b72346b4d41689ae214633addaf21aac65ebcacc627c	39af2cbcca473b055df99bd970492eecf08bf30979b84ae605cde3904b881dd6	backend/utils/adt/array_userfuncs.c:1323
pg_catalog.jsonb_concat(pg_catalog.jsonb,pg_catalog.jsonb)	jsonb_concat	internal	c43bae5e09e1bf4da560b059e91204d1d0994985d0c717a2b01715ff957ab273	747570cf80664001a3b995f8fd14be52e82d316d8997717a4fea2f2aa0d28857	backend/utils/adt/jsonfuncs.c:4652
pg_catalog.jsonb_delete(pg_catalog.jsonb,pg_catalog.text)	jsonb_delete	internal	7dd28480f72639bad98b602a7d2605dddec1061136c0df8173d0dec836b90454	7317d336ade50fe57c74998889de0673ad16cd6c4f7f8df128a36ddc1f771e3d	backend/utils/adt/jsonfuncs.c:4693
pg_catalog.jsonb_delete(pg_catalog.jsonb,pg_catalog.int4)	jsonb_delete_idx	internal	6b98912da53a08e5ab9dd79acde862d31f0de23a8031835a9c800f6360c271a9	9c54a70a8d831c236a4788a0fb192dc8dd3ddb099c53a0fd14bb011b5b8e524d	backend/utils/adt/jsonfuncs.c:4833
pg_catalog.jsonb_set(pg_catalog.jsonb,pg_catalog._text,pg_catalog.jsonb,pg_catalog.bool)	jsonb_set	internal	e223b59d6eb88830ea499d456eebd393455103d6663d9578efe8265cef3ba196	be9e862825f13ce0a106ab9d859eb822c2628d1adde958cb00d8e69b6f5cb7bc	backend/utils/adt/jsonfuncs.c:4897
pg_catalog.jsonb_delete(pg_catalog.jsonb,pg_catalog._text)	jsonb_delete_array	internal	7bfea322a8be5cb5e647780135da7f51e5fd78ffef6c8489877f83272183dbce	8e784055c0088682de3a97af65bb1d4bd8e03f044eb1168a4fd2cc121a4c26b7	backend/utils/adt/jsonfuncs.c:4746
pg_catalog.jsonb_array_elements_text(pg_catalog.jsonb)	jsonb_array_elements_text	internal	ae2b80fae0c3ef90bd6dace8e2cb56c7df3c46c24b91c15d7dc5179879d57be6	6ec5baf139336806ee0eaffe732a2127157a6b28eea065f79ac389f82ccf7511	backend/utils/adt/jsonfuncs.c:2214
pg_catalog.jsonb_object_field(pg_catalog.jsonb,pg_catalog.text)	jsonb_object_field	internal	0d1efdb2700e55bbb548b36842500a6d564e618523f00412b654c597ab32e589	a50b5012468a0330a636f53cd1586c2589eda84ab935c96346f4ef123794a399	backend/utils/adt/jsonfuncs.c:862
pg_catalog.to_regtype(pg_catalog.text)	to_regtype	internal	97e73be56c8eb7cffb0947b4c84def2af7421e4f940d9538b897de82f96d77f8	f5f67b3bc51683bfa38102bd9c6ea4f182fd3762c165fa7efc5384ed4b88e49e	-
pg_catalog.to_jsonb(pg_catalog.anyelement)	to_jsonb	internal	fb95a1e7545445d14b7b4fad656b7ca64ef2647b28639cb14d10c05094ff83e7	a45685c1cdb2685626dbbf28c4076311619751e0fecba7c5460d045ae21e526f	backend/utils/adt/jsonb.c:1099
pg_catalog.jsonb_out(pg_catalog.jsonb)	jsonb_out	internal	1df57baa08d31195d70174c051592573025966d4b56343393d641b2b9d56551b	334fc7eef61a1e4dc4ea389f405ce3ebb6392670ac843c1feb53d7f7a2fef18f	-
pg_catalog.jsonb_in(pg_catalog.cstring)	jsonb_in	internal	f7afc7d275691fc2639f21d2343b6ef2b7be5a3dc558a43398d9161d4bf749fb	96ca723205a423f79bd8ff1191f9503bbb5a7752525fa5194bb19cca8be0e78c	-
pg_catalog.jsonb_object_keys(pg_catalog.jsonb)	jsonb_object_keys	internal	2dc4dbdea60adf0b77e39c7f4b378c7ee719a772042e4e88e818342d739f581f	df4878735e427bbea93c9b3b1d2ab64bcbf987ae4c05bf6284cfe7383f07847a	backend/utils/adt/jsonfuncs.c:568
pg_catalog.jsonb_extract_path_text(pg_catalog.jsonb,pg_catalog._text)	jsonb_extract_path_text	internal	14255914785c45db351aef798265a1bc140b9c864e03d125278f733c824d2d81	868c00596722c789b5edd3e880a48b088e7991420818b01babdac7a016a7623d	backend/utils/adt/jsonfuncs.c:1494
pg_catalog.json_populate_record(pg_catalog.anyelement,pg_catalog.json,pg_catalog.bool)	json_populate_record	internal	f7e5ec1fa7a11b122cf94fa50a9f033d996482947648138ea96d0060be1391cd	b7a34332e52c2f7ba9de99e5941073424bd00bc19a495d180f3d8e15b901c1f1	-
pg_catalog.json_typeof(pg_catalog.json)	json_typeof	internal	0f64a5dbd7fd8c4554c4e74a772433fdfa554c70d4c0f3f12b1e393db0ed298e	32fd040c2481ffcd273375cb8bd9cd947a8ef30911514500bc8e10f7dd8433a4	backend/utils/adt/json.c:1883
pg_catalog.jsonb_path_exists(pg_catalog.jsonb,pg_catalog.jsonpath,pg_catalog.jsonb,pg_catalog.bool)	jsonb_path_exists	internal	4924de1e0418df78da45b9d31d28217fffb1f7aa3970d97210aae449161791c9	9a508b38885831347ce59633a1bf9e914320a70e5309f578f5c495c47d0cf63b	backend/utils/adt/jsonpath_exec.c:425
pg_catalog.jsonb_path_query_array(pg_catalog.jsonb,pg_catalog.jsonpath,pg_catalog.jsonb,pg_catalog.bool)	jsonb_path_query_array	internal	f33480cbb167d474971bf809087cbc7bd24ab7974d72d8ee4036b94d7f884a0b	3321181e17161fb6187172d64d933f7dc00c41e0b7246be51b2be6a13976fe94	backend/utils/adt/jsonpath_exec.c:605
pg_catalog.jsonb_ne(pg_catalog.jsonb,pg_catalog.jsonb)	jsonb_ne	internal	dcff151ffb60d919db15e3ba00a262132413e15d8f84822c0319ac362fc26489	964e35ca497331f5ccfd7d96740ffc3a36dd9e99f043181eb00283d52073bd06	backend/utils/adt/jsonb_op.c:149
pg_catalog.jsonb_lt(pg_catalog.jsonb,pg_catalog.jsonb)	jsonb_lt	internal	357a7b9453bc9deac17cb52cd0d58911af6369ba88bb36b6b43fbe3730d9706e	964e35ca497331f5ccfd7d96740ffc3a36dd9e99f043181eb00283d52073bd06	backend/utils/adt/jsonb_op.c:166
pg_catalog.jsonb_gt(pg_catalog.jsonb,pg_catalog.jsonb)	jsonb_gt	internal	d291e71fdeba2d67eb43bed640c95f6e6fb2bcd686644626ece2131fddf0327b	964e35ca497331f5ccfd7d96740ffc3a36dd9e99f043181eb00283d52073bd06	backend/utils/adt/jsonb_op.c:180
pg_catalog.jsonb_le(pg_catalog.jsonb,pg_catalog.jsonb)	jsonb_le	internal	32b43c4967eea550426ec5d4f9e19766770dfd292d123099957896b5476f6f42	964e35ca497331f5ccfd7d96740ffc3a36dd9e99f043181eb00283d52073bd06	backend/utils/adt/jsonb_op.c:194
pg_catalog.jsonb_ge(pg_catalog.jsonb,pg_catalog.jsonb)	jsonb_ge	internal	e9fd512c1e8c7af56fef903cf1a3825cbe7ca85de080a7a311187e95a98080d9	964e35ca497331f5ccfd7d96740ffc3a36dd9e99f043181eb00283d52073bd06	backend/utils/adt/jsonb_op.c:208
pg_catalog.jsonb_eq(pg_catalog.jsonb,pg_catalog.jsonb)	jsonb_eq	internal	e9c6fbe7f432e2d332e4013001d81127bd401f5a3c8c0fe7de25ccf3bacf4c40	964e35ca497331f5ccfd7d96740ffc3a36dd9e99f043181eb00283d52073bd06	backend/utils/adt/jsonb_op.c:222
pg_catalog.jsonb_contains(pg_catalog.jsonb,pg_catalog.jsonb)	jsonb_contains	internal	dbd29ed3c536100ee58e9813b86e38f30b9119e969828a6972832e09a279a3f0	964e35ca497331f5ccfd7d96740ffc3a36dd9e99f043181eb00283d52073bd06	backend/utils/adt/jsonb_op.c:112
pg_catalog.jsonb_exists(pg_catalog.jsonb,pg_catalog.text)	jsonb_exists	internal	91395067bbc9f23a077a6c948098b9830ef8a63388798ce47344173830632fec	1a97b63db78f889d20bda0c4adae0ece872507c920c9e3ad32f41e89c64e0097	backend/utils/adt/jsonb_op.c:21
pg_catalog.jsonb_exists_any(pg_catalog.jsonb,pg_catalog._text)	jsonb_exists_any	internal	f42ed08e380c1eee70b6dd922ad34c4d4789783f60dd907cd68b0debeb6aa1e1	157abc7fad5b4ff75bc6a17d800918c58f4bfb96a951b101e6e494267ca84bd8	backend/utils/adt/jsonb_op.c:46
pg_catalog.jsonb_exists_all(pg_catalog.jsonb,pg_catalog._text)	jsonb_exists_all	internal	6b638783c62e945ed74fe7cf5e60edce17f9decf24c4930a57c3630b2563125b	157abc7fad5b4ff75bc6a17d800918c58f4bfb96a951b101e6e494267ca84bd8	-
pg_catalog.jsonb_contained(pg_catalog.jsonb,pg_catalog.jsonb)	jsonb_contained	internal	cb7079607234307c084e0635d6cbddb741f72039e2c58e7cd10c10e2a4df4144	964e35ca497331f5ccfd7d96740ffc3a36dd9e99f043181eb00283d52073bd06	backend/utils/adt/jsonb_op.c:130
pg_catalog.xid8in(pg_catalog.cstring)	xid8in	internal	6ea10ec3f4eb946dac81436e440f57661bda99ee5a587e69ef43a984c11c67d7	37357a3f74af1e5683d30a444c700ef95ed000f6703d1cb0dbd2c8f750869558	-
pg_catalog.xid8out(pg_catalog.xid8)	xid8out	internal	b51eb7988507cdbf5fd36e04fdadf4b9f69946ce24214020ccf5a894a1759d2a	f5df3ce96e59bea915038862be24da20a693dec22bd37098d0ddf114bd32ce12	-
pg_catalog.jsonb_subscript_handler(pg_catalog.internal)	jsonb_subscript_handler	internal	4de0902b6a055fc2397ba281c175aa6178217227aae20bd49f40ba358fb876c1	20ec2cd69c700f078b28c713fae6300ade1fd7a4313bc96bc56f28c8be2c983d	-
pg_catalog.array_subscript_handler(pg_catalog.internal)	array_subscript_handler	internal	0b9b1421223821dbdb7595596ecda871a809ca5b09d15da5e5ead708ac75cb32	dc0abdab84a8ef71f21cb9b030887b92304708fa25aad4238fe087c61bf98989	-
pg_catalog.raw_array_subscript_handler(pg_catalog.internal)	raw_array_subscript_handler	internal	d548eacb416f380818c7d565d8f724e8876c73efe3a9814abe0b001d7a94b0d3	20ec2cd69c700f078b28c713fae6300ade1fd7a4313bc96bc56f28c8be2c983d	-
pg_catalog.pg_input_is_valid(pg_catalog.text,pg_catalog.text)	pg_input_is_valid	internal	726ee00c59dd19915d2a70d76b18c31843da4ecf1c10772cfc82e95402d9f92b	7258825571bd4fd97e37a44b24c7a06c3fcae4baf1113ae0287d0ec65b77f71a	backend/utils/adt/misc.c:696
pg_catalog.pg_input_error_info(pg_catalog.text,pg_catalog.text)	pg_input_error_info	internal	89f2cf4083b0ef72e2694e5b20ae01464963b0cd66655b1cb4da30baeae4d34e	6d3c4dcce802ed6dc27887b71635c4bf2361500336753fde434f331a62676a8e	-
pg_catalog.array_agg_combine(pg_catalog.internal,pg_catalog.internal)	array_agg_combine	internal	105f4f4368fe15abec34d120e532183f3adf723397a39f3b138805a3a7b29911	2c1b14d53f1371fc4df84ed090cb7b773ab6313049fd14f5db772e919b5d7548	-
pg_catalog.array_agg_serialize(pg_catalog.internal)	array_agg_serialize	internal	9c5ca8ac488e44c9cbbb31aebc96aedd8a6ba7f8c18bf7a28ae9e3cf14cf424f	642ecd5578c72871b98e52b15ce699deb0524dde110ca120e0bb3482d1e95b36	-
pg_catalog.array_agg_deserialize(pg_catalog.bytea,pg_catalog.internal)	array_agg_deserialize	internal	747d8e18b229fb029eeb8a010d6cc30616cbeaa3a2c2483199489913bef98b22	742be95d48eddfd02e763572a303083b0b83bbe7e54b8fbf9eb2aca12ba6e36f	-
pg_catalog.pg_column_toast_chunk_id(pg_catalog.any)	pg_column_toast_chunk_id	internal	9c6d78cc9111aa252c32ec22cf2839e68ace0aafe8ce353b361da71e23347582	7442c980a72ca63ce19b0acb7d48faa449e00ea635446cb0912fc7a0f2f662d9	backend/utils/adt/varlena.c:5382
pg_catalog.to_regtypemod(pg_catalog.text)	to_regtypemod	internal	2ab659d09a323237ebb214ce872d6feefc89c111ef7f27b0cc6e8944a75546ec	e3c59a47f6a35d06d191a4233c233bb40fcab458d061355f6ca826981e870ac0	-
`

const applyLayoutSupportIdentities = `
pg_catalog.string_to_array(pg_catalog.text,pg_catalog.text,pg_catalog.text)	text_to_array_null	internal	d2e58052b6d177c0969ed65a1baca6d0459b6875d0208e548ec9afebc1b44edd	0d00d9f4d8601e79bbbcc1fc15c05ac2bfc6dc33353fe585644509673a747603	backend/utils/adt/varlena.c:4805
pg_catalog.string_to_array(pg_catalog.text,pg_catalog.text)	text_to_array	internal	f21440fa6fb4fd75e38d04f26c1e8c122245614c9d81e3d85d1bf53dc8533f3d	426388c8f5e8b7479be0db9a55add6932cfc83a7812fc68108b5d049231cb56d	backend/utils/adt/varlena.c:4779
pg_catalog.hash_array(pg_catalog.anyarray)	hash_array	internal	11c9854ceddbcb5183856b5483b8f3760309413b3b4ba1551fce81bd0d7e7288	049295a7deb9b5cea032b9c2a4a566c5e418cefd49056317f443ac34677807f8	-
pg_catalog.hash_array_extended(pg_catalog.anyarray,pg_catalog.int8)	hash_array_extended	internal	0ff574be8cb7532c71d9183c1d5d7ee11cf8e503f91325dfd54d94c38036579e	27bfb647c470ee3cf21f34329375fb5d6a15e702efd762aefcc31fccc54b0cfb	-
pg_catalog.current_database()	current_database	internal	d802c2d22b41f8ed246c011959116b9e77e2f7600129b606b7582861791e556c	3b18f64608ef9a44ca2dc22ee77e7482077027c788ea4fbf7c7cb0dba86202ec	backend/utils/adt/misc.c:195
pg_catalog.timestamptz_eq(pg_catalog.timestamptz,pg_catalog.timestamptz)	timestamp_eq	internal	6a1353c534722d49b5e691b83ae0d9469a07216d0149dbb7b6dfeaa68cb04c97	dfcc4b2c0eb7b069161ce70f8eb04e1e57cadc4f4499466c915de5cf9dce63a8	backend/utils/adt/timestamp.c:2220
pg_catalog.timestamptz_ne(pg_catalog.timestamptz,pg_catalog.timestamptz)	timestamp_ne	internal	d6b85d09735ddd2149e8dadfaeed146227e6145712859051ba23e09c9aa3c2f8	dfcc4b2c0eb7b069161ce70f8eb04e1e57cadc4f4499466c915de5cf9dce63a8	backend/utils/adt/timestamp.c:2229
pg_catalog.timestamptz_lt(pg_catalog.timestamptz,pg_catalog.timestamptz)	timestamp_lt	internal	54c648862a9dfb7479dbd5f457dc82ccfedbc737640679725bd3039aae7a1c8a	dfcc4b2c0eb7b069161ce70f8eb04e1e57cadc4f4499466c915de5cf9dce63a8	backend/utils/adt/timestamp.c:2238
pg_catalog.timestamptz_le(pg_catalog.timestamptz,pg_catalog.timestamptz)	timestamp_le	internal	6c1fc6628a64aa9c68b4c7201288493dc6bcab3f2ec2e2490b1c59885713c399	dfcc4b2c0eb7b069161ce70f8eb04e1e57cadc4f4499466c915de5cf9dce63a8	backend/utils/adt/timestamp.c:2256
pg_catalog.timestamptz_ge(pg_catalog.timestamptz,pg_catalog.timestamptz)	timestamp_ge	internal	1589a088921f84cb56c78b957ed0fccae98c82f493528d6a0d9c29200bd8b5e0	dfcc4b2c0eb7b069161ce70f8eb04e1e57cadc4f4499466c915de5cf9dce63a8	backend/utils/adt/timestamp.c:2265
pg_catalog.timestamptz_gt(pg_catalog.timestamptz,pg_catalog.timestamptz)	timestamp_gt	internal	5e451f740d032f55879d5e5344cfb78f6f4e0720142cafdda29d2ca302912b60	dfcc4b2c0eb7b069161ce70f8eb04e1e57cadc4f4499466c915de5cf9dce63a8	backend/utils/adt/timestamp.c:2247
pg_catalog.timestamptz_pl_interval(pg_catalog.timestamptz,pg_catalog.interval)	timestamptz_pl_interval	internal	1efbfbc04bb65bb68bf44143d7994f2ffb77602229cec2b20c79d2c48377cf9d	8dd742d2d1b6d84f27252b6e45c4b30699b04de07a32782da62fafad43b165f0	backend/utils/adt/timestamp.c:3402
pg_catalog.timestamptz_mi_interval(pg_catalog.timestamptz,pg_catalog.interval)	timestamptz_mi_interval	internal	340318e19b9d9db5c457c03b158cfcef67ac466e3d8154b28dbdcf43b746cae2	8dd742d2d1b6d84f27252b6e45c4b30699b04de07a32782da62fafad43b165f0	backend/utils/adt/timestamp.c:3411
pg_catalog.timestamptz_smaller(pg_catalog.timestamptz,pg_catalog.timestamptz)	timestamp_smaller	internal	6fe84e602600df4b61751e85c4cf079e5b16f29825a16d7370093e4174bb2242	125d4eb8740e4b47eb642ef21f7b35bd94ecb2b93bb917b31a0f79d761555d37	-
pg_catalog.timestamptz_larger(pg_catalog.timestamptz,pg_catalog.timestamptz)	timestamp_larger	internal	cd64a7df228c2c805f210f923f7eda14933e6bf59bc8e331d0aa87055640ffdc	125d4eb8740e4b47eb642ef21f7b35bd94ecb2b93bb917b31a0f79d761555d37	-
pg_catalog.pg_char_to_encoding(pg_catalog.name)	PG_char_to_encoding	internal	8ccf969c6418f99b64fc6ebe7e420ea62cb581c02e5361781c8df2b8ce4a8ba1	23a3eef361cc2f0aa1bad7ff8debd55c3baba64ce11b90c87e62436423e4a86e	backend/utils/mb/mbutils.c:1411
pg_catalog.int84mi(pg_catalog.int8,pg_catalog.int4)	int84mi	internal	57c57dec3260eae19d119691692849b7754b39c88a73e9985ad761578f272eef	8ddebcd2c6f17f616a8ecf006ab30d7bc10868184bc90704f5e59f24b6f0e662	backend/utils/adt/int8.c:934
pg_catalog.now()	now	internal	ed5eb9a37e2d8231af3388319b941995f6dc8755c56043d0cc52b5fe405a87de	80a486a99e5c5d60927f2333e36987d2d6600f2861cb0cd365181460c13dd1ef	backend/utils/adt/timestamp.c:1609
pg_catalog.timestamptz_cmp(pg_catalog.timestamptz,pg_catalog.timestamptz)	timestamp_cmp	internal	3e85dd87565465be92e4e87532dc6b7a2e4d99127fdfc8527380c0f3082970eb	b65d9fbb1d5bd6d0d22ee2bfd2a00021e3b8372f39011b7ef5ddf3c9314cb64d	-
pg_catalog.nextval(pg_catalog.regclass)	nextval_oid	internal	db21712e72b47165971ceda49e2cf6a3a05e729f109585f8867024d0240d299e	494f736e7ba94b44e6e361ec858ba12d582a7ee7cae087a45327c9f3095fb780	backend/commands/sequence.c:627
pg_catalog.pg_encoding_to_char(pg_catalog.int4)	PG_encoding_to_char	internal	aa45c5e191c5d374813ab2f06fd4e049c06d21c79688f54614f2b4920b31eb1f	98501d633cdc776b35bacbe5fc131c5276ecca532bd78e87885204b6e1df9016	backend/utils/mb/mbutils.c:1419
pg_catalog.int4_avg_accum(pg_catalog._int8,pg_catalog.int4)	int4_avg_accum	internal	5eb65620bf1073c21e9ee04c19376bad1c5b816caccfa8fe6a7ccd73d3cc76b1	2c1152fed919edea5a737afe3c961aaeee410c6038010cdaf76bf386857a6fea	-
pg_catalog.timestamp_smaller(pg_catalog.timestamp,pg_catalog.timestamp)	timestamp_smaller	internal	6fe84e602600df4b61751e85c4cf079e5b16f29825a16d7370093e4174bb2242	445fd61bc01596ee1f08c42843f6097ca2256157ad0dff5e400fa429e28759d5	-
pg_catalog.timestamp_larger(pg_catalog.timestamp,pg_catalog.timestamp)	timestamp_larger	internal	cd64a7df228c2c805f210f923f7eda14933e6bf59bc8e331d0aa87055640ffdc	445fd61bc01596ee1f08c42843f6097ca2256157ad0dff5e400fa429e28759d5	-
pg_catalog.timestamp_cmp(pg_catalog.timestamp,pg_catalog.timestamp)	timestamp_cmp	internal	3e85dd87565465be92e4e87532dc6b7a2e4d99127fdfc8527380c0f3082970eb	c7332f7e0418c686e9eb4b658b70362ca0928b3d10b1e6e41e6f87da259d5e90	-
pg_catalog.timestamp_eq(pg_catalog.timestamp,pg_catalog.timestamp)	timestamp_eq	internal	6a1353c534722d49b5e691b83ae0d9469a07216d0149dbb7b6dfeaa68cb04c97	f3d7c25847fd4ebc4ad853c8e86bea9ad339cb7357d2bbee91fcf8231bd1544d	backend/utils/adt/timestamp.c:2220
pg_catalog.timestamp_ne(pg_catalog.timestamp,pg_catalog.timestamp)	timestamp_ne	internal	d6b85d09735ddd2149e8dadfaeed146227e6145712859051ba23e09c9aa3c2f8	f3d7c25847fd4ebc4ad853c8e86bea9ad339cb7357d2bbee91fcf8231bd1544d	backend/utils/adt/timestamp.c:2229
pg_catalog.timestamp_lt(pg_catalog.timestamp,pg_catalog.timestamp)	timestamp_lt	internal	54c648862a9dfb7479dbd5f457dc82ccfedbc737640679725bd3039aae7a1c8a	f3d7c25847fd4ebc4ad853c8e86bea9ad339cb7357d2bbee91fcf8231bd1544d	backend/utils/adt/timestamp.c:2238
pg_catalog.timestamp_le(pg_catalog.timestamp,pg_catalog.timestamp)	timestamp_le	internal	6c1fc6628a64aa9c68b4c7201288493dc6bcab3f2ec2e2490b1c59885713c399	f3d7c25847fd4ebc4ad853c8e86bea9ad339cb7357d2bbee91fcf8231bd1544d	backend/utils/adt/timestamp.c:2256
pg_catalog.timestamp_ge(pg_catalog.timestamp,pg_catalog.timestamp)	timestamp_ge	internal	1589a088921f84cb56c78b957ed0fccae98c82f493528d6a0d9c29200bd8b5e0	f3d7c25847fd4ebc4ad853c8e86bea9ad339cb7357d2bbee91fcf8231bd1544d	backend/utils/adt/timestamp.c:2265
pg_catalog.timestamp_gt(pg_catalog.timestamp,pg_catalog.timestamp)	timestamp_gt	internal	5e451f740d032f55879d5e5344cfb78f6f4e0720142cafdda29d2ca302912b60	f3d7c25847fd4ebc4ad853c8e86bea9ad339cb7357d2bbee91fcf8231bd1544d	backend/utils/adt/timestamp.c:2247
pg_catalog.current_setting(pg_catalog.text)	show_config_by_name	internal	9977a9615782b453226ebcb230942b1bd56500c690c20ce00c6d5c8fd925708b	a153925da4744e1f26119d96b7e0cfaeb6643107f0ee75fa914f687fd5be0707	backend/utils/misc/guc_funcs.c:807
pg_catalog.set_config(pg_catalog.text,pg_catalog.text,pg_catalog.bool)	set_config_by_name	internal	74a0b026539f6b79975d1a9ced7e674d15a4eb3b67994eb9398bcef0b7c2523b	2d78f408fdfff2c06e4783d95f7f922878eb5876ecb4aa9ed10784a6a68bc415	backend/utils/misc/guc_funcs.c:332
pg_catalog.transaction_timestamp()	now	internal	ed5eb9a37e2d8231af3388319b941995f6dc8755c56043d0cc52b5fe405a87de	80a486a99e5c5d60927f2333e36987d2d6600f2861cb0cd365181460c13dd1ef	-
pg_catalog.clock_timestamp()	clock_timestamp	internal	a59ae724e96588d28a8825cf3c2d70304e5fb5ef12865b14979d554ecd6c2a34	1e5323c950be05d5fd356cd5658208affd0baa7f8f67ea771017bea44a936e92	backend/utils/adt/timestamp.c:1621
pg_catalog.ginarrayextract(pg_catalog.anyarray,pg_catalog.internal,pg_catalog.internal)	ginarrayextract	internal	9e364fab5db66b167bb0f89dbf5f973b55f55d081e45ae033960c70acdfafa88	a7cbb9ec6d84ba7244e9b7d981ec14ec0b3e21d06eff9ec74dc50d9b156dfcac	-
pg_catalog.ginarrayconsistent(pg_catalog.internal,pg_catalog.int2,pg_catalog.anyarray,pg_catalog.int4,pg_catalog.internal,pg_catalog.internal,pg_catalog.internal,pg_catalog.internal)	ginarrayconsistent	internal	34c5e3bdf7004214859959445352d3d8c16ca47a7aa7925fc0e3f0bb041a5225	f5addb92c51197f657ad41ff9a5d3ebfb1ce75f870fff4dab0bc5e7b5134b438	-
pg_catalog.ginqueryarrayextract(pg_catalog.anyarray,pg_catalog.internal,pg_catalog.int2,pg_catalog.internal,pg_catalog.internal,pg_catalog.internal,pg_catalog.internal)	ginqueryarrayextract	internal	81ebcb06917c4625802d9bcbe06ab3941d340a7a63ddc83d91015f7d57ae0480	263bc31869685c994b9ec487c71523d7ee53c6c37d27bcbb2493f3b0656e0de3	-
pg_catalog.txid_current()	pg_current_xact_id	internal	80371d813b9ab845b215a597fc1a0856614caced1bdb5f1d1e8aa17fba2240ac	cd862f7cdfae281419b5a94de035927e191baaa393f7e5654692a93919cb6405	-
pg_catalog.uuid_eq(pg_catalog.uuid,pg_catalog.uuid)	uuid_eq	internal	7c343c3045c3fab7d8daee143b1c1b1b7cf335ceb3fef3afca9282abf11a9d55	ed5d5fa381800a817195a99614728688b1f6073a3d9e5ac1284955ce3ab2056a	backend/utils/adt/uuid.c:245
pg_catalog.pg_notify(pg_catalog.text,pg_catalog.text)	pg_notify	internal	5ef238f4a7a5148a5a3c37cac3f6a1106302045cd2f8a95ca77ab19a47aee1d7	e22915b248a40f1d382fb86d6bc9253db5705122a76877618b8513054777d6f2	backend/commands/async.c:556
pg_catalog.concat_ws(pg_catalog.text,pg_catalog.any)	text_concat_ws	internal	f08d62c4c1dfbf5d0d356498f5dd2b3f8bbfef62635036a091598582078af58c	0a5922d8152925f7f474554131da471d93dacff66d511372fcf0a860a3b50153	backend/utils/adt/varlena.c:5785
pg_catalog.pg_advisory_xact_lock(pg_catalog.int8)	pg_advisory_xact_lock_int8	internal	bc619d81732bd309484cd1d42b15c04159f7f370a4480411418b8d09d75c5b95	c88591f4ae0db919849109cb23e44d93b9609d3ad6dfde46a906b4be79eec7bc	backend/utils/adt/lockfuncs.c:649
pg_catalog.pg_advisory_xact_lock_shared(pg_catalog.int8)	pg_advisory_xact_lock_shared_int8	internal	429a634957f918e8198f5d96f209eb4a9a9650738c9841855ed7a334f99201a4	c88591f4ae0db919849109cb23e44d93b9609d3ad6dfde46a906b4be79eec7bc	backend/utils/adt/lockfuncs.c:682
pg_catalog.pg_try_advisory_xact_lock(pg_catalog.int8)	pg_try_advisory_xact_lock_int8	internal	3f7a7d8af4356c65fd23a7018dd2ae2439e593f3a1201cdf1a1dc1633be272ed	455ef6100199a921b5156c774d478d9dfd43b49c13f770583223afd72d1eca97	backend/utils/adt/lockfuncs.c:720
pg_catalog.pg_try_advisory_xact_lock_shared(pg_catalog.int8)	pg_try_advisory_xact_lock_shared_int8	internal	66a4d513546c0a0da4730e2504158892bd08d95ba9c88a065923094648dc05c9	455ef6100199a921b5156c774d478d9dfd43b49c13f770583223afd72d1eca97	backend/utils/adt/lockfuncs.c:759
pg_catalog.pg_advisory_xact_lock(pg_catalog.int4,pg_catalog.int4)	pg_advisory_xact_lock_int4	internal	f56620ec5b2f6deb02e0e87c9b4138d513374cc8106f87ac5efc98e5003e8812	94d0311e40f06f968d05cf675455a8f40c2de43edc2908b52fce98198edda5c2	backend/utils/adt/lockfuncs.c:832
pg_catalog.pg_advisory_xact_lock_shared(pg_catalog.int4,pg_catalog.int4)	pg_advisory_xact_lock_shared_int4	internal	f7fe6bc4cf0271d1238d5231403fecaa17b1c4079e29397a156fc880f8a55acb	94d0311e40f06f968d05cf675455a8f40c2de43edc2908b52fce98198edda5c2	backend/utils/adt/lockfuncs.c:867
pg_catalog.pg_try_advisory_xact_lock(pg_catalog.int4,pg_catalog.int4)	pg_try_advisory_xact_lock_int4	internal	c7ece348743b1584662e334b948483280a9a9cb097dcf67c05c810be8ce6d99a	91cf2459d67d2787dde1382001253870145746aa64e897e41a9386f4c36b3399	backend/utils/adt/lockfuncs.c:907
pg_catalog.pg_try_advisory_xact_lock_shared(pg_catalog.int4,pg_catalog.int4)	pg_try_advisory_xact_lock_shared_int4	internal	68159e3f8e55a5da99a6b1934b83f622563ba8b880aaf5928ae3a6d31b21b21d	91cf2459d67d2787dde1382001253870145746aa64e897e41a9386f4c36b3399	backend/utils/adt/lockfuncs.c:948
pg_catalog.current_setting(pg_catalog.text,pg_catalog.bool)	show_config_by_name_missing_ok	internal	51c7d03bc682c20f62b0c72ffcd6a86f932b1f83a4d2a5ad4a3b150e3b8b0c5f	e23620d81bfd8fa678bf177c97265666868b67b1753ae967dfe1e48c55ef7e06	backend/utils/misc/guc_funcs.c:825
pg_catalog.tsvector_to_array(pg_catalog.tsvector)	tsvector_to_array	internal	1bde87798fb2aa01223abaee3ab54f6580824db497946235cd46f673d2b42429	ffa046ca3c232c9140f5bf1e4e6282b21a02b27ba8b013dafd19dc6d8b19db8b	backend/utils/adt/tsvector_op.c:736
pg_catalog.txid_status(pg_catalog.int8)	pg_xact_status	internal	ab204ba69c4f3f390986856f6a22fbdc7b2bb4702a8b2fd7f18e8fc1d94891dd	c989598a1f938d2cdd1e40594171630c295d7f67a3bd07c852f1b6dd297ccd48	-
pg_catalog.gen_random_uuid()	gen_random_uuid	internal	4a323f9fad2b17460805d7ba601e0e0849e78542fd221df6e12ed0b625219fe0	bd20fab9696cf8bdee40bc318b571eacaeac93408e8eb0e206fec18757a6b91a	backend/utils/adt/uuid.c:545
pg_catalog.make_interval(pg_catalog.int4,pg_catalog.int4,pg_catalog.int4,pg_catalog.int4,pg_catalog.int4,pg_catalog.int4,pg_catalog.float8)	make_interval	internal	eeb02a8271a87eb70b0fcca13156434cd56ba8b9894bc6578f2761aeb5e2bbc8	ec3969631e6156beb5f30a016ccca15c2a2727a26bd3596142e744fa7c696792	backend/utils/adt/timestamp.c:1530
pg_catalog.format(pg_catalog.text,pg_catalog.any)	text_format	internal	55848498a003326d2f64856f8ceb14feea4718c087e174b98a65cdebcc63b6a9	0a5922d8152925f7f474554131da471d93dacff66d511372fcf0a860a3b50153	backend/utils/adt/varlena.c:5916
pg_catalog.format(pg_catalog.text)	text_format_nv	internal	47a44bc37c06103dc67d7ddcd6664d910e7ae0c3f12f50b707363a651100f7d2	beace1c59ccdc2c4905acf92d141345d59a42cc987a36ce0f253f68391c67345	backend/utils/adt/varlena.c:6420
pg_catalog.int4_avg_accum_inv(pg_catalog._int8,pg_catalog.int4)	int4_avg_accum_inv	internal	6c6be81f738900368d111541761855017a9aefe7b48d09b42906926cf9855c67	2c1152fed919edea5a737afe3c961aaeee410c6038010cdaf76bf386857a6fea	-
pg_catalog.int2int4_sum(pg_catalog._int8)	int2int4_sum	internal	e850f4680d29910d41619abd58b170d89cf1001d564a9f94713dc5e7c9aeefe3	b141462d607734487add429922b85015c56d2e938a626cb997f1541371a78d1b	-
pg_catalog.setweight(pg_catalog.tsvector,pg_catalog.char)	tsvector_setweight	internal	752cba2c436da2b6927f0cfd457e24b0eaf9392c8a8dce93850d41b3ad9db305	7e2a4ddccaeddda1faf7962f10038034616fe400ad20828efbb2145aba9844a8	backend/utils/adt/tsvector_op.c:251
pg_catalog.tsvector_concat(pg_catalog.tsvector,pg_catalog.tsvector)	tsvector_concat	internal	cfc63ce6bc9ac634244290bcb128f44596803d6c82a187579e19641add3494bc	6b326fdb333a413c65994da236cea9c23feb92953c1c71d0746c411340704b73	backend/utils/adt/tsvector_op.c:939
pg_catalog.ts_match_vq(pg_catalog.tsvector,pg_catalog.tsquery)	ts_match_vq	internal	b34c1afb1e5c32bffe070f4d0fdaf1e94d98e715cb4a88208bfc9692ce0d1b29	7b034142666bd2da74936c6b0c7222053578969064d1b88f4315c3a726c39b74	backend/utils/adt/tsvector_op.c:2235
pg_catalog.ts_match_qv(pg_catalog.tsquery,pg_catalog.tsvector)	ts_match_qv	internal	7324affaa4f5c45d37606f45207a5afb412ac4bc4c238289d41d62731b1cc4e3	9d7fe410de9b603df0669e305ff27bac770c81638edb5ccdbeffd37241ad9bba	backend/utils/adt/tsvector_op.c:2227
pg_catalog.to_tsvector(pg_catalog.regconfig,pg_catalog.text)	to_tsvector_byid	internal	5850a80c65014381ca270d9f2e8fca63fc73a40b95dc6a1084c4d8a925213724	0d3ae316ebd6ae4adc2f4df39cdc7a69c725931d31f36e7e11f2bc1d5939d84d	backend/tsearch/to_tsany.c:256
pg_catalog.to_tsvector(pg_catalog.text)	to_tsvector	internal	052e408445ae1ddf1330910c2ac9d7f269f9b6bbed9d3d71dae12c8f95d78af7	e9c2029fa9b9111cdf8b67de3e15ace55eb4c876bf02871055414aa555d36bc6	backend/tsearch/to_tsany.c:283
pg_catalog.ginarraytriconsistent(pg_catalog.internal,pg_catalog.int2,pg_catalog.anyarray,pg_catalog.int4,pg_catalog.internal,pg_catalog.internal,pg_catalog.internal)	ginarraytriconsistent	internal	70d3e558bf4492253242afb1352400d3d054dada56b6bc55692a45c7257d9a26	42cf6d67327963c0ae8d9d875a4c4939a01113f91c86b3f742539c3d154ab4ee	-
pg_catalog.jsonb_cmp(pg_catalog.jsonb,pg_catalog.jsonb)	jsonb_cmp	internal	aa2b0a0fe7182e6b543ca0dda83de47d1888c89d210976541f13730f73ac53bc	6d33285fd6acf70e83e69a2ff1e14a35613d3599ef0a8c4ff010fd5f68b2c621	-
pg_catalog.pg_current_xact_id()	pg_current_xact_id	internal	80371d813b9ab845b215a597fc1a0856614caced1bdb5f1d1e8aa17fba2240ac	6ae0fdfabff649421a1d2242e20c1bfbcb9ae6548365a73dc19e303b1cfd7974	backend/utils/adt/xid8funcs.c:334
pg_catalog.pg_xact_status(pg_catalog.xid8)	pg_xact_status	internal	ab204ba69c4f3f390986856f6a22fbdc7b2bb4702a8b2fd7f18e8fc1d94891dd	29058457eaaee64791d18b974222eb3c1a4e9291ab7c51c376acb058d7efea66	backend/utils/adt/xid8funcs.c:640
pg_catalog.date_add(pg_catalog.timestamptz,pg_catalog.interval)	timestamptz_pl_interval	internal	1efbfbc04bb65bb68bf44143d7994f2ffb77602229cec2b20c79d2c48377cf9d	8dd742d2d1b6d84f27252b6e45c4b30699b04de07a32782da62fafad43b165f0	-
pg_catalog.date_subtract(pg_catalog.timestamptz,pg_catalog.interval)	timestamptz_mi_interval	internal	340318e19b9d9db5c457c03b158cfcef67ac466e3d8154b28dbdcf43b746cae2	8dd742d2d1b6d84f27252b6e45c4b30699b04de07a32782da62fafad43b165f0	-
pg_catalog.pg_database_collation_actual_version(pg_catalog.oid)	pg_database_collation_actual_version	internal	468e78452bd14939061ddf8c93254dff20310a4f98d747fb0ef3898145f8ff90	89554002a9346aee27496a6eb932e8fd19efd1f62d6376f19403cb7aa304dbb4	backend/commands/dbcommands.c:2777
pg_catalog.uuidv4()	gen_random_uuid	internal	4a323f9fad2b17460805d7ba601e0e0849e78542fd221df6e12ed0b625219fe0	bd20fab9696cf8bdee40bc318b571eacaeac93408e8eb0e206fec18757a6b91a	-
public.gin_btree_consistent(pg_catalog.internal,pg_catalog.int2,pg_catalog.anyelement,pg_catalog.int4,pg_catalog.internal,pg_catalog.internal)	gin_btree_consistent	c	50d6ab2177d127b47dcb356023482c0eb8ce0c5c309e3ea0fe968489ff249aa7	8895f2482c509d67f74655b321d8ee60e4a56c2913f0c92d8a93e960dae3f861	-
public.gin_extract_value_timestamptz(pg_catalog.timestamptz,pg_catalog.internal)	gin_extract_value_timestamptz	c	c049361baf07d345251a783c6a10a11941355e34025016b3bda6f77851f6a024	9d488667d4ffb5ca428730522930e98bc7fb2d9f9bbbab324923ea05aa308517	-
public.gin_compare_prefix_timestamptz(pg_catalog.timestamptz,pg_catalog.timestamptz,pg_catalog.int2,pg_catalog.internal)	gin_compare_prefix_timestamptz	c	b5c924e947fadcc1475d9f24a51e9cc20b2224c8260335a6779db3e0b0b504ff	9059b8a3720513fa6601e9a6b896e7a0adcb9df9d960e49b3645fe502123b22d	-
public.gin_extract_query_timestamptz(pg_catalog.timestamptz,pg_catalog.internal,pg_catalog.int2,pg_catalog.internal,pg_catalog.internal)	gin_extract_query_timestamptz	c	d964797e280257cab722ebd9a358202e96ec6e112c230a49fae12ed6a32e1b4b	72aead129109a1a7a3941cda6e06928a7a0f60e30dc8e6763b413bd99bb4117a	-
public.vector_in(pg_catalog.cstring,pg_catalog.oid,pg_catalog.int4)	vector_in	c	d8714629c110d070c03efb490e1f46d2302133990c6ae40a3d9ba6cbcb337392	d8b33b2b31e6f8e0084eed44749c0d0002ca69da79b5c347f160ec84ae423cdf	-
public.vector_out(public.vector)	vector_out	c	850882c33cb0b809d4a0bec02a4ce5d6657d05351ef66b3da54628929427a896	6a810224f916437ef761543a818039857bcb9310b349e46fbc587173df643518	-
public.vector_typmod_in(pg_catalog._cstring)	vector_typmod_in	c	656e2daabf225575c01e6cecb55225e26df37f6f9688c5b388125c56bf60bfc1	888c816e01f5d41c2475a63e4f409b8f628ad71c7447e2ea520a237d570722a9	-
public.vector_recv(pg_catalog.internal,pg_catalog.oid,pg_catalog.int4)	vector_recv	c	d0c53d42a73c2b8e5fd38f5d92a6f93e14d741aeede98124ebdad196ae4a8d1e	5accdc675d9e5ec31c9b9274e25884a5cc243d331789b46ac5ce2278ab9b7894	-
public.vector_send(public.vector)	vector_send	c	4b52a5b7eaf80e9b3dc20e2d2c5fc069047ee14f0804c87d6bb9cd4eb2ef0b48	af644997b56a1c8ec6b730686dc0018317583f83929df63d68f3d55d5a5af509	-
public.cosine_distance(public.vector,public.vector)	cosine_distance	c	985cfadad4891cba3d60527c106e40357e75f6e48b1745aef07ad6040df659af	7188365c5a467d393242013ea422fa890ccfeeaca93992ddd8cc33be95703fe6	-
public.vector_norm(public.vector)	vector_norm	c	33484f81c272c4a23913ca7fa466876ecbf1fbfbba6efc3c4e4ab56e96b7c00d	2e2549614c8cda4b63a7e42ced21e3aa6ed2a1d65af8397ed057198cb38d084d	-
public.vector_eq(public.vector,public.vector)	vector_eq	c	91884df8b444f4aef80af5b7c66f15152c3d50160c21fbc69ca3a6750320c061	7ad055938e3a7e530e9dce1d6a4aead6651efa778e74cdf645090309901474f8	-
public.vector_negative_inner_product(public.vector,public.vector)	vector_negative_inner_product	c	6b95ede894e1775a65281c440659c8405965c72c9c2c3e1ab1d8ab010e15e557	7188365c5a467d393242013ea422fa890ccfeeaca93992ddd8cc33be95703fe6	-
public.vector(public.vector,pg_catalog.int4,pg_catalog.bool)	vector	c	b0d51c58c8b9c1f458fadf16c7d375630ef51da4df81915893b05c0fa4ed8bc6	636fff87abf9516fcf653987bf8ad73a9c4d41ee010d047e8433676ffec15527	-
public.halfvec_in(pg_catalog.cstring,pg_catalog.oid,pg_catalog.int4)	halfvec_in	c	276aaf44d59758b2325b53da38c8f843ca51acfa79b2ca002be61b03f72f705d	61da8f7f6e2d1fb57d7bf06b6510ac561f83ba530b5d7ae69a480b31fc22bf90	-
public.halfvec_out(public.halfvec)	halfvec_out	c	aa821afeb1c0a2509d6b6a8fa7d04180de27738ea1999b54144ffe140da996ce	6d952cf7591bbf528220c075e6dbb71a8f25dc393148d64949078afe28673d3d	-
public.halfvec_typmod_in(pg_catalog._cstring)	halfvec_typmod_in	c	73ae0b15ff4e37e5a16402b160451f86a062cd949f11ff2befc949383471d4fd	888c816e01f5d41c2475a63e4f409b8f628ad71c7447e2ea520a237d570722a9	-
public.halfvec_recv(pg_catalog.internal,pg_catalog.oid,pg_catalog.int4)	halfvec_recv	c	b91ab5c1ce0ee9b2ee976a42294d0e2209e0fd21da1e46b025a38ea85d27b5f0	97166bc74b89ea8a2cc3a038e8dc55011b88fc433fc0ab755582ce1dea8e6467	-
public.halfvec_send(public.halfvec)	halfvec_send	c	7deecad8a879359daee1d3d5a6b49560844ea7f6eec026afc69ee6bf5c84d507	8367abd0f07c7393d2d0a7bc5e1666d2dc3db1b6edda46fb0d90e5c0321b20e9	-
public.subvector(public.halfvec,pg_catalog.int4,pg_catalog.int4)	halfvec_subvector	c	0f54b6b462b0f4e00d142cc90a813661c50dbfabf9e528e47863cdae3827150c	233509a9a02897606c8a532701d7bea5813cacb06912fafd3a9d70f1d1c35c2a	-
public.halfvec_eq(public.halfvec,public.halfvec)	halfvec_eq	c	cc7a0cef23892fef194413ad0de4719cd7ddae410b961dd8f45610d62d4202de	0125ddf6a01343f0722b27b737df82c8ef049bdbfb442f389051e0dbc358ec33	-
public.halfvec(public.halfvec,pg_catalog.int4,pg_catalog.bool)	halfvec	c	e25f7e4de84467bfc159962b7f41f10ec7eda8ea495015010367e430413729ae	d1289c9822485db6afe3d41b36acbbcf6f1ecfe3d7b8b4103a08ecb429551da1	-
public.vector_to_halfvec(public.vector,pg_catalog.int4,pg_catalog.bool)	vector_to_halfvec	c	eaece86f60699c3f91e39a91cc90e2d6f23ba695fa843d5b5d158317cf785683	940385972164a66e41b7db49c3ee6c5b48b7d24c12b1384e70d071ce7869f104	-
`

const applyLayoutColumnIdentities = `
pg_catalog.pg_database.datcollate	pg_catalog.text/-1	pg_catalog.C
pg_catalog.pg_database.datctype	pg_catalog.text/-1	pg_catalog.C
pg_catalog.pg_database.datlocale	pg_catalog.text/-1	pg_catalog.C
pg_catalog.pg_database.datlocprovider	pg_catalog.char/-1	-
pg_catalog.pg_database.datname	pg_catalog.name/-1	pg_catalog.C
pg_catalog.pg_database.encoding	pg_catalog.int4/-1	-
pg_catalog.pg_database.oid	pg_catalog.oid/-1	-
pg_catalog.pg_extension.extname	pg_catalog.name/-1	pg_catalog.C
pg_catalog.pg_extension.extversion	pg_catalog.text/-1	pg_catalog.C
pg_catalog.pg_extension.oid	pg_catalog.oid/-1	-
pg_catalog.pg_namespace.nspname	pg_catalog.name/-1	pg_catalog.C
pg_catalog.pg_namespace.oid	pg_catalog.oid/-1	-
pg_catalog.pg_proc.oid	pg_catalog.oid/-1	-
pg_catalog.pg_proc.proconfig	pg_catalog._text/-1	pg_catalog.C
pg_catalog.pg_proc.proisstrict	pg_catalog.bool/-1	-
pg_catalog.pg_proc.prosqlbody	pg_catalog.pg_node_tree/-1	pg_catalog.C
pg_catalog.pg_proc.prosrc	pg_catalog.text/-1	pg_catalog.C
pg_catalog.pg_ts_config.cfgname	pg_catalog.name/-1	pg_catalog.C
pg_catalog.pg_ts_config.cfgnamespace	pg_catalog.oid/-1	-
pg_catalog.pg_ts_config.cfgparser	pg_catalog.oid/-1	-
pg_catalog.pg_ts_config.oid	pg_catalog.oid/-1	-
pg_catalog.pg_ts_config_map.mapcfg	pg_catalog.oid/-1	-
pg_catalog.pg_ts_config_map.mapdict	pg_catalog.oid/-1	-
pg_catalog.pg_ts_config_map.mapseqno	pg_catalog.int4/-1	-
pg_catalog.pg_ts_config_map.maptokentype	pg_catalog.int4/-1	-
pg_catalog.pg_ts_dict.dictinitoption	pg_catalog.text/-1	pg_catalog.C
pg_catalog.pg_ts_dict.dictname	pg_catalog.name/-1	pg_catalog.C
pg_catalog.pg_ts_dict.dictnamespace	pg_catalog.oid/-1	-
pg_catalog.pg_ts_dict.dicttemplate	pg_catalog.oid/-1	-
pg_catalog.pg_ts_dict.oid	pg_catalog.oid/-1	-
pg_catalog.pg_ts_parser.oid	pg_catalog.oid/-1	-
pg_catalog.pg_ts_parser.prsname	pg_catalog.name/-1	pg_catalog.C
pg_catalog.pg_ts_parser.prsnamespace	pg_catalog.oid/-1	-
pg_catalog.pg_ts_template.oid	pg_catalog.oid/-1	-
pg_catalog.pg_ts_template.tmplname	pg_catalog.name/-1	pg_catalog.C
pg_catalog.pg_ts_template.tmplnamespace	pg_catalog.oid/-1	-
public.access_group_members.group_name	pg_catalog.text/-1	pg_catalog.default
public.access_group_members.person	pg_catalog.text/-1	pg_catalog.default
public.artifact_deletions.artifact_id	pg_catalog.uuid/-1	-
public.artifact_retirements.artifact_id	pg_catalog.uuid/-1	-
public.artifact_retirements.updates_through	pg_catalog.int8/-1	-
public.artifact_retirements.versions_through	pg_catalog.int8/-1	-
public.artifact_reviews.actor	pg_catalog.jsonb/-1	-
public.artifact_reviews.artifact_id	pg_catalog.uuid/-1	-
public.artifact_reviews.carries_version	pg_catalog.int4/-1	-
public.artifact_reviews.content_sha256	pg_catalog.text/-1	pg_catalog.default
public.artifact_reviews.content_sha256_source	pg_catalog.text/-1	pg_catalog.default
public.artifact_reviews.created_at	pg_catalog.timestamptz/-1	-
public.artifact_reviews.event_seq	pg_catalog.int8/-1	-
public.artifact_reviews.id	pg_catalog.uuid/-1	-
public.artifact_reviews.kind	pg_catalog.text/-1	pg_catalog.default
public.artifact_reviews.reason	pg_catalog.text/-1	pg_catalog.default
public.artifact_reviews.state	pg_catalog.text/-1	pg_catalog.default
public.artifact_reviews.version	pg_catalog.int4/-1	-
public.artifact_version_counts.artifact_id	pg_catalog.uuid/-1	-
public.artifact_version_counts.version_count	pg_catalog.int8/-1	-
public.artifact_version_forms.delta	pg_catalog.jsonb/-1	-
public.artifact_version_forms.delta_base	pg_catalog.int4/-1	-
public.artifact_version_forms.text_form	pg_catalog.int2/-1	-
public.artifact_version_forms.text_length	pg_catalog.int4/-1	-
public.artifact_version_forms.text_sha256	pg_catalog.bytea/-1	-
public.artifact_version_forms.version_id	pg_catalog.uuid/-1	-
public.artifact_versions.artifact_id	pg_catalog.uuid/-1	-
public.artifact_versions.created_at	pg_catalog.timestamptz/-1	-
public.artifact_versions.id	pg_catalog.uuid/-1	-
public.artifact_versions.markdown	pg_catalog.text/-1	pg_catalog.default
public.artifact_versions.named	pg_catalog.bool/-1	-
public.artifact_versions.number	pg_catalog.int4/-1	-
public.artifact_versions.search	pg_catalog.tsvector/-1	-
public.artifact_versions.sha256	pg_catalog.text/-1	pg_catalog.default
public.artifacts.created_at	pg_catalog.timestamptz/-1	-
public.artifacts.created_by	pg_catalog.jsonb/-1	-
public.artifacts.id	pg_catalog.uuid/-1	-
public.artifacts.is_primary	pg_catalog.bool/-1	-
public.artifacts.issue_key	pg_catalog.text/-1	pg_catalog.default
public.artifacts.kind	pg_catalog.text/-1	pg_catalog.default
public.artifacts.name	pg_catalog.text/-1	pg_catalog.default
public.artifacts.project_key	pg_catalog.text/-1	pg_catalog.default
public.artifacts.ref_key	pg_catalog.text/-1	pg_catalog.default
public.artifacts.role	pg_catalog.text/-1	pg_catalog.default
public.artifacts.session_id	pg_catalog.text/-1	pg_catalog.default
public.artifacts.slug	pg_catalog.text/-1	pg_catalog.default
public.ask_block_refs.ask_id	pg_catalog.uuid/-1	-
public.ask_block_refs.to_id	pg_catalog.text/-1	pg_catalog.default
public.ask_block_refs.to_kind	pg_catalog.text/-1	pg_catalog.default
public.ask_block_state.ask_id	pg_catalog.uuid/-1	-
public.ask_block_state.owed_at	pg_catalog.timestamptz/-1	-
public.ask_block_state.windows_owed_at	pg_catalog.timestamptz/-1	-
public.ask_blocks.ask_id	pg_catalog.uuid/-1	-
public.ask_blocks.node_id	pg_catalog.text/-1	pg_catalog.default
public.ask_blocks.position	pg_catalog.int4/-1	-
public.asks.anchor	pg_catalog.jsonb/-1	-
public.asks.answer	pg_catalog.jsonb/-1	-
public.asks.approval	pg_catalog.jsonb/-1	-
public.asks.artifact_id	pg_catalog.uuid/-1	-
public.asks.author	pg_catalog.jsonb/-1	-
public.asks.block_artifact_id	pg_catalog.uuid/-1	-
public.asks.block_id	pg_catalog.text/-1	pg_catalog.default
public.asks.created_at	pg_catalog.timestamptz/-1	-
public.asks.id	pg_catalog.uuid/-1	-
public.asks.issue_key	pg_catalog.text/-1	pg_catalog.default
public.asks.kind	pg_catalog.text/-1	pg_catalog.default
public.asks.options	pg_catalog.jsonb/-1	-
public.asks.question	pg_catalog.text/-1	pg_catalog.default
public.asks.search	pg_catalog.tsvector/-1	-
public.asks.state	pg_catalog.text/-1	pg_catalog.default
public.asks.written_version	pg_catalog.int4/-1	-
public.backlink_count_epochs.epoch	pg_catalog.int8/-1	-
public.backlink_marks.target_id	pg_catalog.text/-1	pg_catalog.default
public.backlink_marks.target_kind	pg_catalog.text/-1	pg_catalog.default
public.backlink_pending.key	pg_catalog.text/-1	pg_catalog.default
public.backlink_pending.kind	pg_catalog.text/-1	pg_catalog.default
public.block_grammar_owed.enqueued_at	pg_catalog.timestamptz/-1	-
public.block_grammar_owed.id	pg_catalog.uuid/-1	-
public.block_grammar_owed.kind	pg_catalog.text/-1	pg_catalog.default
public.block_refs.artifact_id	pg_catalog.uuid/-1	-
public.block_refs.from_node	pg_catalog.text/-1	pg_catalog.default
public.block_refs.to_id	pg_catalog.text/-1	pg_catalog.default
public.block_refs.to_kind	pg_catalog.text/-1	pg_catalog.default
public.check_result_retractions.result_id	pg_catalog.uuid/-1	-
public.check_results.check_issue_key	pg_catalog.text/-1	pg_catalog.default
public.check_results.ci_absent	pg_catalog.bool/-1	-
public.check_results.id	pg_catalog.uuid/-1	-
public.check_results.issue_key	pg_catalog.text/-1	pg_catalog.default
public.check_state_serials.basis_owed	pg_catalog.xid8/-1	-
public.check_state_serials.issue_key	pg_catalog.text/-1	pg_catalog.default
public.check_state_serials.parent_verification_owed	pg_catalog.xid8/-1	-
public.check_state_serials.serial	pg_catalog.int8/-1	-
public.check_state_serials.verification_serial	pg_catalog.int8/-1	-
public.check_state_sets.issue_key	pg_catalog.text/-1	pg_catalog.default
public.check_state_sets.verification_serial	pg_catalog.int8/-1	-
public.check_states_owed.issue_key	pg_catalog.text/-1	pg_catalog.default
public.ci_check_map_heads.repo	pg_catalog.text/-1	pg_catalog.default
public.ci_check_runs.check_run_id	pg_catalog.int8/-1	-
public.ci_check_runs.check_suite_id	pg_catalog.int8/-1	-
public.ci_check_runs.completed_at	pg_catalog.timestamptz/-1	-
public.ci_check_runs.head_sha	pg_catalog.text/-1	pg_catalog.default
public.ci_check_runs.listed_attempt	pg_catalog.int2/-1	-
public.ci_check_runs.repo	pg_catalog.text/-1	pg_catalog.default
public.ci_check_runs.repository_id	pg_catalog.int8/-1	-
public.ci_check_runs.started_at	pg_catalog.timestamptz/-1	-
public.ci_check_runs.stub	pg_catalog.bool/-1	-
public.ci_commit_statuses.head_sha	pg_catalog.text/-1	pg_catalog.default
public.ci_commit_statuses.repo	pg_catalog.text/-1	pg_catalog.default
public.ci_event_gaps.gap_to	pg_catalog.timestamptz/-1	-
public.ci_event_positions.durable	pg_catalog.text/-1	pg_catalog.default
public.ci_event_positions.stream_epoch	pg_catalog.int8/-1	-
public.ci_event_positions.worker	pg_catalog.int2/-1	-
public.ci_head_evidence.generation	pg_catalog.int8/-1	-
public.ci_head_evidence.head_sha	pg_catalog.text/-1	pg_catalog.default
public.ci_head_evidence.repo	pg_catalog.text/-1	pg_catalog.default
public.ci_lane_controls.generation	pg_catalog.int8/-1	-
public.ci_lane_controls.id	pg_catalog.text/-1	pg_catalog.default
public.ci_receipt_uncovered.head_sha	pg_catalog.text/-1	pg_catalog.default
public.ci_receipt_uncovered.repo	pg_catalog.text/-1	pg_catalog.default
public.ci_receipt_uncovered.stream_epoch	pg_catalog.int8/-1	-
public.ci_workflow_jobs.completed_at	pg_catalog.timestamptz/-1	-
public.ci_workflow_jobs.job_id	pg_catalog.int8/-1	-
public.ci_workflow_jobs.run_attempt	pg_catalog.int4/-1	-
public.ci_workflow_jobs.started_at	pg_catalog.timestamptz/-1	-
public.ci_workflow_runs.check_suite_id	pg_catalog.int8/-1	-
public.ci_workflow_runs.run_attempt	pg_catalog.int4/-1	-
public.ci_workflow_runs.stub	pg_catalog.bool/-1	-
public.comment_block_refs.comment_id	pg_catalog.uuid/-1	-
public.comment_block_refs.to_id	pg_catalog.text/-1	pg_catalog.default
public.comment_block_refs.to_kind	pg_catalog.text/-1	pg_catalog.default
public.comment_block_state.comment_id	pg_catalog.uuid/-1	-
public.comment_block_state.owed_at	pg_catalog.timestamptz/-1	-
public.comment_block_state.windows_owed_at	pg_catalog.timestamptz/-1	-
public.comment_blocks.comment_id	pg_catalog.uuid/-1	-
public.comment_blocks.position	pg_catalog.int4/-1	-
public.comment_deliveries.comment_id	pg_catalog.uuid/-1	-
public.comment_list_marks.artifact_id	pg_catalog.uuid/-1	-
public.comment_list_marks.comment_id	pg_catalog.uuid/-1	-
public.comment_list_marks.issue_key	pg_catalog.text/-1	pg_catalog.default
public.comment_list_marks.seq	pg_catalog.int8/-1	-
public.comment_mentions.comment_id	pg_catalog.uuid/-1	-
public.comment_watermarks.artifact_id	pg_catalog.uuid/-1	-
public.comment_watermarks.issue_key	pg_catalog.text/-1	pg_catalog.default
public.comment_watermarks.seq	pg_catalog.int8/-1	-
public.comments.anchor	pg_catalog.jsonb/-1	-
public.comments.artifact_id	pg_catalog.uuid/-1	-
public.comments.ask_id	pg_catalog.uuid/-1	-
public.comments.author	pg_catalog.jsonb/-1	-
public.comments.body	pg_catalog.text/-1	pg_catalog.default
public.comments.created_at	pg_catalog.timestamptz/-1	-
public.comments.deleted_at	pg_catalog.timestamptz/-1	-
public.comments.id	pg_catalog.uuid/-1	-
public.comments.issue_key	pg_catalog.text/-1	pg_catalog.default
public.comments.replies_to_block	pg_catalog.text/-1	pg_catalog.default
public.comments.reply_to	pg_catalog.uuid/-1	-
public.comments.search	pg_catalog.tsvector/-1	-
public.comments.written_version	pg_catalog.int4/-1	-
public.dashboard_builds.build	pg_catalog.text/-1	pg_catalog.default
public.dashboard_builds.last_live_at	pg_catalog.timestamptz/-1	-
public.delivery_changes.kind	pg_catalog.text/-1	pg_catalog.default
public.delivery_changes.ref	pg_catalog.text/-1	pg_catalog.default
public.delivery_changes.repo	pg_catalog.text/-1	pg_catalog.default
public.delivery_changes.run_kind	pg_catalog.text/-1	pg_catalog.default
public.delivery_changes.t_new	pg_catalog.timestamptz/-1	-
public.delivery_changes.t_old	pg_catalog.timestamptz/-1	-
public.delivery_changes_pending.id	pg_catalog.int8/-1	-
public.delivery_changes_pending.kind	pg_catalog.text/-1	pg_catalog.default
public.delivery_changes_pending.ref	pg_catalog.text/-1	pg_catalog.default
public.delivery_changes_pending.repo	pg_catalog.text/-1	pg_catalog.default
public.delivery_changes_pending.run_kind	pg_catalog.text/-1	pg_catalog.default
public.delivery_changes_pending.t_new	pg_catalog.timestamptz/-1	-
public.delivery_changes_pending.t_old	pg_catalog.timestamptz/-1	-
public.delivery_pull_requests.attribution_checked_at	pg_catalog.timestamptz/-1	-
public.delivery_pull_requests.attribution_gone_since	pg_catalog.timestamptz/-1	-
public.delivery_pull_requests.attribution_retry_after	pg_catalog.timestamptz/-1	-
public.delivery_pull_requests.attribution_title_only_keys	pg_catalog._text/-1	pg_catalog.default
public.delivery_pull_requests.attribution_tried_at	pg_catalog.timestamptz/-1	-
public.delivery_pull_requests.facts_refused_at	pg_catalog.timestamptz/-1	-
public.delivery_pull_requests.merged_at	pg_catalog.timestamptz/-1	-
public.delivery_pull_requests.number	pg_catalog.int4/-1	-
public.delivery_pull_requests.repo	pg_catalog.text/-1	pg_catalog.default
public.delivery_pull_requests.updated_at	pg_catalog.timestamptz/-1	-
public.delivery_rank_issue_revisions.issue_key	pg_catalog.text/-1	pg_catalog.default
public.delivery_rank_issue_revisions.revision	pg_catalog.int8/-1	-
public.delivery_rank_project_revisions.project_key	pg_catalog.text/-1	pg_catalog.default
public.delivery_rank_project_revisions.revision	pg_catalog.int8/-1	-
public.delivery_run_jobs.repo	pg_catalog.text/-1	pg_catalog.default
public.delivery_run_jobs.run_id	pg_catalog.int8/-1	-
public.delivery_run_jobs.started_at	pg_catalog.timestamptz/-1	-
public.delivery_runs.head_commit_at	pg_catalog.timestamptz/-1	-
public.delivery_runs.jobs_complete	pg_catalog.bool/-1	-
public.delivery_runs.jobs_final_attempt	pg_catalog.int4/-1	-
public.delivery_runs.jobs_final_digest	pg_catalog.bytea/-1	-
public.delivery_runs.kind	pg_catalog.text/-1	pg_catalog.default
public.delivery_runs.repo	pg_catalog.text/-1	pg_catalog.default
public.delivery_runs.run_id	pg_catalog.int8/-1	-
public.delivery_runs.started_at	pg_catalog.timestamptz/-1	-
public.delivery_session_groups.updated_at	pg_catalog.timestamptz/-1	-
public.delivery_settings.last_error	pg_catalog.text/-1	pg_catalog.default
public.delivery_settings.last_event_at	pg_catalog.timestamptz/-1	-
public.delivery_settings.last_reconcile_at	pg_catalog.timestamptz/-1	-
public.delivery_settings.updated_at	pg_catalog.timestamptz/-1	-
public.design_gate_changes.changed_at	pg_catalog.timestamptz/-1	-
public.design_gate_changes.id	pg_catalog.int8/-1	-
public.design_gate_changes.issue	pg_catalog.text/-1	pg_catalog.default
public.doc_checkpoints.artifact_id	pg_catalog.uuid/-1	-
public.doc_checkpoints.ceiling	pg_catalog.int8/-1	-
public.doc_updates.artifact_id	pg_catalog.uuid/-1	-
public.doc_updates.content_changed	pg_catalog.bool/-1	-
public.doc_updates.version	pg_catalog.int8/-1	-
public.document_block_versions.artifact_id	pg_catalog.uuid/-1	-
public.document_block_versions.version	pg_catalog.int4/-1	-
public.document_block_versions.windows_owed_at	pg_catalog.timestamptz/-1	-
public.document_blocks.artifact_id	pg_catalog.uuid/-1	-
public.document_blocks.block_id	pg_catalog.text/-1	pg_catalog.default
public.document_blocks.node_id	pg_catalog.text/-1	pg_catalog.default
public.document_blocks.type	pg_catalog.text/-1	pg_catalog.default
public.document_search.artifact_id	pg_catalog.uuid/-1	-
public.document_search.created_at	pg_catalog.timestamptz/-1	-
public.document_search.number	pg_catalog.int4/-1	-
public.document_search.search	pg_catalog.tsvector/-1	-
public.embedding_issue_sources.key	pg_catalog.text/-1	pg_catalog.default
public.embedding_issue_sources.source	pg_catalog.text/-1	pg_catalog.default
public.embeddings.attempt_count	pg_catalog.int4/-1	-
public.embeddings.confirmed_failures	pg_catalog.int4/-1	-
public.embeddings.content_hash	pg_catalog.text/-1	pg_catalog.default
public.embeddings.covers	pg_catalog._text/-1	pg_catalog.default
public.embeddings.created_at	pg_catalog.timestamptz/-1	-
public.embeddings.dead	pg_catalog.bool/-1	-
public.embeddings.dead_model	pg_catalog.text/-1	pg_catalog.default
public.embeddings.embedded_hash	pg_catalog.text/-1	pg_catalog.default
public.embeddings.embedding	public.vector/1536	-
public.embeddings.id	pg_catalog.text/-1	pg_catalog.default
public.embeddings.kind	pg_catalog.text/-1	pg_catalog.default
public.embeddings.model	pg_catalog.text/-1	pg_catalog.default
public.embeddings.next_attempt_at	pg_catalog.timestamptz/-1	-
public.embeddings.pending_since	pg_catalog.timestamptz/-1	-
public.embeddings.project_key	pg_catalog.text/-1	pg_catalog.default
public.embeddings.text_snapshot	pg_catalog.text/-1	pg_catalog.default
public.embeddings_write_counts.class	pg_catalog.text/-1	pg_catalog.default
public.embeddings_write_counts.n	pg_catalog.int8/-1	-
public.events.actor	pg_catalog.jsonb/-1	-
public.events.artifact_id	pg_catalog.uuid/-1	-
public.events.created_at	pg_catalog.timestamptz/-1	-
public.events.id	pg_catalog.int8/-1	-
public.events.issue_key	pg_catalog.text/-1	pg_catalog.default
public.events.payload	pg_catalog.jsonb/-1	-
public.events.seq	pg_catalog.int4/-1	-
public.events.type	pg_catalog.text/-1	pg_catalog.default
public.file_text.artifact_id	pg_catalog.uuid/-1	-
public.file_text.claimed_at	pg_catalog.timestamptz/-1	-
public.file_text.failures	pg_catalog.int4/-1	-
public.file_text.number	pg_catalog.int4/-1	-
public.file_text.owed_at	pg_catalog.timestamptz/-1	-
public.file_text.state	pg_catalog.text/-1	pg_catalog.default
public.file_text.text	pg_catalog.text/-1	pg_catalog.default
public.github_rate_limits.revision	pg_catalog.int8/-1	-
public.github_rate_limits.shared_until	pg_catalog.timestamptz/-1	-
public.github_rate_limits.shared_until_writes	pg_catalog.int8/-1	-
public.github_rate_limits.until	pg_catalog.timestamptz/-1	-
public.github_read_attempts.read	pg_catalog.text/-1	pg_catalog.default
public.graph_nodes.attributes	pg_catalog.jsonb/-1	-
public.graph_nodes.id	pg_catalog.text/-1	pg_catalog.default
public.graph_nodes.kind	pg_catalog.text/-1	pg_catalog.default
public.graph_nodes.state	pg_catalog.text/-1	pg_catalog.default
public.graph_nodes.supertag	pg_catalog.text/-1	pg_catalog.default
public.graph_tuples.asserted	pg_catalog.bool/-1	-
public.graph_tuples.at	pg_catalog.timestamptz/-1	-
public.graph_tuples.from_id	pg_catalog.text/-1	pg_catalog.default
public.graph_tuples.from_kind	pg_catalog.text/-1	pg_catalog.default
public.graph_tuples.kind	pg_catalog.text/-1	pg_catalog.default
public.graph_tuples.seq	pg_catalog.int8/-1	-
public.graph_tuples.to_id	pg_catalog.text/-1	pg_catalog.default
public.graph_tuples.to_kind	pg_catalog.text/-1	pg_catalog.default
public.issue_components.issue_key	pg_catalog.text/-1	pg_catalog.default
public.issue_external_links.issue_key	pg_catalog.text/-1	pg_catalog.default
public.issue_external_links.url	pg_catalog.text/-1	pg_catalog.default
public.issue_facts.closed_at	pg_catalog.timestamptz/-1	-
public.issue_facts.issue_key	pg_catalog.text/-1	pg_catalog.default
public.issue_facts.project_key	pg_catalog.text/-1	pg_catalog.default
public.issue_facts.repo	pg_catalog.text/-1	pg_catalog.default
public.issue_facts.updated_at	pg_catalog.timestamptz/-1	-
public.issue_filings.filed_at	pg_catalog.timestamptz/-1	-
public.issue_filings.issue_key	pg_catalog.text/-1	pg_catalog.default
public.issue_filings.project_key	pg_catalog.text/-1	pg_catalog.default
public.issue_links.issue_key	pg_catalog.text/-1	pg_catalog.default
public.issue_links.kind	pg_catalog.text/-1	pg_catalog.default
public.issue_links.target_key	pg_catalog.text/-1	pg_catalog.default
public.issue_resolved.component_owner	pg_catalog.text/-1	pg_catalog.default
public.issue_resolved.issue_key	pg_catalog.text/-1	pg_catalog.default
public.issue_resolved.priority	pg_catalog.int2/-1	-
public.issue_resolved.priority_source	pg_catalog.text/-1	pg_catalog.default
public.issue_resolved.repo	pg_catalog.text/-1	pg_catalog.default
public.issue_resolved.repo_too_deep	pg_catalog.bool/-1	-
public.issue_role_holders.daemon_proven	pg_catalog.bool/-1	-
public.issue_role_holders.issue_key	pg_catalog.text/-1	pg_catalog.default
public.issue_role_holders.recorded_at	pg_catalog.timestamptz/-1	-
public.issue_role_holders.role	pg_catalog.text/-1	pg_catalog.default
public.issue_role_holders.session	pg_catalog.text/-1	pg_catalog.default
public.issue_role_session_holders.claim	pg_catalog.text/-1	pg_catalog.default
public.issue_role_session_holders.daemon_proven	pg_catalog.bool/-1	-
public.issue_role_session_holders.issue_key	pg_catalog.text/-1	pg_catalog.default
public.issue_role_session_holders.recorded_at	pg_catalog.timestamptz/-1	-
public.issue_role_session_holders.role	pg_catalog.text/-1	pg_catalog.default
public.issue_role_session_holders.session	pg_catalog.text/-1	pg_catalog.default
public.issue_role_session_holders.works_step	pg_catalog.bool/-1	-
public.issue_sessions.first_at	pg_catalog.timestamptz/-1	-
public.issue_sessions.issue_key	pg_catalog.text/-1	pg_catalog.default
public.issue_sessions.session_id	pg_catalog.text/-1	pg_catalog.default
public.issue_task_progress_rules.counted_version	pg_catalog.int4/-1	-
public.issue_task_progress_rules.issue_key	pg_catalog.text/-1	pg_catalog.default
public.issues.claimed_by	pg_catalog.jsonb/-1	-
public.issues.closed_at	pg_catalog.timestamptz/-1	-
public.issues.created_at	pg_catalog.timestamptz/-1	-
public.issues.created_by	pg_catalog.jsonb/-1	-
public.issues.key	pg_catalog.text/-1	pg_catalog.default
public.issues.last_event_at	pg_catalog.timestamptz/-1	-
public.issues.last_event_at_seq	pg_catalog.int8/-1	-
public.issues.last_seq	pg_catalog.int4/-1	-
public.issues.number	pg_catalog.int4/-1	-
public.issues.parent_key	pg_catalog.text/-1	pg_catalog.default
public.issues.priority	pg_catalog.int2/-1	-
public.issues.project_key	pg_catalog.text/-1	pg_catalog.default
public.issues.rank	pg_catalog.text/-1	pg_catalog.C
public.issues.repo	pg_catalog.text/-1	pg_catalog.default
public.issues.search	pg_catalog.tsvector/-1	-
public.issues.status	pg_catalog.text/-1	pg_catalog.default
public.issues.tasks_version	pg_catalog.int4/-1	-
public.issues.title	pg_catalog.text/-1	pg_catalog.default
public.legion_current.changed_at	pg_catalog.timestamptz/-1	-
public.legion_current.field	pg_catalog.text/-1	pg_catalog.default
public.legion_current.issue_key	pg_catalog.text/-1	pg_catalog.default
public.legion_current.observed_at	pg_catalog.timestamptz/-1	-
public.legion_current.project	pg_catalog.text/-1	pg_catalog.default
public.legion_current.value	pg_catalog.jsonb/-1	-
public.legion_observations.changed_at	pg_catalog.timestamptz/-1	-
public.legion_observations.field	pg_catalog.text/-1	pg_catalog.default
public.legion_observations.issue_key	pg_catalog.text/-1	pg_catalog.default
public.legion_observations.observed_at	pg_catalog.timestamptz/-1	-
public.legion_observations.project	pg_catalog.text/-1	pg_catalog.default
public.legion_observations.value	pg_catalog.jsonb/-1	-
public.meaning_vectors.author_kind	pg_catalog.text/-1	pg_catalog.default
public.meaning_vectors.embedding	public.halfvec/1536	-
public.meaning_vectors.id	pg_catalog.text/-1	pg_catalog.default
public.meaning_vectors.kind	pg_catalog.text/-1	pg_catalog.default
public.meaning_vectors.model	pg_catalog.text/-1	pg_catalog.default
public.meaning_vectors.owner_id	pg_catalog.text/-1	pg_catalog.default
public.meaning_vectors.project_key	pg_catalog.text/-1	pg_catalog.default
public.meaning_vectors_fill.done	pg_catalog.bool/-1	-
public.meaning_vectors_fill.id	pg_catalog.text/-1	pg_catalog.default
public.meaning_vectors_fill.kind	pg_catalog.text/-1	pg_catalog.default
public.meaning_vectors_fill.paused	pg_catalog.bool/-1	-
public.meaning_vectors_fill.progress_at	pg_catalog.timestamptz/-1	-
public.meaning_vectors_fill.singleton	pg_catalog.bool/-1	-
public.meaning_vectors_owner_repairs.kind	pg_catalog.text/-1	pg_catalog.default
public.meaning_vectors_owner_repairs.owner_id	pg_catalog.text/-1	pg_catalog.default
public.merge_bot_pull_request_claims.body_issue_key	pg_catalog.text/-1	pg_catalog.default
public.merge_bot_pull_request_claims.head_in_repo	pg_catalog.bool/-1	-
public.merge_bot_pull_request_claims.head_sha	pg_catalog.text/-1	pg_catalog.default
public.merge_bot_pull_request_claims.number	pg_catalog.int4/-1	-
public.merge_bot_pull_request_claims.repo	pg_catalog.text/-1	pg_catalog.default
public.merge_bot_pull_request_claims.updated_at	pg_catalog.timestamptz/-1	-
public.merge_bot_staging_left.head	pg_catalog.text/-1	pg_catalog.default
public.merge_bot_staging_left.number	pg_catalog.int4/-1	-
public.merge_bot_staging_left.repo	pg_catalog.text/-1	pg_catalog.default
public.merge_bot_staging_left.staging	pg_catalog.uuid/-1	-
public.merge_bot_staging_left.told_at	pg_catalog.timestamptz/-1	-
public.merge_bot_staging_prefixes.is_whole	pg_catalog.bool/-1	-
public.merge_bot_staging_prefixes.prefix_key	pg_catalog.text/-1	pg_catalog.default
public.merge_bot_staging_prefixes.prefix_length	pg_catalog.int4/-1	-
public.merge_bot_staging_prefixes.repo	pg_catalog.text/-1	pg_catalog.default
public.merge_bot_staging_prefixes.staging	pg_catalog.uuid/-1	-
public.merge_bot_stagings.ended_at	pg_catalog.timestamptz/-1	-
public.merge_bot_stagings.id	pg_catalog.uuid/-1	-
public.merge_bot_stagings.members	pg_catalog.jsonb/-1	-
public.merge_bot_stagings.repo	pg_catalog.text/-1	pg_catalog.default
public.merge_bot_stagings.sha	pg_catalog.text/-1	pg_catalog.default
public.merge_bot_stagings.started_at	pg_catalog.timestamptz/-1	-
public.merge_bot_stagings.told_members	pg_catalog._int4/-1	-
public.merge_bot_stagings.verdict	pg_catalog.text/-1	pg_catalog.default
public.merge_bot_tells.head	pg_catalog.text/-1	pg_catalog.default
public.merge_bot_tells.number	pg_catalog.int4/-1	-
public.merge_bot_tells.repo	pg_catalog.text/-1	pg_catalog.default
public.merge_bot_tells.staging	pg_catalog.uuid/-1	-
public.merge_bot_tells.told_at	pg_catalog.timestamptz/-1	-
public.merge_window_dispatch_changes.changed_at	pg_catalog.timestamptz/-1	-
public.merge_window_dispatch_changes.issue	pg_catalog.text/-1	pg_catalog.default
public.merge_window_dispatch_changes.kind	pg_catalog.text/-1	pg_catalog.default
public.merge_window_dispatch_changes.number	pg_catalog.int4/-1	-
public.merge_window_dispatch_changes.repo	pg_catalog.text/-1	pg_catalog.default
public.merge_window_dispatch_changes.source_id	pg_catalog.text/-1	pg_catalog.default
public.merge_window_events.event_at	pg_catalog.timestamptz/-1	-
public.merge_window_events.head	pg_catalog.text/-1	pg_catalog.default
public.merge_window_events.kind	pg_catalog.text/-1	pg_catalog.default
public.merge_window_events.number	pg_catalog.int4/-1	-
public.merge_window_events.repo	pg_catalog.text/-1	pg_catalog.default
public.merge_window_events.source	pg_catalog.text/-1	pg_catalog.default
public.merge_window_events.source_id	pg_catalog.text/-1	pg_catalog.default
public.merge_window_repositories.repo	pg_catalog.text/-1	pg_catalog.default
public.message_block_refs.message_id	pg_catalog.uuid/-1	-
public.message_block_refs.to_id	pg_catalog.text/-1	pg_catalog.default
public.message_block_refs.to_kind	pg_catalog.text/-1	pg_catalog.default
public.message_block_state.message_id	pg_catalog.uuid/-1	-
public.message_block_state.owed_at	pg_catalog.timestamptz/-1	-
public.message_block_state.windows_owed_at	pg_catalog.timestamptz/-1	-
public.message_blocks.message_id	pg_catalog.uuid/-1	-
public.message_blocks.position	pg_catalog.int4/-1	-
public.messages.author	pg_catalog.jsonb/-1	-
public.messages.body	pg_catalog.text/-1	pg_catalog.default
public.messages.created_at	pg_catalog.timestamptz/-1	-
public.messages.deleted_at	pg_catalog.timestamptz/-1	-
public.messages.id	pg_catalog.uuid/-1	-
public.messages.in_reply_to	pg_catalog.uuid/-1	-
public.messages.issue_key	pg_catalog.text/-1	pg_catalog.default
public.messages.search	pg_catalog.tsvector/-1	-
public.owner_lock_legacy_mark.seen_at	pg_catalog.timestamptz/-1	-
public.people.email	pg_catalog.text/-1	pg_catalog.default
public.people.member_kind	pg_catalog.text/-1	pg_catalog.default
public.people.signin_epoch	pg_catalog.int8/-1	-
public.priority_members.claimed	pg_catalog.bool/-1	-
public.priority_members.closed_at	pg_catalog.timestamptz/-1	-
public.priority_members.created_at	pg_catalog.timestamptz/-1	-
public.priority_members.inherited	pg_catalog.bool/-1	-
public.priority_members.issue_key	pg_catalog.text/-1	pg_catalog.default
public.priority_members.last_event_at	pg_catalog.timestamptz/-1	-
public.priority_members.last_event_at_seq	pg_catalog.int8/-1	-
public.priority_members.last_seq	pg_catalog.int4/-1	-
public.priority_members.own	pg_catalog.bool/-1	-
public.priority_members.priority_id	pg_catalog.text/-1	pg_catalog.default
public.priority_members.project_key	pg_catalog.text/-1	pg_catalog.default
public.priority_members.rank	pg_catalog.text/-1	pg_catalog.C
public.priority_members.status	pg_catalog.text/-1	pg_catalog.default
public.priority_tuples.asserted	pg_catalog.bool/-1	-
public.priority_tuples.at	pg_catalog.timestamptz/-1	-
public.priority_tuples.from_id	pg_catalog.text/-1	pg_catalog.default
public.priority_tuples.from_kind	pg_catalog.text/-1	pg_catalog.default
public.priority_tuples.kind	pg_catalog.text/-1	pg_catalog.default
public.priority_tuples.seq	pg_catalog.int8/-1	-
public.priority_tuples.to_id	pg_catalog.text/-1	pg_catalog.default
public.priority_tuples.to_kind	pg_catalog.text/-1	pg_catalog.default
public.project_access.principal	pg_catalog.text/-1	pg_catalog.default
public.project_access.principal_kind	pg_catalog.text/-1	pg_catalog.default
public.project_access.project_key	pg_catalog.text/-1	pg_catalog.default
public.project_rank_orders.project_key	pg_catalog.text/-1	pg_catalog.default
public.project_rank_orders.rank_order	pg_catalog.text/-1	pg_catalog.default
public.projects.default_assignee	pg_catalog.text/-1	pg_catalog.default
public.projects.default_repo	pg_catalog.text/-1	pg_catalog.default
public.projects.key	pg_catalog.text/-1	pg_catalog.default
public.projects.owner	pg_catalog.text/-1	pg_catalog.default
public.projects.visibility	pg_catalog.text/-1	pg_catalog.default
public.pull_request_event_window_checks.head_sha	pg_catalog.text/-1	pg_catalog.default
public.pull_request_event_window_checks.number	pg_catalog.int8/-1	-
public.pull_request_event_window_checks.repo	pg_catalog.text/-1	pg_catalog.default
public.pull_request_event_window_checks.version	pg_catalog.int8/-1	-
public.pull_request_former_heads.event_at	pg_catalog.timestamptz/-1	-
public.pull_request_former_heads.head_sha	pg_catalog.text/-1	pg_catalog.default
public.pull_request_former_heads.left_at	pg_catalog.timestamptz/-1	-
public.pull_request_former_heads.number	pg_catalog.int4/-1	-
public.pull_request_former_heads.repo	pg_catalog.text/-1	pg_catalog.default
public.pull_request_heads.attribution_rule	pg_catalog.int4/-1	-
public.pull_request_heads.base_ref	pg_catalog.text/-1	pg_catalog.default
public.pull_request_heads.checked_at	pg_catalog.timestamptz/-1	-
public.pull_request_heads.ci_head_version	pg_catalog.int8/-1	-
public.pull_request_heads.ci_read_sha	pg_catalog.text/-1	pg_catalog.default
public.pull_request_heads.ci_read_version	pg_catalog.int8/-1	-
public.pull_request_heads.ci_record_expires_at	pg_catalog.timestamptz/-1	-
public.pull_request_heads.closed_at	pg_catalog.timestamptz/-1	-
public.pull_request_heads.event_at	pg_catalog.timestamptz/-1	-
public.pull_request_heads.github_read_at	pg_catalog.timestamptz/-1	-
public.pull_request_heads.github_read_order	pg_catalog.int8/-1	-
public.pull_request_heads.head_ref	pg_catalog.text/-1	pg_catalog.default
public.pull_request_heads.head_sha	pg_catalog.text/-1	pg_catalog.default
public.pull_request_heads.issue_key	pg_catalog.text/-1	pg_catalog.default
public.pull_request_heads.number	pg_catalog.int4/-1	-
public.pull_request_heads.opened_at	pg_catalog.timestamptz/-1	-
public.pull_request_heads.repo	pg_catalog.text/-1	pg_catalog.default
public.pull_request_heads.state	pg_catalog.text/-1	pg_catalog.default
public.pull_request_heads.title	pg_catalog.text/-1	pg_catalog.default
public.pull_request_heads.url	pg_catalog.text/-1	pg_catalog.default
public.pull_request_link_reads.number	pg_catalog.int4/-1	-
public.pull_request_link_reads.repo	pg_catalog.text/-1	pg_catalog.default
public.pull_request_moves_owed.number	pg_catalog.int4/-1	-
public.pull_request_moves_owed.repo	pg_catalog.text/-1	pg_catalog.default
public.pull_request_moves_owed.revision	pg_catalog.int8/-1	-
public.pull_request_reads_owed.number	pg_catalog.int4/-1	-
public.pull_request_reads_owed.owed_at	pg_catalog.timestamptz/-1	-
public.pull_request_reads_owed.reason	pg_catalog.text/-1	pg_catalog.default
public.pull_request_reads_owed.repo	pg_catalog.text/-1	pg_catalog.default
public.pull_request_reads_owed.revision	pg_catalog.int8/-1	-
public.pull_request_texts.body	pg_catalog.text/-1	pg_catalog.default
public.pull_request_texts.body_trailer_keys	pg_catalog._text/-1	pg_catalog.default
public.pull_request_texts.branch_keys	pg_catalog._text/-1	pg_catalog.default
public.pull_request_texts.cited_issues	pg_catalog._text/-1	pg_catalog.default
public.pull_request_texts.commit_keys	pg_catalog._text/-1	pg_catalog.default
public.pull_request_texts.commit_messages	pg_catalog._text/-1	pg_catalog.default
public.pull_request_texts.commit_trailer_keys	pg_catalog._text/-1	pg_catalog.default
public.pull_request_texts.head_ref	pg_catalog.text/-1	pg_catalog.default
public.pull_request_texts.reading	pg_catalog.text/-1	pg_catalog.default
public.pull_request_texts.repo	pg_catalog.text/-1	pg_catalog.default
public.pull_request_texts.title	pg_catalog.text/-1	pg_catalog.default
public.pull_request_texts.title_keys	pg_catalog._text/-1	pg_catalog.default
public.pull_request_window_checks.head_sha	pg_catalog.text/-1	pg_catalog.default
public.pull_request_window_checks.number	pg_catalog.int4/-1	-
public.pull_request_window_checks.repo	pg_catalog.text/-1	pg_catalog.default
public.pull_request_window_checks.version	pg_catalog.int8/-1	-
public.pull_request_window_facts.cross_repository	pg_catalog.bool/-1	-
public.pull_request_window_facts.head_sha	pg_catalog.text/-1	pg_catalog.default
public.pull_request_window_facts.number	pg_catalog.int4/-1	-
public.pull_request_window_facts.repo	pg_catalog.text/-1	pg_catalog.default
public.pull_request_window_facts.unread	pg_catalog._text/-1	pg_catalog.default
public.pull_request_window_facts.unread_causes	pg_catalog.jsonb/-1	-
public.question_document_revisions.artifact_id	pg_catalog.uuid/-1	-
public.question_document_revisions.weight	pg_catalog.int8/-1	-
public.question_document_revisions.xid	pg_catalog.xid8/-1	-
public.question_owner_revisions.artifact_id	pg_catalog.uuid/-1	-
public.question_owner_revisions.issue_key	pg_catalog.text/-1	pg_catalog.default
public.question_owner_revisions.weight	pg_catalog.int8/-1	-
public.question_owner_revisions.xid	pg_catalog.xid8/-1	-
public.question_project_revisions.project_key	pg_catalog.text/-1	pg_catalog.default
public.question_project_revisions.weight	pg_catalog.int8/-1	-
public.question_project_revisions.xid	pg_catalog.xid8/-1	-
public.question_version_revisions.artifact_id	pg_catalog.uuid/-1	-
public.question_version_revisions.number	pg_catalog.int4/-1	-
public.question_version_revisions.weight	pg_catalog.int8/-1	-
public.question_version_revisions.xid	pg_catalog.xid8/-1	-
public.refs.from_id	pg_catalog.text/-1	pg_catalog.default
public.refs.from_kind	pg_catalog.text/-1	pg_catalog.default
public.refs.to_id	pg_catalog.text/-1	pg_catalog.default
public.refs.to_kind	pg_catalog.text/-1	pg_catalog.default
public.refs_decisions_forms_owed.id	pg_catalog.uuid/-1	-
public.refs_decisions_forms_owed.kind	pg_catalog.text/-1	pg_catalog.default
public.refs_forms_owed.enqueued_at	pg_catalog.timestamptz/-1	-
public.refs_forms_owed.id	pg_catalog.uuid/-1	-
public.refs_forms_owed.kind	pg_catalog.text/-1	pg_catalog.default
public.refs_grammar_owed.enqueued_at	pg_catalog.timestamptz/-1	-
public.refs_grammar_owed.id	pg_catalog.uuid/-1	-
public.refs_grammar_owed.kind	pg_catalog.text/-1	pg_catalog.default
public.refs_one_source_owed.id	pg_catalog.uuid/-1	-
public.refs_one_source_owed.kind	pg_catalog.text/-1	pg_catalog.default
public.refs_result_forms_owed.id	pg_catalog.uuid/-1	-
public.refs_result_forms_owed.kind	pg_catalog.text/-1	pg_catalog.default
public.refs_store_forms_owed.id	pg_catalog.uuid/-1	-
public.refs_store_forms_owed.kind	pg_catalog.text/-1	pg_catalog.default
public.request_keys.headers	pg_catalog.jsonb/-1	-
public.request_keys.response	pg_catalog.bytea/-1	-
public.request_keys.status	pg_catalog.int4/-1	-
public.route_roster.expires_at	pg_catalog.timestamptz/-1	-
public.route_roster.id	pg_catalog.bool/-1	-
public.route_roster.sessions	pg_catalog.jsonb/-1	-
public.route_roster_session_projects.id	pg_catalog.bool/-1	-
public.route_roster_session_projects.projects	pg_catalog.jsonb/-1	-
public.search_coverage_counts.items	pg_catalog.int8/-1	-
public.search_coverage_counts.kind	pg_catalog.text/-1	pg_catalog.default
public.search_coverage_deltas.dead	pg_catalog.bool/-1	-
public.search_coverage_deltas.items	pg_catalog.int8/-1	-
public.search_coverage_deltas.kind	pg_catalog.text/-1	pg_catalog.default
public.search_coverage_deltas.matched	pg_catalog.bool/-1	-
public.search_coverage_deltas.model	pg_catalog.text/-1	pg_catalog.default
public.search_coverage_issues.dead	pg_catalog.bool/-1	-
public.search_coverage_issues.has_text	pg_catalog.bool/-1	-
public.search_coverage_issues.inputs	pg_catalog.text/-1	pg_catalog.default
public.search_coverage_issues.key	pg_catalog.text/-1	pg_catalog.default
public.search_coverage_issues.matched	pg_catalog.bool/-1	-
public.search_coverage_issues.model	pg_catalog.text/-1	pg_catalog.default
public.search_coverage_issues.waited_since	pg_catalog.timestamptz/-1	-
public.search_items.id	pg_catalog.text/-1	pg_catalog.default
public.search_items.kind	pg_catalog.text/-1	pg_catalog.default
public.search_items.search	pg_catalog.tsvector/-1	-
public.search_items.text	pg_catalog.text/-1	pg_catalog.default
public.search_items_bm25_terms.counts	pg_catalog._int4/-1	-
public.search_items_bm25_terms.id	pg_catalog.text/-1	pg_catalog.default
public.search_items_bm25_terms.kind	pg_catalog.text/-1	pg_catalog.default
public.search_items_bm25_terms.length	pg_catalog.int4/-1	-
public.search_items_bm25_terms.lexemes	pg_catalog._text/-1	pg_catalog.default
public.search_items_bm25_terms.stamp	pg_catalog.text/-1	pg_catalog.default
public.search_items_queue.item_id	pg_catalog.text/-1	pg_catalog.default
public.search_items_queue.kind	pg_catalog.text/-1	pg_catalog.default
public.search_term_queue.artifact_id	pg_catalog.uuid/-1	-
public.search_term_queue.id	pg_catalog.int8/-1	-
public.search_term_queue.issue_key	pg_catalog.text/-1	pg_catalog.default
public.search_term_queue.item_id	pg_catalog.uuid/-1	-
public.search_term_queue.kind	pg_catalog.text/-1	pg_catalog.default
public.search_term_queue.old_search	pg_catalog.tsvector/-1	-
public.server_processes.dashboard_build	pg_catalog.text/-1	pg_catalog.default
public.server_processes.heartbeat_at	pg_catalog.timestamptz/-1	-
public.server_processes.owner_lock_protocol	pg_catalog.int4/-1	-
public.session_owners.login	pg_catalog.text/-1	pg_catalog.default
public.session_owners.session_id	pg_catalog.text/-1	pg_catalog.default
public.session_projects.project_key	pg_catalog.text/-1	pg_catalog.default
public.session_projects.session_id	pg_catalog.text/-1	pg_catalog.default
public.session_reached_projects.project_key	pg_catalog.text/-1	pg_catalog.default
public.session_reached_projects.session_id	pg_catalog.text/-1	pg_catalog.default
public.session_titles.session_id	pg_catalog.text/-1	pg_catalog.default
public.session_titles.title	pg_catalog.text/-1	pg_catalog.default
public.session_titles.titled_at	pg_catalog.timestamptz/-1	-
public.task_progress_owed.issue_key	pg_catalog.text/-1	pg_catalog.default
public.user_agent_thread_dismissed.message_id	pg_catalog.uuid/-1	-
public.user_threads.artifact_id	pg_catalog.uuid/-1	-
public.user_threads.dismissed_at	pg_catalog.timestamptz/-1	-
public.user_threads.issue_key	pg_catalog.text/-1	pg_catalog.default
public.user_threads.kind	pg_catalog.text/-1	pg_catalog.default
public.user_threads.last_reply_id	pg_catalog.uuid/-1	-
public.user_threads.login	pg_catalog.text/-1	pg_catalog.default
public.user_threads.project_key	pg_catalog.text/-1	pg_catalog.default
public.user_threads.read_through	pg_catalog.timestamptz/-1	-
public.user_threads.replied_at	pg_catalog.timestamptz/-1	-
public.user_threads.thread_id	pg_catalog.uuid/-1	-
public.user_threads.version	pg_catalog.int8/-1	-
public.workflow_nodes.attributes	pg_catalog.jsonb/-1	-
public.workflow_nodes.id	pg_catalog.text/-1	pg_catalog.default
public.workflow_nodes.kind	pg_catalog.text/-1	pg_catalog.default
`

const applyLayoutCallIdentities = `
array_agg	{"builtins":[{"execution_identity_sha256":"03a407a202ae164a67c120fbd11636a6415569bf374b2b17b50d686273582efb","signature":"pg_catalog.array_agg(pg_catalog.anyarray)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"ed43f2a2d1ed3f55c96df10ae4e534e339ffef3bc2206eae5ffa679c2d0f9226","signature":"pg_catalog.array_agg(pg_catalog.anynonarray)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"}],"created":[]}
array_append	{"builtins":[{"execution_identity_sha256":"261074e77bcc765d33fb327e09e5e32e046fa53c530fc29a9d20ab589275601d","signature":"pg_catalog.array_append(pg_catalog.anycompatiblearray,pg_catalog.anycompatible)","source_sha256":"3fa61334d48c29fd9cf52f74d146ce6ffb0bc32527209ca32d09fb7bff1eeee2"}],"created":[]}
array_fill	{"builtins":[{"execution_identity_sha256":"288c606cb4bf77a63e701840754a9faaf10942fe842da9cccf509490afed2786","signature":"pg_catalog.array_fill(pg_catalog.anyelement,pg_catalog._int4)","source_sha256":"079f882770dc71c12bc117db0c1bbee1f585cce9abe54574611433587d1e46aa"},{"execution_identity_sha256":"406423586bfbc899a08d0de84944bb6df36468e21f105a7885d9e300f8f59153","signature":"pg_catalog.array_fill(pg_catalog.anyelement,pg_catalog._int4,pg_catalog._int4)","source_sha256":"0f3fccd96120c9c1aef13f3032b649c397088e05e2c685452162886eeba16a7f"}],"created":[]}
array_length	{"builtins":[{"execution_identity_sha256":"42fcedfe442856ed5d38be2e96e44834d0d9157a8939a3fd5f9fcbdde3dd99b0","signature":"pg_catalog.array_length(pg_catalog.anyarray,pg_catalog.int4)","source_sha256":"675a66c152131d115a65429bac4ab35c780a4fea6a61cff754b41d64be32c7d1"}],"created":[]}
array_position	{"builtins":[{"execution_identity_sha256":"19f518b947a6b4b9a27a6de94707bb7047bd61305d069767d8d1b99097f961b4","signature":"pg_catalog.array_position(pg_catalog.anycompatiblearray,pg_catalog.anycompatible)","source_sha256":"0092b109ee0b578f9f2af765d667339e7c080bf84acbead25160659901e17878"},{"execution_identity_sha256":"39af2cbcca473b055df99bd970492eecf08bf30979b84ae605cde3904b881dd6","signature":"pg_catalog.array_position(pg_catalog.anycompatiblearray,pg_catalog.anycompatible,pg_catalog.int4)","source_sha256":"d9fcdc2a46f7fefa9454b72346b4d41689ae214633addaf21aac65ebcacc627c"}],"created":[]}
array_to_string	{"builtins":[{"execution_identity_sha256":"8f3300c2b32a273744850755d598e382b5ed73e1f128f9c604449e3b3bf19d94","signature":"pg_catalog.array_to_string(pg_catalog.anyarray,pg_catalog.text)","source_sha256":"6058f8274898f86d0ea477d73837b94e33974fc83d15686935b805b93f2411fd"},{"execution_identity_sha256":"9d209a28d93a67d2e6169526febda982322905cf1813795b3f870b9d3db8f634","signature":"pg_catalog.array_to_string(pg_catalog.anyarray,pg_catalog.text,pg_catalog.text)","source_sha256":"6399d51b97ececb98b134722bbd7bd945cbbf8cccd10fe587747299a192413db"}],"created":[]}
artifact_review_carried_version	{"builtins":[],"created":[{"execution_identity_sha256":"ce63a8604d4369907cbb9a4e0044770f27a165e561f6607e58c4b3d657cde210","signature":"public.artifact_review_carried_version(pg_catalog.uuid,pg_catalog.int4,pg_catalog.text,pg_catalog.jsonb,pg_catalog.text)","source_sha256":"39677ea22df3c045a269476fbb8d55454445a64329cf8a948bf975666f1cbb5a"}]}
artifact_review_named_version	{"builtins":[],"created":[{"execution_identity_sha256":"c97e1fd10f19ae4fa93675e471c50d5da4b123d8b15eb58f4ff8be83d1ead05f","signature":"public.artifact_review_named_version(pg_catalog.int4,pg_catalog.text)","source_sha256":"655075da2af737fd73895c2702d742e0ca30bed1034bae014769e55565c32935"}]}
artifact_reviews_own_row	{"builtins":[],"created":[{"execution_identity_sha256":"d653572c72995f5fc09f14f02d43871881ba30a847250235aaf2961c8cce1ea7","signature":"public.artifact_reviews_own_row(pg_catalog.xid)","source_sha256":"cf2f21bf5ca16fb0f468a8147addbc6930f0c2697f9cc063ca9645f1c516c74f"}]}
artifact_version_text_sha256	{"builtins":[],"created":[{"execution_identity_sha256":"87f15a3b350aacb8df6c27e6cd1a29208258c1f3b9fa0b8f75c49ccbf8526480","signature":"public.artifact_version_text_sha256(pg_catalog.uuid,pg_catalog.int4)","source_sha256":"fbdd78cb3352f219985e08304986602540539d1e111ea2e8847de00a9ab14d69"}]}
ascii	{"builtins":[{"execution_identity_sha256":"dbf6345e0c3944e8b2b268672ccd4df13c9119268e04dfe78d2da185870e2b83","signature":"pg_catalog.ascii(pg_catalog.text)","source_sha256":"c543ece81605c7d202121c62080a0db4020fc2c75bfac35d101d7f3e93c93949"}],"created":[]}
ask_search_suffix	{"builtins":[],"created":[{"execution_identity_sha256":"26ccac766f6e2bb3018cdbb1c620e1a74bb90366144535afdff7dec03fdb94ea","signature":"public.ask_search_suffix(pg_catalog.jsonb,pg_catalog.jsonb)","source_sha256":"b22c946d6c4658a480cf2fb27070b6d9cd359cc5a208a2bae1811d1ef8eeaf44"}]}
asks_approved_review_identity_readable	{"builtins":[],"created":[{"execution_identity_sha256":"3c4e3b0e46b4989b803727d02be0da48876058a8cce39fe7ad3b73c1e2986cd6","signature":"public.asks_approved_review_identity_readable(pg_catalog.jsonb)","source_sha256":"06ec54276fa104d2a915916b599d688787faf96562c8b52cafc324df68f9fb1a"}]}
attribution_keys	{"builtins":[],"created":[{"execution_identity_sha256":"85f94c0606c359eea67c74408094f52b3023defd7eaa3f6efb3ff081f95003c4","signature":"public.attribution_keys(pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog._text)","source_sha256":"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"}]}
attribution_reading	{"builtins":[],"created":[{"execution_identity_sha256":"d7c0203dbab4927510e0a5319cc3c8d1aab312a0e0d4e86b0943cb176234a08c","signature":"public.attribution_reading()","source_sha256":"4e837a5029d85054f716af1330012e47e1477b69fe7c127decd81452b807f22d"}]}
backlink_ask_of_part	{"builtins":[],"created":[{"execution_identity_sha256":"ba6af3ecc444f306eaa716f9c0420d1ffa556997462200c58978fa641134aa12","signature":"public.backlink_ask_of_part(pg_catalog.text)","source_sha256":"93e32746a4b129a1617f9b1218b8744692afd552e689644d43b9d19bb0f7abe9"}]}
backlink_mark_links	{"builtins":[],"created":[{"execution_identity_sha256":"c08d5288fb9eac3ca9d6218befbce403be3cd9f37a7134d63bfbd1e0d114a02f","signature":"public.backlink_mark_links(pg_catalog._text,pg_catalog._text)","source_sha256":"83feda8628ea522986df97418f311ed125664eeba05891a91403cb652f61dc95"}]}
backlink_mark_pending	{"builtins":[],"created":[{"execution_identity_sha256":"d7fee5eddb10f9158ae42c5d9ceaf0737c4cdce4b2cd5e6d48bbe2749291ffeb","signature":"public.backlink_mark_pending(pg_catalog.text,pg_catalog._text)","source_sha256":"9aff46b1054d71512b74be529c7e1660563c4fa71f5beaca87d03e384d1c78f8"}]}
block_id_key	{"builtins":[],"created":[{"execution_identity_sha256":"b7a8b7753da6db1243e443af46160bbeb16c62747a33b2a465fc9f99d91b133d","signature":"public.block_id_key(pg_catalog.text)","source_sha256":"af0a42f01a0e9aabe999d86f724c1c33e3e8cdbf07da714b13e97f474a9bb460"}]}
bool_or	{"builtins":[{"execution_identity_sha256":"9b90ab3f872f2371196de3210bd3eb9be51fe871a66451c6ab9682849eea776e","signature":"pg_catalog.bool_or(pg_catalog.bool)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"}],"created":[]}
btrim	{"builtins":[{"execution_identity_sha256":"8e5b9f491ea18291c039b546b11ff461359294a57a026e84d39bbe82c0e31a1e","signature":"pg_catalog.btrim(pg_catalog.bytea,pg_catalog.bytea)","source_sha256":"0aca848f58716cf0e1df5fc484e7e00ab1b3227e97dd7d4a826bfc2b2ab1158c"},{"execution_identity_sha256":"4a29950459a7f0ad7d2573a3ab03fb32aca57aa721d3cf3a42918ee3c044aba6","signature":"pg_catalog.btrim(pg_catalog.text)","source_sha256":"eec661e6a2d6f27702734cde296cfbd31231a3135b1348994721e43e456eff9d"},{"execution_identity_sha256":"18d564905efd457710d88e8271c2377d4b52d210ba47988b3cdc68e50815aa78","signature":"pg_catalog.btrim(pg_catalog.text,pg_catalog.text)","source_sha256":"28ffe05f19359c2c561a9c9d623e662b1b4bfa9bbdffc1263a79b460a68de448"}],"created":[]}
cardinality	{"builtins":[{"execution_identity_sha256":"049295a7deb9b5cea032b9c2a4a566c5e418cefd49056317f443ac34677807f8","signature":"pg_catalog.cardinality(pg_catalog.anyarray)","source_sha256":"e873d0cfa6f2822fab2c575d97afcdf982b534803100450a0ab1af811a83a7e5"}],"created":[]}
check_states_head_holders	{"builtins":[],"created":[{"execution_identity_sha256":"3fd627ab0debda4a20e522388d15685ec578c5932e144613a5e395fd474cb987","signature":"public.check_states_head_holders(pg_catalog._text,pg_catalog.int4,pg_catalog.bool)","source_sha256":"5c67d6467cf7ccfdf02bfba8f3b14e9b55eb96e671976e4eb894a057b1692002"}]}
check_states_issue_repo	{"builtins":[],"created":[{"execution_identity_sha256":"e06b577999fb00e1d9f66fafb490ad8df9e7711c3ba46104f8ea5ca512c1c1fa","signature":"public.check_states_issue_repo(pg_catalog.text)","source_sha256":"9f5f4b822837f4a217b57ae63740f9c61372fbb31d632c301a642399bf5956ae"}]}
check_states_link_holders	{"builtins":[],"created":[{"execution_identity_sha256":"6dfb923492663ec002a37277717e573730c0f41bec1c2244dde8afab4f55e853","signature":"public.check_states_link_holders(pg_catalog._text,pg_catalog.int4)","source_sha256":"e0a6c96cdbb58f1ce370e0eb6fa65639f5cd9fe5d3a83c62ccd7517fe97d16f0"}]}
check_states_owe	{"builtins":[],"created":[{"execution_identity_sha256":"3a362dfa277f9b99ba5e3be14924edf27409bdea3b9763b83b42a62027379eec","signature":"public.check_states_owe(pg_catalog.text)","source_sha256":"4e4fb7a697b68f4b3986eb895b92572b378ed0946cc7cf3278598d6e00defb77"}]}
check_states_owe_ci_attesters	{"builtins":[],"created":[{"execution_identity_sha256":"0f56c95f358916a3bdd610db70329242c26478b762fc939399830e4bfbb83b73","signature":"public.check_states_owe_ci_attesters(pg_catalog._text)","source_sha256":"3f0a207d02c595cd063ac31f14edb3a92253bb51eec7c1486f198ab271f808d6"}]}
check_states_owe_pull_request	{"builtins":[],"created":[{"execution_identity_sha256":"13225ef902e54b4ece12e92ae0e2b8be51e0efb3a7c3eb22c1d2774c87c9f45a","signature":"public.check_states_owe_pull_request(pg_catalog.text,pg_catalog.int4)","source_sha256":"415831557a2d12513a5c6eca760cdc2ff78b45bfcf94a339549e34d5e606bffe"}]}
check_states_repo_spellings	{"builtins":[],"created":[{"execution_identity_sha256":"66b43e3dfdb8f6d4fbb84c1432adfdb7dbcb8677b736628975975e6b10114069","signature":"public.check_states_repo_spellings(pg_catalog.text)","source_sha256":"fa562e0f5089db19086024ecd088596e7959f6f0349743eae36f22efebffad1d"}]}
ci_evidence_repository_id	{"builtins":[],"created":[{"execution_identity_sha256":"72c0a5028952656570797a899b170f2da874c562114c59e9391523cc9ee87335","signature":"public.ci_evidence_repository_id(pg_catalog.text)","source_sha256":"0874d3026d1309f2ddc38287f874457907cfa58a300d06947ec166b61f56d157"}]}
ci_suite_newest_attempt	{"builtins":[],"created":[{"execution_identity_sha256":"dc037988c23e14a9f31f44df103ab02e9278f6b9a592c125ee4521c4372da49f","signature":"public.ci_suite_newest_attempt(pg_catalog.int8)","source_sha256":"652866f7d327078ed5f899053a97b00a06d98d916a78afd723bb287c7bde45e1"}]}
ci_window_evidence_stamp	{"builtins":[],"created":[{"execution_identity_sha256":"240b69a744e9ce57fea455d255e7f24ae8a73e8262932922794ed113f0342a38","signature":"public.ci_window_evidence_stamp(pg_catalog.text,pg_catalog.text)","source_sha256":"57432db54b38db375a4edce05e3ae41fbe988233f4e614bdeced50939d5b4bf9"}]}
clock_timestamp	{"builtins":[{"execution_identity_sha256":"1e5323c950be05d5fd356cd5658208affd0baa7f8f67ea771017bea44a936e92","signature":"pg_catalog.clock_timestamp()","source_sha256":"a59ae724e96588d28a8825cf3c2d70304e5fb5ef12865b14979d554ecd6c2a34"}],"created":[]}
comment_list_mark	{"builtins":[],"created":[{"execution_identity_sha256":"3edf98f02c37ed5a70d6528571aa76fc3f361d2c195f8341a0c3c86f98d8c3aa","signature":"public.comment_list_mark(pg_catalog.text,pg_catalog.uuid,pg_catalog.uuid)","source_sha256":"4798b5cf3dd8e5913e4845baf2c92580912ff6a6587e9e7283e67ad170890dd0"}]}
comment_list_mark_below	{"builtins":[],"created":[{"execution_identity_sha256":"55bd6d3a52a09346d2ea52e5f1e30c995c472df8240f430b99ba2c3436a02684","signature":"public.comment_list_mark_below(pg_catalog._uuid)","source_sha256":"1bb69a2d2a541b5e573af9e01c319c2dd2a7105099f1138adb19290785fc1f26"}]}
comment_list_mark_document	{"builtins":[],"created":[{"execution_identity_sha256":"3ec6e01cef6e0a1dedbd86f27b9adcc983768a9cf33dd494983bb23e71f78ad6","signature":"public.comment_list_mark_document(pg_catalog.uuid,pg_catalog.text)","source_sha256":"e2235a8b104e66df10a8687887c94e15a287e51dc1a1508be83f470bc9d413cd"}]}
comment_list_mark_scope	{"builtins":[],"created":[{"execution_identity_sha256":"bb0c682a39bed5c0892cde83bc1c83f589c49c21eb2a6602a032d663102ba86e","signature":"public.comment_list_mark_scope(pg_catalog._uuid)","source_sha256":"977f8f5d921c91ea934f7eb280a08a0bd4d34589c9232af8a662cea9c9e25df0"}]}
comment_quoted_item	{"builtins":[],"created":[{"execution_identity_sha256":"55244a5463852374389f864bd09d84b25a01db9d9a957656ad531133856a654c","signature":"public.comment_quoted_item(pg_catalog.text)","source_sha256":"e50b66eaa2e3d83eaf6a3984e9bf4188911fb051f511b8f19b808a8b6c47cce3"}]}
concat_ws	{"builtins":[{"execution_identity_sha256":"0a5922d8152925f7f474554131da471d93dacff66d511372fcf0a860a3b50153","signature":"pg_catalog.concat_ws(pg_catalog.text,pg_catalog.any)","source_sha256":"f08d62c4c1dfbf5d0d356498f5dd2b3f8bbfef62635036a091598582078af58c"}],"created":[]}
convert_from	{"builtins":[{"execution_identity_sha256":"b298cc6f7f79e4917a0dca9a90ba1b5a2519d4e705c5d13a426c33d772771883","signature":"pg_catalog.convert_from(pg_catalog.bytea,pg_catalog.name)","source_sha256":"3b639272f0c9b9f96d9a596fa2da7ee87a22a51085330134299fdc5ec2f7f0fa"}],"created":[]}
convert_to	{"builtins":[{"execution_identity_sha256":"5c0cfd52b57ad535b33b2c30eebfa4a36bb5ac1932513ced2f683d92ffef175c","signature":"pg_catalog.convert_to(pg_catalog.text,pg_catalog.name)","source_sha256":"af07fe48c5300d745a3f0b763f4f3be3c30f169a07a6cc6ad2ca643bf5527342"}],"created":[]}
count	{"builtins":[{"execution_identity_sha256":"33e4e124fb5bbea7162ce3ee2fab9b433447888cb087ccfb444688a5c15fe603","signature":"pg_catalog.count()","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"bfc1092799b777b6ecc0306ca065cc601ec5f19f606640ea7a386d2d17a53f31","signature":"pg_catalog.count(pg_catalog.any)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"}],"created":[]}
current_database	{"builtins":[{"execution_identity_sha256":"3b18f64608ef9a44ca2dc22ee77e7482077027c788ea4fbf7c7cb0dba86202ec","signature":"pg_catalog.current_database()","source_sha256":"d802c2d22b41f8ed246c011959116b9e77e2f7600129b606b7582861791e556c"}],"created":[]}
current_setting	{"builtins":[{"execution_identity_sha256":"a153925da4744e1f26119d96b7e0cfaeb6643107f0ee75fa914f687fd5be0707","signature":"pg_catalog.current_setting(pg_catalog.text)","source_sha256":"9977a9615782b453226ebcb230942b1bd56500c690c20ce00c6d5c8fd925708b"},{"execution_identity_sha256":"e23620d81bfd8fa678bf177c97265666868b67b1753ae967dfe1e48c55ef7e06","signature":"pg_catalog.current_setting(pg_catalog.text,pg_catalog.bool)","source_sha256":"51c7d03bc682c20f62b0c72ffcd6a86f932b1f83a4d2a5ad4a3b150e3b8b0c5f"}],"created":[]}
decode	{"builtins":[{"execution_identity_sha256":"9b61d265fcded9acf1f97bd8e8551fce88e4f4c36b5937a7fc4826cb165ff104","signature":"pg_catalog.decode(pg_catalog.text,pg_catalog.text)","source_sha256":"1108fc2f7a4d3cf0fdc2c44b698237edc5085e8a3c04802b0540625b146fc37c"}],"created":[]}
delivery_change_log	{"builtins":[],"created":[{"execution_identity_sha256":"f95089fdc69985afa352f5589ba4c83845ccd95461a02c6ea6498540bc25b757","signature":"public.delivery_change_log(pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.timestamptz,pg_catalog.timestamptz)","source_sha256":"2cfe2c743347cfd8d0333a3fbbc42f804afad666e72b61c6caa692688adde820"}]}
delivery_change_log_pending	{"builtins":[],"created":[{"execution_identity_sha256":"5a16310804bbd1355f00e1bced7a5716f2cdea0e1b5dd170ccdf608d8a35d894","signature":"public.delivery_change_log_pending(pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.timestamptz,pg_catalog.timestamptz)","source_sha256":"b8032e549588591e7beb5985d41cf71b2c3d6dc7d198a309948fd3eb58530657"}]}
delivery_rank_advance_issue	{"builtins":[],"created":[{"execution_identity_sha256":"fe1aeeb3696bc2339dfb2f98703843050fe6a844472aa1f18c1a9253962f6b61","signature":"public.delivery_rank_advance_issue(pg_catalog.text)","source_sha256":"4fbf365825b3b9a1c9622ca016b39d02ca0711d3cc61d0a4170cdd3c3626d611"}]}
delivery_rank_advance_project	{"builtins":[],"created":[{"execution_identity_sha256":"fe1aeeb3696bc2339dfb2f98703843050fe6a844472aa1f18c1a9253962f6b61","signature":"public.delivery_rank_advance_project(pg_catalog.text)","source_sha256":"319122278334ec430b30fbedfbe720b8e8ce35eae279f6f1f674168f0536adc7"}]}
embeddings_enqueue	{"builtins":[],"created":[{"execution_identity_sha256":"3e8817eb07a1dfe80ce128b00bd87ec0c3b994196938cc4fff1db26835358e1e","signature":"public.embeddings_enqueue(pg_catalog.text,pg_catalog.text,pg_catalog.text)","source_sha256":"ea24728c27e36a55f0b359c87464f42175f71ffa192cec111ae60a82c6a2303d"}]}
embeddings_owner_project_key	{"builtins":[],"created":[{"execution_identity_sha256":"47a413aafd992be68aa14a7b9394a93760dedce84b6b0d516ec0621b042d68df","signature":"public.embeddings_owner_project_key(pg_catalog.text,pg_catalog.text)","source_sha256":"56a857228009b42414439d71a1e91e51dc18e909bce7c34d031243cd7b830359"}]}
encode	{"builtins":[{"execution_identity_sha256":"0bf331ef42e748b54d0072199654ed70876af90078f706ed017cac2b626dcb28","signature":"pg_catalog.encode(pg_catalog.bytea,pg_catalog.text)","source_sha256":"be713d6aeb8ec9087441696c491db9eaefd926c1309cab3448d0c28cb0fbdd7f"}],"created":[]}
every	{"builtins":[{"execution_identity_sha256":"9b90ab3f872f2371196de3210bd3eb9be51fe871a66451c6ab9682849eea776e","signature":"pg_catalog.every(pg_catalog.bool)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"}],"created":[]}
extract	{"builtins":[{"execution_identity_sha256":"830cbc46bc4a4700bf5d8fb72ba2110af796766aa8717e79650c083f98943204","signature":"pg_catalog.extract(pg_catalog.text,pg_catalog.date)","source_sha256":"f25b5b256c514ee7dc946481cb09b7c8451e52f8c0bc67cfa46f88cc6d6feeb5"},{"execution_identity_sha256":"c9aade121aaeadb0346f85de9c3e729c40dc5add7129d3ad42f073266346d12b","signature":"pg_catalog.extract(pg_catalog.text,pg_catalog.interval)","source_sha256":"5fd41bc74b132e9de9fbca4b82189e26cb314bcb77e8a2f7f6776f9238943f7c"},{"execution_identity_sha256":"fb95d6e704db1973bf9de7452d383eb65101838376f8dc25c16a13cdfc89a09c","signature":"pg_catalog.extract(pg_catalog.text,pg_catalog.time)","source_sha256":"43f0467a8059385fa26cbf75125c829f2bc29059ac1e359790ce9194de6213b8"},{"execution_identity_sha256":"3e8ae2527b26d4ddd3d7c3746feea1c07660cd6689ee69056ed4eeb78bb93db5","signature":"pg_catalog.extract(pg_catalog.text,pg_catalog.timestamp)","source_sha256":"82e5e2009565aaa696fdfe9e9f9420a9a89fdb62f5e1baed9e8a68c791ca0267"},{"execution_identity_sha256":"afddc75fcbad7793dd11684d3fec1dbcd0b9a64a07fefb29c22344eacbbe4149","signature":"pg_catalog.extract(pg_catalog.text,pg_catalog.timestamptz)","source_sha256":"317453805f2a22d09a8af0561b51b49675edeec4aebc53368ff9b3fe344c0bdd"},{"execution_identity_sha256":"4c327754e61a5686140b6057062ef24a29affca5921a35326f6372aff21b5962","signature":"pg_catalog.extract(pg_catalog.text,pg_catalog.timetz)","source_sha256":"413e46bd470ea3faf0e0848e6e7e1cebdbbd109a0e025bfcda0ce80b0ce7ff31"}],"created":[]}
floor	{"builtins":[{"execution_identity_sha256":"802d828ce58717856381dd96861db8955ecba0099bcf4f367feed21e297fc8cc","signature":"pg_catalog.floor(pg_catalog.float8)","source_sha256":"e96257b15e9a7fea3f046b6a1c07a7bd1b1a958387c2dec250ccdd65a31582ef"},{"execution_identity_sha256":"340f56720c8b0a48ef341a2dd3092b17862e25c967881d44376d08621aac29c7","signature":"pg_catalog.floor(pg_catalog.numeric)","source_sha256":"63be88372827cef81288a808b341876f75d2c86faf471422f7ea0b854591d676"}],"created":[]}
format	{"builtins":[{"execution_identity_sha256":"beace1c59ccdc2c4905acf92d141345d59a42cc987a36ce0f253f68391c67345","signature":"pg_catalog.format(pg_catalog.text)","source_sha256":"47a44bc37c06103dc67d7ddcd6664d910e7ae0c3f12f50b707363a651100f7d2"},{"execution_identity_sha256":"0a5922d8152925f7f474554131da471d93dacff66d511372fcf0a860a3b50153","signature":"pg_catalog.format(pg_catalog.text,pg_catalog.any)","source_sha256":"55848498a003326d2f64856f8ceb14feea4718c087e174b98a65cdebcc63b6a9"}],"created":[]}
generate_series	{"builtins":[{"execution_identity_sha256":"474d0e051aa31206772749957a861b90150df625a748abb793e8235f40425e3e","signature":"pg_catalog.generate_series(pg_catalog.int4,pg_catalog.int4)","source_sha256":"b92558be3995fe579c0ca87ffaacbfb38fa67c374f37282f36ad127854c64193"},{"execution_identity_sha256":"a536665d1686610d343da7109fb2dd58bd461369b159f6410f365612e4b276d0","signature":"pg_catalog.generate_series(pg_catalog.int4,pg_catalog.int4,pg_catalog.int4)","source_sha256":"236c438df82d9f89dc728600f4b9e323985b86c9e31cf4498e3d5048e6d9886f"},{"execution_identity_sha256":"f1291cfe453ebc52da1bdbab3387dcec7a623c11556f76348eea82b577558258","signature":"pg_catalog.generate_series(pg_catalog.int8,pg_catalog.int8)","source_sha256":"e4d37aa461892c3a0dcd56c08eda10f3024c05dde1ffc7c82118f0d92ef69501"},{"execution_identity_sha256":"5d0834ab52940cd68191e4001e542a6cc3a3bc48bfd16ef3b2187cdf23bbda69","signature":"pg_catalog.generate_series(pg_catalog.int8,pg_catalog.int8,pg_catalog.int8)","source_sha256":"2635fe08f7fc193ee5b464833f742fc9e5b803b9c88a05e5b725cbb78541fe87"},{"execution_identity_sha256":"529078bb687ceff2e6a6a72c2b4f576da95788aece5d9c3b869b8ce297fd0fc3","signature":"pg_catalog.generate_series(pg_catalog.numeric,pg_catalog.numeric)","source_sha256":"c6d7453da83db3e7431b82d783baf8ecd281f16b60e9fa205d19b612475fdf7c"},{"execution_identity_sha256":"e01db969177951579339ed8e7e79b05055f3deee8b429dacb76d07b3fa359524","signature":"pg_catalog.generate_series(pg_catalog.numeric,pg_catalog.numeric,pg_catalog.numeric)","source_sha256":"9a3f675c6548ed881cdbbf0e2cd15522cdb2b57a8b5c9504c3e41d51ccbc403d"},{"execution_identity_sha256":"36bc0b936e4bcebf3cff2f3c5258b8962dce70abb14c9e721ff876369deba59b","signature":"pg_catalog.generate_series(pg_catalog.timestamp,pg_catalog.timestamp,pg_catalog.interval)","source_sha256":"19afaa53da2b6efa2eaff8bba9626e62999c4208496a64ea2153b09780f94d78"},{"execution_identity_sha256":"9bd5394ccf6ba3398a98eaae6cc1a1b6f90ae8f9afaba18f7e5c0f179c144beb","signature":"pg_catalog.generate_series(pg_catalog.timestamptz,pg_catalog.timestamptz,pg_catalog.interval)","source_sha256":"7391e3576e84742cf7c9e169d8fff199e9cc1e2536cc6a6ec243a087c376dd6d"},{"execution_identity_sha256":"af44d3d7deba4b434da682eea9eb509a4883e62217dc4cfd1fde240968998952","signature":"pg_catalog.generate_series(pg_catalog.timestamptz,pg_catalog.timestamptz,pg_catalog.interval,pg_catalog.text)","source_sha256":"f6e13abf8be0022703ced3010c61856eb6121ac9229ab85a66ce3bc9d29df412"}],"created":[]}
get_byte	{"builtins":[{"execution_identity_sha256":"abd2766f3b0d65c09dc7574f1328228b8c28e4f82fb8bcbcb0de89960c83fa38","signature":"pg_catalog.get_byte(pg_catalog.bytea,pg_catalog.int4)","source_sha256":"7e21d8604d41192aa4948eb3b43f1aa1d9f15807bbb89cb002c7dfa74b83051c"}],"created":[]}
hashtext	{"builtins":[{"execution_identity_sha256":"dbf6345e0c3944e8b2b268672ccd4df13c9119268e04dfe78d2da185870e2b83","signature":"pg_catalog.hashtext(pg_catalog.text)","source_sha256":"260a10a1bbab59741ef30dd22ab89e1427c986ce3f22d8fc4df3dc034898b50c"}],"created":[]}
hashtextextended	{"builtins":[{"execution_identity_sha256":"e1dbcb40875ed3cb813b7fdcf79297db80710ae46c6daba71d46e321ba0f3e99","signature":"pg_catalog.hashtextextended(pg_catalog.text,pg_catalog.int8)","source_sha256":"328175c9145edcd28ada1392550e9ac3fe0d16d9d46a0ae166206ebff6d61c39"}],"created":[]}
issue_embedding_spec	{"builtins":[],"created":[{"execution_identity_sha256":"a69f2933149de903113cf0327b64faaffec8c0b2a92f4cc3fb9d3d4379319a8b","signature":"public.issue_embedding_spec(pg_catalog.text)","source_sha256":"92dd6bb201151339807f292c7eb3780c5ad417e3bb0d62eccdc45b3d946c1a64"}]}
issue_embedding_text	{"builtins":[],"created":[{"execution_identity_sha256":"e3ffdf6f346efe5ae798092f82a78a9dff0ed24eb4d4cf79f3db7485324e90b3","signature":"public.issue_embedding_text(pg_catalog.text,pg_catalog.text)","source_sha256":"39b8a7d714a0330249f17d2510660561bb605d69c157b1345fe83a7d1a49b0d0"}]}
issue_resolved_recompute	{"builtins":[],"created":[{"execution_identity_sha256":"e3a49858db04f661f38b7c6e39df10311e82f8f4932c49b8416b1ff7ea8df8df","signature":"public.issue_resolved_recompute(pg_catalog._text,pg_catalog.bool)","source_sha256":"50d16da0ba3b4bebf58b29b3f5c87260ee101021358e3dfbfecc5733774f6a88"}]}
issue_search_vector	{"builtins":[],"created":[{"execution_identity_sha256":"9ad08b397d2bb8ba55cefca3a88fd30a9c025bd8c2ef1b961b6b2c4917da16e2","signature":"public.issue_search_vector(pg_catalog.text,pg_catalog.text,pg_catalog.text)","source_sha256":"8954dc62dc16dc5163ec4b9f992ffd29755a4ae29f72d28156ea83bbf81fbfb1"}]}
json_build_object	{"builtins":[{"execution_identity_sha256":"271d01f9ec53500b3bae27a6d8f464d12525aee1434be808f5c14da70a39d9e0","signature":"pg_catalog.json_build_object()","source_sha256":"0a0f180b52dfd3c3b26ce71d8d7defe79066f06243bededfc297cb8829a07b66"},{"execution_identity_sha256":"6f8d85ca6217077dfd19b04ff7b2d6a3ac611955bd2008275ff2bb4efc384f3b","signature":"pg_catalog.json_build_object(pg_catalog.any)","source_sha256":"dd224956c78e358c02341a54877cb6351e51a6c0d23e35a5824b30ded5732dd7"}],"created":[]}
json_typeof	{"builtins":[{"execution_identity_sha256":"32fd040c2481ffcd273375cb8bd9cd947a8ef30911514500bc8e10f7dd8433a4","signature":"pg_catalog.json_typeof(pg_catalog.json)","source_sha256":"0f64a5dbd7fd8c4554c4e74a772433fdfa554c70d4c0f3f12b1e393db0ed298e"}],"created":[]}
jsonb_agg	{"builtins":[{"execution_identity_sha256":"25b6bfbc4d6a859fa35ef3c57c7e1fcaa6864b6db250e7566aaf0365f5a57773","signature":"pg_catalog.jsonb_agg(pg_catalog.anyelement)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"}],"created":[]}
jsonb_array_elements	{"builtins":[{"execution_identity_sha256":"faa45294789c84570d90e5a6479bd306330292030006e71b6ae08d8610b8df30","signature":"pg_catalog.jsonb_array_elements(pg_catalog.jsonb)","source_sha256":"6f94a15251f3d2bbf5f330d494dd917e34e853e4520c27d4516d5c00dfad5afc"}],"created":[]}
jsonb_array_elements_text	{"builtins":[{"execution_identity_sha256":"6ec5baf139336806ee0eaffe732a2127157a6b28eea065f79ac389f82ccf7511","signature":"pg_catalog.jsonb_array_elements_text(pg_catalog.jsonb)","source_sha256":"ae2b80fae0c3ef90bd6dace8e2cb56c7df3c46c24b91c15d7dc5179879d57be6"}],"created":[]}
jsonb_array_length	{"builtins":[{"execution_identity_sha256":"c62a246c09d9421f265d70b832bd367b170bce58eb60182386acdc6c8e3aeb07","signature":"pg_catalog.jsonb_array_length(pg_catalog.jsonb)","source_sha256":"1c187e3a5ac3ae360aa44c2d466b14cc120784e2a082723f1ef45ca9e923f6c2"}],"created":[]}
jsonb_build_array	{"builtins":[{"execution_identity_sha256":"dec861f4fe255110ab2f70e421d8a81c879128730ddf404100b215ff9a6ac17f","signature":"pg_catalog.jsonb_build_array()","source_sha256":"47d4cf9eb7741d2fa97b664d2a84c97d37531f870867b62614e2b6b44978c4c1"},{"execution_identity_sha256":"f49f49fe6fd71b872d1bddb575952ff4a75f15a281a93a514d50170633404570","signature":"pg_catalog.jsonb_build_array(pg_catalog.any)","source_sha256":"85d878f46c17d8c6bc8a3a5f31d1dee6cbb620e66ef3fbc2159b8839edae5339"}],"created":[]}
jsonb_build_object	{"builtins":[{"execution_identity_sha256":"dec861f4fe255110ab2f70e421d8a81c879128730ddf404100b215ff9a6ac17f","signature":"pg_catalog.jsonb_build_object()","source_sha256":"9a4fb4de21ccb67ed4c7044d08726e294cc0bad57466d6ba5bd1e24ac700a4db"},{"execution_identity_sha256":"f49f49fe6fd71b872d1bddb575952ff4a75f15a281a93a514d50170633404570","signature":"pg_catalog.jsonb_build_object(pg_catalog.any)","source_sha256":"f88158c5e49171d16b355ea7fcc8717dbe2688ef6771b5fcf1e3169b261ad651"}],"created":[]}
jsonb_each	{"builtins":[{"execution_identity_sha256":"2c4271d862e1183539fd94df78ef1c8e20af6109d1aa01410fd91fb98e057239","signature":"pg_catalog.jsonb_each(pg_catalog.jsonb)","source_sha256":"4c54b035677e67f2b1ec65c32afecdf7efa2a2cd3ca4511a99957e144b0ca6d9"}],"created":[]}
jsonb_object_agg	{"builtins":[{"execution_identity_sha256":"243729cb05b8d75cd7f71566d0f3b1823f4d36b57d2ff17c31eaf2675560c00a","signature":"pg_catalog.jsonb_object_agg(pg_catalog.any,pg_catalog.any)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"}],"created":[]}
jsonb_object_keys	{"builtins":[{"execution_identity_sha256":"df4878735e427bbea93c9b3b1d2ab64bcbf987ae4c05bf6284cfe7383f07847a","signature":"pg_catalog.jsonb_object_keys(pg_catalog.jsonb)","source_sha256":"2dc4dbdea60adf0b77e39c7f4b378c7ee719a772042e4e88e818342d739f581f"}],"created":[]}
jsonb_set	{"builtins":[{"execution_identity_sha256":"be9e862825f13ce0a106ab9d859eb822c2628d1adde958cb00d8e69b6f5cb7bc","signature":"pg_catalog.jsonb_set(pg_catalog.jsonb,pg_catalog._text,pg_catalog.jsonb,pg_catalog.bool)","source_sha256":"e223b59d6eb88830ea499d456eebd393455103d6663d9578efe8265cef3ba196"}],"created":[]}
jsonb_typeof	{"builtins":[{"execution_identity_sha256":"634dd046e3daadae376c2ef758acdcd0170ef23516d5fa6def7cd0b9c0cd9a32","signature":"pg_catalog.jsonb_typeof(pg_catalog.jsonb)","source_sha256":"1133a38b17f7488574d7173918602f1fb1b417275878110a39da195e3d098e63"}],"created":[]}
lag	{"builtins":[{"execution_identity_sha256":"88b70c978f4f804222167e2ba627f60ea2a44d4f050a35cdcebbd26f8e291710","signature":"pg_catalog.lag(pg_catalog.anycompatible,pg_catalog.int4,pg_catalog.anycompatible)","source_sha256":"829e2371a8be280ea7ca2dfb14237539129568de00889bb372ad772c25d2758d"},{"execution_identity_sha256":"3ffb34c51d722af900fb2afeddb7b485afdab14c87ba7596fdaeaa58a82cff41","signature":"pg_catalog.lag(pg_catalog.anyelement)","source_sha256":"a31713e86260f9e71831b44d0e6c02f27de8ee70674483baf54d72d4fda7dd27"},{"execution_identity_sha256":"d41f274a78e64882ac31e66c38a1f3e45a8f2014a86aaa6426206700cdcf1cee","signature":"pg_catalog.lag(pg_catalog.anyelement,pg_catalog.int4)","source_sha256":"1cc9ff91625651e7658c3395b5caedcc195e0f9eb8d8bbf09fcf31ff85be7dec"}],"created":[]}
left	{"builtins":[{"execution_identity_sha256":"8d511e1eb7bf2275167d4e35afddec6ee409f4393708de40bc80c4e240e824eb","signature":"pg_catalog.left(pg_catalog.text,pg_catalog.int4)","source_sha256":"448d01f444e8210670fd01059c938511ab38b6de4da30440f34c481029472bbc"}],"created":[]}
length	{"builtins":[{"execution_identity_sha256":"9c761af4d428d69a652d4f1f2e75bf695420e91ebb40ec6cd0f77d468018ea80","signature":"pg_catalog.length(pg_catalog.bit)","source_sha256":"763aace0673cb34465a6209a69c4d3d60d3704a5caba443d31d7a8ffff62f9fb"},{"execution_identity_sha256":"231187bfca47097e517b9475a9c2b8de26e66b193044271206c29c43950354e9","signature":"pg_catalog.length(pg_catalog.bpchar)","source_sha256":"b398f90c270cbed9fe240b926a5510150ab4df921f607d31431e2de5d03404f4"},{"execution_identity_sha256":"5dc61018ace3f72365bb5ff434549a1d57c24769cb3709ca480d534d25f48d8c","signature":"pg_catalog.length(pg_catalog.bytea)","source_sha256":"cd56b9e0812bc1ff57743b7494cd31af253b923d43ebc98e7ce6a91b27069b1e"},{"execution_identity_sha256":"ca5842fe377828d9e474ce467331770a63991330cfef030b8774a2de344f2d5b","signature":"pg_catalog.length(pg_catalog.bytea,pg_catalog.name)","source_sha256":"0892423181765e5f606919651962c47806c60b29637597578407d1ad858cec19"},{"execution_identity_sha256":"592c8132acdaa7ee29ca51d8bb7ee14a86099cf587000b1885996990b971d0b4","signature":"pg_catalog.length(pg_catalog.lseg)","source_sha256":"0e3baabcd6c743a7b60031030e52e99b79ec2029641266fc59c58c5fc4f3f32d"},{"execution_identity_sha256":"c9995cd5d8feb817e290f4472e52a9a4114802bc7131e0caa347b92b74c8b7a5","signature":"pg_catalog.length(pg_catalog.path)","source_sha256":"251f0e9fc43a3609248dde8615f63a14862d6a91954c89b2149a91313de1d0ad"},{"execution_identity_sha256":"dbf6345e0c3944e8b2b268672ccd4df13c9119268e04dfe78d2da185870e2b83","signature":"pg_catalog.length(pg_catalog.text)","source_sha256":"7fa8c48959d8fea01a53e2cefb705455632f8708ff621f3f87ae9c285dd1b846"},{"execution_identity_sha256":"d604dfff5743880132ebff56f2306c2b5847b877fc776a08eefb8188a9901556","signature":"pg_catalog.length(pg_catalog.tsvector)","source_sha256":"cd0b0521192ae67f5772c36a9347fcefdf1fe856f604a059c84b645bf65c22ef"}],"created":[]}
lower	{"builtins":[{"execution_identity_sha256":"9e22fe6992a5666ebd0e3138bc37f886749bd39def0ccc4eec6e804fbe3358a1","signature":"pg_catalog.lower(pg_catalog.anymultirange)","source_sha256":"db82d52389fe43bb61b11c5f4c979aefb0012118bd0780618660a44f439d7a1f"},{"execution_identity_sha256":"d2bfc13a8456b5e1df093f64017ee3884a519fddfdf9673b7376e43bfa732793","signature":"pg_catalog.lower(pg_catalog.anyrange)","source_sha256":"688860ae0b9dc7ac838f10401cd515b4a63ace8fcb92018399f345856aa19444"},{"execution_identity_sha256":"4a29950459a7f0ad7d2573a3ab03fb32aca57aa721d3cf3a42918ee3c044aba6","signature":"pg_catalog.lower(pg_catalog.text)","source_sha256":"8c6fb1e9e37a1aea1d308c785192e1a17d71cef08c7f50a68d2e0ab292b2e7f4"}],"created":[]}
ltrim	{"builtins":[{"execution_identity_sha256":"8e5b9f491ea18291c039b546b11ff461359294a57a026e84d39bbe82c0e31a1e","signature":"pg_catalog.ltrim(pg_catalog.bytea,pg_catalog.bytea)","source_sha256":"0940fdf84ad1b0299d54f835d6c574248517f717b3927dac1b8b48576eb983e7"},{"execution_identity_sha256":"4a29950459a7f0ad7d2573a3ab03fb32aca57aa721d3cf3a42918ee3c044aba6","signature":"pg_catalog.ltrim(pg_catalog.text)","source_sha256":"8d88b57babcf5265ed84702ce136ccdb9458f7b4d74774003010c593511679fd"},{"execution_identity_sha256":"18d564905efd457710d88e8271c2377d4b52d210ba47988b3cdc68e50815aa78","signature":"pg_catalog.ltrim(pg_catalog.text,pg_catalog.text)","source_sha256":"a95e72b30e205d155bcaa8d3d858e0764a4305de971f5ba5cfffb8e71d46aa9f"}],"created":[]}
make_interval	{"builtins":[{"execution_identity_sha256":"ec3969631e6156beb5f30a016ccca15c2a2727a26bd3596142e744fa7c696792","signature":"pg_catalog.make_interval(pg_catalog.int4,pg_catalog.int4,pg_catalog.int4,pg_catalog.int4,pg_catalog.int4,pg_catalog.int4,pg_catalog.float8)","source_sha256":"eeb02a8271a87eb70b0fcca13156434cd56ba8b9894bc6578f2761aeb5e2bbc8"}],"created":[]}
max	{"builtins":[{"execution_identity_sha256":"03a407a202ae164a67c120fbd11636a6415569bf374b2b17b50d686273582efb","signature":"pg_catalog.max(pg_catalog.anyarray)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"0d2e320b1c11c2587f4eea88cf1571e5a13c6f530f0596154f379e0d16add056","signature":"pg_catalog.max(pg_catalog.anyenum)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"6530acb4b2ebfc939ee2f76f7d73fd0cf90ec082555e5952da71e66690ffe17a","signature":"pg_catalog.max(pg_catalog.bpchar)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"95d19c71b1153a4eac28a2be2ffec5b2097b0fda8bef1861193676be4ede21b6","signature":"pg_catalog.max(pg_catalog.bytea)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"fabe2f1f63bb8dedfec169bf6b01e03c6008e91e8a2536389a81b1c692931398","signature":"pg_catalog.max(pg_catalog.date)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"1344f734826901642c75bc0a853dbccb9301128e43752619ad3303c59f60d176","signature":"pg_catalog.max(pg_catalog.float4)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"eb17264555acea4119c009007653455f523de1fa165b6033cc45e5f97de0e2ee","signature":"pg_catalog.max(pg_catalog.float8)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"50be83ab7b6c4eb255fda3376469de7093d16f93ba0af11d35d99949015397a5","signature":"pg_catalog.max(pg_catalog.inet)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"c696859cf24ae32de4ab729d74473b3e44e219d5dbd6253c3610043fdf0d1515","signature":"pg_catalog.max(pg_catalog.int2)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"081e72a1e8c56e2195866c4287e5d27ffc2b2c016545a9c5be52e99a12d2166f","signature":"pg_catalog.max(pg_catalog.int4)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"2397ed44300cd72ed50d844b618e6ae283083dbd8ca8409a4b9a3cbdbdd82a25","signature":"pg_catalog.max(pg_catalog.int8)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"405c4bba52ba4dff639421739b83fd336ee38d60c020b27122453986d1bdb2b6","signature":"pg_catalog.max(pg_catalog.interval)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"a0d9b3b3ab2836b3a97e02b1e4e24532c6d2c90c5213e44fff11d7c920547690","signature":"pg_catalog.max(pg_catalog.money)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"024fdea3e5c5c6ec4d9d635dd365c9af59147e57fc7cb7738b57ffe77ee04307","signature":"pg_catalog.max(pg_catalog.numeric)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"7ac8efd71619fadefdb25cf5bf69f98acb04367c0ae269e37da709ffdeb9a996","signature":"pg_catalog.max(pg_catalog.oid)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"30238f3c7ef0bc8c57e6689d60fc86164752c061229b7852dcb4e8be713ccf80","signature":"pg_catalog.max(pg_catalog.pg_lsn)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"1d4f25528cdd74d90609e5135d763bff3dee7aba9b5a6f008ed1e79b5db90e1f","signature":"pg_catalog.max(pg_catalog.record)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"f5c15a2dca14854d88a5c270e2cf0410d13936d751ae7ca0b1de701d5e6420f9","signature":"pg_catalog.max(pg_catalog.text)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"c9e83f45fe9efd8bd157680ecda892a97b5438cf349ea296cf56774ea59cc6bf","signature":"pg_catalog.max(pg_catalog.tid)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"d93c25c0a8fbeeabf4a491513fef189f0655cbbbd43d71cc335c18ab720a537c","signature":"pg_catalog.max(pg_catalog.time)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"bad6a1a99a19f4690af2ee61e93e0801e29adae5f89d8b85822a4d13bb4b1892","signature":"pg_catalog.max(pg_catalog.timestamp)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"13db3d506039e65765a28724f6adee83859a6a3cf885f292a892a2d5282e6b55","signature":"pg_catalog.max(pg_catalog.timestamptz)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"9c70ccd493c6301f872040055bebab598320b7b42e6dc8f4095adb88d0851bc0","signature":"pg_catalog.max(pg_catalog.timetz)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"6097f30d53e5c6ed245e70c2c5704424d791e16a77885201706d41e8cbbc0eb4","signature":"pg_catalog.max(pg_catalog.xid8)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"}],"created":[]}
md5	{"builtins":[{"execution_identity_sha256":"c3855416b8f4b0651908543f48fe554b56f4a7a2780cdce07843ff4578ba5787","signature":"pg_catalog.md5(pg_catalog.bytea)","source_sha256":"a85f5f064aad78b8df27d4abc15368575bd2e10e6263f1af0b20941c004182cf"},{"execution_identity_sha256":"e7fcff17cdcfd435bbb1a2c9ffb5f9b876a327f0d423aaf09650072881098ded","signature":"pg_catalog.md5(pg_catalog.text)","source_sha256":"9d14fdfdae2dca08fc56976f47ff8ce05d9b5dba940190faff6c3c132ac4ad2f"}],"created":[]}
meaning_vectors_owner	{"builtins":[],"created":[{"execution_identity_sha256":"6c90478e5360a1c3d4584d7a2c2364ad6911d20bd0ef01b05f54d8d03fdde5d8","signature":"public.meaning_vectors_owner(pg_catalog.text,pg_catalog.text)","source_sha256":"648004ddcfede58d2114d6f1c526a0b3f93e3ac83f3fb04998e1f53a698e6c0c"}]}
meaning_vectors_queue_owner_if_source	{"builtins":[],"created":[{"execution_identity_sha256":"7bd09680d8a09452438a28b0040539fcd22b27aefc31757d3d5795005266a883","signature":"public.meaning_vectors_queue_owner_if_source(pg_catalog.text,pg_catalog.text)","source_sha256":"54de3c3681485869471d15ee58811be5865d248f529e47f2c135d50d6b45bb2d"}]}
meaning_vectors_sync	{"builtins":[],"created":[{"execution_identity_sha256":"6195ad30108537a0ad664170a65f05529210df4f1cee406535b185589d7001fc","signature":"public.meaning_vectors_sync(pg_catalog.text,pg_catalog.text,pg_catalog.text)","source_sha256":"74b13e476ca0dc07cddec2e557274b53a8612d2d351cdcb3e089584d7aa9f5e1"}]}
meaning_vectors_sync_owner	{"builtins":[],"created":[{"execution_identity_sha256":"7bd09680d8a09452438a28b0040539fcd22b27aefc31757d3d5795005266a883","signature":"public.meaning_vectors_sync_owner(pg_catalog.text,pg_catalog.text)","source_sha256":"48587a2450c8f346bf4efab55c25129c253c625057d624260057a9346a5650e1"}]}
merge_bot_claim_candidates	{"builtins":[],"created":[{"execution_identity_sha256":"3e2b3daf03551b6a9b564ce337e66475ac4c0ca5fe9833bea0b5a2dfe9519291","signature":"public.merge_bot_claim_candidates(pg_catalog.text)","source_sha256":"d2eac9ee6b02c51af62ccd6b4532e88295859e70dc7dcff88f77f2f7e1b75c94"}]}
merge_bot_claimed_issue	{"builtins":[],"created":[{"execution_identity_sha256":"03d268ba2d9d8a8f89df23cb936816c4a58e88f080c132acb3d6d8b63c5f8369","signature":"public.merge_bot_claimed_issue(public.pull_request_heads,pg_catalog.timestamptz)","source_sha256":"5ae9800680708e6f7b1e76c4886e3d51d2247746f5af3666162451d7eb06eda1"}]}
merge_bot_linked_issue	{"builtins":[],"created":[{"execution_identity_sha256":"394dcdf98911fc57a9733cca01206c542abc607d3cd5ed0ffa4afdb9afc86344","signature":"public.merge_bot_linked_issue(pg_catalog.text)","source_sha256":"93119961563a8951d4529e0578c560a022763b6626aaefd3d3df3386c34fe943"}]}
merge_window_dispatch_rows	{"builtins":[],"created":[{"execution_identity_sha256":"417c91b4b1550b4fa3cb9bc8ad4ab084d8736c668b7df26a9f04b6cbbde704d8","signature":"public.merge_window_dispatch_rows(pg_catalog._text,pg_catalog.text,pg_catalog.text,pg_catalog.timestamptz)","source_sha256":"45854263c159706eec88af4b0aab8dc91b86ea601c9cf7c4c484193aa9045946"}]}
merge_window_issue_pulls	{"builtins":[],"created":[{"execution_identity_sha256":"8f08092c4cc835e29e38def4a7cbbcf11d3ce8f7d2f7df35324ba8bb624f8978","signature":"public.merge_window_issue_pulls(pg_catalog.text)","source_sha256":"b87f35ea984c54dc8f3caa7f90e73a00feda8e7748d5a46635ce1dda3b4a7f8c"},{"execution_identity_sha256":"d8627511793fdeeea31b62dde1e82a1b127c7ac51241b14cad9e112c7f8d7d48","signature":"public.merge_window_issue_pulls(pg_catalog.text,pg_catalog._text)","source_sha256":"cc86d7467512c436030fd6e0eb46f91c80189f7e14b65d390e04471b909b05bf"}]}
merge_window_journal_claimed_dispatch_changes	{"builtins":[],"created":[{"execution_identity_sha256":"96e267d1ec59dc0f77e9d7556fa3c9049667b761ef85176846ec1079cecb6230","signature":"public.merge_window_journal_claimed_dispatch_changes(pg_catalog._text)","source_sha256":"752be51a21c3dff7840da7fe804ed571a86a4aa966ccb5d9c4f446abeb1e43c3"}]}
min	{"builtins":[{"execution_identity_sha256":"03a407a202ae164a67c120fbd11636a6415569bf374b2b17b50d686273582efb","signature":"pg_catalog.min(pg_catalog.anyarray)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"0d2e320b1c11c2587f4eea88cf1571e5a13c6f530f0596154f379e0d16add056","signature":"pg_catalog.min(pg_catalog.anyenum)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"6530acb4b2ebfc939ee2f76f7d73fd0cf90ec082555e5952da71e66690ffe17a","signature":"pg_catalog.min(pg_catalog.bpchar)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"95d19c71b1153a4eac28a2be2ffec5b2097b0fda8bef1861193676be4ede21b6","signature":"pg_catalog.min(pg_catalog.bytea)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"fabe2f1f63bb8dedfec169bf6b01e03c6008e91e8a2536389a81b1c692931398","signature":"pg_catalog.min(pg_catalog.date)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"1344f734826901642c75bc0a853dbccb9301128e43752619ad3303c59f60d176","signature":"pg_catalog.min(pg_catalog.float4)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"eb17264555acea4119c009007653455f523de1fa165b6033cc45e5f97de0e2ee","signature":"pg_catalog.min(pg_catalog.float8)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"50be83ab7b6c4eb255fda3376469de7093d16f93ba0af11d35d99949015397a5","signature":"pg_catalog.min(pg_catalog.inet)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"c696859cf24ae32de4ab729d74473b3e44e219d5dbd6253c3610043fdf0d1515","signature":"pg_catalog.min(pg_catalog.int2)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"081e72a1e8c56e2195866c4287e5d27ffc2b2c016545a9c5be52e99a12d2166f","signature":"pg_catalog.min(pg_catalog.int4)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"2397ed44300cd72ed50d844b618e6ae283083dbd8ca8409a4b9a3cbdbdd82a25","signature":"pg_catalog.min(pg_catalog.int8)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"405c4bba52ba4dff639421739b83fd336ee38d60c020b27122453986d1bdb2b6","signature":"pg_catalog.min(pg_catalog.interval)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"a0d9b3b3ab2836b3a97e02b1e4e24532c6d2c90c5213e44fff11d7c920547690","signature":"pg_catalog.min(pg_catalog.money)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"024fdea3e5c5c6ec4d9d635dd365c9af59147e57fc7cb7738b57ffe77ee04307","signature":"pg_catalog.min(pg_catalog.numeric)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"7ac8efd71619fadefdb25cf5bf69f98acb04367c0ae269e37da709ffdeb9a996","signature":"pg_catalog.min(pg_catalog.oid)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"30238f3c7ef0bc8c57e6689d60fc86164752c061229b7852dcb4e8be713ccf80","signature":"pg_catalog.min(pg_catalog.pg_lsn)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"1d4f25528cdd74d90609e5135d763bff3dee7aba9b5a6f008ed1e79b5db90e1f","signature":"pg_catalog.min(pg_catalog.record)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"f5c15a2dca14854d88a5c270e2cf0410d13936d751ae7ca0b1de701d5e6420f9","signature":"pg_catalog.min(pg_catalog.text)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"c9e83f45fe9efd8bd157680ecda892a97b5438cf349ea296cf56774ea59cc6bf","signature":"pg_catalog.min(pg_catalog.tid)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"d93c25c0a8fbeeabf4a491513fef189f0655cbbbd43d71cc335c18ab720a537c","signature":"pg_catalog.min(pg_catalog.time)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"bad6a1a99a19f4690af2ee61e93e0801e29adae5f89d8b85822a4d13bb4b1892","signature":"pg_catalog.min(pg_catalog.timestamp)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"13db3d506039e65765a28724f6adee83859a6a3cf885f292a892a2d5282e6b55","signature":"pg_catalog.min(pg_catalog.timestamptz)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"9c70ccd493c6301f872040055bebab598320b7b42e6dc8f4095adb88d0851bc0","signature":"pg_catalog.min(pg_catalog.timetz)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"6097f30d53e5c6ed245e70c2c5704424d791e16a77885201706d41e8cbbc0eb4","signature":"pg_catalog.min(pg_catalog.xid8)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"}],"created":[]}
moved_to_reach	{"builtins":[],"created":[{"execution_identity_sha256":"22fa1f257743888a8e0b6363c8dadf607b07f812f9314f23fa46ab02f922cac8","signature":"public.moved_to_reach(pg_catalog.text)","source_sha256":"5c04edbbdf0a6cf7908d13460911b5fb3af327d6ba219fa811ec69f4e38d08ec"}]}
nextval	{"builtins":[{"execution_identity_sha256":"494f736e7ba94b44e6e361ec858ba12d582a7ee7cae087a45327c9f3095fb780","signature":"pg_catalog.nextval(pg_catalog.regclass)","source_sha256":"db21712e72b47165971ceda49e2cf6a3a05e729f109585f8867024d0240d299e"}],"created":[]}
now	{"builtins":[{"execution_identity_sha256":"80a486a99e5c5d60927f2333e36987d2d6600f2861cb0cd365181460c13dd1ef","signature":"pg_catalog.now()","source_sha256":"ed5eb9a37e2d8231af3388319b941995f6dc8755c56043d0cc52b5fe405a87de"}],"created":[]}
octet_length	{"builtins":[{"execution_identity_sha256":"9c761af4d428d69a652d4f1f2e75bf695420e91ebb40ec6cd0f77d468018ea80","signature":"pg_catalog.octet_length(pg_catalog.bit)","source_sha256":"6b7e7f9d95a735abdcd9801d6cdac21108ed95a9edfac4ae2ce2c18d9604dae3"},{"execution_identity_sha256":"231187bfca47097e517b9475a9c2b8de26e66b193044271206c29c43950354e9","signature":"pg_catalog.octet_length(pg_catalog.bpchar)","source_sha256":"c30e4639145997fdc9691344e60b1e327cbbf30d5e88af3e69bb779b1ebd5770"},{"execution_identity_sha256":"5dc61018ace3f72365bb5ff434549a1d57c24769cb3709ca480d534d25f48d8c","signature":"pg_catalog.octet_length(pg_catalog.bytea)","source_sha256":"cd56b9e0812bc1ff57743b7494cd31af253b923d43ebc98e7ce6a91b27069b1e"},{"execution_identity_sha256":"dbf6345e0c3944e8b2b268672ccd4df13c9119268e04dfe78d2da185870e2b83","signature":"pg_catalog.octet_length(pg_catalog.text)","source_sha256":"4c1abfec51c6575dee20965f9a14957af6dba905c38723c57de511c4df134d82"}],"created":[]}
owner_lock_fleet_read	{"builtins":[],"created":[{"execution_identity_sha256":"c3608888d14c0688cf9a098bdfb0f09edaf0a23c49dc5a0ad465f3d92de4f2f8","signature":"public.owner_lock_fleet_read(pg_catalog.float8,pg_catalog.float8)","source_sha256":"d9cd94d16ed872881548b0141a4deecd7cdf52f635abee103ff87a46ce0a820b"}]}
pg_advisory_xact_lock	{"builtins":[{"execution_identity_sha256":"94d0311e40f06f968d05cf675455a8f40c2de43edc2908b52fce98198edda5c2","signature":"pg_catalog.pg_advisory_xact_lock(pg_catalog.int4,pg_catalog.int4)","source_sha256":"f56620ec5b2f6deb02e0e87c9b4138d513374cc8106f87ac5efc98e5003e8812"},{"execution_identity_sha256":"c88591f4ae0db919849109cb23e44d93b9609d3ad6dfde46a906b4be79eec7bc","signature":"pg_catalog.pg_advisory_xact_lock(pg_catalog.int8)","source_sha256":"bc619d81732bd309484cd1d42b15c04159f7f370a4480411418b8d09d75c5b95"}],"created":[]}
pg_advisory_xact_lock_shared	{"builtins":[{"execution_identity_sha256":"94d0311e40f06f968d05cf675455a8f40c2de43edc2908b52fce98198edda5c2","signature":"pg_catalog.pg_advisory_xact_lock_shared(pg_catalog.int4,pg_catalog.int4)","source_sha256":"f7fe6bc4cf0271d1238d5231403fecaa17b1c4079e29397a156fc880f8a55acb"},{"execution_identity_sha256":"c88591f4ae0db919849109cb23e44d93b9609d3ad6dfde46a906b4be79eec7bc","signature":"pg_catalog.pg_advisory_xact_lock_shared(pg_catalog.int8)","source_sha256":"429a634957f918e8198f5d96f209eb4a9a9650738c9841855ed7a334f99201a4"}],"created":[]}
pg_char_to_encoding	{"builtins":[{"execution_identity_sha256":"23a3eef361cc2f0aa1bad7ff8debd55c3baba64ce11b90c87e62436423e4a86e","signature":"pg_catalog.pg_char_to_encoding(pg_catalog.name)","source_sha256":"8ccf969c6418f99b64fc6ebe7e420ea62cb581c02e5361781c8df2b8ce4a8ba1"}],"created":[]}
pg_column_toast_chunk_id	{"builtins":[{"execution_identity_sha256":"7442c980a72ca63ce19b0acb7d48faa449e00ea635446cb0912fc7a0f2f662d9","signature":"pg_catalog.pg_column_toast_chunk_id(pg_catalog.any)","source_sha256":"9c6d78cc9111aa252c32ec22cf2839e68ace0aafe8ce353b361da71e23347582"}],"created":[]}
pg_current_xact_id	{"builtins":[{"execution_identity_sha256":"6ae0fdfabff649421a1d2242e20c1bfbcb9ae6548365a73dc19e303b1cfd7974","signature":"pg_catalog.pg_current_xact_id()","source_sha256":"80371d813b9ab845b215a597fc1a0856614caced1bdb5f1d1e8aa17fba2240ac"}],"created":[]}
pg_database_collation_actual_version	{"builtins":[{"execution_identity_sha256":"89554002a9346aee27496a6eb932e8fd19efd1f62d6376f19403cb7aa304dbb4","signature":"pg_catalog.pg_database_collation_actual_version(pg_catalog.oid)","source_sha256":"468e78452bd14939061ddf8c93254dff20310a4f98d747fb0ef3898145f8ff90"}],"created":[]}
pg_encoding_to_char	{"builtins":[{"execution_identity_sha256":"98501d633cdc776b35bacbe5fc131c5276ecca532bd78e87885204b6e1df9016","signature":"pg_catalog.pg_encoding_to_char(pg_catalog.int4)","source_sha256":"aa45c5e191c5d374813ab2f06fd4e049c06d21c79688f54614f2b4920b31eb1f"}],"created":[]}
pg_input_is_valid	{"builtins":[{"execution_identity_sha256":"7258825571bd4fd97e37a44b24c7a06c3fcae4baf1113ae0287d0ec65b77f71a","signature":"pg_catalog.pg_input_is_valid(pg_catalog.text,pg_catalog.text)","source_sha256":"726ee00c59dd19915d2a70d76b18c31843da4ecf1c10772cfc82e95402d9f92b"}],"created":[]}
pg_notify	{"builtins":[{"execution_identity_sha256":"e22915b248a40f1d382fb86d6bc9253db5705122a76877618b8513054777d6f2","signature":"pg_catalog.pg_notify(pg_catalog.text,pg_catalog.text)","source_sha256":"5ef238f4a7a5148a5a3c37cac3f6a1106302045cd2f8a95ca77ab19a47aee1d7"}],"created":[]}
pg_try_advisory_xact_lock	{"builtins":[{"execution_identity_sha256":"91cf2459d67d2787dde1382001253870145746aa64e897e41a9386f4c36b3399","signature":"pg_catalog.pg_try_advisory_xact_lock(pg_catalog.int4,pg_catalog.int4)","source_sha256":"c7ece348743b1584662e334b948483280a9a9cb097dcf67c05c810be8ce6d99a"},{"execution_identity_sha256":"455ef6100199a921b5156c774d478d9dfd43b49c13f770583223afd72d1eca97","signature":"pg_catalog.pg_try_advisory_xact_lock(pg_catalog.int8)","source_sha256":"3f7a7d8af4356c65fd23a7018dd2ae2439e593f3a1201cdf1a1dc1633be272ed"}],"created":[]}
pg_try_advisory_xact_lock_shared	{"builtins":[{"execution_identity_sha256":"91cf2459d67d2787dde1382001253870145746aa64e897e41a9386f4c36b3399","signature":"pg_catalog.pg_try_advisory_xact_lock_shared(pg_catalog.int4,pg_catalog.int4)","source_sha256":"68159e3f8e55a5da99a6b1934b83f622563ba8b880aaf5928ae3a6d31b21b21d"},{"execution_identity_sha256":"455ef6100199a921b5156c774d478d9dfd43b49c13f770583223afd72d1eca97","signature":"pg_catalog.pg_try_advisory_xact_lock_shared(pg_catalog.int8)","source_sha256":"66a4d513546c0a0da4730e2504158892bd08d95ba9c88a065923094648dc05c9"}],"created":[]}
pg_xact_status	{"builtins":[{"execution_identity_sha256":"29058457eaaee64791d18b974222eb3c1a4e9291ab7c51c376acb058d7efea66","signature":"pg_catalog.pg_xact_status(pg_catalog.xid8)","source_sha256":"ab204ba69c4f3f390986856f6a22fbdc7b2bb4702a8b2fd7f18e8fc1d94891dd"}],"created":[]}
priority_members_lock	{"builtins":[],"created":[{"execution_identity_sha256":"6ab9e6b6cb35102acc852be6bcccec807d785ec0b0f202fa9b691a2d4a1edcb1","signature":"public.priority_members_lock()","source_sha256":"c7936aecf957d51b9184e68fa580df48e20ecf41339ce355de94adc0313a43b1"}]}
priority_members_lock_shared	{"builtins":[],"created":[{"execution_identity_sha256":"6ab9e6b6cb35102acc852be6bcccec807d785ec0b0f202fa9b691a2d4a1edcb1","signature":"public.priority_members_lock_shared()","source_sha256":"e1793ffc79a48f66bfbed07aa2f351ada04039b2b9bb2499330909e96c0e6fa3"}]}
priority_members_recompute	{"builtins":[],"created":[{"execution_identity_sha256":"d75f62029df1022c5e34e2414fb4eaed9466cabe477ad5e2871d970979c3057c","signature":"public.priority_members_recompute(pg_catalog._text,pg_catalog.text,pg_catalog.bool)","source_sha256":"81719d6e073762dae610dd700398e96540af732ef859ac6516400908ed76e78d"}]}
priority_members_trigger_lock	{"builtins":[],"created":[{"execution_identity_sha256":"8e43ac366954563787f731a48891ce735b05665b2b43318604ca87e5e50df72b","signature":"public.priority_members_trigger_lock(pg_catalog.text,pg_catalog.bool)","source_sha256":"2037bea3761b8706a2de107d7526909baf8df959bb4dfc0af5ea05635f2f5f85"}]}
pull_request_head_in_repo	{"builtins":[],"created":[{"execution_identity_sha256":"076e4b8e43055b8889b42c82ec782f3b753c8b20f49cd963499ab8274c7a2e13","signature":"public.pull_request_head_in_repo(pg_catalog.text,pg_catalog.int4)","source_sha256":"c0675cc9a350d7bb67b6498f38ea53824e8f7f66ec15ad7c3a25a53c30b0d7d2"}]}
pull_request_texts_keys	{"builtins":[],"created":[{"execution_identity_sha256":"cfa913c0be226c90fc028448d01d5d5f2044086f0e990ea090ff90a52554ec46","signature":"public.pull_request_texts_keys()","source_sha256":"0245c3d6964a7c672264a9b6fe642d5f417848d50a481924b8f251fa7975ffbe"}]}
question_document_bump	{"builtins":[],"created":[{"execution_identity_sha256":"e810fcf84fba73c5dbf88ea1519cb96d18295d4af55c4c6a528ddfc820ffd61a","signature":"public.question_document_bump(pg_catalog.uuid)","source_sha256":"0428a6d0c3b6c4c49da7a64b895b35a2c6fd1837386c352d84e41702b399a8b6"}]}
question_owner_bump	{"builtins":[],"created":[{"execution_identity_sha256":"8a9c5014f2d1b569aade1cbb43ee662ac3e7150fcbc290868c054d15d165c81b","signature":"public.question_owner_bump(pg_catalog.text,pg_catalog.uuid)","source_sha256":"b8d0efe6c12d26c380b573280187cafd9929e774aaacbda3c0aa85c497647549"}]}
question_project_bump	{"builtins":[],"created":[{"execution_identity_sha256":"7227498b3a0bdbfc809aae3cb44d227582fdc27b527c9215c0449d7ead0eb0d6","signature":"public.question_project_bump(pg_catalog.text)","source_sha256":"df355c7de68680980027b8842ef458b103983c584a72d23747281bfb51a28a8e"}]}
question_version_bump	{"builtins":[],"created":[{"execution_identity_sha256":"62f315373049e95766a8c7b61a4b58e93b882e50f1842a5014f85411bb8b2f6a","signature":"public.question_version_bump(pg_catalog.uuid,pg_catalog.int4)","source_sha256":"ee3d3743ec36b73992be9bdf7f55e464a8b01e0c76c8a5655696e499598968d4"}]}
recompute_issue_session	{"builtins":[],"created":[{"execution_identity_sha256":"44caafb70278dbc63882f04e1f875c1812f97738468eeccdfdd0698af1ac4ac0","signature":"public.recompute_issue_session(pg_catalog.text,pg_catalog.text)","source_sha256":"8f2ed31158e076b1091d93929cbfec3f17b4dc0d67eb3c0a07728d17e5b0af01"}]}
regexp_match	{"builtins":[{"execution_identity_sha256":"3a7fbb17ddb4679a24003e7e9d1c4af9e0a1d153c05d039617c366bb0d7d1601","signature":"pg_catalog.regexp_match(pg_catalog.text,pg_catalog.text)","source_sha256":"1d0bfc00ece0f28d315bf093bf9f6577b5d9c6ff1dec61b068c55aa648ee63db"},{"execution_identity_sha256":"0574f5b2aac40fa828c3db86eaba937ee42399d23416336178621a9472e5ce80","signature":"pg_catalog.regexp_match(pg_catalog.text,pg_catalog.text,pg_catalog.text)","source_sha256":"978387405ac1079bf27c688adeb363bca0c2a128e1d791c93573f4e2e89f669d"}],"created":[]}
regexp_matches	{"builtins":[{"execution_identity_sha256":"e682024e0d5d1f8edb4545460501029c16b564cee21100ace47345c4b20ee1e3","signature":"pg_catalog.regexp_matches(pg_catalog.text,pg_catalog.text)","source_sha256":"3f377670f67a4fee2de0ebc99b03dc7bf9547bc7982d6694d97dec0e222beecb"},{"execution_identity_sha256":"19b01159d225dbc1192878b91b239584650eb9585b67bc1c77fcd6b2eda067f5","signature":"pg_catalog.regexp_matches(pg_catalog.text,pg_catalog.text,pg_catalog.text)","source_sha256":"e19f0a4c651c8a23a4f75daeb231d0d427140396be24f5e66ae9c64573cf1556"}],"created":[]}
regexp_replace	{"builtins":[{"execution_identity_sha256":"aac7d069e1fd27e21646712e937cbce2314a98b286f2b015e165b88aa19643f1","signature":"pg_catalog.regexp_replace(pg_catalog.text,pg_catalog.text,pg_catalog.text)","source_sha256":"8844bae87b8b04e0954ec784f1e2923fcff5dba8145dc56b97aeb3e78b9f209c"},{"execution_identity_sha256":"2dd8a96d62fb9b1c6c73051d08cb762b7ce214301541078e2af28f6814893b5d","signature":"pg_catalog.regexp_replace(pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.int4)","source_sha256":"ef496fa86ed19239a3b26e734e99cd5cef9ae00f174ab3d4785f7fe12e3e8367"},{"execution_identity_sha256":"afd0fd343c6c8cfc2467e65fe8c523cd2eafc9fd6470afc8ed7711f819ff11af","signature":"pg_catalog.regexp_replace(pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.int4,pg_catalog.int4)","source_sha256":"05c6880e01435799d51633d14c26c68312a75157d39368ecdcab6c715c7afc56"},{"execution_identity_sha256":"ab84fdfa01b925055c93c8992d66590e1be0bbe1a16388f2ffbaef93359560c4","signature":"pg_catalog.regexp_replace(pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.int4,pg_catalog.int4,pg_catalog.text)","source_sha256":"13dfa8ae5fcab3a78c103f7583947dd3f450a1415e82b7f0b5dd9d9b02308835"},{"execution_identity_sha256":"aba8d478080730bdafd0ddb33765ea4299f26dec0d7015a4a1a475ec499a6e99","signature":"pg_catalog.regexp_replace(pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.text)","source_sha256":"114665b510e1260cf329075966bcf5a83bb8285b67b442a7adf066b175d708b4"}],"created":[]}
replace	{"builtins":[{"execution_identity_sha256":"221db846b7eedbae9f8ee31e1842d2eb5a5af20b80757e86a0b2d8cee8d936ed","signature":"pg_catalog.replace(pg_catalog.text,pg_catalog.text,pg_catalog.text)","source_sha256":"b7423d62177e73aa6cb89eb72bb00ea1802aee89c4b9213fc8aca26de9ef2d81"}],"created":[]}
reverse	{"builtins":[{"execution_identity_sha256":"4a8b4fb56885eca4a01ce95c3ff47e8474a5e372000687107bd73040147feacb","signature":"pg_catalog.reverse(pg_catalog.bytea)","source_sha256":"c72fe717e310b2a93e34880be8c7353e19074ea4b1c579fd0595c05cd0820ac4"},{"execution_identity_sha256":"4a29950459a7f0ad7d2573a3ab03fb32aca57aa721d3cf3a42918ee3c044aba6","signature":"pg_catalog.reverse(pg_catalog.text)","source_sha256":"4cefb3f4b1dc49761cb25517f6befe92fce41486db95dc7ebdac24553424ded5"}],"created":[]}
row_number	{"builtins":[{"execution_identity_sha256":"b3900f46edde992a998846add51a4189496b6cd66d411a1d97c99eda505a39e3","signature":"pg_catalog.row_number()","source_sha256":"d40de5d9700f621e0ee7742bf761440d3fff17371a55ac2d505188706a1f5f2b"}],"created":[]}
search_coverage_issue_inputs	{"builtins":[],"created":[{"execution_identity_sha256":"fec69bb4d61934ea7504cdc58313294cf9261b946448998d5f0dcd9675f2694b","signature":"public.search_coverage_issue_inputs(pg_catalog.text,pg_catalog.timestamptz,pg_catalog.text,pg_catalog.xid)","source_sha256":"3897dd84defb9d8aabaafdc752dda25f5aa2678f22d3756cfec227220cb3e771"}]}
search_coverage_issue_refresh	{"builtins":[],"created":[{"execution_identity_sha256":"d3ed096f908760e3bd1bf40257027c4027f3f057a0b6d96417b37fffb064747f","signature":"public.search_coverage_issue_refresh(pg_catalog.text)","source_sha256":"2c6dc8634f5f964f8bc3377f7be95d444943c8b1c3b5b7003151796ae1270cfa"}]}
search_document_text	{"builtins":[],"created":[{"execution_identity_sha256":"c87e6430856746eacb59e2d9bfe2b951e3482878488a75d85b4c67e653c13122","signature":"public.search_document_text(pg_catalog.text)","source_sha256":"6bfe2ca4c520158d2277087c61a03eceb294045f31cb9f1733c07a296ad07250"}]}
search_items_bm25_config	{"builtins":[],"created":[{"execution_identity_sha256":"23534beb9367f39891c79175e766797a7e7ed4b2223a0f827260f137efb49333","signature":"public.search_items_bm25_config()","source_sha256":"1a7d2b4970fb8f26caf4ebe37dd67cdd6a81e8ec20d168297cd8936d2b15de25"}]}
search_items_bm25_fieldnorm	{"builtins":[],"created":[{"execution_identity_sha256":"8ba7f9a7f7505bea9676bbe45118e4855bf4dd91ce47dfd369ad649fddfd5f8a","signature":"public.search_items_bm25_fieldnorm(pg_catalog.int4)","source_sha256":"b8784f7121dbf358ae1221fe0cae72b70d7fa603a3d0a9ff55706b67dcec7e82"}]}
search_items_bm25_fingerprint	{"builtins":[],"created":[{"execution_identity_sha256":"3c61754d36cdcb5170c2325d9ce92976c07efaae842e9637016e91d061408c8e","signature":"public.search_items_bm25_fingerprint(pg_catalog.regconfig)","source_sha256":"415686c2425984668d41762a5901b04ec862ea471c3d6a87ef03380385772ecf"}]}
search_items_bm25_min_bytes	{"builtins":[],"created":[{"execution_identity_sha256":"1b40287d85c35a8f45e405c8a2c3d9f627c915e948c4f68bf3d86cdc1cd0da0b","signature":"public.search_items_bm25_min_bytes()","source_sha256":"34efc5e1d84a93fd419ec58a799ee425757af1b57a2c927658bc3c3f67dd5958"}]}
search_items_bm25_terms_of	{"builtins":[],"created":[{"execution_identity_sha256":"4ae4dabc8671061b6b93737e04c113f2abfff4384f0316664791757b830ea69a","signature":"public.search_items_bm25_terms_of(pg_catalog.text)","source_sha256":"c29332dd58ae511d46a2fb5b6ada6dc9efe598c93afcabd2c2eefbb7a42c65eb"}]}
search_text	{"builtins":[],"created":[{"execution_identity_sha256":"77d3d74c9cba53a0f0596269717ed648684a401dc9445e1d2a280e9db570decb","signature":"public.search_text(pg_catalog.text)","source_sha256":"a945b1c642ab8faca2862b6ed1aefc55f54a6316a64306007cdca93c1db68386"}]}
search_vector	{"builtins":[],"created":[{"execution_identity_sha256":"8d89537ee1653a356795ba12c8ebe354b8122cf0e6fcae73cc443fe9e1e11637","signature":"public.search_vector(pg_catalog.text,pg_catalog.text)","source_sha256":"a11ceaffb999f111aa4fcb97ced771a19c2f686816fcbd578862cad6567d9fb5"}]}
set_config	{"builtins":[{"execution_identity_sha256":"2d78f408fdfff2c06e4783d95f7f922878eb5876ecb4aa9ed10784a6a68bc415","signature":"pg_catalog.set_config(pg_catalog.text,pg_catalog.text,pg_catalog.bool)","source_sha256":"74a0b026539f6b79975d1a9ced7e674d15a4eb3b67994eb9398bcef0b7c2523b"}],"created":[]}
setweight	{"builtins":[{"execution_identity_sha256":"7e2a4ddccaeddda1faf7962f10038034616fe400ad20828efbb2145aba9844a8","signature":"pg_catalog.setweight(pg_catalog.tsvector,pg_catalog.char)","source_sha256":"752cba2c436da2b6927f0cfd457e24b0eaf9392c8a8dce93850d41b3ad9db305"},{"execution_identity_sha256":"e8e7f76d4fc6b64e4f132dcb36dc4d87acf130d7de18203afa6056fd7c1930f4","signature":"pg_catalog.setweight(pg_catalog.tsvector,pg_catalog.char,pg_catalog._text)","source_sha256":"b5437c174f3a42d607915e6966ce9ace4ebe2543460e1f0e5d69a17827b68c29"}],"created":[]}
sha256	{"builtins":[{"execution_identity_sha256":"ec1c5c746bc1be4e3759f102114b3d892145d25b5b92dc5c7f0aca8da514877e","signature":"pg_catalog.sha256(pg_catalog.bytea)","source_sha256":"c1f5ee49e4f529d103f3cd9fbf9d575196208b278e388f4c196101c7587afc29"}],"created":[]}
split_part	{"builtins":[{"execution_identity_sha256":"049e0acd128f1db26d9cb7b4d24afd4c3433500bbef47185b0f616c64e15c6b3","signature":"pg_catalog.split_part(pg_catalog.text,pg_catalog.text,pg_catalog.int4)","source_sha256":"09178820cd176090a9196a6f1f0bc225d0e450c00111dccf8a4b2e5fe709b013"}],"created":[]}
string_agg	{"builtins":[{"execution_identity_sha256":"54561ed61fa59523c477a3eebf57344b77f21b073fcffa6c55dcb0012ba82151","signature":"pg_catalog.string_agg(pg_catalog.bytea,pg_catalog.bytea)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"63185ed4e642aec009d8f9af975da8bbda017f517da5ae56668cd1762767be64","signature":"pg_catalog.string_agg(pg_catalog.text,pg_catalog.text)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"}],"created":[]}
string_to_array	{"builtins":[{"execution_identity_sha256":"426388c8f5e8b7479be0db9a55add6932cfc83a7812fc68108b5d049231cb56d","signature":"pg_catalog.string_to_array(pg_catalog.text,pg_catalog.text)","source_sha256":"f21440fa6fb4fd75e38d04f26c1e8c122245614c9d81e3d85d1bf53dc8533f3d"},{"execution_identity_sha256":"0d00d9f4d8601e79bbbcc1fc15c05ac2bfc6dc33353fe585644509673a747603","signature":"pg_catalog.string_to_array(pg_catalog.text,pg_catalog.text,pg_catalog.text)","source_sha256":"d2e58052b6d177c0969ed65a1baca6d0459b6875d0208e548ec9afebc1b44edd"}],"created":[]}
strpos	{"builtins":[{"execution_identity_sha256":"7e001c3d9491e66465234b8a6570ae963445f4ad557071e442b328ddcf0a588f","signature":"pg_catalog.strpos(pg_catalog.text,pg_catalog.text)","source_sha256":"43a013fdf27c5941331f3b1b313227b430db8aa94b35a6ecf86c8400ce059c0d"}],"created":[]}
substr	{"builtins":[{"execution_identity_sha256":"57b38b6eba5ede7e68e2bd993e29b2ab7ffdd96c54c77e20b3923e0e63e6ac9d","signature":"pg_catalog.substr(pg_catalog.bytea,pg_catalog.int4)","source_sha256":"92d2f7e5ca469aefea399dfe0476c9bc548253807454037b737ad662c1effdf0"},{"execution_identity_sha256":"fca1d1bca57365ea47464c73b307e3406e6d74fb638759e120fbeb10d63984e1","signature":"pg_catalog.substr(pg_catalog.bytea,pg_catalog.int4,pg_catalog.int4)","source_sha256":"782e6bf425f00999dd1eb125ad8c90049f3b439fae9a67215de27cc00b7f4a8b"},{"execution_identity_sha256":"8d511e1eb7bf2275167d4e35afddec6ee409f4393708de40bc80c4e240e824eb","signature":"pg_catalog.substr(pg_catalog.text,pg_catalog.int4)","source_sha256":"0f38a62016e8f73e63a463bd61b3d73bc5065a9db438f9ee4d449ca838d82e02"},{"execution_identity_sha256":"f39d06a80d7fb83e7821e567d7ab52ed69b2543bd56580722f91ed17877e95bb","signature":"pg_catalog.substr(pg_catalog.text,pg_catalog.int4,pg_catalog.int4)","source_sha256":"23de11c19cf64b5115ac52ec58ad2a91e63963bcee9e947ef91168ab6f4ba778"}],"created":[]}
substring	{"builtins":[{"execution_identity_sha256":"a8fe1afda945712c1d925eddcb22587e24729e2ed5f2bf47a428c759f9b55e7f","signature":"pg_catalog.substring(pg_catalog.bit,pg_catalog.int4)","source_sha256":"3546320ea3e1674e50215bff1fae4908fb76c5ea869a8ee9e1fca39f5a344923"},{"execution_identity_sha256":"1c3b3ead0fd2ef253f0ad70166bb18020a010cc19ca9dd6b2b5346f2c753da1e","signature":"pg_catalog.substring(pg_catalog.bit,pg_catalog.int4,pg_catalog.int4)","source_sha256":"772bda03f01f78ac097ec8090f5452087aba6a112a4ad7b3b1933bea869d1e76"},{"execution_identity_sha256":"57b38b6eba5ede7e68e2bd993e29b2ab7ffdd96c54c77e20b3923e0e63e6ac9d","signature":"pg_catalog.substring(pg_catalog.bytea,pg_catalog.int4)","source_sha256":"92d2f7e5ca469aefea399dfe0476c9bc548253807454037b737ad662c1effdf0"},{"execution_identity_sha256":"fca1d1bca57365ea47464c73b307e3406e6d74fb638759e120fbeb10d63984e1","signature":"pg_catalog.substring(pg_catalog.bytea,pg_catalog.int4,pg_catalog.int4)","source_sha256":"782e6bf425f00999dd1eb125ad8c90049f3b439fae9a67215de27cc00b7f4a8b"},{"execution_identity_sha256":"8d511e1eb7bf2275167d4e35afddec6ee409f4393708de40bc80c4e240e824eb","signature":"pg_catalog.substring(pg_catalog.text,pg_catalog.int4)","source_sha256":"0f38a62016e8f73e63a463bd61b3d73bc5065a9db438f9ee4d449ca838d82e02"},{"execution_identity_sha256":"f39d06a80d7fb83e7821e567d7ab52ed69b2543bd56580722f91ed17877e95bb","signature":"pg_catalog.substring(pg_catalog.text,pg_catalog.int4,pg_catalog.int4)","source_sha256":"23de11c19cf64b5115ac52ec58ad2a91e63963bcee9e947ef91168ab6f4ba778"},{"execution_identity_sha256":"18d564905efd457710d88e8271c2377d4b52d210ba47988b3cdc68e50815aa78","signature":"pg_catalog.substring(pg_catalog.text,pg_catalog.text)","source_sha256":"d33fffd751904d9f1a4930e0399abb0e8483417cb95ff19022a7277d58c3b583"},{"execution_identity_sha256":"abdb563430655cb1796d6eac086d25657c8a3c68f23dd7bd75b2187bae50849e","signature":"pg_catalog.substring(pg_catalog.text,pg_catalog.text,pg_catalog.text)","source_sha256":"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"}],"created":[]}
sum	{"builtins":[{"execution_identity_sha256":"1344f734826901642c75bc0a853dbccb9301128e43752619ad3303c59f60d176","signature":"pg_catalog.sum(pg_catalog.float4)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"eb17264555acea4119c009007653455f523de1fa165b6033cc45e5f97de0e2ee","signature":"pg_catalog.sum(pg_catalog.float8)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"7b29bc99ade5d423f8abbc04258baea83753c25e0cec1455d9c62ed47e5da238","signature":"pg_catalog.sum(pg_catalog.int2)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"e279d015ac5cd8832c3eed7996abd56ee8aeec3fcd3a49b4e524d5b222dccc3f","signature":"pg_catalog.sum(pg_catalog.int4)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"b3dea61c1ce96b03782203a8ad72f896bc781315eb9e324b786af61fe8feeba1","signature":"pg_catalog.sum(pg_catalog.int8)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"405c4bba52ba4dff639421739b83fd336ee38d60c020b27122453986d1bdb2b6","signature":"pg_catalog.sum(pg_catalog.interval)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"a0d9b3b3ab2836b3a97e02b1e4e24532c6d2c90c5213e44fff11d7c920547690","signature":"pg_catalog.sum(pg_catalog.money)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"024fdea3e5c5c6ec4d9d635dd365c9af59147e57fc7cb7738b57ffe77ee04307","signature":"pg_catalog.sum(pg_catalog.numeric)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"}],"created":[{"execution_identity_sha256":"ac4ecdc161f35eb0642f9267ef53b992d3340e629e7f1799a506348adc72e2d5","signature":"public.sum(public.halfvec)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"},{"execution_identity_sha256":"9ab356bcf6aefd7fe3cee4b258ae733c9dd94b36348ddfc6ea7795cb5449f063","signature":"public.sum(public.vector)","source_sha256":"47a318ba1be02bec16c33911fa02867727817a1c7824b78d7bd3dfb6542ff495"}]}
title_lexemes	{"builtins":[],"created":[{"execution_identity_sha256":"78f4b46f6aa7021e499b6812c8f7225777aca0cc3385340da8db62a9d9cd3d2b","signature":"public.title_lexemes(pg_catalog.text)","source_sha256":"d4b5bf12f1ba5a06b01f503df0796aa38f8510b0dcdbf8ef49aa2c869b278603"}]}
to_jsonb	{"builtins":[{"execution_identity_sha256":"a45685c1cdb2685626dbbf28c4076311619751e0fecba7c5460d045ae21e526f","signature":"pg_catalog.to_jsonb(pg_catalog.anyelement)","source_sha256":"fb95a1e7545445d14b7b4fad656b7ca64ef2647b28639cb14d10c05094ff83e7"}],"created":[]}
to_tsvector	{"builtins":[{"execution_identity_sha256":"8c096e2eed6810551592c33cddc8e171e7a922dfe6b21096628cdf4d2e19ca0d","signature":"pg_catalog.to_tsvector(pg_catalog.json)","source_sha256":"cb5b550a0905d40023f9c32fd29a97b7e68295f1d914596ab64202fae4481121"},{"execution_identity_sha256":"600d504d676fe5373c5ea9d3b486e7e4387f31cc747ece35edc4dc2ebea105ab","signature":"pg_catalog.to_tsvector(pg_catalog.jsonb)","source_sha256":"d913ad096f04fbaaff7931e9e33f9293263565a15370571ae261aa8dc38f6569"},{"execution_identity_sha256":"a83fd50eb9c057018b4df86c080836a1735d81d0217914ae46e8cebfd7cb55a3","signature":"pg_catalog.to_tsvector(pg_catalog.regconfig,pg_catalog.json)","source_sha256":"e06d75ad46b7b1b05969c8991a699ef7269f6ba8cab8e1172429a0c8b3bca94e"},{"execution_identity_sha256":"bb42b6a42d582e91ceefcbc3431a8f180a65a91d13261043bb7d32d4792ee590","signature":"pg_catalog.to_tsvector(pg_catalog.regconfig,pg_catalog.jsonb)","source_sha256":"896348019470a736cc556d5f711f7847165580e3373ae022c47e3373dc7bb80a"},{"execution_identity_sha256":"0d3ae316ebd6ae4adc2f4df39cdc7a69c725931d31f36e7e11f2bc1d5939d84d","signature":"pg_catalog.to_tsvector(pg_catalog.regconfig,pg_catalog.text)","source_sha256":"5850a80c65014381ca270d9f2e8fca63fc73a40b95dc6a1084c4d8a925213724"},{"execution_identity_sha256":"e9c2029fa9b9111cdf8b67de3e15ace55eb4c876bf02871055414aa555d36bc6","signature":"pg_catalog.to_tsvector(pg_catalog.text)","source_sha256":"052e408445ae1ddf1330910c2ac9d7f269f9b6bbed9d3d71dae12c8f95d78af7"}],"created":[]}
translate	{"builtins":[{"execution_identity_sha256":"221db846b7eedbae9f8ee31e1842d2eb5a5af20b80757e86a0b2d8cee8d936ed","signature":"pg_catalog.translate(pg_catalog.text,pg_catalog.text,pg_catalog.text)","source_sha256":"7fd690e20d081646429b8b6a37835c428a6406013aa2499209837334ae3f1456"}],"created":[]}
trunc	{"builtins":[{"execution_identity_sha256":"802d828ce58717856381dd96861db8955ecba0099bcf4f367feed21e297fc8cc","signature":"pg_catalog.trunc(pg_catalog.float8)","source_sha256":"ad196251db59ccb0bab463fc310c722522503846cb067d831a82d64811c7d174"},{"execution_identity_sha256":"8c6f6ad04b36a40316371d55125e9038fa1740a045548db1f7b9385d777287ed","signature":"pg_catalog.trunc(pg_catalog.macaddr)","source_sha256":"ef2826ae2056036072e332aa33e7b52b7e718debdbd461797205c36ee5d5e1e6"},{"execution_identity_sha256":"7fc5ac80674723a1f50fca3071346b039a47c36ddc9833c7909ccca0742c0da2","signature":"pg_catalog.trunc(pg_catalog.macaddr8)","source_sha256":"0794f40bb2e039526c067f70252285e9ee953d748c044c469216115fb233b466"},{"execution_identity_sha256":"5d74b7081c23a10aca141a7533dd0340da926d21bb42404cffa08d3ce4540cd9","signature":"pg_catalog.trunc(pg_catalog.numeric)","source_sha256":"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},{"execution_identity_sha256":"ccb629fd3065d127fda616b5c3e1b30329974c123dfbc25f9935ad3d1ee5f7d2","signature":"pg_catalog.trunc(pg_catalog.numeric,pg_catalog.int4)","source_sha256":"864dfc0d35558b0a98dd5e7a3bbe1d4015fcfc38bef76d962f519b208640c3b7"}],"created":[]}
tsvector_to_array	{"builtins":[{"execution_identity_sha256":"ffa046ca3c232c9140f5bf1e4e6282b21a02b27ba8b013dafd19dc6d8b19db8b","signature":"pg_catalog.tsvector_to_array(pg_catalog.tsvector)","source_sha256":"1bde87798fb2aa01223abaee3ab54f6580824db497946235cd46f673d2b42429"}],"created":[]}
unnest	{"builtins":[{"execution_identity_sha256":"2a38c7c3e18eccd00a5ed465874cdb3d35e0fe413df9269fa645e48bcf3bb6b7","signature":"pg_catalog.unnest(pg_catalog.anyarray)","source_sha256":"20d00a74a8e5c18a818d4f7dfdc14c06daecba7fdbe9ec61df7db6df568ccc56"},{"execution_identity_sha256":"e754574596e5c0641554636521594498ab6ffbe96f97ad1700ba0a5115028c92","signature":"pg_catalog.unnest(pg_catalog.anymultirange)","source_sha256":"e638ed5124a2454f514f2df96f3c9ec2a18c1dac622f7d14dfce9fa2e02c99cc"},{"execution_identity_sha256":"17feb91a21ca087c1a847ee12f15e56f6eeb2c49ae8a16c5528f557de9bab49a","signature":"pg_catalog.unnest(pg_catalog.tsvector)","source_sha256":"cdbf3fd34da469dc40ff5aa8b5a1c1d5e134ca411e1280c302890899dff1b19c"}],"created":[]}
upper	{"builtins":[{"execution_identity_sha256":"9e22fe6992a5666ebd0e3138bc37f886749bd39def0ccc4eec6e804fbe3358a1","signature":"pg_catalog.upper(pg_catalog.anymultirange)","source_sha256":"4b17e947ab28fdb8e82e456868615abe6ea2ae25be326a7e6e1778c205eddbc5"},{"execution_identity_sha256":"d2bfc13a8456b5e1df093f64017ee3884a519fddfdf9673b7376e43bfa732793","signature":"pg_catalog.upper(pg_catalog.anyrange)","source_sha256":"9c17d6e678f03067930ac9762a58619a91693becede036b1d8e170947c7acd05"},{"execution_identity_sha256":"4a29950459a7f0ad7d2573a3ab03fb32aca57aa721d3cf3a42918ee3c044aba6","signature":"pg_catalog.upper(pg_catalog.text)","source_sha256":"aee610558292023758a4229ddcf75f167c9904313a83cf795232ed7f7e2131c9"}],"created":[]}
user_threads_login	{"builtins":[],"created":[{"execution_identity_sha256":"727abdcbccf9e888a3401e9acb56f1e57606b5b199592045019419c73abee94a","signature":"public.user_threads_login(pg_catalog.text)","source_sha256":"9f34832e060042a174b6dd22c25e8f5f8c0b7f5c3104cbf09bce514ba839bbe9"}]}
user_threads_record	{"builtins":[],"created":[{"execution_identity_sha256":"90e4f532615adaf4daed667947af1812b7145b9e9f8f406ec548e5215a9aceb6","signature":"public.user_threads_record(pg_catalog.uuid,pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.timestamptz,pg_catalog.uuid,pg_catalog.bool,pg_catalog.text,pg_catalog.uuid)","source_sha256":"8a049d53dea527588589b7b8685ba7455039f3eb88e166e2423039db839c1613"}]}
`

const applyLayoutTriggerIdentities = `
public.artifact_deletions_question_revisions()	[{"args_hex":"","enabled":"O","name":"artifact_deletions_question_revisions_written","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifact_deletions","type":13},{"args_hex":"","enabled":"O","name":"artifact_deletions_question_revisions_changed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifact_deletions","type":17}]
public.artifact_review_carried_version(pg_catalog.uuid,pg_catalog.int4,pg_catalog.text,pg_catalog.jsonb,pg_catalog.text)	[]
public.artifact_review_content_sha256_insert()	[{"args_hex":"","enabled":"O","name":"artifact_reviews_content_sha256_insert","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifact_reviews","type":7}]
public.artifact_review_content_sha256_update()	[{"args_hex":"","enabled":"O","name":"artifact_reviews_content_sha256_update","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifact_reviews","type":19}]
public.artifact_review_named_version(pg_catalog.int4,pg_catalog.text)	[]
public.artifact_reviews_carries_version()	[{"args_hex":"","enabled":"O","name":"artifact_reviews_carries_version","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifact_reviews","type":7}]
public.artifact_reviews_event_seq()	[{"args_hex":"","enabled":"O","name":"artifact_reviews_event_seq","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifact_reviews","type":5}]
public.artifact_reviews_own_row(pg_catalog.xid)	[]
public.artifact_version_search(pg_catalog.tsvector)	[]
public.artifact_version_text(pg_catalog.uuid,pg_catalog.int4)	[]
public.artifact_version_text_sha256(pg_catalog.uuid,pg_catalog.int4)	[]
public.artifact_versions_document_search()	[{"args_hex":"","enabled":"O","name":"artifact_versions_document_search","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifact_versions","type":21}]
public.artifact_versions_file_text()	[{"args_hex":"","enabled":"O","name":"artifact_versions_file_text","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifact_versions","type":5}]
public.artifact_versions_issues_search()	[{"args_hex":"","enabled":"O","name":"artifact_versions_issues_search","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifact_versions","type":5}]
public.artifact_versions_question_revisions()	[{"args_hex":"","enabled":"O","name":"artifact_versions_question_revisions_written","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifact_versions","type":13},{"args_hex":"","enabled":"O","name":"artifact_versions_question_revisions_changed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifact_versions","type":17}]
public.artifact_versions_search()	[{"args_hex":"","enabled":"O","name":"artifact_versions_search","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifact_versions","type":23}]
public.artifact_versions_version_count()	[{"args_hex":"","enabled":"O","name":"artifact_versions_version_count_insert","nargs":0,"new_alias":"new_rows","old_alias":null,"relation":"public.artifact_versions","type":4},{"args_hex":"","enabled":"O","name":"artifact_versions_version_count_delete","nargs":0,"new_alias":null,"old_alias":"old_rows","relation":"public.artifact_versions","type":8}]
public.artifacts_question_revisions()	[{"args_hex":"","enabled":"O","name":"artifacts_question_revisions_inserted","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifacts","type":5},{"args_hex":"","enabled":"O","name":"artifacts_question_revisions_changed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifacts","type":17},{"args_hex":"","enabled":"O","name":"artifacts_question_revisions_deleted","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifacts","type":9}]
public.artifacts_ref_key()	[{"args_hex":"","enabled":"O","name":"artifacts_ref_key","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifacts","type":23}]
public.artifacts_scope_marks()	[{"args_hex":"","enabled":"A","name":"artifacts_scope_marks","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifacts","type":29}]
public.ask_search_suffix(pg_catalog.jsonb,pg_catalog.jsonb)	[]
public.asks_approved_review_identity_readable(pg_catalog.jsonb)	[]
public.asks_default_approval_requested_version()	[{"args_hex":"","enabled":"O","name":"asks_default_approval_requested_version","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.asks","type":7}]
public.asks_normalize_approval_documents()	[{"args_hex":"","enabled":"O","name":"asks_normalize_approval_documents","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.asks","type":23}]
public.asks_normalize_approved_carries_version()	[{"args_hex":"","enabled":"O","name":"asks_normalize_approved_carries_version","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.asks","type":23}]
public.asks_question_revisions()	[{"args_hex":"","enabled":"O","name":"asks_question_revisions_written","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.asks","type":13},{"args_hex":"","enabled":"O","name":"asks_question_revisions_changed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.asks","type":17}]
public.asks_scope_marks()	[{"args_hex":"","enabled":"A","name":"asks_scope_marks","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.asks","type":29}]
public.asks_search()	[{"args_hex":"","enabled":"O","name":"asks_search","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.asks","type":23}]
public.asks_search_term_queue()	[{"args_hex":"","enabled":"O","name":"asks_search_term_queue","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.asks","type":29}]
public.asks_written_version()	[{"args_hex":"","enabled":"O","name":"asks_written_version","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.asks","type":7}]
public.attribution_database_refusal()	[]
public.attribution_keys(pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog._text)	[]
public.attribution_reading()	[]
public.backlink_ask_of_part(pg_catalog.text)	[]
public.backlink_count_epochs_rise()	[{"args_hex":"","enabled":"A","name":"backlink_count_epochs_rise","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.backlink_count_epochs","type":19}]
public.backlink_counts_guard()	[{"args_hex":"","enabled":"A","name":"backlink_marks_guard","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.backlink_marks","type":58},{"args_hex":"","enabled":"A","name":"backlink_pending_guard","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.backlink_pending","type":58},{"args_hex":"","enabled":"A","name":"backlink_counts_guard","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.backlink_counts","type":58},{"args_hex":"","enabled":"A","name":"backlink_count_epochs_guard","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.backlink_count_epochs","type":62}]
public.backlink_mark_artifacts()	[{"args_hex":"","enabled":"A","name":"backlink_mark_artifacts_insert","nargs":0,"new_alias":"new_rows","old_alias":null,"relation":"public.artifacts","type":4},{"args_hex":"","enabled":"A","name":"backlink_mark_artifacts_update","nargs":0,"new_alias":"new_rows","old_alias":"old_rows","relation":"public.artifacts","type":16},{"args_hex":"","enabled":"A","name":"backlink_mark_artifacts_delete","nargs":0,"new_alias":null,"old_alias":"old_rows","relation":"public.artifacts","type":8}]
public.backlink_mark_ask_block_refs()	[{"args_hex":"","enabled":"A","name":"backlink_mark_ask_block_refs_insert","nargs":0,"new_alias":"new_rows","old_alias":null,"relation":"public.ask_block_refs","type":4},{"args_hex":"","enabled":"A","name":"backlink_mark_ask_block_refs_update","nargs":0,"new_alias":"new_rows","old_alias":"old_rows","relation":"public.ask_block_refs","type":16},{"args_hex":"","enabled":"A","name":"backlink_mark_ask_block_refs_delete","nargs":0,"new_alias":null,"old_alias":"old_rows","relation":"public.ask_block_refs","type":8}]
public.backlink_mark_ask_blocks()	[{"args_hex":"","enabled":"A","name":"backlink_mark_ask_blocks_insert","nargs":0,"new_alias":"new_rows","old_alias":null,"relation":"public.ask_blocks","type":4},{"args_hex":"","enabled":"A","name":"backlink_mark_ask_blocks_update","nargs":0,"new_alias":"new_rows","old_alias":"old_rows","relation":"public.ask_blocks","type":16},{"args_hex":"","enabled":"A","name":"backlink_mark_ask_blocks_delete","nargs":0,"new_alias":null,"old_alias":"old_rows","relation":"public.ask_blocks","type":8}]
public.backlink_mark_block_refs()	[{"args_hex":"","enabled":"A","name":"backlink_mark_block_refs_insert","nargs":0,"new_alias":"new_rows","old_alias":null,"relation":"public.block_refs","type":4},{"args_hex":"","enabled":"A","name":"backlink_mark_block_refs_update","nargs":0,"new_alias":"new_rows","old_alias":"old_rows","relation":"public.block_refs","type":16},{"args_hex":"","enabled":"A","name":"backlink_mark_block_refs_delete","nargs":0,"new_alias":null,"old_alias":"old_rows","relation":"public.block_refs","type":8}]
public.backlink_mark_comment_block_refs()	[{"args_hex":"","enabled":"A","name":"backlink_mark_comment_block_refs_insert","nargs":0,"new_alias":"new_rows","old_alias":null,"relation":"public.comment_block_refs","type":4},{"args_hex":"","enabled":"A","name":"backlink_mark_comment_block_refs_update","nargs":0,"new_alias":"new_rows","old_alias":"old_rows","relation":"public.comment_block_refs","type":16},{"args_hex":"","enabled":"A","name":"backlink_mark_comment_block_refs_delete","nargs":0,"new_alias":null,"old_alias":"old_rows","relation":"public.comment_block_refs","type":8}]
public.backlink_mark_comment_blocks()	[{"args_hex":"","enabled":"A","name":"backlink_mark_comment_blocks_insert","nargs":0,"new_alias":"new_rows","old_alias":null,"relation":"public.comment_blocks","type":4},{"args_hex":"","enabled":"A","name":"backlink_mark_comment_blocks_update","nargs":0,"new_alias":"new_rows","old_alias":"old_rows","relation":"public.comment_blocks","type":16},{"args_hex":"","enabled":"A","name":"backlink_mark_comment_blocks_delete","nargs":0,"new_alias":null,"old_alias":"old_rows","relation":"public.comment_blocks","type":8}]
public.backlink_mark_document_blocks()	[{"args_hex":"","enabled":"A","name":"backlink_mark_document_blocks_insert","nargs":0,"new_alias":"new_rows","old_alias":null,"relation":"public.document_blocks","type":4},{"args_hex":"","enabled":"A","name":"backlink_mark_document_blocks_update","nargs":0,"new_alias":"new_rows","old_alias":"old_rows","relation":"public.document_blocks","type":16},{"args_hex":"","enabled":"A","name":"backlink_mark_document_blocks_delete","nargs":0,"new_alias":null,"old_alias":"old_rows","relation":"public.document_blocks","type":8}]
public.backlink_mark_graph_nodes()	[{"args_hex":"","enabled":"A","name":"backlink_mark_graph_nodes_insert","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.graph_nodes","type":5},{"args_hex":"","enabled":"A","name":"backlink_mark_graph_nodes_update","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.graph_nodes","type":17},{"args_hex":"","enabled":"A","name":"backlink_mark_graph_nodes_delete","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.graph_nodes","type":9}]
public.backlink_mark_graph_tuples()	[{"args_hex":"","enabled":"A","name":"backlink_mark_graph_tuples_insert","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.graph_tuples","type":5},{"args_hex":"","enabled":"A","name":"backlink_mark_graph_tuples_update","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.graph_tuples","type":17},{"args_hex":"","enabled":"A","name":"backlink_mark_graph_tuples_delete","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.graph_tuples","type":9}]
public.backlink_mark_links(pg_catalog._text,pg_catalog._text)	[]
public.backlink_mark_message_block_refs()	[{"args_hex":"","enabled":"A","name":"backlink_mark_message_block_refs_insert","nargs":0,"new_alias":"new_rows","old_alias":null,"relation":"public.message_block_refs","type":4},{"args_hex":"","enabled":"A","name":"backlink_mark_message_block_refs_update","nargs":0,"new_alias":"new_rows","old_alias":"old_rows","relation":"public.message_block_refs","type":16},{"args_hex":"","enabled":"A","name":"backlink_mark_message_block_refs_delete","nargs":0,"new_alias":null,"old_alias":"old_rows","relation":"public.message_block_refs","type":8}]
public.backlink_mark_message_blocks()	[{"args_hex":"","enabled":"A","name":"backlink_mark_message_blocks_insert","nargs":0,"new_alias":"new_rows","old_alias":null,"relation":"public.message_blocks","type":4},{"args_hex":"","enabled":"A","name":"backlink_mark_message_blocks_update","nargs":0,"new_alias":"new_rows","old_alias":"old_rows","relation":"public.message_blocks","type":16},{"args_hex":"","enabled":"A","name":"backlink_mark_message_blocks_delete","nargs":0,"new_alias":null,"old_alias":"old_rows","relation":"public.message_blocks","type":8}]
public.backlink_mark_pending(pg_catalog.text,pg_catalog._text)	[]
public.backlink_mark_refs()	[{"args_hex":"","enabled":"A","name":"backlink_mark_refs_insert","nargs":0,"new_alias":"new_rows","old_alias":null,"relation":"public.refs","type":4},{"args_hex":"","enabled":"A","name":"backlink_mark_refs_update","nargs":0,"new_alias":"new_rows","old_alias":"old_rows","relation":"public.refs","type":16},{"args_hex":"","enabled":"A","name":"backlink_mark_refs_delete","nargs":0,"new_alias":null,"old_alias":"old_rows","relation":"public.refs","type":8}]
public.backlink_mark_truncate()	[{"args_hex":"","enabled":"A","name":"backlink_mark_artifacts_truncate","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifacts","type":34},{"args_hex":"","enabled":"A","name":"backlink_mark_ask_block_refs_truncate","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.ask_block_refs","type":34},{"args_hex":"","enabled":"A","name":"backlink_mark_ask_blocks_truncate","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.ask_blocks","type":34},{"args_hex":"","enabled":"A","name":"backlink_mark_block_refs_truncate","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.block_refs","type":34},{"args_hex":"","enabled":"A","name":"backlink_mark_comment_block_refs_truncate","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.comment_block_refs","type":34},{"args_hex":"","enabled":"A","name":"backlink_mark_comment_blocks_truncate","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.comment_blocks","type":34},{"args_hex":"","enabled":"A","name":"backlink_mark_document_blocks_truncate","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.document_blocks","type":34},{"args_hex":"","enabled":"A","name":"backlink_mark_graph_nodes_truncate","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.graph_nodes","type":34},{"args_hex":"","enabled":"A","name":"backlink_mark_graph_tuples_truncate","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.graph_tuples","type":34},{"args_hex":"","enabled":"A","name":"backlink_mark_message_block_refs_truncate","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.message_block_refs","type":34},{"args_hex":"","enabled":"A","name":"backlink_mark_message_blocks_truncate","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.message_blocks","type":34},{"args_hex":"","enabled":"A","name":"backlink_mark_refs_truncate","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.refs","type":34}]
public.block_grammar_owe()	[{"args_hex":"61736b00","enabled":"O","name":"asks_block_grammar_owed","nargs":1,"new_alias":null,"old_alias":null,"relation":"public.asks","type":21},{"args_hex":"636f6d6d656e7400","enabled":"O","name":"comments_block_grammar_owed","nargs":1,"new_alias":null,"old_alias":null,"relation":"public.comments","type":21},{"args_hex":"6d65737361676500","enabled":"O","name":"messages_block_grammar_owed","nargs":1,"new_alias":null,"old_alias":null,"relation":"public.messages","type":21}]
public.block_id_key(pg_catalog.text)	[]
public.block_moved_to(pg_catalog.text)	[]
public.block_pointer_targets(pg_catalog.text,pg_catalog.text)	[]
public.block_ref_listed(pg_catalog._text,pg_catalog.text)	[]
public.block_schema_changed()	[{"args_hex":"","enabled":"O","name":"graph_nodes_block_schema_removed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.graph_nodes","type":9},{"args_hex":"","enabled":"O","name":"graph_nodes_block_schema_written","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.graph_nodes","type":21}]
public.broker_revocations_notify()	[{"args_hex":"","enabled":"O","name":"broker_revocations_notify","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.broker_revocations","type":21},{"args_hex":"","enabled":"O","name":"machine_login_revocations_notify","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.machine_login_revocations","type":21}]
public.check_states_head_holders(pg_catalog._text,pg_catalog.int4,pg_catalog.bool)	[]
public.check_states_issue_repo(pg_catalog.text)	[]
public.check_states_link_holders(pg_catalog._text,pg_catalog.int4)	[]
public.check_states_notify_unstamped_publication()	[{"args_hex":"","enabled":"O","name":"check_states_notify_unstamped_publication","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.check_state_serials","type":21}]
public.check_states_owe(pg_catalog.text)	[]
public.check_states_owe_check_block()	[{"args_hex":"","enabled":"O","name":"check_states_owe_check_block_insert","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.document_blocks","type":5},{"args_hex":"","enabled":"O","name":"check_states_owe_check_block_update","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.document_blocks","type":17},{"args_hex":"","enabled":"O","name":"check_states_owe_check_block_delete","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.document_blocks","type":9}]
public.check_states_owe_ci_attesters(pg_catalog._text)	[]
public.check_states_owe_ci_role_holders()	[{"args_hex":"","enabled":"O","name":"check_states_owe_ci_role_holders_insert","nargs":0,"new_alias":"next_holders","old_alias":null,"relation":"public.issue_role_session_holders","type":4},{"args_hex":"","enabled":"O","name":"check_states_owe_ci_role_holders_update","nargs":0,"new_alias":"next_holders","old_alias":"previous_holders","relation":"public.issue_role_session_holders","type":16},{"args_hex":"","enabled":"O","name":"check_states_owe_ci_role_holders_delete","nargs":0,"new_alias":null,"old_alias":"previous_holders","relation":"public.issue_role_session_holders","type":8}]
public.check_states_owe_commit(pg_catalog.text,pg_catalog.text)	[]
public.check_states_owe_external_link()	[{"args_hex":"","enabled":"O","name":"check_states_owe_external_link_write","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issue_external_links","type":13},{"args_hex":"","enabled":"O","name":"check_states_owe_external_link_update","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issue_external_links","type":17}]
public.check_states_owe_former_head()	[{"args_hex":"","enabled":"O","name":"check_states_owe_former_head","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.pull_request_former_heads","type":13}]
public.check_states_owe_head()	[{"args_hex":"","enabled":"O","name":"check_states_owe_head_insert","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.pull_request_heads","type":5},{"args_hex":"","enabled":"O","name":"check_states_owe_head_update","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.pull_request_heads","type":17},{"args_hex":"","enabled":"O","name":"check_states_owe_head_delete","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.pull_request_heads","type":9}]
public.check_states_owe_issue_tree()	[{"args_hex":"","enabled":"O","name":"check_states_owe_issue_tree","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":17}]
public.check_states_owe_project()	[{"args_hex":"","enabled":"O","name":"check_states_owe_project","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.projects","type":17}]
public.check_states_owe_project_approval_requirement()	[{"args_hex":"","enabled":"O","name":"check_states_owe_project_approval_requirement","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.projects","type":17}]
public.check_states_owe_pull_request(pg_catalog.text,pg_catalog.int4)	[]
public.check_states_owe_reparented_approval()	[{"args_hex":"","enabled":"O","name":"check_states_owe_reparented_approval","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":17}]
public.check_states_owe_result()	[{"args_hex":"","enabled":"O","name":"check_states_owe_check_results","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.check_results","type":5}]
public.check_states_owe_retraction()	[{"args_hex":"","enabled":"O","name":"check_states_owe_check_result_retractions","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.check_result_retractions","type":5}]
public.check_states_owe_verification_approval()	[{"args_hex":"","enabled":"O","name":"check_states_owe_verification_approval","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifact_reviews","type":5}]
public.check_states_owed_notify_later()	[{"args_hex":"","enabled":"O","name":"check_states_owed_notify_later","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.check_states_owed","type":5}]
public.check_states_rekey_former_heads(pg_catalog.text,pg_catalog.text,pg_catalog.int4)	[]
public.check_states_repo_spellings(pg_catalog.text)	[]
public.ci_check_map_heads_owe()	[{"args_hex":"","enabled":"O","name":"ci_check_map_heads_owe_insert","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.ci_check_map_heads","type":5},{"args_hex":"","enabled":"O","name":"ci_check_map_heads_owe_update","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.ci_check_map_heads","type":17}]
public.ci_evidence_repository_id(pg_catalog.text)	[]
public.ci_suite_current(pg_catalog.int8,pg_catalog.timestamptz,pg_catalog.int2)	[]
public.ci_suite_newest_attempt(pg_catalog.int8)	[]
public.ci_suite_short(pg_catalog.int8,pg_catalog.int4)	[]
public.ci_window_evidence_current(pg_catalog.text,pg_catalog.text,pg_catalog.jsonb)	[]
public.ci_window_evidence_stamp(pg_catalog.text,pg_catalog.text)	[]
public.comment_list_mark(pg_catalog.text,pg_catalog.uuid,pg_catalog.uuid)	[]
public.comment_list_mark_below(pg_catalog._uuid)	[]
public.comment_list_mark_document(pg_catalog.uuid,pg_catalog.text)	[]
public.comment_list_mark_scope(pg_catalog._uuid)	[]
public.comment_list_marks_guard()	[{"args_hex":"","enabled":"A","name":"comment_list_marks_guard","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.comment_list_marks","type":27}]
public.comment_quoted_item(pg_catalog.text)	[]
public.comment_side_table_watermark()	[{"args_hex":"","enabled":"A","name":"comment_deliveries_watermark","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.comment_deliveries","type":29},{"args_hex":"","enabled":"A","name":"comment_mentions_watermark","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.comment_mentions","type":29}]
public.comment_watermark_bump(pg_catalog.text,pg_catalog.uuid)	[]
public.comment_watermarks_guard()	[{"args_hex":"","enabled":"A","name":"comment_watermarks_guard","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.comment_watermarks","type":27}]
public.comments_question_revisions()	[{"args_hex":"","enabled":"O","name":"comments_question_revisions_changed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.comments","type":17},{"args_hex":"","enabled":"O","name":"comments_question_revisions_deleted","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.comments","type":9}]
public.comments_scope_marks()	[{"args_hex":"","enabled":"A","name":"comments_scope_marks","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.comments","type":29}]
public.comments_search()	[{"args_hex":"","enabled":"O","name":"comments_search","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.comments","type":23}]
public.comments_search_term_queue()	[{"args_hex":"","enabled":"O","name":"comments_search_term_queue","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.comments","type":29}]
public.comments_watermark()	[{"args_hex":"","enabled":"A","name":"comments_watermark","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.comments","type":29}]
public.comments_written_version()	[{"args_hex":"","enabled":"O","name":"comments_written_version","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.comments","type":7}]
public.dashboard_builds_last_live()	[{"args_hex":"","enabled":"O","name":"server_processes_last_live","nargs":0,"new_alias":null,"old_alias":"gone","relation":"public.server_processes","type":8}]
public.decisions_documents()	[]
public.delivery_change_log(pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.timestamptz,pg_catalog.timestamptz)	[]
public.delivery_change_log_pending(pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.timestamptz,pg_catalog.timestamptz)	[]
public.delivery_changes_drain(pg_catalog.int4)	[]
public.delivery_forget_title_only_keys()	[{"args_hex":"","enabled":"O","name":"delivery_forget_title_only_keys","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.delivery_pull_requests","type":19}]
public.delivery_intents_notify()	[{"args_hex":"","enabled":"O","name":"delivery_intents_notify","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.delivery_intents","type":4}]
public.delivery_pull_requests_changed()	[{"args_hex":"","enabled":"O","name":"delivery_pull_requests_changed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.delivery_pull_requests","type":29}]
public.delivery_rank_advance_issue(pg_catalog.text)	[]
public.delivery_rank_advance_project(pg_catalog.text)	[]
public.delivery_rank_issue_revision()	[{"args_hex":"","enabled":"O","name":"delivery_rank_issue_revision","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":17}]
public.delivery_rank_link_revision()	[{"args_hex":"","enabled":"O","name":"delivery_rank_link_revision","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issue_links","type":29}]
public.delivery_rank_setting_revision()	[{"args_hex":"","enabled":"O","name":"delivery_rank_setting_revision","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.project_rank_orders","type":29}]
public.delivery_rank_visibility_revision()	[{"args_hex":"","enabled":"O","name":"delivery_rank_visibility_revision","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.projects","type":17}]
public.delivery_run_jobs_changed()	[{"args_hex":"","enabled":"O","name":"delivery_run_jobs_changed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.delivery_run_jobs","type":29}]
public.delivery_runs_changed()	[{"args_hex":"","enabled":"O","name":"delivery_runs_changed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.delivery_runs","type":29}]
public.delivery_session_groups_changed()	[{"args_hex":"","enabled":"O","name":"delivery_session_group_members_changed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.delivery_session_group_members","type":29},{"args_hex":"","enabled":"O","name":"delivery_session_groups_changed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.delivery_session_groups","type":29}]
public.delivery_settings_changed()	[{"args_hex":"","enabled":"O","name":"delivery_settings_changed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.delivery_settings","type":29}]
public.document_block_versions_owe()	[{"args_hex":"","enabled":"O","name":"artifact_versions_block_index_owed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifact_versions","type":5}]
public.document_blocks_owe_asks_added()	[{"args_hex":"","enabled":"O","name":"document_blocks_asks_refs_forms_added","nargs":0,"new_alias":"added","old_alias":null,"relation":"public.document_blocks","type":4}]
public.document_blocks_owe_asks_gone()	[{"args_hex":"","enabled":"O","name":"document_blocks_asks_refs_forms_gone","nargs":0,"new_alias":null,"old_alias":"gone","relation":"public.document_blocks","type":8}]
public.document_blocks_owe_asks_moved()	[{"args_hex":"","enabled":"O","name":"document_blocks_asks_refs_forms_moved","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.document_blocks","type":17}]
public.document_blocks_question_revisions()	[{"args_hex":"","enabled":"O","name":"document_blocks_question_revisions_inserted","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.document_blocks","type":5},{"args_hex":"","enabled":"O","name":"document_blocks_question_revisions_changed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.document_blocks","type":17},{"args_hex":"","enabled":"O","name":"document_blocks_question_revisions_deleted","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.document_blocks","type":9}]
public.document_edit_notices_notify()	[{"args_hex":"","enabled":"O","name":"document_edit_notices_notify","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.document_edit_notices","type":21}]
public.document_search_items_queue()	[{"args_hex":"","enabled":"O","name":"document_search_items_queue","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.document_search","type":29}]
public.document_search_term_queue()	[{"args_hex":"","enabled":"O","name":"document_search_term_queue","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.document_search","type":21}]
public.embeddings_enqueue(pg_catalog.text,pg_catalog.text,pg_catalog.text)	[]
public.embeddings_enqueue_issue()	[{"args_hex":"","enabled":"O","name":"issues_embeddings_enqueue","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":21}]
public.embeddings_enqueue_issue_spec()	[{"args_hex":"","enabled":"O","name":"artifact_versions_issue_embeddings_enqueue","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifact_versions","type":5}]
public.embeddings_enqueue_window(pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog._text)	[]
public.embeddings_label_project_key()	[{"args_hex":"","enabled":"O","name":"embeddings_project_key_label","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.embeddings","type":7}]
public.embeddings_owner_project_key(pg_catalog.text,pg_catalog.text)	[]
public.embeddings_write_counts_append()	[]
public.events_issue_sessions_deleted()	[{"args_hex":"","enabled":"O","name":"events_issue_sessions_deleted","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.events","type":9}]
public.events_issue_sessions_inserted()	[{"args_hex":"","enabled":"O","name":"events_issue_sessions_inserted","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.events","type":5}]
public.events_issue_sessions_truncated()	[{"args_hex":"","enabled":"O","name":"events_issue_sessions_truncated","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.events","type":32}]
public.events_issue_sessions_updated()	[{"args_hex":"","enabled":"O","name":"events_issue_sessions_updated","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.events","type":17}]
public.events_notify()	[{"args_hex":"","enabled":"O","name":"events_notify","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.events","type":4}]
public.events_session_title()	[{"args_hex":"","enabled":"O","name":"events_session_title","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.events","type":5}]
public.github_rate_limits_write()	[{"args_hex":"","enabled":"O","name":"github_rate_limits_write","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.github_rate_limits","type":23}]
public.github_read_attempts_notify()	[{"args_hex":"","enabled":"O","name":"github_read_attempts_notify","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.github_read_attempts","type":21}]
public.graph_nodes_question_revisions()	[{"args_hex":"","enabled":"O","name":"graph_nodes_question_revisions_inserted","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.graph_nodes","type":5},{"args_hex":"","enabled":"O","name":"graph_nodes_question_revisions_changed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.graph_nodes","type":17},{"args_hex":"","enabled":"O","name":"graph_nodes_question_revisions_deleted","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.graph_nodes","type":9}]
public.graph_nodes_scope_marks()	[{"args_hex":"","enabled":"A","name":"graph_nodes_scope_marks_insert","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.graph_nodes","type":5},{"args_hex":"","enabled":"A","name":"graph_nodes_scope_marks_delete","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.graph_nodes","type":9},{"args_hex":"","enabled":"A","name":"graph_nodes_scope_marks_update","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.graph_nodes","type":17}]
public.graph_tuples_question_revisions()	[{"args_hex":"","enabled":"O","name":"graph_tuples_question_revisions_inserted","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.graph_tuples","type":5},{"args_hex":"","enabled":"O","name":"graph_tuples_question_revisions_changed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.graph_tuples","type":17},{"args_hex":"","enabled":"O","name":"graph_tuples_question_revisions_deleted","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.graph_tuples","type":9}]
public.issue_components_issue_resolved()	[{"args_hex":"","enabled":"O","name":"issue_components_issue_resolved","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issue_components","type":13},{"args_hex":"","enabled":"O","name":"issue_components_issue_resolved_moved","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issue_components","type":17}]
public.issue_embedding_spec(pg_catalog.text)	[]
public.issue_embedding_text(pg_catalog.text,pg_catalog.text)	[]
public.issue_facts_changed()	[{"args_hex":"","enabled":"O","name":"issue_facts_changed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issue_facts","type":29}]
public.issue_filings_changed()	[{"args_hex":"","enabled":"O","name":"issue_filings_changed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issue_filings","type":29}]
public.issue_resolved_recompute(pg_catalog._text,pg_catalog.bool)	[]
public.issue_search_vector(pg_catalog.text,pg_catalog.text,pg_catalog.text)	[]
public.issues_issue_resolved()	[{"args_hex":"","enabled":"O","name":"issues_issue_resolved_insert","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":5},{"args_hex":"","enabled":"O","name":"issues_issue_resolved_update","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":17}]
public.issues_open_notify()	[{"args_hex":"","enabled":"O","name":"issues_open_notify","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":17}]
public.issues_priority_members_delete()	[{"args_hex":"","enabled":"O","name":"issues_priority_members_delete","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":9}]
public.issues_priority_members_fields()	[{"args_hex":"","enabled":"O","name":"issues_priority_members_fields","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":17}]
public.issues_priority_members_pair()	[{"args_hex":"","enabled":"O","name":"issues_priority_members_pair","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":17}]
public.issues_priority_members_rank()	[{"args_hex":"","enabled":"O","name":"issues_priority_members_rank","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":17}]
public.issues_priority_members_recompute()	[{"args_hex":"","enabled":"O","name":"issues_priority_members_insert","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":5},{"args_hex":"","enabled":"O","name":"issues_priority_members_parent","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":17}]
public.issues_search()	[{"args_hex":"","enabled":"O","name":"issues_search","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":23}]
public.issues_search_items_queue()	[{"args_hex":"","enabled":"O","name":"issues_search_items_queue","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":29}]
public.issues_search_term_queue()	[{"args_hex":"","enabled":"O","name":"issues_search_term_queue","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":29}]
public.item_blocks_owe()	[{"args_hex":"61736b00","enabled":"O","name":"asks_item_blocks_owed","nargs":1,"new_alias":null,"old_alias":null,"relation":"public.asks","type":21},{"args_hex":"636f6d6d656e7400","enabled":"O","name":"comments_item_blocks_owed","nargs":1,"new_alias":null,"old_alias":null,"relation":"public.comments","type":21},{"args_hex":"6d65737361676500","enabled":"O","name":"messages_item_blocks_owed","nargs":1,"new_alias":null,"old_alias":null,"relation":"public.messages","type":21}]
public.legion_observations_current()	[{"args_hex":"","enabled":"O","name":"legion_observations_current","nargs":0,"new_alias":"written","old_alias":null,"relation":"public.legion_observations","type":4}]
public.meaning_vectors_embedding_clear_stmt()	[{"args_hex":"","enabled":"O","name":"meaning_vectors_clear","nargs":0,"new_alias":"new_rows","old_alias":"old_rows","relation":"public.embeddings","type":16}]
public.meaning_vectors_embedding_delete_stmt()	[{"args_hex":"","enabled":"O","name":"meaning_vectors_delete","nargs":0,"new_alias":null,"old_alias":"deleted","relation":"public.embeddings","type":8}]
public.meaning_vectors_embedding_insert()	[{"args_hex":"","enabled":"O","name":"meaning_vectors_insert","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.embeddings","type":5}]
public.meaning_vectors_embedding_truncate()	[{"args_hex":"","enabled":"O","name":"meaning_vectors_truncate","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.embeddings","type":32}]
public.meaning_vectors_embedding_update()	[{"args_hex":"","enabled":"O","name":"meaning_vectors_update","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.embeddings","type":17},{"args_hex":"","enabled":"O","name":"meaning_vectors_relabel","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.embeddings","type":17}]
public.meaning_vectors_fill_batch(pg_catalog.int4)	[]
public.meaning_vectors_fill_progress()	[{"args_hex":"","enabled":"O","name":"meaning_vectors_fill_progress","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.meaning_vectors_fill","type":19}]
public.meaning_vectors_owner(pg_catalog.text,pg_catalog.text)	[]
public.meaning_vectors_owner_changed()	[{"args_hex":"","enabled":"O","name":"meaning_vectors_issue_changed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":17},{"args_hex":"","enabled":"O","name":"meaning_vectors_issue_insert","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":5},{"args_hex":"","enabled":"O","name":"meaning_vectors_issue_deleted","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":9},{"args_hex":"","enabled":"O","name":"meaning_vectors_artifact_changed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifacts","type":17},{"args_hex":"","enabled":"O","name":"meaning_vectors_artifact_insert","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifacts","type":5},{"args_hex":"","enabled":"O","name":"meaning_vectors_artifact_deleted","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifacts","type":9},{"args_hex":"","enabled":"O","name":"meaning_vectors_comment_changed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.comments","type":17},{"args_hex":"","enabled":"O","name":"meaning_vectors_comment_insert","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.comments","type":5},{"args_hex":"","enabled":"O","name":"meaning_vectors_comment_deleted","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.comments","type":9},{"args_hex":"","enabled":"O","name":"meaning_vectors_message_changed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.messages","type":17},{"args_hex":"","enabled":"O","name":"meaning_vectors_message_insert","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.messages","type":5},{"args_hex":"","enabled":"O","name":"meaning_vectors_message_deleted","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.messages","type":9},{"args_hex":"","enabled":"O","name":"meaning_vectors_ask_changed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.asks","type":17},{"args_hex":"","enabled":"O","name":"meaning_vectors_ask_insert","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.asks","type":5},{"args_hex":"","enabled":"O","name":"meaning_vectors_ask_deleted","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.asks","type":9}]
public.meaning_vectors_partition_name(pg_catalog.text)	[]
public.meaning_vectors_queue_owner_if_source(pg_catalog.text,pg_catalog.text)	[]
public.meaning_vectors_repair_owner(pg_catalog.text,pg_catalog.text)	[]
public.meaning_vectors_sync(pg_catalog.text,pg_catalog.text,pg_catalog.text)	[]
public.meaning_vectors_sync_owner(pg_catalog.text,pg_catalog.text)	[]
public.merge_bot_claim_candidates(pg_catalog.text)	[]
public.merge_bot_claimed_heads(pg_catalog.text,pg_catalog.text,pg_catalog._int4,pg_catalog.int4)	[]
public.merge_bot_claimed_issue(public.pull_request_heads,pg_catalog.timestamptz)	[]
public.merge_bot_index_staging_prefixes()	[{"args_hex":"","enabled":"O","name":"merge_bot_staging_prefix_index","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.merge_bot_stagings","type":21}]
public.merge_bot_linked_issue(pg_catalog.text)	[]
public.merge_bot_mark_notice_told()	[{"args_hex":"","enabled":"O","name":"merge_bot_notice_told","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.merge_bot_tells","type":5}]
public.merge_window_design_gate_rows()	[{"args_hex":"","enabled":"O","name":"merge_window_design_gate_rows","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.design_gate_changes","type":5}]
public.merge_window_dispatch_rows(pg_catalog._text,pg_catalog.text,pg_catalog.text,pg_catalog.timestamptz)	[]
public.merge_window_event_rows()	[{"args_hex":"","enabled":"O","name":"merge_window_event_rows","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.events","type":5}]
public.merge_window_group_rows()	[{"args_hex":"","enabled":"O","name":"merge_window_group_rows","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.merge_bot_stagings","type":21}]
public.merge_window_issue_pulls(pg_catalog.text)	[]
public.merge_window_issue_pulls(pg_catalog.text,pg_catalog._text)	[]
public.merge_window_journal_claimed_dispatch_changes(pg_catalog._text)	[]
public.merge_window_journal_dispatch_changes()	[]
public.merge_window_notify()	[{"args_hex":"","enabled":"O","name":"merge_window_notify_delete","nargs":0,"new_alias":null,"old_alias":"changed","relation":"public.merge_window_merge_groups","type":8},{"args_hex":"","enabled":"O","name":"merge_window_notify_delete","nargs":0,"new_alias":null,"old_alias":"changed","relation":"public.merge_window_repositories","type":8},{"args_hex":"","enabled":"O","name":"merge_window_notify_delete","nargs":0,"new_alias":null,"old_alias":"changed","relation":"public.pull_request_reviews","type":8},{"args_hex":"","enabled":"O","name":"merge_window_notify_delete","nargs":0,"new_alias":null,"old_alias":"changed","relation":"public.pull_request_window_checks","type":8},{"args_hex":"","enabled":"O","name":"merge_window_notify_delete","nargs":0,"new_alias":null,"old_alias":"changed","relation":"public.pull_request_window_facts","type":8},{"args_hex":"","enabled":"O","name":"merge_window_notify_insert","nargs":0,"new_alias":"changed","old_alias":null,"relation":"public.merge_window_merge_groups","type":4},{"args_hex":"","enabled":"O","name":"merge_window_notify_insert","nargs":0,"new_alias":"changed","old_alias":null,"relation":"public.merge_window_repositories","type":4},{"args_hex":"","enabled":"O","name":"merge_window_notify_insert","nargs":0,"new_alias":"changed","old_alias":null,"relation":"public.pull_request_reviews","type":4},{"args_hex":"","enabled":"O","name":"merge_window_notify_insert","nargs":0,"new_alias":"changed","old_alias":null,"relation":"public.pull_request_window_checks","type":4},{"args_hex":"","enabled":"O","name":"merge_window_notify_insert","nargs":0,"new_alias":"changed","old_alias":null,"relation":"public.pull_request_window_facts","type":4},{"args_hex":"","enabled":"O","name":"merge_window_notify_update","nargs":0,"new_alias":"changed","old_alias":null,"relation":"public.merge_window_merge_groups","type":16},{"args_hex":"","enabled":"O","name":"merge_window_notify_update","nargs":0,"new_alias":"changed","old_alias":null,"relation":"public.merge_window_repositories","type":16},{"args_hex":"","enabled":"O","name":"merge_window_notify_update","nargs":0,"new_alias":"changed","old_alias":null,"relation":"public.pull_request_reviews","type":16},{"args_hex":"","enabled":"O","name":"merge_window_notify_update","nargs":0,"new_alias":"changed","old_alias":null,"relation":"public.pull_request_window_checks","type":16},{"args_hex":"","enabled":"O","name":"merge_window_notify_update","nargs":0,"new_alias":"changed","old_alias":null,"relation":"public.pull_request_window_facts","type":16},{"args_hex":"","enabled":"O","name":"merge_window_events_notify","nargs":0,"new_alias":"changed","old_alias":null,"relation":"public.merge_window_events","type":4},{"args_hex":"","enabled":"O","name":"merge_window_dispatch_changes_notify","nargs":0,"new_alias":"changed","old_alias":null,"relation":"public.merge_window_dispatch_changes","type":4},{"args_hex":"","enabled":"O","name":"merge_window_notify_insert","nargs":0,"new_alias":"changed","old_alias":null,"relation":"public.pull_request_event_window_checks","type":4},{"args_hex":"","enabled":"O","name":"merge_window_notify_update","nargs":0,"new_alias":"changed","old_alias":null,"relation":"public.pull_request_event_window_checks","type":16},{"args_hex":"","enabled":"O","name":"merge_window_notify_delete","nargs":0,"new_alias":null,"old_alias":"changed","relation":"public.pull_request_event_window_checks","type":8}]
public.merge_window_workflow_rows()	[{"args_hex":"","enabled":"O","name":"merge_window_workflow_rows","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.workflow_nodes","type":17}]
public.messages_scope_marks()	[{"args_hex":"","enabled":"A","name":"messages_scope_marks","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.messages","type":29}]
public.messages_search()	[{"args_hex":"","enabled":"O","name":"messages_search","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.messages","type":23}]
public.messages_search_items_queue()	[{"args_hex":"","enabled":"O","name":"messages_search_items_queue","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.messages","type":29}]
public.messages_search_term_queue()	[{"args_hex":"","enabled":"O","name":"messages_search_term_queue","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.messages","type":29}]
public.moved_to_reach(pg_catalog.text)	[]
public.owner_lock(pg_catalog.text,pg_catalog.int4,pg_catalog._text,pg_catalog.float8,pg_catalog.float8)	[]
public.owner_lock_fleet(pg_catalog.float8,pg_catalog.float8)	[]
public.owner_lock_fleet_read(pg_catalog.float8,pg_catalog.float8)	[]
public.owner_lock_legacy_arrival()	[{"args_hex":"","enabled":"O","name":"dashboard_builds_owner_lock_legacy_arrival","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.dashboard_builds","type":7}]
public.owner_lock_legacy_registration()	[{"args_hex":"","enabled":"O","name":"server_processes_owner_lock_legacy_arrival","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.server_processes","type":7}]
public.people_signin_epoch_advance()	[{"args_hex":"","enabled":"O","name":"people_signin_epoch_advance","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.people","type":19}]
public.priority_members_lock()	[]
public.priority_members_lock_shared()	[]
public.priority_members_mark_exclusive()	[{"args_hex":"","enabled":"O","name":"priority_tuples_priority_members_exclusive","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.priority_tuples","type":5},{"args_hex":"","enabled":"O","name":"issue_components_issue_resolved_exclusive","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issue_components","type":13},{"args_hex":"","enabled":"O","name":"issue_components_issue_resolved_moved_exclusive","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issue_components","type":17},{"args_hex":"","enabled":"O","name":"issues_priority_members_insert_exclusive","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":5},{"args_hex":"","enabled":"O","name":"issues_priority_members_parent_exclusive","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":17},{"args_hex":"","enabled":"O","name":"issues_issue_resolved_insert_exclusive","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":5},{"args_hex":"","enabled":"O","name":"issues_issue_resolved_update_exclusive","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":17}]
public.priority_members_recompute(pg_catalog._text,pg_catalog.text,pg_catalog.bool)	[]
public.priority_members_trigger_lock(pg_catalog.text,pg_catalog.bool)	[]
public.priority_tuples_priority_members_recompute()	[{"args_hex":"","enabled":"O","name":"priority_tuples_priority_members","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.priority_tuples","type":5}]
public.project_access_question_revisions()	[{"args_hex":"","enabled":"O","name":"project_access_question_revisions_written","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.project_access","type":13},{"args_hex":"","enabled":"O","name":"project_access_question_revisions_changed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.project_access","type":17}]
public.projects_owner_from_default()	[{"args_hex":"","enabled":"O","name":"projects_owner_from_default","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.projects","type":7}]
public.projects_owner_kept()	[{"args_hex":"","enabled":"O","name":"projects_owner_kept","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.projects","type":19}]
public.projects_question_revisions()	[{"args_hex":"","enabled":"O","name":"projects_question_revisions_changed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.projects","type":17}]
public.projects_session_projects_swept()	[{"args_hex":"","enabled":"O","name":"projects_session_projects_swept","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.projects","type":9}]
public.pull_request_event_window_checks_cause()	[{"args_hex":"","enabled":"O","name":"pull_request_event_window_checks_cause_insert","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.pull_request_event_window_checks","type":5},{"args_hex":"","enabled":"O","name":"pull_request_event_window_checks_cause_update","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.pull_request_event_window_checks","type":17}]
public.pull_request_former_heads_close()	[{"args_hex":"","enabled":"O","name":"pull_request_former_heads_close","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.pull_request_heads","type":17}]
public.pull_request_head_in_repo(pg_catalog.text,pg_catalog.int4)	[]
public.pull_request_heads_ci_record_expiry()	[{"args_hex":"","enabled":"O","name":"pull_request_heads_ci_record_expiry","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.pull_request_heads","type":19}]
public.pull_request_heads_ci_version()	[{"args_hex":"","enabled":"O","name":"pull_request_heads_ci_version","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.pull_request_heads","type":19}]
public.pull_request_heads_closed_at()	[{"args_hex":"","enabled":"O","name":"pull_request_heads_closed_at","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.pull_request_heads","type":19}]
public.pull_request_heads_moves_to(pg_catalog.text,pg_catalog.int4,pg_catalog.text,pg_catalog.text)	[]
public.pull_request_heads_older_read()	[{"args_hex":"","enabled":"O","name":"pull_request_heads_older_read","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.pull_request_heads","type":19}]
public.pull_request_heads_unread_write()	[{"args_hex":"","enabled":"O","name":"pull_request_heads_unread_write","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.pull_request_heads","type":19}]
public.pull_request_moves_owe()	[{"args_hex":"","enabled":"O","name":"pull_request_moves_owe_insert","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.pull_request_heads","type":5},{"args_hex":"","enabled":"O","name":"pull_request_moves_owe_update","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.pull_request_heads","type":17}]
public.pull_request_texts_keys()	[{"args_hex":"","enabled":"O","name":"pull_request_texts_keys","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.pull_request_texts","type":23}]
public.pull_request_window_checks_cause()	[{"args_hex":"","enabled":"O","name":"pull_request_window_checks_cause_insert","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.pull_request_window_checks","type":5},{"args_hex":"","enabled":"O","name":"pull_request_window_checks_cause_update","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.pull_request_window_checks","type":17}]
public.pull_request_window_checks_version()	[{"args_hex":"","enabled":"O","name":"pull_request_window_checks_version","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.pull_request_window_checks","type":23},{"args_hex":"","enabled":"O","name":"pull_request_event_window_checks_version","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.pull_request_event_window_checks","type":23}]
public.pull_request_window_unread_causes()	[{"args_hex":"","enabled":"O","name":"pull_request_window_unread_causes","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.pull_request_window_facts","type":19}]
public.question_document_bump(pg_catalog.uuid)	[]
public.question_owner_bump(pg_catalog.text,pg_catalog.uuid)	[]
public.question_project_bump(pg_catalog.text)	[]
public.question_version_bump(pg_catalog.uuid,pg_catalog.int4)	[]
public.recompute_issue_session(pg_catalog.text,pg_catalog.text)	[]
public.record_project_made_private()	[{"args_hex":"","enabled":"O","name":"projects_made_private_reached","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.projects","type":17}]
public.refs_decisions_forms_owe_inserted_ask_block_refs()	[{"args_hex":"","enabled":"O","name":"ask_block_refs_decisions_forms_owed_insert","nargs":0,"new_alias":"fresh","old_alias":null,"relation":"public.ask_block_refs","type":4}]
public.refs_decisions_forms_owe_inserted_block_refs()	[{"args_hex":"","enabled":"O","name":"block_refs_decisions_forms_owed_insert","nargs":0,"new_alias":"fresh","old_alias":null,"relation":"public.block_refs","type":4}]
public.refs_decisions_forms_owe_inserted_comment_block_refs()	[{"args_hex":"","enabled":"O","name":"comment_block_refs_decisions_forms_owed_insert","nargs":0,"new_alias":"fresh","old_alias":null,"relation":"public.comment_block_refs","type":4}]
public.refs_decisions_forms_owe_inserted_message_block_refs()	[{"args_hex":"","enabled":"O","name":"message_block_refs_decisions_forms_owed_insert","nargs":0,"new_alias":"fresh","old_alias":null,"relation":"public.message_block_refs","type":4}]
public.refs_decisions_forms_relay()	[{"args_hex":"","enabled":"O","name":"refs_forms_owed_decisions_relay","nargs":0,"new_alias":null,"old_alias":"gone","relation":"public.refs_forms_owed","type":8}]
public.refs_excerpts_owed_notify()	[{"args_hex":"","enabled":"O","name":"refs_excerpts_owed_notify","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.refs","type":21}]
public.refs_forms_owe()	[{"args_hex":"61736b00","enabled":"O","name":"asks_refs_forms_owed_insert","nargs":1,"new_alias":null,"old_alias":null,"relation":"public.asks","type":5},{"args_hex":"61736b00","enabled":"O","name":"asks_refs_forms_owed_update","nargs":1,"new_alias":null,"old_alias":null,"relation":"public.asks","type":17},{"args_hex":"636f6d6d656e7400","enabled":"O","name":"comments_refs_forms_owed_insert","nargs":1,"new_alias":null,"old_alias":null,"relation":"public.comments","type":5},{"args_hex":"636f6d6d656e7400","enabled":"O","name":"comments_refs_forms_owed_update","nargs":1,"new_alias":null,"old_alias":null,"relation":"public.comments","type":17},{"args_hex":"6d65737361676500","enabled":"O","name":"messages_refs_forms_owed","nargs":1,"new_alias":null,"old_alias":null,"relation":"public.messages","type":21}]
public.refs_forms_owe_deleted()	[{"args_hex":"","enabled":"O","name":"refs_forms_owed_delete","nargs":0,"new_alias":null,"old_alias":"gone","relation":"public.refs","type":8}]
public.refs_forms_owe_deleted_ask_block_refs()	[{"args_hex":"","enabled":"O","name":"ask_block_refs_refs_forms_owed_delete","nargs":0,"new_alias":null,"old_alias":"gone","relation":"public.ask_block_refs","type":8}]
public.refs_forms_owe_deleted_block_refs()	[{"args_hex":"","enabled":"O","name":"block_refs_refs_forms_owed_delete","nargs":0,"new_alias":null,"old_alias":"gone","relation":"public.block_refs","type":8}]
public.refs_forms_owe_deleted_comment_block_refs()	[{"args_hex":"","enabled":"O","name":"comment_block_refs_refs_forms_owed_delete","nargs":0,"new_alias":null,"old_alias":"gone","relation":"public.comment_block_refs","type":8}]
public.refs_forms_owe_deleted_message_block_refs()	[{"args_hex":"","enabled":"O","name":"message_block_refs_refs_forms_owed_delete","nargs":0,"new_alias":null,"old_alias":"gone","relation":"public.message_block_refs","type":8}]
public.refs_forms_owe_version()	[{"args_hex":"","enabled":"O","name":"artifact_versions_refs_forms_owed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifact_versions","type":5}]
public.refs_grammar_owe()	[{"args_hex":"61736b00","enabled":"O","name":"asks_refs_grammar_owed_insert","nargs":1,"new_alias":null,"old_alias":null,"relation":"public.asks","type":5},{"args_hex":"61736b00","enabled":"O","name":"asks_refs_grammar_owed_update","nargs":1,"new_alias":null,"old_alias":null,"relation":"public.asks","type":17},{"args_hex":"636f6d6d656e7400","enabled":"O","name":"comments_refs_grammar_owed_insert","nargs":1,"new_alias":null,"old_alias":null,"relation":"public.comments","type":5},{"args_hex":"636f6d6d656e7400","enabled":"O","name":"comments_refs_grammar_owed_update","nargs":1,"new_alias":null,"old_alias":null,"relation":"public.comments","type":17},{"args_hex":"6d65737361676500","enabled":"O","name":"messages_refs_grammar_owed","nargs":1,"new_alias":null,"old_alias":null,"relation":"public.messages","type":21}]
public.refs_grammar_owe_ask_scope()	[{"args_hex":"","enabled":"O","name":"asks_refs_grammar_scope_insert","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.asks","type":5},{"args_hex":"","enabled":"O","name":"asks_refs_grammar_scope_update","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.asks","type":17}]
public.refs_grammar_owe_version()	[{"args_hex":"","enabled":"O","name":"artifact_versions_refs_grammar_owed","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifact_versions","type":5}]
public.refs_one_source_relay()	[{"args_hex":"","enabled":"O","name":"refs_forms_owed_one_source_relay","nargs":0,"new_alias":null,"old_alias":"gone","relation":"public.refs_forms_owed","type":8}]
public.refs_result_forms_relay()	[{"args_hex":"","enabled":"O","name":"refs_forms_owed_result_relay","nargs":0,"new_alias":null,"old_alias":"gone","relation":"public.refs_forms_owed","type":8}]
public.refs_store_forms_relay()	[{"args_hex":"","enabled":"O","name":"refs_forms_owed_store_relay","nargs":0,"new_alias":null,"old_alias":"gone","relation":"public.refs_forms_owed","type":8}]
public.request_keys_wire_answer()	[{"args_hex":"","enabled":"O","name":"request_keys_wire_answer","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.request_keys","type":23}]
public.role_holders_mirror()	[{"args_hex":"","enabled":"O","name":"role_holders_mirror","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issue_role_holders","type":29}]
public.search_condition_words(pg_catalog.tsquery,pg_catalog.int4,pg_catalog.interval)	[]
public.search_coverage_artifact_versions_refresh()	[{"args_hex":"","enabled":"O","name":"search_coverage_artifact_versions_rows","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifact_versions","type":29}]
public.search_coverage_artifacts_refresh()	[{"args_hex":"","enabled":"O","name":"search_coverage_artifacts_rows","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifacts","type":29}]
public.search_coverage_count_embeddings()	[{"args_hex":"","enabled":"O","name":"search_coverage_embeddings_delete","nargs":0,"new_alias":null,"old_alias":"old_rows","relation":"public.embeddings","type":8},{"args_hex":"","enabled":"O","name":"search_coverage_embeddings_insert","nargs":0,"new_alias":"new_rows","old_alias":null,"relation":"public.embeddings","type":4},{"args_hex":"","enabled":"O","name":"search_coverage_embeddings_update","nargs":0,"new_alias":"new_rows","old_alias":"old_rows","relation":"public.embeddings","type":16}]
public.search_coverage_count_rows()	[{"args_hex":"646f63756d656e745f76657273696f6e00","enabled":"O","name":"search_coverage_artifact_versions_delete","nargs":1,"new_alias":null,"old_alias":"old_rows","relation":"public.artifact_versions","type":8},{"args_hex":"646f63756d656e745f76657273696f6e00","enabled":"O","name":"search_coverage_artifact_versions_insert","nargs":1,"new_alias":"new_rows","old_alias":null,"relation":"public.artifact_versions","type":4},{"args_hex":"726573756c7400","enabled":"O","name":"search_coverage_check_results_delete","nargs":1,"new_alias":null,"old_alias":"old_rows","relation":"public.check_results","type":8},{"args_hex":"726573756c7400","enabled":"O","name":"search_coverage_check_results_insert","nargs":1,"new_alias":"new_rows","old_alias":null,"relation":"public.check_results","type":4},{"args_hex":"636f6d706f6e656e7400","enabled":"O","name":"search_coverage_components_delete","nargs":1,"new_alias":null,"old_alias":"old_rows","relation":"public.components","type":8},{"args_hex":"636f6d706f6e656e7400","enabled":"O","name":"search_coverage_components_insert","nargs":1,"new_alias":"new_rows","old_alias":null,"relation":"public.components","type":4},{"args_hex":"68616e646f666600","enabled":"O","name":"search_coverage_handoffs_delete","nargs":1,"new_alias":null,"old_alias":"old_rows","relation":"public.handoffs","type":8},{"args_hex":"68616e646f666600","enabled":"O","name":"search_coverage_handoffs_insert","nargs":1,"new_alias":"new_rows","old_alias":null,"relation":"public.handoffs","type":4}]
public.search_coverage_issue_classes()	[{"args_hex":"","enabled":"O","name":"search_coverage_issue_classes","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.search_coverage_issues","type":29}]
public.search_coverage_issue_inputs(pg_catalog.text,pg_catalog.timestamptz,pg_catalog.text,pg_catalog.xid)	[]
public.search_coverage_issue_refresh(pg_catalog.text)	[]
public.search_coverage_issues_refresh()	[{"args_hex":"","enabled":"O","name":"search_coverage_issues_rows","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":29}]
public.search_coverage_truncated()	[{"args_hex":"646f63756d656e745f76657273696f6e00","enabled":"O","name":"search_coverage_artifact_versions_truncate","nargs":1,"new_alias":null,"old_alias":null,"relation":"public.artifact_versions","type":32},{"args_hex":"","enabled":"O","name":"search_coverage_artifacts_truncate","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifacts","type":32},{"args_hex":"726573756c7400","enabled":"O","name":"search_coverage_check_results_truncate","nargs":1,"new_alias":null,"old_alias":null,"relation":"public.check_results","type":32},{"args_hex":"636f6d706f6e656e7400","enabled":"O","name":"search_coverage_components_truncate","nargs":1,"new_alias":null,"old_alias":null,"relation":"public.components","type":32},{"args_hex":"646f63756d656e745f626c6f636b00636f6d6d656e745f626c6f636b006d6573736167655f626c6f636b0061736b5f7061727400","enabled":"O","name":"search_coverage_embeddings_truncate","nargs":4,"new_alias":null,"old_alias":null,"relation":"public.embeddings","type":32},{"args_hex":"68616e646f666600","enabled":"O","name":"search_coverage_handoffs_truncate","nargs":1,"new_alias":null,"old_alias":null,"relation":"public.handoffs","type":32},{"args_hex":"","enabled":"O","name":"search_coverage_issues_truncate","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":32}]
public.search_document_text(pg_catalog.text)	[]
public.search_items_bm25_config()	[]
public.search_items_bm25_fieldnorm(pg_catalog.int4)	[]
public.search_items_bm25_fingerprint(pg_catalog.regconfig)	[]
public.search_items_bm25_min_bytes()	[]
public.search_items_bm25_terms_of(pg_catalog.text)	[]
public.search_items_bm25_terms_write()	[{"args_hex":"","enabled":"O","name":"search_items_bm25_terms_insert","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.search_items","type":5},{"args_hex":"","enabled":"O","name":"search_items_bm25_terms_update","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.search_items","type":17}]
public.search_items_queue_by_id()	[{"args_hex":"646f63756d656e7400","enabled":"O","name":"artifacts_search_items_queue","nargs":1,"new_alias":null,"old_alias":null,"relation":"public.artifacts","type":29},{"args_hex":"61736b00","enabled":"O","name":"asks_search_items_queue","nargs":1,"new_alias":null,"old_alias":null,"relation":"public.asks","type":29},{"args_hex":"636f6d6d656e7400","enabled":"O","name":"comments_search_items_queue","nargs":1,"new_alias":null,"old_alias":null,"relation":"public.comments","type":29}]
public.search_items_queue_notify()	[{"args_hex":"","enabled":"O","name":"search_items_queue_notify","nargs":0,"new_alias":"search_items_queue_added","old_alias":null,"relation":"public.search_items_queue","type":4}]
public.search_text(pg_catalog.text)	[]
public.search_vector(pg_catalog.text,pg_catalog.text)	[]
public.server_build_announcements_notify()	[{"args_hex":"","enabled":"O","name":"server_build_announcements_notify","nargs":0,"new_alias":"server_build_announcements_added","old_alias":null,"relation":"public.server_build_announcements","type":4}]
public.server_processes_membership_notify()	[{"args_hex":"","enabled":"O","name":"server_processes_joined","nargs":0,"new_alias":"server_processes_joined","old_alias":null,"relation":"public.server_processes","type":4},{"args_hex":"","enabled":"O","name":"server_processes_left","nargs":0,"new_alias":null,"old_alias":"server_processes_left","relation":"public.server_processes","type":8}]
public.session_clause_visible(pg_catalog.text,pg_catalog.jsonb,pg_catalog.bool)	[]
public.session_content_visible(pg_catalog.text,pg_catalog.jsonb)	[]
public.sync_route_roster_session_projects()	[{"args_hex":"","enabled":"O","name":"route_roster_session_projects_sync","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.route_roster","type":21}]
public.task_progress_owe()	[{"args_hex":"","enabled":"O","name":"task_progress_owe_versions","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.artifact_versions","type":5},{"args_hex":"","enabled":"O","name":"task_progress_owe_issues","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.issues","type":5}]
public.title_lexemes(pg_catalog.text)	[]
public.user_agent_thread_dismissed_clear()	[{"args_hex":"","enabled":"O","name":"user_agent_thread_dismissed_clear","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.messages","type":5}]
public.user_threads_ask()	[{"args_hex":"","enabled":"O","name":"user_threads_ask","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.asks","type":21}]
public.user_threads_comment()	[{"args_hex":"","enabled":"O","name":"user_threads_comment","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.comments","type":5}]
public.user_threads_login(pg_catalog.text)	[]
public.user_threads_message()	[{"args_hex":"","enabled":"O","name":"user_threads_message","nargs":0,"new_alias":null,"old_alias":null,"relation":"public.messages","type":5}]
public.user_threads_record(pg_catalog.uuid,pg_catalog.text,pg_catalog.text,pg_catalog.text,pg_catalog.timestamptz,pg_catalog.uuid,pg_catalog.bool,pg_catalog.text,pg_catalog.uuid)	[]
`
