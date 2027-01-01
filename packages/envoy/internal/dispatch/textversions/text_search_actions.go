package textversions

type tsState uint8

const (
	tsBase tsState = iota
	tsInNumWord
	tsInASCIIWord
	tsInWord
	tsInUnsignedInt
	tsInSignedIntFirst
	tsInSignedInt
	tsInSpace
	tsInUDecimalFirst
	tsInUDecimal
	tsInDecimalFirst
	tsInDecimal
	tsInVerVersion
	tsInSVerVersion
	tsInVersionFirst
	tsInVersion
	tsInMantissaFirst
	tsInMantissaSign
	tsInMantissa
	tsInXMLEntityFirst
	tsInXMLEntity
	tsInXMLEntityNumFirst
	tsInXMLEntityNum
	tsInXMLEntityHexNumFirst
	tsInXMLEntityHexNum
	tsInXMLEntityEnd
	tsInHostFirstDomain
	tsInHostDomainSecond
	tsInHostDomain
	tsInPortFirst
	tsInPort
	tsInHostFirstAN
	tsInHost
	tsInEmail
	tsInFileFirst
	tsInFileTwiddle
	tsInPathFirst
	tsInPathFirstFirst
	tsInPathSecond
	tsInFile
	tsInFileNext
	tsInURLPathStart
	tsInURLPath
	tsInFURL
	tsInProtocolFirst
	tsInProtocolSecond
	tsInProtocolEnd
	tsInHyphenASCIIWordFirst
	tsInHyphenASCIIWord
	tsInHyphenWordFirst
	tsInHyphenWord
	tsInHyphenNumWordFirst
	tsInHyphenNumWord
	tsInHyphenDigitLookahead
	tsInParseHyphen
	tsInParseHyphenHyphen
	tsInHyphenWordPart
	tsInHyphenASCIIWordPart
	tsInHyphenNumWordPart
	tsInHyphenUnsignedInt
	tsNull
)

type tsToken uint8

const (
	tokNone tsToken = iota
	tokASCIIWord
	tokWord
	tokNumWord
	tokEmail
	tokURL
	tokHost
	tokSFloat
	tokVersion
	tokHWordNumPart
	tokHWordPart
	tokHWordASCIIPart
	tokBlank
	tokProtocol
	tokNumHWord
	tokASCIIHWord
	tokHWord
	tokURLPath
	tokFile
	tokFloat
	tokInt
	tokUInt
	tokEntity
)

type tsDictionary uint8

const (
	tsNotIndexed tsDictionary = iota
	tsEnglishStem
	tsSimple
)

func (t tsToken) dictionary() tsDictionary {
	switch t {
	case tokASCIIWord, tokWord, tokHWordPart, tokHWordASCIIPart, tokASCIIHWord, tokHWord:
		return tsEnglishStem
	case tokBlank, tokProtocol, tokEntity, tokNone:
		return tsNotIndexed
	}
	return tsSimple
}

type tsAction struct {
	test    tsTest
	c       byte
	class   tsClass
	flags   tsFlag
	to      tsState
	token   tsToken
	special tsSpecial
}

type tsTest uint8

const (
	testOther tsTest = iota
	testEOF
	testEq
	testClass
	testNotAlnum
	testStopHost
	testHost
	testURLPath
)

type tsFlag uint8

const (
	tsNext  tsFlag = 0
	tsBingo tsFlag = 1 << (iota - 1)
	tsPop
	tsPush
	tsRerun
	tsClear
	tsClearAll
)

type tsSpecial uint8

const (
	specialNone tsSpecial = iota
	specialFURL
	specialHyphen
	specialVerVersion
)

func onEOF(flags tsFlag, to tsState, token tsToken) tsAction {
	return tsAction{test: testEOF, flags: flags, to: to, token: token}
}

func onEq(c byte, flags tsFlag, to tsState, token tsToken) tsAction {
	return tsAction{test: testEq, c: c, flags: flags, to: to, token: token}
}

func onClass(class tsClass, flags tsFlag, to tsState, token tsToken) tsAction {
	return tsAction{test: testClass, class: class, flags: flags, to: to, token: token}
}

