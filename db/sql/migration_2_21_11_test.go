package sql

import (
	"testing"

	"github.com/semaphoreui/semaphore/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMigration_2_21_11_FileTriggerColumns verifies the file-event trigger
// columns are added and map the FileEventList value, and that the rollback
// migration drops them again.
func TestMigration_2_21_11_FileTriggerColumns(t *testing.T) {
	before := "2.21.10"
	store := InitConfigCreateTestStoreAt(&before)
	project, err := store.CreateProject(db.Project{Name: "file-trigger-migration"})
	require.NoError(t, err)

	target := "2.21.11"
	require.NoError(t, db.Migrate(store, &target))

	_, err = store.Sql().Exec(store.PrepareQuery(
		"insert into project__schedule (project_id, cron_format, `name`, `active`, `type`, watch_path, file_events) "+
			"values (?, '', 'file schedule', 1, 'file', ?, ?)"),
		project.ID, "/srv/watch/inbox", "create,write,create")
	require.NoError(t, err)

	schedules, err := store.GetSchedules()
	require.NoError(t, err)

	var found *db.Schedule
	for i := range schedules {
		if schedules[i].Type == db.ScheduleTypeFile {
			found = &schedules[i]
			break
		}
	}
	require.NotNil(t, found, "GetSchedules must include file-type schedules")
	assert.Equal(t, "/srv/watch/inbox", found.WatchPath)
	assert.Equal(t, db.FileEventList{"create", "write", "create"}, found.FileEvents,
		"the comma-separated column scans into FileEventList without de-duping")

	require.NoError(t, db.Rollback(store, "2.21.10"))

	_, err = store.Sql().SelectInt("select count(watch_path) from project__schedule")
	assert.Error(t, err, "watch_path must be dropped by the rollback migration")
	_, err = store.Sql().SelectInt("select count(file_events) from project__schedule")
	assert.Error(t, err, "file_events must be dropped by the rollback migration")
}
