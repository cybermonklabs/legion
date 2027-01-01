//go:build testhooks

package usecases

type CallerWriterForTest = callerWriter

var DecodeDelegatedBodyForTest = decodeDelegatedBody

const SignInCommitAgeForTest = signInCommitAge

var DeleteUnlistedRecipientsForTest = deleteUnlistedRecipients

var V2DecoderReadBodyForTest = (*V2Decoder).ReadBody

var V2DecoderReadJSONBytesForTest = (*V2Decoder).readJSONBytes
