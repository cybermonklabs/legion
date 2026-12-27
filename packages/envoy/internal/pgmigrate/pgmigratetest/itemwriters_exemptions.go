package pgmigratetest

//itemwriters:exempt ["identity.go", "CheckVersionsOfAnEarlierRunner", "none, and none to take: the table is a migration runner's version table, which the store's runner names at run time (schema_migrations, broker_schema_migrations), never an item row; the runner writes it under the store's migration lock, and the test helpers in a test's own database"]
//itemwriters:exempt ["identity.go", "RunIdentityChecks", "none, and none to take: the table is a migration runner's version table, which the store's runner names at run time (schema_migrations, broker_schema_migrations), never an item row; the runner writes it under the store's migration lock, and the test helpers in a test's own database"]
