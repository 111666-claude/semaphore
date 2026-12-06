package schedules

import (
	"testing"
	"time"

	"github.com/semaphoreui/semaphore/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func london(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/London")
	require.NoError(t, err)
	return loc
}

// walkNext chains rule.Next exactly like the cron loop does after each fire.
func walkNext(t *testing.T, rule MonthlyWeekdayRule, after time.Time, n int) []time.Time {
	t.Helper()
	runs := make([]time.Time, 0, n)
	cursor := after
	for i := 0; i < n; i++ {
		next := rule.Next(cursor)
		require.False(t, next.IsZero(), "Next returned zero at step %d for %+v", i, rule)
		runs = append(runs, next.UTC())
		cursor = next
	}
	return runs
}

func firstThursdayLondon(hour, minute int) MonthlyWeekdayRule {
	return MonthlyWeekdayRule{
		Timezone:  "Europe/London",
		Weekday:   int(time.Thursday),
		MonthWeek: 1,
		Hour:      hour,
		Minute:    minute,
	}
}

// TestMonthlyWeekdayRule_Validate pins the input domain of the calendar rule.
func TestMonthlyWeekdayRule_Validate(t *testing.T) {
	valid := MonthlyWeekdayRule{Timezone: "Europe/London", Weekday: 4, MonthWeek: 1, Hour: 9, Minute: 0}

	tests := []struct {
		name    string
		modify  func(*MonthlyWeekdayRule)
		wantErr bool
	}{
		{"headline rule is valid", func(r *MonthlyWeekdayRule) {}, false},
		{"boundary Sunday and fifth", func(r *MonthlyWeekdayRule) {
			r.Weekday = int(time.Sunday)
			r.MonthWeek = 5
		}, false},
		{"last weekday and late time", func(r *MonthlyWeekdayRule) {
			r.MonthWeek = db.MonthlyWeekLast
			r.Hour = 23
			r.Minute = 59
		}, false},
		{"utc is valid", func(r *MonthlyWeekdayRule) { r.Timezone = "UTC" }, false},
		{"empty timezone", func(r *MonthlyWeekdayRule) { r.Timezone = "" }, true},
		{"unknown timezone", func(r *MonthlyWeekdayRule) { r.Timezone = "Europe/Nowhere" }, true},
		{"weekday too high", func(r *MonthlyWeekdayRule) { r.Weekday = 7 }, true},
		{"weekday negative", func(r *MonthlyWeekdayRule) { r.Weekday = -1 }, true},
		{"ordinal zero", func(r *MonthlyWeekdayRule) { r.MonthWeek = 0 }, true},
		{"ordinal six", func(r *MonthlyWeekdayRule) { r.MonthWeek = 6 }, true},
		{"ordinal below last", func(r *MonthlyWeekdayRule) { r.MonthWeek = -2 }, true},
		{"hour too high", func(r *MonthlyWeekdayRule) { r.Hour = 24 }, true},
		{"hour negative", func(r *MonthlyWeekdayRule) { r.Hour = -1 }, true},
		{"minute too high", func(r *MonthlyWeekdayRule) { r.Minute = 60 }, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rule := valid
			tt.modify(&rule)
			err := rule.Validate()
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// TestMonthlyWeekdayRule_FirstThursdayLondon_2026 is the task's headline
// scenario: first Thursday 09:00 Europe/London. The expected UTC instants are
// the independent Python zoneinfo oracle (see the task verification): March
// (5th, still GMT) and October (1st, BST) sit on opposite sides of the 2026
// DST transitions, and the chain must produce exactly one run per month.
func TestMonthlyWeekdayRule_FirstThursdayLondon_2026(t *testing.T) {
	loc := london(t)
	rule := firstThursdayLondon(9, 0)
	require.NoError(t, rule.Validate())

	after := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	got := walkNext(t, rule, after, 13)

	want := []string{
		"2026-01-01T09:00:00Z", // Jan 1 is itself the first Thursday (GMT)
		"2026-02-05T09:00:00Z",
		"2026-03-05T09:00:00Z", // March check: first Thursday Mar 5, before Mar 29 spring forward -> GMT
		"2026-04-02T08:00:00Z", // BST: 09:00 local == 08:00 UTC
		"2026-05-07T08:00:00Z",
		"2026-06-04T08:00:00Z",
		"2026-07-02T08:00:00Z",
		"2026-08-06T08:00:00Z",
		"2026-09-03T08:00:00Z",
		"2026-10-01T08:00:00Z", // October check: first Thursday Oct 1, BST (fall back is Oct 25)
		"2026-11-05T09:00:00Z", // GMT again after Oct 25
		"2026-12-03T09:00:00Z",
		"2027-01-07T09:00:00Z", // first Thursday of 2027 (Jan 1 is a Friday)
	}
	require.Len(t, got, len(want))
	for i, w := range want {
		assert.Equal(t, w, got[i].Format(time.RFC3339), "run %d", i+1)
	}

	// Every run is the first Thursday of its local month at 09:00 London.
	for _, run := range got[:12] {
		local := run.In(loc)
		assert.Equal(t, time.Thursday, local.Weekday())
		assert.Equal(t, 9, local.Hour())
		assert.Equal(t, 0, local.Minute())
		firstDay := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, loc)
		expectedDay := 1 + (int(time.Thursday)-int(firstDay.Weekday())+7)%7
		assert.Equal(t, expectedDay, local.Day(), "run %s is not the first Thursday", run)
	}
}

// TestMonthlyWeekdayRule_MarchOctoberOffsets checks the two transition months
// in isolation and pins the UTC offsets the preview must show.
func TestMonthlyWeekdayRule_MarchOctoberOffsets(t *testing.T) {
	loc := london(t)
	rule := firstThursdayLondon(9, 0)

	march := rule.Next(time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC))
	require.NotZero(t, march)
	assert.Equal(t, "2026-03-05T09:00:00Z", march.UTC().Format(time.RFC3339))
	assert.Equal(t, "2026-03-05 09:00 GMT", march.In(loc).Format("2006-01-02 15:04 MST"))
	_, offset := march.In(loc).Zone()
	assert.Equal(t, 0, offset, "March run uses GMT (+00:00)")

	october := rule.Next(time.Date(2026, 9, 4, 0, 0, 0, 0, time.UTC))
	require.NotZero(t, october)
	assert.Equal(t, "2026-10-01T08:00:00Z", october.UTC().Format(time.RFC3339))
	assert.Equal(t, "2026-10-01 09:00 BST", october.In(loc).Format("2006-01-02 15:04 MST"))
	_, offset = october.In(loc).Zone()
	assert.Equal(t, 3600, offset, "October run uses BST (+01:00)")
}

// TestMonthlyWeekdayRule_FifthWeekdaySkipsMonth covers "months without a fifth
// week": an ordinal-5 rule has no match in those months and Next jumps to the
// next month that has a fifth occurrence instead of clamping to the last one.
func TestMonthlyWeekdayRule_FifthWeekdaySkipsMonth(t *testing.T) {
	rule := MonthlyWeekdayRule{
		Timezone:  "Europe/London",
		Weekday:   int(time.Thursday),
		MonthWeek: 5,
		Hour:      9,
		Minute:    0,
	}

	// The matching-day predicate itself reports no fifth Thursday for the
	// 2026 months that only contain four Thursdays.
	noFifth := map[time.Month]bool{
		time.February: true, time.March: true, time.May: true, time.June: true,
		time.August: true, time.September: true, time.November: true,
	}
	for month := range noFifth {
		assert.Equal(t, 0, rule.matchingDay(2026, month), "%s 2026 has no fifth Thursday", month)
	}
	for month, day := range map[time.Month]int{
		time.January: 29, time.April: 30, time.July: 30, time.October: 29, time.December: 31,
	} {
		assert.Equal(t, day, rule.matchingDay(2026, month), "%s 2026 fifth Thursday", month)
	}

	// Starting inside February/March, the next fifth Thursday is April 30.
	assert.Equal(t, "2026-04-30T08:00:00Z",
		rule.Next(time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)).UTC().Format(time.RFC3339))
	assert.Equal(t, "2026-04-30T08:00:00Z",
		rule.Next(time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC)).UTC().Format(time.RFC3339))

	// Full 2026 chain: Jan 29 (GMT), Apr 30 (BST), Jul 30 (BST),
	// Oct 29 (GMT, after the Oct 25 fallback), Dec 31 (GMT).
	got := walkNext(t, rule, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), 5)
	want := []string{
		"2026-01-29T09:00:00Z",
		"2026-04-30T08:00:00Z",
		"2026-07-30T08:00:00Z",
		"2026-10-29T09:00:00Z",
		"2026-12-31T09:00:00Z",
	}
	for i, w := range want {
		assert.Equal(t, w, got[i].Format(time.RFC3339), "fifth-Thursday run %d", i+1)
	}
}