func onTest(test tsTest, flags tsFlag, to tsState, token tsToken) tsAction {
	return tsAction{test: test, flags: flags, to: to, token: token}
}

func otherwise(flags tsFlag, to tsState, token tsToken) tsAction {
	return tsAction{test: testOther, flags: flags, to: to, token: token}
}

func (a tsAction) with(special tsSpecial) tsAction {
	a.special = special
	return a
}

const clAlnum = clAlpha | clDigit

var tsActions = [tsNull][]tsAction{
	tsBase: {
		onEOF(tsNext, tsNull, 0),
		onClass(clASCIILetter, tsNext, tsInASCIIWord, 0),
		onClass(clAlpha, tsNext, tsInWord, 0),
		onClass(clDigit, tsNext, tsInUnsignedInt, 0),
		onEq('-', tsPush, tsInSignedIntFirst, 0),
		onEq('+', tsPush, tsInSignedIntFirst, 0),
		onEq('&', tsPush, tsInXMLEntityFirst, 0),
		onEq('~', tsPush, tsInFileTwiddle, 0),
		onEq('/', tsPush, tsInFileFirst, 0),
		onEq('.', tsPush, tsInPathFirstFirst, 0),
		otherwise(tsNext, tsInSpace, 0),
	},
	tsInNumWord: {
		onEOF(tsBingo, tsBase, tokNumWord),
		onClass(clAlnum, tsNext, tsInNumWord, 0),
		onClass(clSpecial, tsNext, tsInNumWord, 0),
		onEq('@', tsPush, tsInEmail, 0),
		onEq('/', tsPush, tsInFileFirst, 0),
		onEq('.', tsPush, tsInFileNext, 0),
		onEq('-', tsPush, tsInHyphenNumWordFirst, 0),
		otherwise(tsBingo, tsBase, tokNumWord),
	},
	tsInASCIIWord: {
		onEOF(tsBingo, tsBase, tokASCIIWord),
		onClass(clASCIILetter, tsNext, tsNull, 0),
		onEq('.', tsPush, tsInHostFirstDomain, 0),
		onEq('.', tsPush, tsInFileNext, 0),
		onEq('-', tsPush, tsInHostFirstAN, 0),
		onEq('-', tsPush, tsInHyphenASCIIWordFirst, 0),
		onEq('_', tsPush, tsInHostFirstAN, 0),
		onEq('@', tsPush, tsInEmail, 0),
		onEq(':', tsPush, tsInProtocolFirst, 0),
		onEq('/', tsPush, tsInFileFirst, 0),
		onClass(clDigit, tsPush, tsInHost, 0),
		onClass(clDigit, tsNext, tsInNumWord, 0),
		onClass(clAlpha, tsNext, tsInWord, 0),
		onClass(clSpecial, tsNext, tsInWord, 0),
		otherwise(tsBingo, tsBase, tokASCIIWord),
	},
	tsInWord: {
		onEOF(tsBingo, tsBase, tokWord),
		onClass(clAlpha, tsNext, tsNull, 0),
		onClass(clSpecial, tsNext, tsNull, 0),
		onClass(clDigit, tsNext, tsInNumWord, 0),
		onEq('-', tsPush, tsInHyphenWordFirst, 0),
		otherwise(tsBingo, tsBase, tokWord),
	},
	tsInUnsignedInt: {
		onEOF(tsBingo, tsBase, tokUInt),
		onClass(clDigit, tsNext, tsNull, 0),
		onEq('.', tsPush, tsInHostFirstDomain, 0),
		onEq('.', tsPush, tsInUDecimalFirst, 0),
		onEq('e', tsPush, tsInMantissaFirst, 0),
		onEq('E', tsPush, tsInMantissaFirst, 0),
		onEq('-', tsPush, tsInHostFirstAN, 0),
		onEq('_', tsPush, tsInHostFirstAN, 0),
		onEq('@', tsPush, tsInEmail, 0),
		onClass(clASCIILetter, tsPush, tsInHost, 0),
		onClass(clAlpha, tsNext, tsInNumWord, 0),
		onClass(clSpecial, tsNext, tsInNumWord, 0),
		onEq('/', tsPush, tsInFileFirst, 0),
		otherwise(tsBingo, tsBase, tokUInt),
	},
	tsInSignedIntFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsNext|tsClear, tsInSignedInt, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInSignedInt: {
		onEOF(tsBingo, tsBase, tokInt),
		onClass(clDigit, tsNext, tsNull, 0),
		onEq('.', tsPush, tsInDecimalFirst, 0),
		onEq('e', tsPush, tsInMantissaFirst, 0),
		onEq('E', tsPush, tsInMantissaFirst, 0),
		otherwise(tsBingo, tsBase, tokInt),
	},
	tsInSpace: {
		onEOF(tsBingo, tsBase, tokBlank),
		onEq('-', tsBingo, tsBase, tokBlank),
		onEq('+', tsBingo, tsBase, tokBlank),
		onEq('&', tsBingo, tsBase, tokBlank),
		onEq('/', tsBingo, tsBase, tokBlank),
		onTest(testNotAlnum, tsNext, tsInSpace, 0),
		otherwise(tsBingo, tsBase, tokBlank),
	},
	tsInUDecimalFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsClear, tsInUDecimal, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInUDecimal: {
		onEOF(tsBingo, tsBase, tokFloat),
		onClass(clDigit, tsNext, tsInUDecimal, 0),
		onEq('.', tsPush, tsInVersionFirst, 0),
		onEq('e', tsPush, tsInMantissaFirst, 0),
		onEq('E', tsPush, tsInMantissaFirst, 0),
		otherwise(tsBingo, tsBase, tokFloat),
	},
	tsInDecimalFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsClear, tsInDecimal, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInDecimal: {
		onEOF(tsBingo, tsBase, tokFloat),
		onClass(clDigit, tsNext, tsInDecimal, 0),
		onEq('.', tsPush, tsInVerVersion, 0),
		onEq('e', tsPush, tsInMantissaFirst, 0),
		onEq('E', tsPush, tsInMantissaFirst, 0),
		otherwise(tsBingo, tsBase, tokFloat),
	},
	tsInVerVersion: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsRerun, tsInSVerVersion, 0).with(specialVerVersion),
		otherwise(tsPop, tsNull, 0),
	},
	tsInSVerVersion: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsBingo|tsClearAll, tsInUnsignedInt, tokBlank),
		otherwise(tsNext, tsNull, 0),
	},
	tsInVersionFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsClear, tsInVersion, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInVersion: {
		onEOF(tsBingo, tsBase, tokVersion),
		onClass(clDigit, tsNext, tsInVersion, 0),
		onEq('.', tsPush, tsInVersionFirst, 0),
		otherwise(tsBingo, tsBase, tokVersion),
	},
	tsInMantissaFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsClear, tsInMantissa, 0),
		onEq('+', tsNext, tsInMantissaSign, 0),
		onEq('-', tsNext, tsInMantissaSign, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInMantissaSign: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsClear, tsInMantissa, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInMantissa: {
		onEOF(tsBingo, tsBase, tokSFloat),
		onClass(clDigit, tsNext, tsInMantissa, 0),
		otherwise(tsBingo, tsBase, tokSFloat),
	},
	tsInXMLEntityFirst: {
		onEOF(tsPop, tsNull, 0),
		onEq('#', tsNext, tsInXMLEntityNumFirst, 0),
		onClass(clASCIILetter, tsNext, tsInXMLEntity, 0),
		onEq(':', tsNext, tsInXMLEntity, 0),
		onEq('_', tsNext, tsInXMLEntity, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInXMLEntity: {
		onEOF(tsPop, tsNull, 0),
		onClass(clAlnum, tsNext, tsInXMLEntity, 0),
		onEq(':', tsNext, tsInXMLEntity, 0),
		onEq('_', tsNext, tsInXMLEntity, 0),
		onEq('.', tsNext, tsInXMLEntity, 0),
		onEq('-', tsNext, tsInXMLEntity, 0),
		onEq(';', tsNext, tsInXMLEntityEnd, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInXMLEntityNumFirst: {
		onEOF(tsPop, tsNull, 0),
		onEq('x', tsNext, tsInXMLEntityHexNumFirst, 0),
		onEq('X', tsNext, tsInXMLEntityHexNumFirst, 0),
		onClass(clDigit, tsNext, tsInXMLEntityNum, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInXMLEntityHexNumFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clXDigit, tsNext, tsInXMLEntityHexNum, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInXMLEntityNum: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsNext, tsInXMLEntityNum, 0),
		onEq(';', tsNext, tsInXMLEntityEnd, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInXMLEntityHexNum: {
		onEOF(tsPop, tsNull, 0),
		onClass(clXDigit, tsNext, tsInXMLEntityHexNum, 0),
		onEq(';', tsNext, tsInXMLEntityEnd, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInXMLEntityEnd: {
		otherwise(tsBingo|tsClear, tsBase, tokEntity),
	},
	tsInHostFirstDomain: {
		onEOF(tsPop, tsNull, 0),
		onClass(clASCIILetter, tsNext, tsInHostDomainSecond, 0),
		onClass(clDigit, tsNext, tsInHost, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInHostDomainSecond: {
		onEOF(tsPop, tsNull, 0),
		onClass(clASCIILetter, tsNext, tsInHostDomain, 0),
		onClass(clDigit, tsPush, tsInHost, 0),
		onEq('-', tsPush, tsInHostFirstAN, 0),
		onEq('_', tsPush, tsInHostFirstAN, 0),
		onEq('.', tsPush, tsInHostFirstDomain, 0),
		onEq('@', tsPush, tsInEmail, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInHostDomain: {
		onEOF(tsBingo|tsClearAll, tsBase, tokHost),
		onClass(clASCIILetter, tsNext, tsInHostDomain, 0),
		onClass(clDigit, tsPush, tsInHost, 0),
		onEq(':', tsPush, tsInPortFirst, 0),
		onEq('-', tsPush, tsInHostFirstAN, 0),
		onEq('_', tsPush, tsInHostFirstAN, 0),
		onEq('.', tsPush, tsInHostFirstDomain, 0),
		onEq('@', tsPush, tsInEmail, 0),
		onClass(clDigit, tsPop, tsNull, 0),
		onTest(testStopHost, tsBingo|tsClearAll, tsInURLPathStart, tokHost),
		onEq('/', tsPush, tsInFURL, 0),
		otherwise(tsBingo|tsClearAll, tsBase, tokHost),
	},
	tsInPortFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsNext, tsInPort, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInPort: {
		onEOF(tsBingo|tsClearAll, tsBase, tokHost),
		onClass(clDigit, tsNext, tsInPort, 0),
		onTest(testStopHost, tsBingo|tsClearAll, tsInURLPathStart, tokHost),
		onEq('/', tsPush, tsInFURL, 0),
		otherwise(tsBingo|tsClearAll, tsBase, tokHost),
	},
	tsInHostFirstAN: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsNext, tsInHost, 0),
		onClass(clASCIILetter, tsNext, tsInHost, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInHost: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsNext, tsInHost, 0),
		onClass(clASCIILetter, tsNext, tsInHost, 0),
		onEq('@', tsPush, tsInEmail, 0),
		onEq('.', tsPush, tsInHostFirstDomain, 0),
		onEq('-', tsPush, tsInHostFirstAN, 0),
		onEq('_', tsPush, tsInHostFirstAN, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInEmail: {
		onTest(testStopHost, tsPop, tsNull, 0),
		onTest(testHost, tsBingo|tsClearAll, tsBase, tokEmail),
		otherwise(tsPop, tsNull, 0),
	},
	tsInFileFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clASCIILetter, tsNext, tsInFile, 0),
		onClass(clDigit, tsNext, tsInFile, 0),
		onEq('.', tsNext, tsInPathFirst, 0),
		onEq('_', tsNext, tsInFile, 0),
		onEq('~', tsPush, tsInFileTwiddle, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInFileTwiddle: {
		onEOF(tsPop, tsNull, 0),
		onClass(clASCIILetter, tsNext, tsInFile, 0),
		onClass(clDigit, tsNext, tsInFile, 0),
		onEq('_', tsNext, tsInFile, 0),
		onEq('/', tsNext, tsInFileFirst, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInPathFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clASCIILetter, tsNext, tsInFile, 0),
		onClass(clDigit, tsNext, tsInFile, 0),
		onEq('_', tsNext, tsInFile, 0),
		onEq('.', tsNext, tsInPathSecond, 0),
		onEq('/', tsNext, tsInFileFirst, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInPathFirstFirst: {
		onEOF(tsPop, tsNull, 0),
		onEq('.', tsNext, tsInPathSecond, 0),
		onEq('/', tsNext, tsInFileFirst, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInPathSecond: {
		onEOF(tsBingo|tsClear, tsBase, tokFile),
		onEq('/', tsNext|tsPush, tsInFileFirst, 0),
		onEq('/', tsBingo|tsClear, tsBase, tokFile),
		onClass(clSpace, tsBingo|tsClear, tsBase, tokFile),
		otherwise(tsPop, tsNull, 0),
	},
	tsInFile: {
		onEOF(tsBingo, tsBase, tokFile),
		onClass(clASCIILetter, tsNext, tsInFile, 0),
		onClass(clDigit, tsNext, tsInFile, 0),
		onEq('.', tsPush, tsInFileNext, 0),
		onEq('_', tsNext, tsInFile, 0),
		onEq('-', tsNext, tsInFile, 0),
		onEq('/', tsPush, tsInFileFirst, 0),
		otherwise(tsBingo, tsBase, tokFile),
	},
	tsInFileNext: {
		onEOF(tsPop, tsNull, 0),
		onClass(clASCIILetter, tsClear, tsInFile, 0),
		onClass(clDigit, tsClear, tsInFile, 0),
		onEq('_', tsClear, tsInFile, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInURLPathStart: {
		otherwise(tsNext, tsInURLPath, 0),
	},
	tsInURLPath: {
		onEOF(tsBingo, tsBase, tokURLPath),
		onClass(clURL, tsNext, tsInURLPath, 0),
		otherwise(tsBingo, tsBase, tokURLPath),
	},
	tsInFURL: {
		onEOF(tsPop, tsNull, 0),
		onTest(testURLPath, tsBingo|tsClearAll, tsBase, tokURL).with(specialFURL),
		otherwise(tsPop, tsNull, 0),
	},
	tsInProtocolFirst: {
		onEOF(tsPop, tsNull, 0),
		onEq('/', tsNext, tsInProtocolSecond, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInProtocolSecond: {
		onEOF(tsPop, tsNull, 0),
		onEq('/', tsNext, tsInProtocolEnd, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInProtocolEnd: {
		otherwise(tsBingo|tsClearAll, tsBase, tokProtocol),
	},
	tsInHyphenASCIIWordFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clASCIILetter, tsNext, tsInHyphenASCIIWord, 0),
		onClass(clAlpha, tsNext, tsInHyphenWord, 0),
		onClass(clDigit, tsNext, tsInHyphenDigitLookahead, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInHyphenASCIIWord: {
		onEOF(tsBingo|tsClearAll, tsInParseHyphen, tokASCIIHWord).with(specialHyphen),
		onClass(clASCIILetter, tsNext, tsInHyphenASCIIWord, 0),
		onClass(clAlpha, tsNext, tsInHyphenWord, 0),
		onClass(clSpecial, tsNext, tsInHyphenWord, 0),
		onClass(clDigit, tsNext, tsInHyphenNumWord, 0),
		onEq('-', tsPush, tsInHyphenASCIIWordFirst, 0),
		otherwise(tsBingo|tsClearAll, tsInParseHyphen, tokASCIIHWord).with(specialHyphen),
	},
	tsInHyphenWordFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clAlpha, tsNext, tsInHyphenWord, 0),
		onClass(clDigit, tsNext, tsInHyphenDigitLookahead, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInHyphenWord: {
		onEOF(tsBingo|tsClearAll, tsInParseHyphen, tokHWord).with(specialHyphen),
		onClass(clAlpha, tsNext, tsInHyphenWord, 0),
		onClass(clSpecial, tsNext, tsInHyphenWord, 0),
		onClass(clDigit, tsNext, tsInHyphenNumWord, 0),
		onEq('-', tsPush, tsInHyphenWordFirst, 0),
		otherwise(tsBingo|tsClearAll, tsInParseHyphen, tokHWord).with(specialHyphen),
	},
	tsInHyphenNumWordFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clAlpha, tsNext, tsInHyphenNumWord, 0),
		onClass(clDigit, tsNext, tsInHyphenDigitLookahead, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInHyphenNumWord: {
		onEOF(tsBingo|tsClearAll, tsInParseHyphen, tokNumHWord).with(specialHyphen),
		onClass(clAlnum, tsNext, tsInHyphenNumWord, 0),
		onClass(clSpecial, tsNext, tsInHyphenNumWord, 0),
		onEq('-', tsPush, tsInHyphenNumWordFirst, 0),
		otherwise(tsBingo|tsClearAll, tsInParseHyphen, tokNumHWord).with(specialHyphen),
	},
	tsInHyphenDigitLookahead: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsNext, tsInHyphenDigitLookahead, 0),
		onClass(clAlpha, tsNext, tsInHyphenNumWord, 0),
		onClass(clSpecial, tsNext, tsInHyphenNumWord, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInParseHyphen: {
		onEOF(tsRerun, tsBase, 0),
		onClass(clASCIILetter, tsNext, tsInHyphenASCIIWordPart, 0),
		onClass(clAlpha, tsNext, tsInHyphenWordPart, 0),
		onClass(clDigit, tsPush, tsInHyphenUnsignedInt, 0),
		onEq('-', tsPush, tsInParseHyphenHyphen, 0),
		otherwise(tsRerun, tsBase, 0),
	},
	tsInParseHyphenHyphen: {
		onEOF(tsPop, tsNull, 0),
		onClass(clAlnum, tsBingo|tsClear, tsInParseHyphen, tokBlank),
		onClass(clSpecial, tsBingo|tsClear, tsInParseHyphen, tokBlank),
		otherwise(tsPop, tsNull, 0),
	},
	tsInHyphenWordPart: {
		onEOF(tsBingo, tsBase, tokHWordPart),
		onClass(clAlpha, tsNext, tsInHyphenWordPart, 0),
		onClass(clSpecial, tsNext, tsInHyphenWordPart, 0),
		onClass(clDigit, tsNext, tsInHyphenNumWordPart, 0),
		otherwise(tsBingo, tsInParseHyphen, tokHWordPart),
	},
	tsInHyphenASCIIWordPart: {
		onEOF(tsBingo, tsBase, tokHWordASCIIPart),
		onClass(clASCIILetter, tsNext, tsInHyphenASCIIWordPart, 0),
		onClass(clAlpha, tsNext, tsInHyphenWordPart, 0),
		onClass(clSpecial, tsNext, tsInHyphenWordPart, 0),
		onClass(clDigit, tsNext, tsInHyphenNumWordPart, 0),
		otherwise(tsBingo, tsInParseHyphen, tokHWordASCIIPart),
	},
	tsInHyphenNumWordPart: {
		onEOF(tsBingo, tsBase, tokHWordNumPart),
		onClass(clAlnum, tsNext, tsInHyphenNumWordPart, 0),
		onClass(clSpecial, tsNext, tsInHyphenNumWordPart, 0),
		otherwise(tsBingo, tsInParseHyphen, tokHWordNumPart),
	},
	tsInHyphenUnsignedInt: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsNext, tsNull, 0),
		onClass(clAlpha, tsClear, tsInHyphenNumWordPart, 0),
		onClass(clSpecial, tsClear, tsInHyphenNumWordPart, 0),
		otherwise(tsPop, tsNull, 0),
	},
}
