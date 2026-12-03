package tasks

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/semaphoreui/semaphore/pkg/common_errors"
)

// maxRangeExpansion bounds how many names one range pattern can expand to. A
// pattern such as host[0:999999999] would otherwise allocate a huge slice
// before its hosts are checked against the inventory.
const maxRangeExpansion = 100_000

// maxLimitPatternLength bounds one limit pattern the same way Ansible bounds a
// host name on the command line.
const maxLimitPatternLength = 250

// expandLimitRange expands one limit pattern containing numeric ranges in
// square brackets, e.g. web[01:03].example.com, into the concrete host names
// it denotes. Patterns without brackets are returned unchanged so the plain
// Ansible host and group patterns (wildcards, intersections, exclusions) keep
// working exactly as before.
//
// The expansion follows Ansible's own host-range notation:
//   - ranges are [start:end] or [start:end:step] with non-negative decimal
//     integers, both ends inclusive;
//   - a start with a leading zero and more than one digit marks the range as
//     zero-padded, and the end must then have the same width
//     ([08:10] -> 08, 09, 10); an unpadded start is not zero-padded;
//   - step defaults to 1 and must be positive;
//   - ranges are nested left to right.
//
// A pattern with brackets that does not match this shape is a validation
// error: it must never be handed to Ansible, where it would silently match
// fewer hosts than the user meant (web0[1:3] only matches the literal hosts
// web01 and web03).
func expandLimitRange(pattern string) (hosts []string, err error) {
	if strings.TrimSpace(pattern) == "" {
		return nil, common_errors.NewValidationError("limit pattern must not be empty")
	}
	if utf8.RuneCountInString(pattern) > maxLimitPatternLength {
		return nil, common_errors.NewValidationError(fmt.Sprintf("limit pattern %.20q... is longer than %d characters", pattern, maxLimitPatternLength))
	}

	if !strings.Contains(pattern, "[") {
		if strings.ContainsRune(pattern, ']') {
			return nil, rangeValidationError(pattern, "a range must start with [")
		}
		// Plain host/group pattern: the caller decides whether it exists in the
		// inventory and passes it through to Ansible untouched.
		return []string{pattern}, nil
	}

	segments, err := splitRangePattern(pattern)
	if err != nil {
		return nil, err
	}

	// Fail cheaply on an astronomic range instead of allocating the names.
	total := 1
	for _, segment := range segments {
		if segment.literal == nil {
			total = multiplyRangeCount(total, segment.rng)
			if total > maxRangeExpansion {
				return nil, common_errors.NewValidationError(fmt.Sprintf("invalid host range %q: expands to more than %d hosts", pattern, maxRangeExpansion))
			}
		}
	}

	expanded := []string{""}
	for _, segment := range segments {
		if segment.literal != nil {
			for i := range expanded {
				expanded[i] += *segment.literal
			}
			continue
		}
		expanded, err = appendRangeSegment(expanded, segment.rng)
		if err != nil {
			return nil, common_errors.NewValidationError(fmt.Sprintf("invalid host range %q: %s", pattern, err.Error()))
		}
	}

	return expanded, nil
}

// multiplyRangeCount adds the combinations of one range segment without
// building any names, saturating at maxRangeExpansion+1.
func multiplyRangeCount(total int, rng hostRange) int {
	count := (rng.end-rng.start)/rng.step + 1
	if count > maxRangeExpansion {
		return maxRangeExpansion + 1
	}
	if total > maxRangeExpansion/count {
		return maxRangeExpansion + 1
	}
	return total * count
}

// rangeSegment is either a fixed literal or a numeric range of a bracket pair.
type rangeSegment struct {
	literal *string
	rng     hostRange
}