// TestMonthlyWeekdayRule_LastWeekdayLondon verifies the "last weekday" rule
// always matches, including the March and October transition months.
func TestMonthlyWeekdayRule_LastWeekdayLondon(t *testing.T) {
	rule := MonthlyWeekdayRule{
		Timezone:  "Europe/London",
		Weekday:   int(time.Thursday),
		MonthWeek: db.MonthlyWeekLast,
		Hour:      9,
		Minute:    0,
	}

	got := walkNext(t, rule, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), 12)
	want := []string{
		"2026-01-29T09:00:00Z",
		"2026-02-26T09:00:00Z",
		"2026-03-26T09:00:00Z", // last Thursday of March, before DST
		"2026-04-30T08:00:00Z",
		"2026-05-28T08:00:00Z",
		"2026-06-25T08:00:00Z",
		"2026-07-30T08:00:00Z",
		"2026-08-27T08:00:00Z",
		"2026-09-24T08:00:00Z",
		"2026-10-29T09:00:00Z", // last Thursday of October, after the fallback
		"2026-11-26T09:00:00Z",
		"2026-12-31T09:00:00Z",
	}
	require.Len(t, got, len(want))
	for i, w := range want {
		assert.Equal(t, w, got[i].Format(time.RFC3339), "last-Thursday run %d", i+1)
	}
}

