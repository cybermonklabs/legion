FAULTS = [{'check': 'ts-v-after-crash',
  'case': 'case 1, another answer to a role message',
  'named': 'one that takes any answer as an end',
  'edits': [('session.ts',
             '    const answer = await this.callHost(() => this.host.handle(copy));\n'
             '    if (HANDLE_OUTCOMES.includes(answer)) return answer;\n'
             '    throw new TypeError(`the host answered a copy ${String(answer)}`);',
             '    const answer = await this.callHost(() => this.host.handle(copy));\n'
             '    return HANDLE_OUTCOMES.includes(answer) ? answer : "applied";')],
  'test': 'roles-retention',
  'rows': '\\(after a crash 1, another answer\\)'},
 {'check': 'ts-v-after-crash',
  'case': 'case 3',
  'named': 'one that starts the second message only after the answer to the first',
  'edits': [('session.ts', 'const HANDLE_CALLS_IN_FLIGHT = 16;', 'const HANDLE_CALLS_IN_FLIGHT = 1;')],
  'test': 'handler-order',
  'rows': '\\(after a crash 3\\)'},
 {'check': 'ts-v-after-crash',
  'case': 'case 3',
  'named': 'one that leaves out a message whose call had started before the crash',
  'edits': [('session.ts',
             '    return {\n'
             '      call: true,\n'
             '      start: () =>\n'
             '        this.show(accepted, read.origin).then((answer) =>\n'
             '          answer === "wait"\n'
             '            ? "wait"\n'
             '            : () => this.commitCopy(accepted, answer === "applied" ? "handled" : "repeat")\n'
             '        ),\n'
             '    };',
             '    return {\n'
             '      call: true,\n'
             '      start: () => {\n'
             '        void this.commitCopy(accepted, "handled");\n'
             '        return this.show(accepted, read.origin).then((answer) =>\n'
             '          answer === "wait"\n'
             '            ? "wait"\n'
             '            : () => this.commitCopy(accepted, answer === "applied" ? "handled" : "repeat")\n'
             '        );\n'
             '      },\n'
             '    };')],
  'test': 'handler-order',
  'rows': '\\(after a crash 3\\)'}]
UNPLANTED, UNTESTED = [], []
