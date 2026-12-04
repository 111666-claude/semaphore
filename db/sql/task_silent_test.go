package sql

import (
	"testing"
	"time"

	"github.com/semaphoreui/semaphore/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTaskSilentFlag_RoundTrips verifies the per-run silent option survives
// the task table (insert, by-id read and the joined list query) and defaults
// to false for rows created without it.
func TestTaskSilentFlag_RoundTrips(t *testing.T) {
	store := InitConfigCreateTestStore()
	projectID, repositoryID := newTemplateTestProject(t, store)

	tpl, err := store.CreateTemplate(db.Template{
		ProjectID:    projectID,
		RepositoryID: repositoryID,
		Name:         "silent-check",
		Playbook:     "run.sh",
		App:          db.AppBash,
	})
	require.NoError(t, err)

	silentTask, err := store.CreateTask(db.Task{
		ProjectID:  projectID,
		TemplateID: tpl.ID,
		Silent:     true,
		Created:    time.Now(),
	}, 0)
	require.NoError(t, err)

	normalTask, err := store.CreateTask(db.Task{
		ProjectID:  projectID,
		TemplateID: tpl.ID,
		Created:    time.Now(),
	}, 0)
	require.NoError(t, err)

	gotSilent, err := store.GetTask(projectID, silentTask.ID)
	require.NoError(t, err)
	assert.True(t, gotSilent.Silent, "silent flag must be persisted on the run row")

	gotNormal, err := store.GetTask(projectID, normalTask.ID)
	require.NoError(t, err)
	assert.False(t, gotNormal.Silent, "a run without the option defaults to notifications on")

	tasks, err := store.GetTemplateTasks(projectID, tpl.ID, db.RetrieveQueryParams{})
	require.NoError(t, err)
	require.Len(t, tasks, 2)

	byID := make(map[int]db.TaskWithTpl, len(tasks))
	for _, task := range tasks {
		byID[task.ID] = task
	}
	assert.True(t, byID[silentTask.ID].Silent, "the list query (task.*) carries the silent flag")
	assert.False(t, byID[normalTask.ID].Silent)
}

// TestScheduleTaskParamsSilentFlag verifies the schedule start-options row
// carries silent through create/read/update and that CreateTask copies it onto
// the run the scheduler builds.
func TestScheduleTaskParamsSilentFlag(t *testing.T) {
	store := InitConfigCreateTestStore()
	projectID, repositoryID := newTemplateTestProject(t, store)

	tpl, err := store.CreateTemplate(db.Template{
		ProjectID:    projectID,
		RepositoryID: repositoryID,
		Name:         "cron-troubleshoot",
		Playbook:     "run.sh",
		App:          db.AppBash,
	})
	require.NoError(t, err)

	schedule, err := store.CreateSchedule(db.Schedule{
		ProjectID:  projectID,
		TemplateID: &tpl.ID,
		Name:       "noisy-cron",
		CronFormat: "*/5 * * * *",
		Active:     true,
		TaskParams: &db.TaskParams{
			ProjectID: projectID,
			Silent:    true,
			Message:   "muted while troubleshooting",
		},
	})
	require.NoError(t, err)
	require.NotNil(t, schedule.TaskParamsID)

	loaded, err := store.GetSchedule(projectID, schedule.ID)
	require.NoError(t, err)
	require.NotNil(t, loaded.TaskParams)
	assert.True(t, loaded.TaskParams.Silent)
	assert.Equal(t, "muted while troubleshooting", loaded.TaskParams.Message)

	run := loaded.TaskParams.CreateTask(tpl.ID)
	assert.True(t, run.Silent, "the scheduler's task inherits the schedule's silent start option")
	assert.Equal(t, tpl.ID, run.TemplateID)

	// Turning the option off on the schedule is a normal full update and must
	// persist false (gorp updates every mapped column).
	loaded.TaskParams.Silent = false
	require.NoError(t, store.UpdateSchedule(loaded))

	updated, err := store.GetSchedule(projectID, schedule.ID)
	require.NoError(t, err)
	require.NotNil(t, updated.TaskParams)
	assert.False(t, updated.TaskParams.Silent)

	// Existing task rows are snapshots: the earlier silent run is unaffected by
	// the schedule edit (no write-back path exists).
	assert.True(t, run.Silent)
}
