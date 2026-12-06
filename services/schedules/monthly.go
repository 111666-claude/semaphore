package schedules

import (
	"fmt"
	"time"

	"github.com/semaphoreui/semaphore/db"

	// Embed the IANA zone database so LoadLocation works in minimal containers
	// (and in tests) even when the image ships no /usr/share/zoneinfo.
	_ "time/tzdata"

	"github.com/robfig/cron/v3"
)

// DST policy identifiers returned by the preview API and used in log messages.
// The policy is implemented by resolveLocalWall and is covered by the
// Europe/London transition tests in monthly_test.go.
const (
	// DSTPolicyGapShiftForward applies when the requested local wall time
	// does not exist because clocks jump forward (spring gap): the occurrence
	// is moved forward by the length of the jump, preserving the minute of the
	// requested wall time. Europe/London 01:30 on the 2026-03-29 jump fires at
	// 02:30 BST (2026-03-29T01:30:00Z).
	DSTPolicyGapShiftForward = "gap_shift_forward"
	// DSTPolicyOverlapFirst applies when the requested local wall time exists
	// twice because clocks move back (autumn overlap): the earlier of the two
	// instants is used, i.e. the offset in effect before the transition
	// (daylight saving). Europe/London 01:30 on 2026-10-25 fires at
	// 01:30 BST = 2026-10-25T00:30:00Z.
	DSTPolicyOverlapFirst = "overlap_first"

	DSTPolicyDescription = "local wall time in the schedule timezone; " +
		"spring-forward gaps shift the missing time forward by the clock jump; " +
		"fall-back overlaps use the first (pre-transition) occurrence; each matched " +
		"month produces exactly one instant"
)

// MonthlyWeekdayRule is the calendar rule behind a
// db.ScheduleTypeMonthlyWeekday schedule: the Nth (or last) weekday of every
// month at a fixed local wall-clock time in an IANA timezone.
//
// It implements cron.Schedule (Next) so a SchedulePool can register it with
// robfig/cron exactly like a parsed cron expression. All comparisons are on
// absolute instants; the rule's location only maps local wall time to instants
// and never depends on the cron instance's own location.
type MonthlyWeekdayRule struct {
	// Timezone is an IANA location name, e.g. "Europe/London".
	Timezone string
	// Weekday uses Go's time.Weekday numbering: 0=Sunday ... 6=Saturday.
	Weekday int
	// MonthWeek is 1..5 for the Nth occurrence (a month with fewer than
	// MonthWeek occurrences has no match and is skipped) or db.MonthlyWeekLast
	// (-1) for the last occurrence of Weekday in the month.
	MonthWeek int
	// Hour is the local hour on a 24-hour clock (0..23).
	Hour int
	// Minute is the local minute (0..59).
	Minute int
}

// MonthlyWeekdayRuleFromSchedule builds the rule stored on a schedule row.
func MonthlyWeekdayRuleFromSchedule(schedule db.Schedule) MonthlyWeekdayRule {
	return MonthlyWeekdayRule{
		Timezone:  schedule.Timezone,
		Weekday:   schedule.Weekday,
		MonthWeek: schedule.MonthWeek,
		Hour:      schedule.LocalHour,
		Minute:    schedule.LocalMinute,
	}
}

// Validate checks every field against the calendar domain.
func (r MonthlyWeekdayRule) Validate() error {
	if r.Timezone == "" {
		return fmt.Errorf("timezone is required for %s schedules", db.ScheduleTypeMonthlyWeekday)
	}
	if _, err := time.LoadLocation(r.Timezone); err != nil {
		return fmt.Errorf("invalid timezone %q: %w", r.Timezone, err)
	}
	if r.Weekday < int(time.Sunday) || r.Weekday > int(time.Saturday) {
		return fmt.Errorf("weekday must be between 0 (Sunday) and 6 (Saturday), got %d", r.Weekday)
	}
	if r.MonthWeek != db.MonthlyWeekLast && (r.MonthWeek < 1 || r.MonthWeek > 5) {
		return fmt.Errorf("month_week must be 1..5 (the Nth weekday) or -1 (the last weekday), got %d", r.MonthWeek)
	}
	if r.Hour < 0 || r.Hour > 23 {
		return fmt.Errorf("local_hour must be between 0 and 23, got %d", r.Hour)
	}
	if r.Minute < 0 || r.Minute > 59 {
		return fmt.Errorf("local_minute must be between 0 and 59, got %d", r.Minute)
	}
	return nil
}

// Location loads the rule's IANA timezone. Validate must have succeeded (or
// the error is returned here).
func (r MonthlyWeekdayRule) Location() (*time.Location, error) {
	return time.LoadLocation(r.Timezone)
}

