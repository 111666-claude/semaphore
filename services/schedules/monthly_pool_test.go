package schedules

import (
	"testing"
	"time"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/db/sql"
	"github.com/semaphoreui/semaphore/services/tasks"
	"github.com/semaphoreui/semaphore/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// withUTCScheduleConfig points the pool's fallback cron location at UTC; the
// monthly rule carries its own zone and does not depend on this value.
func withUTCScheduleConfig(t *testing.T) {
	t.Helper()
	require.NotNil(t, util.Config)
	original := util.Config.Schedule
	t.Cleanup(func() { util.Config.Schedule = original })
	util.Config.Schedule = &util.ScheduleConfig{Timezone: "UTC"}
}

// createMonthlyWeekdaySchedule inserts a project, a workflow target row (the
// open-source store has no workflow engine here, but the pool only needs the
// target id for registration) and a persisted monthly_weekday schedule.
func createMonthlyWeekdaySchedule(t *testing.T, store db.Store) db.Schedule {
	t.Helper()
	sqlStore := store.(*sql.SqlDb)

	project, err := store.CreateProject(db.Project{Name: "monthly-p"})
	require.NoError(t, err)

	_, err = sqlStore.Sql().Exec(sqlStore.PrepareQuery(
		"insert into project__workflow_template (project_id, name) values (?, ?)"), project.ID, "wf")
	require.NoError(t, err)
	workflowID, err := sqlStore.Sql().SelectInt(sqlStore.PrepareQuery(
		"select id from project__workflow_template where project_id = ? and name = ?"), project.ID, "wf")
	require.NoError(t, err)
	wfID := int(workflowID)

	schedule, err := store.CreateSchedule(db.Schedule{
		Name:        "first-thursday-maintenance",
		ProjectID:   project.ID,
		WorkflowID:  &wfID,
		Active:      true,
		Type:        db.ScheduleTypeMonthlyWeekday,
		Timezone:    "Europe/London",
		Weekday:     int(time.Thursday),
		MonthWeek:   1,
		LocalHour:   9,
		LocalMinute: 0,
	})
	require.NoError(t, err)
	return schedule
}

func monthlyRuleEntries(pool *SchedulePool) []MonthlyWeekdayRule {
	var rules []MonthlyWeekdayRule
	for _, entry := range pool.cron.Entries() {
		if rule, ok := entry.Schedule.(MonthlyWeekdayRule); ok {
			rules = append(rules, rule)
		}
	}
	return rules
}

// TestSchedulePool_MonthlyWeekdayPersistsAndRegisters verifies the full
// persistence -> pool registration path: the row survives in the store with
// every calendar column, GetSchedules includes it (the loader filter), and
// Refresh registers a MonthlyWeekdayRule carrying exactly the stored rule.
func TestSchedulePool_MonthlyWeekdayPersistsAndRegisters(t *testing.T) {
	store := sql.InitConfigCreateTestStore()
	withUTCScheduleConfig(t)
	schedule := createMonthlyWeekdaySchedule(t, store)

	// GetSchedules is what SchedulePool.Refresh loads; the monthly row has an
	// empty cron_format and no run_at, so the loader filter must include it.
	loaded, err := store.GetSchedules()
	require.NoError(t, err)
	require.Len(t, loaded, 1)
	assert.Equal(t, db.ScheduleTypeMonthlyWeekday, loaded[0].Type)
	assert.Equal(t, "Europe/London", loaded[0].Timezone)
	assert.Equal(t, int(time.Thursday), loaded[0].Weekday)
	assert.Equal(t, 1, loaded[0].MonthWeek)
	assert.Equal(t, 9, loaded[0].LocalHour)
	assert.Equal(t, 0, loaded[0].LocalMinute)

	// A freshly created pool loads the persisted row at construction.
	pool := CreateSchedulePool(store, &tasks.TaskPool{}, &mockAccessKeyInstaller{}, &mockEncryptionService{})
	t.Cleanup(func() { pool.Destroy() })

	rules := monthlyRuleEntries(&pool)
	require.Len(t, rules, 1, "one cron entry must back the monthly schedule")
	assert.Equal(t, MonthlyWeekdayRuleFromSchedule(schedule), rules[0])

	// The rule computes the same next occurrence the standalone engine does.
	expectedNext := rules[0].Next(time.Now())
	require.False(t, expectedNext.IsZero())
	assert.True(t, expectedNext.Equal(MonthlyWeekdayRuleFromSchedule(loaded[0]).Next(time.Now())))
}

// TestSchedulePool_MonthlyWeekdayRestartReschedules simulates a process
// restart: tear the pool down and build a new one over the same database. The
// calendar rule is reconstructed from the persisted row and the next run is
// computed again, so scheduling continues without any in-memory state.
func TestSchedulePool_MonthlyWeekdayRestartReschedules(t *testing.T) {
	store := sql.InitConfigCreateTestStore()
	withUTCScheduleConfig(t)
	schedule := createMonthlyWeekdaySchedule(t, store)
	rule := MonthlyWeekdayRuleFromSchedule(schedule)
	wantNext := rule.Next(time.Now())
	require.False(t, wantNext.IsZero())

	pool1 := CreateSchedulePool(store, &tasks.TaskPool{}, &mockAccessKeyInstaller{}, &mockEncryptionService{})
	rules1 := monthlyRuleEntries(&pool1)
	require.Len(t, rules1, 1)
	assert.Equal(t, rule, rules1[0])
	pool1.Destroy()

	// Restart: a brand-new pool (and cron instance) over the same store.
	pool2 := CreateSchedulePool(store, &tasks.TaskPool{}, &mockAccessKeyInstaller{}, &mockEncryptionService{})
	t.Cleanup(func() { pool2.Destroy() })

	rules2 := monthlyRuleEntries(&pool2)
	require.Len(t, rules2, 1, "the restarted pool must register the persisted schedule")
	assert.Equal(t, rule, rules2[0])

	gotNext := rules2[0].Next(time.Now())
	assert.True(t, gotNext.Equal(wantNext),
		"restart must recompute the same upcoming occurrence: want %v got %v", wantNext, gotNext)

	// Refreshing again (e.g. after an API change) keeps exactly one entry, no
	// duplicate registration.
	pool2.Refresh()
	assert.Len(t, monthlyRuleEntries(&pool2), 1)
}

// TestSchedulePool_MonthlyWeekdayInvalidRuleIsSkipped ensures a corrupt or
// manually-edited rule row is logged-and-skipped rather than breaking the whole
// pool refresh (cron and run_at schedules must still load).
func TestSchedulePool_MonthlyWeekdayInvalidRuleIsSkipped(t *testing.T) {
	store := sql.InitConfigCreateTestStore()
	withUTCScheduleConfig(t)
	schedule := createMonthlyWeekdaySchedule(t, store)

	// Corrupt the timezone directly in the DB.
	_, err := store.Sql().Exec(store.PrepareQuery(
		"update project__schedule set timezone = ? where id = ?"), "Not/AZone", schedule.ID)
	require.NoError(t, err)

	pool := CreateSchedulePool(store, &tasks.TaskPool{}, &mockAccessKeyInstaller{}, &mockEncryptionService{})
	t.Cleanup(func() { pool.Destroy() })

	assert.Empty(t, monthlyRuleEntries(&pool), "invalid rule is not registered")

	// Fix the row and refresh; the entry comes back.
	_, err = store.Sql().Exec(store.PrepareQuery(
		"update project__schedule set timezone = ? where id = ?"), "Europe/London", schedule.ID)
	require.NoError(t, err)
	pool.Refresh()
	assert.Len(t, monthlyRuleEntries(&pool), 1)
}
