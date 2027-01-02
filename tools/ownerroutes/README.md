# Which routes reach an owner rule

The program loads the whole API of Dispatch and follows the calls from each `route_*.go` file, calls through an interface included, to each function that uses an owner rule of `store`.
It names each route file that reaches the rule without declaring it (`MISSING`, with the path of calls), and each that declares it and doesn't reach it (`NAMED, NOT REACHED`).

Run it from the repository root, on a machine with 8 GiB of free memory; it takes about 30 seconds. The argument is the text of the rule, not its name in Go:

    go -C tools build -o /tmp/ownerroutes ./ownerroutes
    /tmp/ownerroutes packages/envoy 'store pull request heads independently of the caller' 'via:(*api/core/legionkit.Server).readOpeningImport'

`via:` and a function lists each route file that reaches that function, and whether the file declares the first rule.
`VALUE` names a function that code outside the routes hands on as a value, and the last line names what starts outside the routes. Those two are to be read by hand, since no call shows who runs them.
