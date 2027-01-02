**Version 108 of [INFRA-6722's spec](dispatch://INFRA-6722/artifact/8660c835-0e9e-4b86-93f3-cc0a62d1ec11) leaves the work on the calls of a project current.** I compared it with version 107, and two passages changed:

- **R3, `r-database`:** the load target must hold on a machine that production can be switched to, and production is switched when its load needs it. The project calls set no machine and no load target.
- **`r-one-source`:** a second copy may be deleted once its value stands in the record that stays, or in an archive that was restored once as a test. The project calls hold no migration and delete no stored copy. The three reads store nothing, and the five writes store the same rows as today.

So nothing in `project-calls`, [#22605](https://github.com/cybermonklabs/legion/pull/22605) or the prepared `project-writes` changes.
