package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/fishandsheep/jkv-catalog/internal/provider"
	"github.com/fishandsheep/jkv-catalog/internal/snapshot"
)

// runCheck probes every unique artifact URL. It reports liveness, and with
// --prune removes artifacts that are definitively dead (HTTP 404/410) plus any
// releases, vendors, or candidates left with nothing installable. Ambiguous
// results never prune: a rate-limited probe must not delete reviewed data.
func runCheck(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("check", flag.ContinueOnError)
	flags.SetOutput(stderr)
	output := flags.String("o", "", "write the (possibly pruned) snapshot here")
	prune := flags.Bool("prune", false, "remove artifacts whose URL is definitively dead")
	report := flags.String("report", "", "write a Markdown liveness report here")
	concurrency := flags.Int("concurrency", 8, "parallel probes")
	// args[0] is the subcommand name; parse the rest.
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	if flags.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: catalogctl check <snapshot.json> [--prune] [-o out.json] [--report file.md] [--concurrency N]")
		return 2
	}
	input, err := os.ReadFile(flags.Arg(0))
	if err != nil {
		fmt.Fprintf(stderr, "read %s: %v\n", flags.Arg(0), err)
		return 1
	}
	value, err := snapshot.Parse(input)
	if err != nil {
		fmt.Fprintf(stderr, "check: %v\n", err)
		return 1
	}

	urls := uniqueArtifactURLs(value)
	checks := provider.Liveness{Concurrency: *concurrency}.Check(context.Background(), urls)
	byURL := map[string]provider.URLCheck{}
	for _, result := range checks {
		byURL[result.URL] = result
	}

	lines := checkReportLines(value, byURL)
	if *report != "" {
		if err := os.WriteFile(*report, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			fmt.Fprintf(stderr, "write report: %v\n", err)
			return 1
		}
	}
	for _, line := range lines {
		fmt.Fprintln(stdout, line)
	}

	if *prune {
		pruned, removed := pruneDeadArtifacts(value, byURL)
		for _, url := range uniqueSortedStrings(removed) {
			fmt.Fprintf(stdout, "pruned dead artifact %s\n", url)
		}
		if *output != "" {
			raw, err := snapshot.Encode(pruned)
			if err != nil {
				fmt.Fprintf(stderr, "encode pruned snapshot: %v\n", err)
				return 1
			}
			if err := os.WriteFile(*output, raw, 0o644); err != nil {
				fmt.Fprintf(stderr, "write %s: %v\n", *output, err)
				return 1
			}
			fmt.Fprintf(stdout, "wrote %s\n", *output)
		}
		// Pruning is the remedy for dead links, so this mode always succeeds;
		// the report records what was removed.
		return 0
	} else if *output != "" {
		if err := os.WriteFile(*output, input, 0o644); err != nil {
			fmt.Fprintf(stderr, "write %s: %v\n", *output, err)
			return 1
		}
	}
	return exitCodeFor(checks)
}

func uniqueSortedStrings(refs []deadRef) []string {
	seen := map[string]bool{}
	var out []string
	for _, item := range refs {
		if !seen[item.url] {
			seen[item.url] = true
			out = append(out, item.url)
		}
	}
	sort.Strings(out)
	return out
}

// exitCodeFor fails the run (non-prune mode) only when artifacts are
// definitively dead, so CI surfaces real problems without breaking on rate
// limits. With --prune the command already succeeded by removing them.
func exitCodeFor(checks []provider.URLCheck) int {
	for _, check := range checks {
		if check.Status == provider.CheckDead {
			return 3
		}
	}
	return 0
}

type deadRef struct {
	candidate, vendor, version, url string
}

func uniqueArtifactURLs(value snapshot.Snapshot) []string {
	seen := map[string]bool{}
	var out []string
	for _, candidate := range value.Candidates {
		for _, vendor := range candidate.Vendors {
			for _, release := range vendor.Releases {
				for _, artifact := range release.Artifacts {
					if !seen[artifact.URL] {
						seen[artifact.URL] = true
						out = append(out, artifact.URL)
					}
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

func checkReportLines(value snapshot.Snapshot, byURL map[string]provider.URLCheck) []string {
	alive, dead, unknown, redirect := 0, 0, 0, 0
	var deadLines []string
	seen := map[string]bool{}
	for _, candidate := range value.Candidates {
		for _, vendor := range candidate.Vendors {
			for _, release := range vendor.Releases {
				for _, artifact := range release.Artifacts {
					check := byURL[artifact.URL]
					if seen[artifact.URL] {
						continue
					}
					seen[artifact.URL] = true
					switch check.Status {
					case provider.CheckAlive:
						alive++
					case provider.CheckDead:
						dead++
						deadLines = append(deadLines, fmt.Sprintf("- **dead** `%s` %s/%s %s", artifact.URL, candidate.Name, vendor.Name, release.Version))
					default:
						unknown++
						deadLines = append(deadLines, fmt.Sprintf("- **unknown** (`%s`) `%s` %s/%s %s", check.Detail, artifact.URL, candidate.Name, vendor.Name, release.Version))
					}
					if check.RedirectHost != "" {
						redirect++
						deadLines = append(deadLines, fmt.Sprintf("- **redirect** `%s` now serves from `%s` (%s/%s %s)", artifact.URL, check.RedirectHost, candidate.Name, vendor.Name, release.Version))
					}
				}
			}
		}
	}
	head := []string{
		"## Artifact liveness report",
		fmt.Sprintf("Probed %d unique URLs: %d alive, %d dead, %d unknown, %d redirecting elsewhere.", alive+dead+unknown, alive, dead, unknown, redirect),
	}
	return append(head, deadLines...)
}

func pruneDeadArtifacts(value snapshot.Snapshot, byURL map[string]provider.URLCheck) (snapshot.Snapshot, []deadRef) {
	var removed []deadRef
	out := value
	out.Candidates = nil
	for _, candidate := range value.Candidates {
		keptCandidate := candidate
		keptCandidate.Vendors = nil
		for _, vendor := range candidate.Vendors {
			keptVendor := vendor
			keptVendor.Releases = nil
			for _, release := range vendor.Releases {
				keptRelease := release
				keptRelease.Artifacts = nil
				for _, artifact := range release.Artifacts {
					if byURL[artifact.URL].Status == provider.CheckDead {
						removed = append(removed, deadRef{candidate.Name, vendor.Name, release.Version, artifact.URL})
						continue
					}
					keptRelease.Artifacts = append(keptRelease.Artifacts, artifact)
				}
				if len(keptRelease.Artifacts) > 0 {
					keptVendor.Releases = append(keptVendor.Releases, keptRelease)
				}
			}
			if len(keptVendor.Releases) > 0 {
				keptCandidate.Vendors = append(keptCandidate.Vendors, keptVendor)
			}
		}
		if len(keptCandidate.Vendors) > 0 {
			out.Candidates = append(out.Candidates, keptCandidate)
		}
	}
	return out, removed
}
