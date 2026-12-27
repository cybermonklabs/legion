"""Generated from faults-old."""
FAULTS = [{'check': 'ts-v-protocol',
  'case': 'ScopePermits (approve_only, project-less)',
  'named': 'A declaration that permits project-less mail under approve_only ... each fail their vectors.',
  'edits': [('../../../contracts/src/envoy-native-token.ts',
             '  if (readOnly || approveOnly || !Object.hasOwn(SCOPE_PERMITS_ANY, scope)) return false;\n',
             '  if (readOnly || (approveOnly && originProject !== "") || !Object.hasOwn(SCOPE_PERMITS_ANY, scope)) return false;\n')],
  'test': 'scope-permits',
  'rows': 'approve_only true: project-less direct mail'},
 {'check': 'ts-v-protocol',
  'case': 'ScopePermits (public, unknown visibility)',
  'named': 'one that permits a public origin whose visibility is unknown ... each fail their vectors.',
  'edits': [('../../../contracts/src/envoy-native-token.ts',
             '  return projects.includes(originProject) || (scope === "public" && originVisibility === "public");\n',
             '  return projects.includes(originProject) || (scope === "public" && originVisibility !== "private");\n')],
  'test': 'scope-permits',
  'rows': 'public: .*unlisted project of unknown visibility'},
 {'check': 'ts-v-protocol',
  'case': 'ScopePermits (project-less GitHub topic copy)',
  'named': 'and one that permits a GitHub topic copy from its project-less shape alone each fail their vectors.',
  'edits': [('../../../contracts/src/envoy-native-token.ts',
             '  if (originProject === "") return !originSubject.startsWith(GITHUB_TOPIC_PREFIX);\n',
             '  if (originProject === "") return true;\n')],
  'test': 'scope-permits',
  'rows': 'ScopePermits: (person|consented|named|public): a GitHub copy of no project'},
 {'check': 'ts-v-protocol',
  'case': 'report-before-replacement (callback return or log)',
  'named': 'Controls that ... treat a callback return or log as visible or durable reporting ... each fail.',
  'edits': [('../../test/native/host-stand-in.ts',
             '    reportGap(gap: NativeGapReport) {\n'
             '      reports.push(gap);\n'
             '      const answer = reportAnswers.shift();\n'
             '      if (answer === undefined) {\n'
             '        return apply("gap", gap.session, gap.recordKey, undefined);\n'
             '      }',
             '    reportGap(gap: NativeGapReport) {\n'
             '      reports.push(gap);\n'
             '      const answer = reportAnswers.shift();\n'
             '      if (answer === undefined) {\n'
             '        const base = { item: "gap", session: gap.session, key: gap.recordKey } as const;\n'
             '        event({ ...base, step: "called" });\n'
             '        event({ ...base, step: "answered", outcome: "applied" });\n'
             '        return Promise.resolve("applied");\n'
             '      }')],
  'test': 'report-before-replacement',
  'rows': '\\(1, a\\)'},
 {'check': 'ts-v-role-retention',
  'case': 'shared role-answer vectors (success-only decodeRoleCatchupAnswer)',
  'named': 'A success-only decoder and a decoder that accepts mixed forms, unknown outcomes or invalid intervals each fail their vector or '
           'case 10.',
  'edits': [('../../../contracts/src/envoy-native-catchup.ts',
             '  if (reader.has("outcome")) {\n'
             '    const outcome = reader.oneOf("outcome", ["unavailable"] as const);\n'
             '    reader.keys(ROLE_CATCHUP_UNAVAILABLE_FIELDS);\n'
             '    reader.version(CATCHUP_FORM_VERSION);\n'
             '    reader.matching(\n'
             '      "request",\n'
             '      (id) => id === request.request,\n'
             "      `the request's id ${request.request}`\n"
             '    );\n'
             '    return {\n'
             '      request: request.request,\n'
             '      outcome,\n'
             '      retry_after_ms: reader.integer("retry_after_ms", JSON_SEQUENCE_MAX, 1),\n'
             '    };\n'
             '  }',
             '')],
  'test': 'roles-mailboxes',
  'rows': 'the role-read inbox accepts the unavailable alternative'},
 {'check': 'ts-v-role-retention',
  'case': 'shared role-answer vectors (decodeRoleCatchupAnswer accepts mixed forms)',
  'named': 'A success-only decoder and a decoder that accepts mixed forms, unknown outcomes or invalid intervals each fail their vector or '
           'case 10.',
  'edits': [('../../../contracts/src/envoy-native-catchup.ts',
             '  if (reader.has("outcome")) {\n'
             '    const outcome = reader.oneOf("outcome", ["unavailable"] as const);\n'
             '    reader.keys(ROLE_CATCHUP_UNAVAILABLE_FIELDS);',
             '  if (reader.has("outcome")) {\n    const outcome = reader.oneOf("outcome", ["unavailable"] as const);')],
  'test': 'roles-mailboxes',
  'rows': 'stale, mixed, unknown and malformed unavailable answers'},
 {'check': 'ts-v-role-retention',
  'case': 'shared role-answer vectors (decodeRoleCatchupAnswer accepts unknown outcomes)',
  'named': 'A success-only decoder and a decoder that accepts mixed forms, unknown outcomes or invalid intervals each fail their vector or '
           'case 10.',
  'edits': [('../../../contracts/src/envoy-native-catchup.ts',
             '    const outcome = reader.oneOf("outcome", ["unavailable"] as const);\n',
             '    const outcome = reader.string("outcome") as "unavailable";\n')],
  'test': 'roles-mailboxes',
  'rows': 'stale, mixed, unknown and malformed unavailable answers'},
 {'check': 'ts-v-role-retention',
  'case': 'shared role-answer vectors (decodeRoleCatchupAnswer accepts invalid intervals)',
  'named': 'A success-only decoder and a decoder that accepts mixed forms, unknown outcomes or invalid intervals each fail their vector or '
           'case 10.',
  'edits': [('../../../contracts/src/envoy-native-catchup.ts',
             '      retry_after_ms: reader.integer("retry_after_ms", JSON_SEQUENCE_MAX, 1),\n',
             '      retry_after_ms: (JSON.parse(typeof body === "string" ? body : new TextDecoder().decode(body)) as { retry_after_ms: '
             'number }).retry_after_ms,\n')],
  'test': 'roles-mailboxes',
  'rows': 'stale, mixed, unknown and malformed unavailable answers'}]
UNPLANTED, UNTESTED = [], []
