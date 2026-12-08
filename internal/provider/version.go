package provider

import (
	"sort"

	"github.com/fishandsheep/jkv-catalog/internal/versions"
)

// CompareNumericVersions compares version formats used by the reviewed
// providers numerically, so 3.5.16 sorts after 3.5.9 and 17.0.15-b13 sorts
// after 17.0.15-b12. Providers must never rely on string ordering.
func CompareNumericVersions(left, right string) int { return versions.Compare(left, right) }

// SortVersionsNewestFirst orders version strings newest-first in place.
// Numerically equal but textually distinct versions tie-break by string so
// output bytes stay deterministic regardless of map iteration order.
func SortVersionsNewestFirst(values []string) {
	sort.SliceStable(values, func(left, right int) bool {
		if order := versions.Compare(values[left], values[right]); order != 0 {
			return order > 0
		}
		return values[left] > values[right]
	})
}
