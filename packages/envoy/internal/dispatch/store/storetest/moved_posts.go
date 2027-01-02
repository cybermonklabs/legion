package storetest

// MovedPostsBaseMigration is the newest migration of the base this release stands on: a database
// migrated through it holds the message tables as the base's writers leave them, and every
// migration of this release sorts above it, so a merge of main or a restamp moves this one constant.
const MovedPostsBaseMigration = 20261230194436
