package main

import (
	"fmt"
	"io"
	"os"
	"sort"

	"github.com/fishandsheep/jkv-catalog/internal/provider"
	"github.com/fishandsheep/jkv-catalog/internal/snapshot"
)

// mergeSnapshots unions reviewed data with a freshly generated snapshot.
// Generated content wins where both sides have a release; reviewed releases
// the generation run no longer sees are retained so mirrors pruning old files
// never silently shrink the catalog. `catalogctl check` is what actually
// removes dead artifacts, with an audit trail in the discovery PR.
func mergeSnapshots(existing, generated snapshot.Snapshot) snapshot.Snapshot {
	out := generated
	out.Candidates = nil
	out.Revocations = mergeRevocations(existing.Revocations, generated.Revocations)

	existingCandidates := map[string]snapshot.Candidate{}
	for _, candidate := range existing.Candidates {
		existingCandidates[candidate.Name] = candidate
	}
	for _, generatedCandidate := range generated.Candidates {
		existingCandidate, ok := existingCandidates[generatedCandidate.Name]
		if !ok {
			out.Candidates = append(out.Candidates, generatedCandidate)
			continue
		}
		delete(existingCandidates, generatedCandidate.Name)
		out.Candidates = append(out.Candidates, mergeCandidate(existingCandidate, generatedCandidate))
	}
	// Retain reviewed candidates that generation no longer produces (for
	// example if an entry is removed from initialCandidates) so a code change
	// never silently deletes reviewed tools. check --prune remains the only
	// removal mechanism.
	remaining := make([]string, 0, len(existingCandidates))
	for name := range existingCandidates {
		remaining = append(remaining, name)
	}
	sort.Strings(remaining)
	for _, name := range remaining {
		out.Candidates = append(out.Candidates, existingCandidates[name])
	}
	return out
}

func mergeCandidate(existing, generated snapshot.Candidate) snapshot.Candidate {
	out := generated
	out.Vendors = nil
	existingVendors := map[string]snapshot.Vendor{}
	for _, vendor := range existing.Vendors {
		existingVendors[vendor.Name] = vendor
	}
	for _, generatedVendor := range generated.Vendors {
		existingVendor, ok := existingVendors[generatedVendor.Name]
		if !ok {
			out.Vendors = append(out.Vendors, generatedVendor)
			continue
		}
		out.Vendors = append(out.Vendors, mergeVendor(existingVendor, generatedVendor))
	}
	for _, vendor := range existing.Vendors {
		if !containsVendor(out.Vendors, vendor.Name) {
			out.Vendors = append(out.Vendors, vendor)
		}
	}
	sortVendors(out.DefaultVendor, out.Vendors)
	return out
}

func mergeVendor(existing, generated snapshot.Vendor) snapshot.Vendor {
	out := generated
	existingReleases := map[string]snapshot.Release{}
	for _, release := range existing.Releases {
		existingReleases[release.Version] = release
	}
	for index, generatedRelease := range generated.Releases {
		existingRelease, ok := existingReleases[generatedRelease.Version]
		if !ok {
			continue
		}
		generated.Releases[index] = mergeRelease(existingRelease, generatedRelease)
	}
	for _, release := range existing.Releases {
		if !containsVersion(generated.Releases, release.Version) {
			generated.Releases = append(generated.Releases, release)
		}
	}
	out.Releases = generated.Releases
	sortReleasesNewestFirst(out.Releases)
	return out
}

