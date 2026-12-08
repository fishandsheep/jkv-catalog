// Package versions provides the shared numeric version comparison and
// stable-release predicate used by discovery and snapshot validation.
//
// Compare treats every numeric run numerically, so 3.10.0 > 3.9.16,
// 17.0.15-b13 > 17.0.15-b12, and 25.0.5+8 > 8u512b09. The catalog publishes
// releases newest-first per vendor, and jkv clients take releases[0] as
// "latest", so this comparison is client UX, not a formatting detail.
package versions

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

var numericRunRE = regexp.MustCompile(`[0-9]+`)

var unstableMarkers = []string{"SNAPSHOT", "RC", "MILESTONE", "ALPHA", "BETA"}

var (
	milestoneRE = regexp.MustCompile(`(^|[.-])M[0-9]`)
	eaRE        = regexp.MustCompile(`(^|[.+_-])EA([.+_-]|$)`)
)

// Compare compares left and right by their numeric runs. Missing runs compare
// as zero, so 1.2 < 1.2.1. Non-numeric strings compare as equal when their
// numeric runs match.
func Compare(left, right string) int {
	leftRuns := numericRuns(left)
	rightRuns := numericRuns(right)
	length := max(len(leftRuns), len(rightRuns))
	for index := range length {
		var leftPart, rightPart int
		if index < len(leftRuns) {
			leftPart = leftRuns[index]
		}
		if index < len(rightRuns) {
			rightPart = rightRuns[index]
		}
		if leftPart != rightPart {
			return compareValues(leftPart, rightPart)
		}
	}
	return 0
}

// Less reports whether left sorts before right (older than).
func Less(left, right string) bool { return Compare(left, right) < 0 }

// Stable reports whether a version string denotes a stable release. It rejects
// snapshots, release candidates, milestones, alphas, betas, and EA builds so
// pre-release software never reaches catalog users.
func Stable(version string) bool {
	value := strings.ToUpper(version)
	for _, marker := range unstableMarkers {
		if strings.Contains(value, marker) {
			return false
		}
	}
	return !milestoneRE.MatchString(value) && !eaRE.MatchString(value)
}

func numericRuns(version string) []int {
	raw := numericRunRE.FindAllString(version, -1)
	runs := make([]int, 0, len(raw))
	for _, value := range raw {
		part, err := strconv.Atoi(value)
		if err != nil {
			// Numeric runs longer than int64 cannot occur in reviewed version
			// strings; clamp so ordering stays monotonic instead of failing open.
			part = math.MaxInt
		}
		runs = append(runs, part)
	}
	return runs
}

func compareValues(left, right int) int {
	if left < right {
		return -1
	}
	return 1
}
