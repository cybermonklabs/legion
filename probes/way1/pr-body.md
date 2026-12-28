After a change to the Dispatch API package, CI's vet compiles that package's tests again, only to look for mistakes in them. It does so for five combinations of platform and build tags, and each time it also builds two other packages a second time. No vet result uses what these steps make.

The cause is two test files that stand in the package's directory but use it like any other caller. To check them, the build first makes a copy of the package that includes all of its own tests, @@1,258@@ files.

Now those two files, with their 25 tests, are a package of their own beside the API. The vet checks them there, and checks the API's own test files without compiling them. If somebody adds such an outside test to the API package again, the vet fails and says where it belongs.

The 25 tests run as before: with the race detector, on PostgreSQL, with the same time limits. The API's own tests run in 46 parts instead of 47, so the number of exceptions to the test size limits stays the same.

**What this gives up:** the vet no longer reports mistakes in the API's test files that only the compiler finds, such as a function without a body. The programs that run those tests still do. No test file of this package is built by the vet alone.

## Verification

@@Job@@, on 4 CPUs, both arms on @@base@@:

| Everything CI builds for the change | before | after |
|---|---|---|
| one new function in the API | @@ | @@ |
| one line in an API test file | @@ | @@ |

- **Tests:** @@ names before, @@ + 25 after, none lost and none twice. With the new package left out, the comparison names the 25.
- **The new package alone:** @@ s of its 300 s.
- **Files checked:** @@ pairs of file and combination, the same before and after. With one file taken out, the comparison reports it as lost.
- **Planted mistakes:** @@
- **A name that stops being exported:** @@
- **A mistake only the compiler finds:** @@

Part of INFRA-9656.