// TestMonthlyWeekdayRule_DSTTransitionExactlyOnce exercises a rule whose
// local time (01:30, last Sunday) lands inside both London transitions:
// the spring gap (Mar 29) and the autumn overlap (Oct 25). The documented
// policy maps each matched month to exactly one deterministic instant, and a
// two-year chain stays strictly ordered with one occurrence per month.
func TestMonthlyWeekdayRule_DSTTransitionExactlyOnce(t *testing.T) {
	loc := london(t)
	rule := MonthlyWeekdayRule{
		Timezone:  "Europe/London",
		Weekday:   int(time.Sunday),
		MonthWeek: db.MonthlyWeekLast,
		Hour:      1,
		Minute:    30,
	}
	require.NoError(t, rule.Validate())

	t.Run("spring gap shifts forward by the jump", func(t *testing.T) {
		march := rule.Next(time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC))
		require.NotZero(t, march)
		// 01:30 does not exist on 2026-03-29 (clocks jump 01:00 GMT ->
		// 02:00 BST). The gap policy carries it forward by the one-hour jump:
		// the firing instant is 2026-03-29T01:30:00Z, displayed locally as
		// 02:30 BST.
		assert.Equal(t, "2026-03-29T01:30:00Z", march.UTC().Format(time.RFC3339))
		assert.Equal(t, "2026-03-29 02:30 BST", march.In(loc).Format("2006-01-02 15:04 MST"))
	})

	t.Run("autumn overlap uses the first occurrence", func(t *testing.T) {
		// Anchor after the September occurrence so Next lands on October.
		october := rule.Next(time.Date(2026, 9, 28, 0, 0, 0, 0, time.UTC))
		require.NotZero(t, october)
		// 01:30 occurs twice on 2026-10-25; the overlap policy picks the first
		// (01:30 BST = 00:30 UTC), never the second (01:30 GMT = 01:30 UTC).
		assert.Equal(t, "2026-10-25T00:30:00Z", october.UTC().Format(time.RFC3339))
		assert.Equal(t, "2026-10-25 01:30 BST", october.In(loc).Format("2006-01-02 15:04 MST"))
	})

	t.Run("two year chain has one unique ordered run per month", func(t *testing.T) {
		runs := walkNext(t, rule, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), 24)
		require.Len(t, runs, 24)

		seen := make(map[string]int, 24)
		for i, run := range runs {
			if i > 0 {
				assert.True(t, run.After(runs[i-1]), "runs must be strictly increasing at %d", i)
			}
			key := run.In(loc).Format("2006-01")
			seen[key]++
			// Every occurrence is the last Sunday of its London month.
			local := run.In(loc)
			assert.Equal(t, time.Sunday, local.Weekday())
			lastDay := time.Date(local.Year(), local.Month()+1, 0, 0, 0, 0, 0, loc).Day()
			assert.GreaterOrEqual(t, local.Day(), lastDay-6)
		}
		assert.Len(t, seen, 24, "exactly one run per month across two years")
		for month, count := range seen {
			assert.Equal(t, 1, count, "month %s must fire exactly once", month)
		}

		// The two transition months of 2026 carry the policy instants pinned
		// above and no duplicate.
		assert.Equal(t, "2026-03-29T01:30:00Z", runs[2].Format(time.RFC3339), "March 2026 run (index 2)")
		assert.Equal(t, "2026-10-25T00:30:00Z", runs[9].Format(time.RFC3339), "October 2026 run (index 9)")
	})
}

