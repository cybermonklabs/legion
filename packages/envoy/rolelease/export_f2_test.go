package rolelease

import (
	"strconv"
	"strings"
)

func AdmissionKey(generation uint64, idHash string) string {
	return "adm." + generationToken(generation) + "." + idHash
}

func IndexKey(generation uint64, role, project string, sequence uint64) string {
	return strings.Join([]string{"seq", generationToken(generation), role, project, strconv.FormatUint(sequence, 10)}, ".")
}

func ForwardKey(generation uint64) string { return "fwd." + generationToken(generation) }

func RebuiltKey(generation uint64) string { return "dropped.rebuilt." + generationToken(generation) }

func ImportGroupKey(generation uint64, role, groupID string) string {
	return "kimp." + generationToken(generation) + "." + role + "." + groupID
}

func ImportCoverageKey(generation uint64, role string) string {
	return "kcov." + generationToken(generation) + "." + role
}

func ControlHeadKey(generation uint64, role string) string {
	return "ctl." + generationToken(generation) + "." + role
}

func ControlOperationKey(generation uint64, role, id string) string {
	return ControlHeadKey(generation, role) + "." + id
}

func MarkersKey(generation uint64) string { return "markers." + generationToken(generation) }

func SuccessionLinkKey(successor, predecessor string) string {
	return "link." + successor + "." + predecessor
}

var (
	ImportedKeyHashOf = importedKeyHash
	ControlKeyHashOf  = controlKeyHash
)

var FormatFixedTime = formatFixedTime

const (
	LeasesBucketName     = LeaseBucket
	SuccessionBucketName = SuccessionBucket
	FixedTimeLayout      = recordTimeLayout
)
