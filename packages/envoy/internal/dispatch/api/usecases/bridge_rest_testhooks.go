//go:build testhooks

package usecases

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type CallerWriterForTest = callerWriter

var DecodeDelegatedBodyForTest = decodeDelegatedBody

const SignInCommitAgeForTest = signInCommitAge

var DeleteUnlistedRecipientsForTest = deleteUnlistedRecipients

var V2DecoderReadBodyForTest = (*V2Decoder).ReadBody

var V2DecoderReadJSONBytesForTest = (*V2Decoder).readJSONBytes