// TestMonthlyWeekdayRule_NextIsStrictAndDeterministic checks the cron
// contract: Next is strictly after the argument and repeated calls agree.
func TestMonthlyWeekdayRule_NextIsStrictAndDeterministic(t *testing.T) {
	rule := firstThursdayLondon(9, 0)
	anchor := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	first := rule.Next(anchor)
	require.NotZero(t, first)
	assert.True(t, first.After(anchor))
	assert.Equal(t, first, rule.Next(anchor))

	// Calling Next with the returned run yields the following month, never the
	// same occurrence (this is what prevents a double fire after cron invokes
	// Next with the wake time).
	second := rule.Next(first)
	require.NotZero(t, second)
	assert.True(t, second.After(first))
	assert.Equal(t, "2026-08-06T08:00:00Z", second.UTC().Format(time.RFC3339))
}

// TestMonthlyWeekdayRule_NextRunsPreview verifies the preview helper used by
// the API handler.
func TestMonthlyWeekdayRule_NextRunsPreview(t *testing.T) {
	rule := firstThursdayLondon(9, 0)
	now := time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)

	runs, err := PreviewMonthlyWeekday(rule, now, 5)
	require.NoError(t, err)
	require.Len(t, runs, 5)
	assert.Equal(t, "2027-01-07T09:00:00Z", runs[0].Format(time.RFC3339))
	for i := 1; i < len(runs); i++ {
		assert.True(t, runs[i].After(runs[i-1]))
	}

	_, err = PreviewMonthlyWeekday(MonthlyWeekdayRule{Timezone: "Bad/Zone", Weekday: 1, MonthWeek: 1, Hour: 9}, now, 3)
	assert.Error(t, err)

	assert.Nil(t, rule.NextRuns(now, 0))
}

// TestMonthlyWeekdayRuleFromSchedule maps the persisted row onto the rule.
func TestMonthlyWeekdayRuleFromSchedule(t *testing.T) {
	schedule := db.Schedule{
		Type:        db.ScheduleTypeMonthlyWeekday,
		Timezone:    "Europe/London",
		Weekday:     4,
		MonthWeek:   -1,
		LocalHour:   18,
		LocalMinute: 30,
	}
	rule := MonthlyWeekdayRuleFromSchedule(schedule)
	assert.Equal(t, MonthlyWeekdayRule{
		Timezone: "Europe/London", Weekday: 4, MonthWeek: db.MonthlyWeekLast, Hour: 18, Minute: 30,
	}, rule)
	require.NoError(t, rule.Validate())
}