// matchingDay returns the day-of-month (1..31) of the rule's weekday in the
// given month, or 0 when the month has no such occurrence (only possible for
// MonthWeek 4/5; e.g. a 30-day month whose selected weekday first falls on
// the 2nd has no fifth occurrence, and short months can lack a fourth too).
func (r MonthlyWeekdayRule) matchingDay(year int, month time.Month) int {
	daysInMonth := time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
	weekday := time.Weekday(r.Weekday)

	if r.MonthWeek == db.MonthlyWeekLast {
		last := time.Date(year, month, daysInMonth, 0, 0, 0, 0, time.UTC)
		offset := (int(last.Weekday()) - int(weekday) + 7) % 7
		return daysInMonth - offset
	}

	first := time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
	offset := (int(weekday) - int(first.Weekday()) + 7) % 7
	day := 1 + offset + 7*(r.MonthWeek-1)
	if day > daysInMonth {
		return 0
	}
	return day
}

// Next returns the first occurrence instant strictly after after. It satisfies
// cron.Schedule. An invalid rule or a search beyond 50 years returns the zero
// time, matching robfig/cron's own no-match convention.
func (r MonthlyWeekdayRule) Next(after time.Time) time.Time {
	if err := r.Validate(); err != nil {
		return time.Time{}
	}
	loc, err := r.Location()
	if err != nil {
		return time.Time{}
	}

	afterLocal := after.In(loc)
	year := afterLocal.Year()
	month := afterLocal.Month()
	yearLimit := year + 50

	for year <= yearLimit {
		if day := r.matchingDay(year, month); day > 0 {
			candidate := resolveLocalWall(loc, year, month, day, r.Hour, r.Minute)
			if candidate.After(after) {
				return candidate
			}
		}

		month++
		if month > time.December {
			month = time.January
			year++
		}
	}
	return time.Time{}
}

// NextRuns returns up to count occurrence instants after after, in ascending
// order. It is the backend-authoritative preview used by the schedule form.
func (r MonthlyWeekdayRule) NextRuns(after time.Time, count int) []time.Time {
	if count <= 0 {
		return nil
	}
	runs := make([]time.Time, 0, count)
	cursor := after
	for len(runs) < count {
		next := r.Next(cursor)
		if next.IsZero() {
			break
		}
		runs = append(runs, next.UTC())
		cursor = next
	}
	return runs
}

// PreviewMonthlyWeekday validates the rule and returns the next count runs
// after now (usually time.Now). The zero time and an error are returned for an
// invalid rule.
func PreviewMonthlyWeekday(rule MonthlyWeekdayRule, now time.Time, count int) ([]time.Time, error) {
	if err := rule.Validate(); err != nil {
		return nil, err
	}
	if count <= 0 {
		count = 1
	}
	return rule.NextRuns(now, count), nil
}

// resolveLocalWall maps a local wall-clock minute (y-m-d h:m in loc) to one
// absolute instant using the documented DST policy.
//
// The mapping is found by enumerating the minute-aligned instants in a
// ±24h window around the naive wall time and keeping those whose
// representation in loc has the requested Y/M/D/H/M. IANA offsets are
// minute-aligned for every zone used by this feature (Europe/London and the
// other modern zones); the schedule has minute resolution anyway.
//
//   - exactly one match: the wall time is valid and unambiguous — return it;
//   - two matches: a fall-back overlap — return the earlier instant
//     (DSTPolicyOverlapFirst);
//   - zero matches: a spring-forward gap — return time.Date's deterministic
//     mapping, which carries the missing wall time forward by the jump
//     (DSTPolicyGapShiftForward).
func resolveLocalWall(loc *time.Location, year int, month time.Month, day, hour, minute int) time.Time {
	naive := time.Date(year, month, day, hour, minute, 0, 0, time.UTC)

	var matches []time.Time
	for deltaMinutes := -24 * 60; deltaMinutes <= 24*60; deltaMinutes++ {
		candidate := naive.Add(time.Duration(deltaMinutes) * time.Minute)
		local := candidate.In(loc)
		if local.Year() == year && int(local.Month()) == int(month) &&
			local.Day() == day && local.Hour() == hour && local.Minute() == minute {
			matches = append(matches, candidate)
		}
	}

	switch len(matches) {
	case 1:
		return matches[0]
	case 2:
		// Overlap: matches are ascending; the first is the pre-transition
		// (daylight) occurrence.
		return matches[0]
	default:
		// Gap (or an unexpected offset outside the scan window): fall back to
		// Go's Date mapping, whose double zone lookup shifts a nonexistent
		// wall time forward by the clock jump.
		return time.Date(year, month, day, hour, minute, 0, 0, loc)
	}
}

// Compile-time assertion that the rule is a cron.Schedule.
var _ cron.Schedule = MonthlyWeekdayRule{}
