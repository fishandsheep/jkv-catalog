package main

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/fishandsheep/jkv-catalog/internal/provider"
	"github.com/fishandsheep/jkv-catalog/internal/snapshot"
)

// runDiff renders a Markdown summary of the semantic changes between two
// snapshots: release additions and removals per candidate/vendor, and checksum
// coverage. It feeds the discovery PR body so maintainers review changes, not
// opaque file diffs.
func runDiff(args []string, stdout, stderr io.Writer) int {
	if len(args) != 3 {
		fmt.Fprintln(stderr, "usage: catalogctl diff <old.json> <new.json>")
		return 2
	}
	oldBytes, err := os.ReadFile(args[1])
	if err != nil {
		fmt.Fprintf(stderr, "read %s: %v\n", args[1], err)
		return 1
	}
	newBytes, err := os.ReadFile(args[2])
	if err != nil {
		fmt.Fprintf(stderr, "read %s: %v\n", args[2], err)
		return 1
	}
	oldSnapshot, err := snapshot.ParseLenient(oldBytes)
	if err != nil {
		fmt.Fprintf(stderr, "diff: old %v\n", err)
		return 1
	}
	newSnapshot, err := snapshot.Parse(newBytes)
	if err != nil {
		fmt.Fprintf(stderr, "diff: new %v\n", err)
		return 1
	}
	fmt.Fprint(stdout, renderDiff(oldSnapshot, newSnapshot))
	return 0
}

type releaseKey struct {
	candidate, vendor, version string
}

func renderDiff(oldSnapshot, newSnapshot snapshot.Snapshot) string {
	oldReleases := releaseIndex(oldSnapshot)
	newReleases := releaseIndex(newSnapshot)

	var added, removed []releaseKey
	for key := range newReleases {
		if _, ok := oldReleases[key]; !ok {
			added = append(added, key)
		}
	}
	for key := range oldReleases {
		if _, ok := newReleases[key]; !ok {
			removed = append(removed, key)
		}
	}
	sortKeys(added)
	sortKeys(removed)

	oldChecksums, oldArtifacts := checksumCoverage(oldSnapshot)
	newChecksums, newArtifacts := checksumCoverage(newSnapshot)

	var builder strings.Builder
	fmt.Fprintf(&builder, "## Catalog changes\n\n")
	fmt.Fprintf(&builder, "Releases: %d → %d (added %d, removed %d). Artifacts: %d → %d. Checksum coverage: %d/%d → %d/%d.\n\n",
		len(oldReleases), len(newReleases), len(added), len(removed), oldArtifacts, newArtifacts, oldChecksums, oldArtifacts, newChecksums, newArtifacts)
	if len(added) > 0 {
		builder.WriteString("### Added releases\n\n")
		for _, key := range added {
			fmt.Fprintf(&builder, "- `%s` %s **%s** (%d artifacts)\n", key.candidate, key.vendor, key.version, len(newReleases[key].Artifacts))
		}
		builder.WriteString("\n")
	}
	if len(removed) > 0 {
		builder.WriteString("### Removed releases\n\n")
		for _, key := range removed {
			fmt.Fprintf(&builder, "- `%s` %s **%s**\n", key.candidate, key.vendor, key.version)
		}
		builder.WriteString("\n")
		builder.WriteString("Removals happen when an upstream mirror no longer serves the artifact (confirmed by the liveness check below) or upstream no longer lists a stable version.\n\n")
	}
	return builder.String()
}

func releaseIndex(value snapshot.Snapshot) map[releaseKey]snapshot.Release {
	out := map[releaseKey]snapshot.Release{}
	for _, candidate := range value.Candidates {
		for _, vendor := range candidate.Vendors {
			for _, release := range vendor.Releases {
				out[releaseKey{candidate.Name, vendor.Name, release.Version}] = release
			}
		}
	}
	return out
}

func checksumCoverage(value snapshot.Snapshot) (covered, artifacts int) {
	seen := map[string]bool{}
	for _, candidate := range value.Candidates {
		for _, vendor := range candidate.Vendors {
			for _, release := range vendor.Releases {
				for _, artifact := range release.Artifacts {
					if !seen[artifact.ArtifactID] {
						seen[artifact.ArtifactID] = true
						artifacts++
						if artifact.Checksum != nil {
							covered++
						}
					}
				}
			}
		}
	}
	return covered, artifacts
}

func sortKeys(keys []releaseKey) {
	sort.Slice(keys, func(left, right int) bool {
		if keys[left].candidate != keys[right].candidate {
			return keys[left].candidate < keys[right].candidate
		}
		if keys[left].vendor != keys[right].vendor {
			return keys[left].vendor < keys[right].vendor
		}
		return provider.CompareNumericVersions(keys[left].version, keys[right].version) > 0
	})
}
