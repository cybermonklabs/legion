package delivery

const repeatedNameQuery = "select head from pull_request_heads where repeated_name = $1"

func RepeatedName() string { return repeatedNameQuery }

const secondRepeatedNameQuery = "select head from pull_request_heads where second_repeated_name = $1"

func SecondRepeatedName() string { return secondRepeatedNameQuery }

const repeatedHeadsRelation = "stored as (select * from public.pull_request_heads)"

const repeatedHeadsWith = "with recursive " + repeatedHeadsRelation + "\n"

const repeatedStoredAtQuery = "select count(*) from stored where repeated = $1"

const repeatedStoredAtWriterRead = repeatedHeadsWith + repeatedStoredAtQuery

func RepeatedStoredAt() string { return repeatedStoredAtWriterRead }

const secondRepeatedStoredRead = "with recursive " + repeatedHeadsRelation + "\n" + repeatedStoredAtQuery

func SecondRepeatedStoredAt() string { return secondRepeatedStoredRead }

const identicalStoredAtQuery = "select count(*) from stored where identical = $1"

var identicalStoredAtWriterRead = repeatedHeadsWith + identicalStoredAtQuery

func IdenticalStoredAt() string { return identicalStoredAtWriterRead }

var identicalStoredAtRead = "with recursive stored as (select * from public.pull_request_heads)\n" + identicalStoredAtQuery

func SecondIdenticalStoredAt() string { return identicalStoredAtRead }

var distinctStoredAtRead = "with recursive " + repeatedHeadsRelation + "\n" + identicalStoredAtQuery + " limit 1"

func DistinctStoredAt() string { return distinctStoredAtRead }
