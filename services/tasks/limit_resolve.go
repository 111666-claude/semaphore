package tasks

import (
	"fmt"
	"sort"
	"strings"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/pkg/common_errors"
)

// resolveLimit expands the numeric host ranges of the effective limit against
// the real hosts of the inventory and returns the value to pass as
// `--limit`. It is the single place limit patterns are interpreted, so the
// template default, a manual task override, local runs and remote runners all
// resolve identically.
//
// Plain patterns without brackets (host names, groups, wildcards,
// intersections and exclusions) are validated for shape only and handed to
// Ansible unchanged. A pattern with brackets must be a valid numeric range
// and every name it expands to must exist in the inventory: an out-of-range
// or otherwise unresolvable expression stops the task instead of silently
// matching a subset, the way a raw web0[1:3] pattern does in Ansible.
func resolveLimit(patterns []string, inventory db.Inventory, inventoryFile string) (string, error) {
	patterns = compactLimitPatterns(patterns)
	if len(patterns) == 0 {
		return "", nil
	}

	hosts, err := inventoryHosts(inventory, inventoryFile)
	if err != nil {
		return "", err
	}

	resolved := make([]string, 0, len(patterns))
	seen := map[string]bool{}
	add := func(pattern string) {
		if !seen[pattern] {
			seen[pattern] = true
			resolved = append(resolved, pattern)
		}
	}

	for _, pattern := range patterns {
		if err := validatePlainLimitPattern(pattern); err != nil {
			return "", common_errors.NewValidationError(err.Error())
		}

		// A leading ~ marks an Ansible regular expression: its brackets are
		// regex character classes, not host ranges, so the pattern is handed
		// to Ansible untouched.
		if strings.HasPrefix(pattern, "~") || !strings.Contains(pattern, "[") {
			// No brackets (or a regex): keep the Ansible pattern as written
			// (group, wildcard, intersection, exclusion, regex or a literal
			// host name).
			add(pattern)
			continue
		}

		names, err := expandLimitRange(pattern)
		if err != nil {
			return "", err
		}

		missing := make([]string, 0)
		for _, name := range names {
			if !hosts[name] {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			sort.Strings(missing)
			return "", common_errors.NewValidationError(
				fmt.Sprintf("limit pattern %q does not match any inventory host: %s", pattern, strings.Join(missing, ", ")))
		}
		for _, name := range names {
			add(name)
		}
	}

	return strings.Join(resolved, ","), nil
}

// compactLimitPatterns trims whitespace and drops empty entries: the UI stores
// one pattern per chip, the legacy field split a comma-separated string.
func compactLimitPatterns(patterns []string) []string {
	out := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		if pattern != "" {
			out = append(out, pattern)
		}
	}
	return out
}

// validatePlainLimitPattern rejects characters that can never occur in a
// valid Ansible pattern so a typo is reported instead of reaching the command
// line. A pair of square brackets is validated as a numeric range by the
// range parser; a stray bracket is invalid.
func validatePlainLimitPattern(pattern string) error {
	if strings.ContainsAny(pattern, " \t\r\n") {
		return fmt.Errorf("limit pattern %q must not contain whitespace", pattern)
	}
	if strings.ContainsRune(pattern, ']') && !strings.ContainsRune(pattern, '[') {
		return fmt.Errorf("limit pattern %q has a ] without a matching [", pattern)
	}
	return nil
}
