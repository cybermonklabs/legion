def js(t):
    a='from "ajv/dist/2020";'; assert t.count(a)==1; return t.replace(a,'from "ajv/dist/2020.js";')
EDIT={'packages/dispatch/e2e/fake/contract.ts':js,'packages/dispatch/e2e/stub/recordings-contract.test.ts':js}
