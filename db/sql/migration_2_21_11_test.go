package sql

import (
	"testing"

	"github.com/semaphoreui/semaphore/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMigration_2_21_11_MonthlyWeekdayColumns verifies the monthly weekday
// calendar columns are added on top of 2.21.10, usable by a schedule row, and
// removed again by the rollback companion.
func TestMigration_2_21_11_MonthlyWeekdayColumns(t *testing.T) {
	before := "2.21.10"
	target := "2.21.11"
	store := InitConfigCreateTestStoreAt(&before)

	// The new columns do not exist at 2.21.10.
	_, err := store.Sql().SelectInt("select timezone from project__schedule limit 1")
	assert.Error(t, err, "timezone column must not exist before v2.21.11")

	require.NoError(t, db.Migrate(store, &target))

	project, err := store.CreateProject(db.Project{Name: "migration-p"})
	require.NoError(t, err)

	_, err = store.Sql().Exec(store.PrepareQuery(
		"insert into project__schedule "+
			"(project_id, name, active, type, cron_format, timezone, weekday, month_week, local_hour, local_minute) "+
			"values (?, ?, 1, ?, '', ?, ?, ?, ?, ?)"),
		project.ID, "first-thu", db.ScheduleTypeMonthlyWeekday,
		"Europe/London", 4, 1, 9, 0)
	require.NoError(t, err)

	var got struct {
		Timezone    string `db:"timezone"`
		Weekday     int    `db:"weekday"`
		MonthWeek   int    `db:"month_week"`
		LocalHour   int    `db:"local_hour"`
		LocalMinute int    `db:"local_minute"`
		Type        string `db:"type"`
	}
	err = store.Sql().SelectOne(&got,
		"select timezone, weekday, month_week, local_hour, local_minute, `type` from project__schedule where name = ?",
		"first-thu")
	require.NoError(t, err)
	assert.Equal(t, "Europe/London", got.Timezone)
	assert.Equal(t, 4, got.Weekday)
	assert.Equal(t, 1, got.MonthWeek)
	assert.Equal(t, 9, got.LocalHour)
	assert.Equal(t, 0, got.LocalMinute)
	assert.Equal(t, db.ScheduleTypeMonthlyWeekday, got.Type)

	// Existing-style cron rows still insert with the new columns at defaults.
	_, err = store.Sql().Exec(store.PrepareQuery(
		"insert into project__schedule (project_id, name, active, type, cron_format) values (?, ?, 1, '', '0 0 * * *')"),
		project.ID, "nightly")
	require.NoError(t, err)
	var defaults struct {
		Timezone  string `db:"timezone"`
		MonthWeek int    `db:"month_week"`
	}
	err = store.Sql().SelectOne(&defaults,
		"select timezone, month_week from project__schedule where name = ?", "nightly")
	require.NoError(t, err)
	assert.Equal(t, "", defaults.Timezone)
	assert.Equal(t, 0, defaults.MonthWeek)

	// Rollback runs v2.21.11.err.sql and drops the columns.
	require.NoError(t, db.Rollback(store, "2.21.10"))
	_, err = store.Sql().SelectInt("select timezone from project__schedule limit 1")
	assert.Error(t, err, "timezone column must be dropped by the rollback companion")
}
