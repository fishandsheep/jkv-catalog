package versions

import "testing"

func TestCompareOrdersNumerically(t *testing.T) {
	t.Parallel()
	// Each pair: left must sort strictly after (newer than) right.
	newerFirst := [][2]string{
		{"3.10.0", "3.9.16"}, // numeric, not string order
		{"10.1.7", "9.0.65"}, // two-digit major
		{"17.0.15-b13", "17.0.15-b12"},
		{"25.0.5+8", "8u512b09"}, // mixed formats across majors
		{"8u512b09", "8u452b09"},
		{"1.10.18", "1.9.16"},
		{"1.2.1", "1.2"}, // missing run compares as zero
		{"9.9.1", "9.9.0"},
		{"2.3.12", "1.0.2.RELEASE"},
		{"0.10", "0.9"},
	}
	for _, pair := range newerFirst {
		newer, older := pair[0], pair[1]
		if Compare(newer, older) != 1 {
			t.Errorf("Compare(%q, %q) = %d, want 1", newer, older, Compare(newer, older))
		}
		if Compare(older, newer) != -1 {
			t.Errorf("Compare(%q, %q) = %d, want -1", older, newer, Compare(older, newer))
		}
		if Less(newer, older) {
			t.Errorf("Less(%q, %q) = true, want false", newer, older)
		}
	}
}

func TestCompareEqual(t *testing.T) {
	t.Parallel()
	for _, pair := range [][2]string{
		{"1.0.2", "1.0.2"},
		{"1.0.2.RELEASE", "1.0.2"}, // same numeric runs
		{"v9", "9"},
		{"", "x"}, // no numeric runs at all
	} {
		if got := Compare(pair[0], pair[1]); got != 0 {
			t.Errorf("Compare(%q, %q) = %d, want 0", pair[0], pair[1], got)
		}
	}
}

func TestCompareClampsHugeNumbers(t *testing.T) {
	t.Parallel()
	huge := "1.99999999999999999999"
	// Clamped runs stay monotonic against realistic versions and tie with each
	// other rather than overflowing into incorrect orderings.
	if Compare(huge, "1.5") != 1 {
		t.Fatalf("huge numeric run does not compare as large")
	}
	if Compare(huge, "1.99999999999999999998") != 0 {
		t.Fatal("clamped runs must tie")
	}
}

func TestStable(t *testing.T) {
	t.Parallel()
	for _, version := range []string{
		"1.0.0", "3.9.16", "8u452b09", "21.0.5+11", "17.0.13-b00", "1.0.2.RELEASE",
		"9.2.1", "0.7", "25.0.5", "2.7.18",
	} {
		if !Stable(version) {
			t.Errorf("Stable(%q) = false, want true", version)
		}
	}
	for _, version := range []string{
		"4.1.0-M4", "4.1.0-m4", "1.0.0-MILESTONE", "9.0-rc1", "9.0-RC1",
		"1.0-snapshot", "21.0.5-ea", "21.0.5.EA", "1.0-alpha", "2.0-beta",
		"17.0.1+35-ea.1", "3.0.0-RC2",
	} {
		if Stable(version) {
			t.Errorf("Stable(%q) = true, want false", version)
		}
	}
}