// splitRangePattern walks literal[start:end]literal... and returns the ordered
// segments. Every opening bracket must have a matching closing bracket with a
// valid start:end body.
func splitRangePattern(pattern string) ([]rangeSegment, error) {
	var segments []rangeSegment
	cursor := 0
	for cursor < len(pattern) {
		open := strings.IndexByte(pattern[cursor:], '[')
		if open < 0 {
			literal := pattern[cursor:]
			if strings.ContainsRune(literal, ']') {
				return nil, rangeValidationError(pattern, "a range must start with [")
			}
			segments = append(segments, rangeSegment{literal: &literal})
			break
		}
		open += cursor

		if literal := pattern[cursor:open]; literal != "" {
			if strings.ContainsRune(literal, ']') {
				return nil, rangeValidationError(pattern, "a range must start with [")
			}
			segments = append(segments, rangeSegment{literal: &literal})
		}

		closeBracket := strings.IndexByte(pattern[open:], ']')
		if closeBracket < 0 {
			return nil, rangeValidationError(pattern, "a range must end with ]")
		}
		closeBracket += open

		rng, err := parseHostRange(pattern[open+1:closeBracket], pattern)
		if err != nil {
			return nil, err
		}
		segments = append(segments, rangeSegment{rng: rng})
		cursor = closeBracket + 1
	}
	return segments, nil
}

type hostRange struct {
	start  int
	end    int
	step   int
	padded bool
	width  int
}

func parseHostRange(body string, pattern string) (hostRange, error) {
	parts := strings.Split(body, ":")
	if len(parts) != 2 && len(parts) != 3 {
		return hostRange{}, rangeValidationError(pattern, "a range must have the form [start:end] or [start:end:step]")
	}

	startText := strings.TrimSpace(parts[0])
	endText := strings.TrimSpace(parts[1])
	if startText == "" {
		// Ansible treats an empty start as 0; keep that convenience but make
		// the value explicit in the expansion.
		startText = "0"
	}
	if endText == "" {
		return hostRange{}, rangeValidationError(pattern, "a range must specify an end value")
	}

	start, err := strconv.Atoi(startText)
	if err != nil || start < 0 {
		return hostRange{}, rangeValidationError(pattern, "the start of a range must be a non-negative integer")
	}
	end, err := strconv.Atoi(endText)
	if err != nil || end < 0 {
		return hostRange{}, rangeValidationError(pattern, "the end of a range must be a non-negative integer")
	}
	if end < start {
		return hostRange{}, rangeValidationError(pattern, "the end of a range must not be smaller than its start")
	}

	step := 1
	if len(parts) == 3 {
		stepText := strings.TrimSpace(parts[2])
		step, err = strconv.Atoi(stepText)
		if err != nil || step <= 0 {
			return hostRange{}, rangeValidationError(pattern, "the step of a range must be a positive integer")
		}
	}

	// Ansible keeps the padding width of a multi-digit start that begins with
	// zero; the end must then carry the same width. A single "0" is unpadded.
	rng := hostRange{start: start, end: end, step: step, width: len(startText)}
	if startText[0] == '0' && len(startText) > 1 {
		rng.padded = true
		if len(endText) != rng.width {
			return hostRange{}, rangeValidationError(pattern, "a padded range must have start and end of the same length")
		}
	}
	return rng, nil
}

func appendRangeSegment(names []string, rng hostRange) ([]string, error) {
	values := make([]int, 0, (rng.end-rng.start)/rng.step+1)
	for n := rng.start; n <= rng.end; n += rng.step {
		values = append(values, n)
	}
	if int64(len(names))*int64(len(values)) > maxRangeExpansion {
		return nil, fmt.Errorf("expands to more than %d hosts", maxRangeExpansion)
	}

	result := make([]string, 0, len(names)*len(values))
	for _, name := range names {
		for _, n := range values {
			number := strconv.Itoa(n)
			if rng.padded && len(number) < rng.width {
				number = strings.Repeat("0", rng.width-len(number)) + number
			}
			result = append(result, name+number)
		}
	}
	return result, nil
}

func rangeValidationError(pattern string, reason string) error {
	return common_errors.NewValidationError(fmt.Sprintf("invalid host range %q: %s", pattern, reason))
}
