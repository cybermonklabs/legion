"""Faults found after the six lists were pushed, and the entries whose row needs a guard over 20 s."""
import runpy
FAULTS = [
    {"check": "ts-v-store-answers", "case": "case (a), a tail check, a heartbeat due inside the interval", "named": "A library that asks again before the interval",
     "edits": [("session.ts", "    if (this.tailHold !== undefined) {\n      this.heldTail ??= this.tailAfterHold();\n      return this.heldTail;\n    }\n", "")],
     "test": "store-answers", "rows": "a heartbeat that falls due inside the interval"},
    {"check": "ts-v-store-answers", "case": "case (a), a tail check, two refused at once", "named": "A library that asks again before the interval (the later one)",
     "edits": [("session.ts", "    for (let hold = this.tailHold; hold !== undefined; hold = this.tailHold) {\n      await hold;\n      if (this.tailHold === hold) this.tailHold = undefined;\n    }\n", "    await this.tailHold;\n    this.tailHold = undefined;\n")],
     "test": "store-answers", "rows": "two tail checks out at once"},
    {"check": "ts-v-send-dial", "case": "a refused subject", "named": "a library that takes a subject one byte past the bound",
     "edits": [("publish.ts", "if (Buffer.byteLength(subject) > SUBJECT_MAX_BYTES) {", "if (Buffer.byteLength(subject) > SUBJECT_MAX_BYTES + 1) {")],
     "test": "send-refusal", "rows": "subject no notification has"},
]
for g in ('Access', 'Protocol', 'SendDial', 'Report', 'MergedView', 'Roles'):
    FAULTS += [f for f in runpy.run_path(str(__import__('pathlib').Path(__file__).parent / f'{g}.py'))['FAULTS'] if 'retirement unavailable' in f['rows']]
UNPLANTED, UNTESTED = [], []