// mergeRelease keeps generated artifacts and reclaims reviewed artifacts that
// generation no longer produces, as long as they do not collide by ID or by
// platform claim. Checksums carry forward when the artifact identity and URL
// are unchanged, so fetched or computed digests persist across runs instead of
// being recomputed weekly.
func mergeRelease(existing, generated snapshot.Release) snapshot.Release {
	knownIDs := map[string]bool{}
	claimedPlatforms := map[string]bool{}
	existingByID := map[string]snapshot.Artifact{}
	for _, artifact := range existing.Artifacts {
		existingByID[artifact.ArtifactID] = artifact
	}
	for _, artifact := range generated.Artifacts {
		knownIDs[artifact.ArtifactID] = true
		for _, platform := range artifact.Platforms {
			claimedPlatforms[platform.OS+"/"+platform.Arch] = true
		}
	}
	for index := range generated.Artifacts {
		artifact := &generated.Artifacts[index]
		if artifact.Checksum != nil {
			continue
		}
		if previous, ok := existingByID[artifact.ArtifactID]; ok && previous.URL == artifact.URL && previous.Checksum != nil {
			artifact.Checksum = previous.Checksum
		}
	}
	for _, artifact := range existing.Artifacts {
		if knownIDs[artifact.ArtifactID] {
			continue
		}
		free := make([]snapshot.Platform, 0, len(artifact.Platforms))
		for _, platform := range artifact.Platforms {
			if !claimedPlatforms[platform.OS+"/"+platform.Arch] {
				free = append(free, platform)
			}
		}
		if len(free) == 0 {
			continue
		}
		artifact.Platforms = free
		generated.Artifacts = append(generated.Artifacts, artifact)
		knownIDs[artifact.ArtifactID] = true
		for _, platform := range free {
			claimedPlatforms[platform.OS+"/"+platform.Arch] = true
		}
	}
	return generated
}

func mergeRevocations(existing, generated []snapshot.Revocation) []snapshot.Revocation {
	byID := map[string]snapshot.Revocation{}
	for _, item := range existing {
		byID[item.ArtifactID] = item
	}
	for _, item := range generated {
		byID[item.ArtifactID] = item
	}
	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]snapshot.Revocation, 0, len(ids))
	for _, id := range ids {
		out = append(out, byID[id])
	}
	return out
}

func containsVendor(vendors []snapshot.Vendor, name string) bool {
	for _, vendor := range vendors {
		if vendor.Name == name {
			return true
		}
	}
	return false
}

func containsVersion(releases []snapshot.Release, version string) bool {
	for _, release := range releases {
		if release.Version == version {
			return true
		}
	}
	return false
}

// sortVendors places the default vendor first, then the rest alphabetically.
func sortVendors(defaultVendor string, vendors []snapshot.Vendor) {
	sort.SliceStable(vendors, func(left, right int) bool {
		if left == right {
			return false
		}
		if vendors[left].Name == defaultVendor {
			return true
		}
		if vendors[right].Name == defaultVendor {
			return false
		}
		return vendors[left].Name < vendors[right].Name
	})
}

// sortReleasesNewestFirst orders releases numerically descending; the client
// takes releases[0] as latest. Textual tie-break keeps output deterministic.
func sortReleasesNewestFirst(releases []snapshot.Release) {
	sort.SliceStable(releases, func(left, right int) bool {
		if order := provider.CompareNumericVersions(releases[left].Version, releases[right].Version); order != 0 {
			return order > 0
		}
		return releases[left].Version > releases[right].Version
	})
}

func runMerge(args []string, stdout, stderr io.Writer) int {
	if len(args) != 4 {
		fmt.Fprintln(stderr, "usage: catalogctl merge <existing.json> <generated.json> <output.json>")
		return 2
	}
	existingBytes, err := os.ReadFile(args[1])
	if err != nil {
		fmt.Fprintf(stderr, "read %s: %v\n", args[1], err)
		return 1
	}
	generatedBytes, err := os.ReadFile(args[2])
	if err != nil {
		fmt.Fprintf(stderr, "read %s: %v\n", args[2], err)
		return 1
	}
	// Historical data predates newest-first ordering; merge re-sorts releases
	// before encoding, so read it leniently. Generated data must be strict.
	existing, err := snapshot.ParseLenient(existingBytes)
	if err != nil {
		fmt.Fprintf(stderr, "merge: existing %v\n", err)
		return 1
	}
	generated, err := snapshot.Parse(generatedBytes)
	if err != nil {
		fmt.Fprintf(stderr, "merge: generated %v\n", err)
		return 1
	}
	raw, err := snapshot.Encode(mergeSnapshots(existing, generated))
	if err != nil {
		fmt.Fprintf(stderr, "merge: %v\n", err)
		return 1
	}
	if err := os.WriteFile(args[3], raw, 0o644); err != nil {
		fmt.Fprintf(stderr, "write %s: %v\n", args[3], err)
		return 1
	}
	fmt.Fprintf(stdout, "merged into %s\n", args[3])
	return 0
}
