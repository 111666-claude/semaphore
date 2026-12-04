package tasks

import (
	"strings"
	"testing"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/pkg/task_logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeWorkflowRunTasksRepo answers the run-tasks query the resolver uses;
// every other WorkflowManager method panics via the nil embedded interface.
type fakeWorkflowRunTasksRepo struct {
	db.WorkflowManager
	tasks      []db.TaskWithTpl
	gotRunID   int
	gotProject int
}

func (f *fakeWorkflowRunTasksRepo) GetWorkflowRunTasks(projectID int, runID int, _ db.RetrieveQueryParams) ([]db.TaskWithTpl, error) {
	f.gotProject = projectID
	f.gotRunID = runID
	return f.tasks, nil
}

func TestTaskRunner_resolveWorkflowInputs(t *testing.T) {
	runID := 77

	newRunner := func(t *testing.T, repo db.WorkflowManager, taskID int) TaskRunner {
		t.Helper()
		pool := &TaskPool{workflowRepo: repo, logger: make(chan logRecord, 64)}
		return TaskRunner{
			Task: db.Task{ID: taskID, ProjectID: 3, WorkflowRunID: &runID},
			pool: pool,
		}
	}

	t.Run("collects successful upstream outputs as extra vars", func(t *testing.T) {
		repo := &fakeWorkflowRunTasksRepo{tasks: []db.TaskWithTpl{
			runTaskRow(10, task_logger.TaskSuccessStatus, runID, artifactsDocument(`{"build_version":"1.4.2"}`)),
			runTaskRow(11, task_logger.TaskFailStatus, runID, artifactsDocument(`{"build_version":"must-not-mix"}`)),
			runTaskRow(12, task_logger.TaskSuccessStatus, runID, artifactsDocument(`{"region":"eu"}`)),
		}}
		tr := newRunner(t, repo, 20)

		require.NoError(t, tr.resolveWorkflowInputs())

		assert.Equal(t, runID, repo.gotRunID, "the query is scoped to this run")
		assert.Equal(t, 3, repo.gotProject)
		require.Contains(t, tr.WorkflowInputs(), "build_version")
		assert.Equal(t, "1.4.2", tr.WorkflowInputs()["build_version"])
		assert.Equal(t, "eu", tr.WorkflowInputs()["region"])
	})

	t.Run("standalone task keeps the old behaviour", func(t *testing.T) {
		repo := &fakeWorkflowRunTasksRepo{}
		tr := TaskRunner{
			Task: db.Task{ID: 1, ProjectID: 3},
			pool: &TaskPool{workflowRepo: repo, logger: make(chan logRecord, 8)},
		}

		require.NoError(t, tr.resolveWorkflowInputs())
		assert.Nil(t, tr.WorkflowInputs())
		assert.Equal(t, 0, repo.gotRunID)
	})

	t.Run("no workflow store wired keeps the old behaviour", func(t *testing.T) {
		tr := TaskRunner{
			Task: db.Task{ID: 1, ProjectID: 3, WorkflowRunID: &runID},
			pool: &TaskPool{},
		}

		require.NoError(t, tr.resolveWorkflowInputs())
		assert.Nil(t, tr.WorkflowInputs())
	})

	t.Run("run without successful upstream outputs resolves to nothing", func(t *testing.T) {
		repo := &fakeWorkflowRunTasksRepo{tasks: []db.TaskWithTpl{
			runTaskRow(10, task_logger.TaskRunningStatus, runID, nil),
		}}
		tr := newRunner(t, repo, 20)

		require.NoError(t, tr.resolveWorkflowInputs())
		assert.Nil(t, tr.WorkflowInputs())
	})

	t.Run("over-limit merge fails the resolution", func(t *testing.T) {
		values := strings.Builder{}
		values.WriteString("{")
		for i := range 9 {
			if i > 0 {
				values.WriteString(",")
			}
			values.WriteString(`"k`)
			values.WriteByte('a' + byte(i))
			values.WriteString(`":"`)
			values.WriteString(strings.Repeat("y", 30*1024))
			values.WriteString(`"`)
		}
		values.WriteString("}")
		repo := &fakeWorkflowRunTasksRepo{tasks: []db.TaskWithTpl{
			runTaskRow(10, task_logger.TaskSuccessStatus, runID, artifactsDocument(values.String())),
		}}
		tr := newRunner(t, repo, 20)

		err := tr.resolveWorkflowInputs()
		require.Error(t, err)
		assert.Nil(t, tr.WorkflowInputs())
	})

	t.Run("log lines name sources but never values", func(t *testing.T) {
		repo := &fakeWorkflowRunTasksRepo{tasks: []db.TaskWithTpl{
			runTaskRow(10, task_logger.TaskSuccessStatus, runID, artifactsDocument(`{"token":"secret-value"}`)),
		}}
		tr := newRunner(t, repo, 20)

		require.NoError(t, tr.resolveWorkflowInputs())
		close(tr.pool.logger)
		var logged strings.Builder
		for rec := range tr.pool.logger {
			logged.WriteString(rec.output)
			logged.WriteString("\n")
		}
		assert.NotContains(t, logged.String(), "secret-value")
		assert.Contains(t, logged.String(), "task #10")
	})
}
