package sql

import (
	"testing"
	"time"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/pkg/task_logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpdateTaskEffectiveInventory_KeepsOtherColumns(t *testing.T) {
	store := InitConfigCreateTestStore()
	projectID, repositoryID := newTemplateTestProject(t, store)
	inventory, err := store.CreateInventory(db.Inventory{ProjectID: projectID, Name: "inv"})
	require.NoError(t, err)
	tpl, err := store.CreateTemplate(db.Template{ProjectID: projectID, RepositoryID: repositoryID, Name: "tpl", Playbook: "tpl.yml"})
	require.NoError(t, err)
	task, err := store.CreateTask(db.Task{ProjectID: projectID, TemplateID: tpl.ID, Created: time.Now()}, 0)
	require.NoError(t, err)
	task.Status = task_logger.TaskRunningStatus
	require.NoError(t, store.UpdateTask(task))

	require.NoError(t, store.UpdateTaskEffectiveInventory(projectID, task.ID, &inventory.ID))

	stored, err := store.GetTask(projectID, task.ID)
	require.NoError(t, err)
	require.NotNil(t, stored.EffectiveInventoryID)
	assert.Equal(t, inventory.ID, *stored.EffectiveInventoryID)
	assert.Equal(t, task_logger.TaskRunningStatus, stored.Status)
	assert.Nil(t, stored.InventoryID)
}

func TestUpdateTask_KeepsRecordedInventory(t *testing.T) {
	store := InitConfigCreateTestStore()
	projectID, repositoryID := newTemplateTestProject(t, store)
	inventory, err := store.CreateInventory(db.Inventory{ProjectID: projectID, Name: "inv"})
	require.NoError(t, err)
	tpl, err := store.CreateTemplate(db.Template{ProjectID: projectID, RepositoryID: repositoryID, Name: "tpl", Playbook: "tpl.yml"})
	require.NoError(t, err)
	task, err := store.CreateTask(db.Task{ProjectID: projectID, TemplateID: tpl.ID, Created: time.Now()}, 0)
	require.NoError(t, err)
	require.NoError(t, store.UpdateTaskEffectiveInventory(projectID, task.ID, &inventory.ID))

	task.Status = task_logger.TaskSuccessStatus
	require.NoError(t, store.UpdateTask(task))

	stored, err := store.GetTask(projectID, task.ID)
	require.NoError(t, err)
	assert.Equal(t, task_logger.TaskSuccessStatus, stored.Status)
	require.NotNil(t, stored.EffectiveInventoryID)
	assert.Equal(t, inventory.ID, *stored.EffectiveInventoryID)
}

func TestGetWorkflowRunTasks_ScopesByRunAndReturnsArtifacts(t *testing.T) {
	store := InitConfigCreateTestStore()
	projectID, repositoryID := newTemplateTestProject(t, store)
	tpl, err := store.CreateTemplate(db.Template{ProjectID: projectID, RepositoryID: repositoryID, Name: "tpl", Playbook: "tpl.yml"})
	require.NoError(t, err)

	runA, runB := 101, 202
	nodeA1, nodeA2, nodeB1 := 11, 12, 21
	docA := `{"values":{"build_version":"v-A"}}`
	docB := `{"values":{"build_version":"v-B"}}`

	mkTask := func(runID, nodeID int, status task_logger.TaskStatus, artifacts *string) db.Task {
		task, err := store.CreateTask(db.Task{
			ProjectID:      projectID,
			TemplateID:     tpl.ID,
			WorkflowRunID:  &runID,
			WorkflowNodeID: &nodeID,
			Status:         status,
			Created:        time.Now(),
		}, 0)
		require.NoError(t, err)
		if artifacts != nil {
			require.NoError(t, store.UpdateTaskArtifacts(projectID, task.ID, artifacts))
		}
		return task
	}

	mkTask(runA, nodeA1, task_logger.TaskSuccessStatus, &docA)
	mkTask(runA, nodeA2, task_logger.TaskFailStatus, nil)
	mkTask(runB, nodeB1, task_logger.TaskSuccessStatus, &docB)

	runATasks, err := store.GetWorkflowRunTasks(projectID, runA, db.RetrieveQueryParams{})
	require.NoError(t, err)
	require.Len(t, runATasks, 2, "only the tasks of run A, never run B")
	for _, task := range runATasks {
		require.NotNil(t, task.WorkflowRunID)
		assert.Equal(t, runA, *task.WorkflowRunID)
	}

	// Newest first, as the store contract promises.
	assert.Equal(t, task_logger.TaskFailStatus, runATasks[0].Status)
	assert.Equal(t, task_logger.TaskSuccessStatus, runATasks[1].Status)
	require.NotNil(t, runATasks[1].Artifacts)
	assert.Equal(t, docA, *runATasks[1].Artifacts, "the outputs document the resolver reads comes back intact")

	runBTasks, err := store.GetWorkflowRunTasks(projectID, runB, db.RetrieveQueryParams{})
	require.NoError(t, err)
	require.Len(t, runBTasks, 1)
	require.NotNil(t, runBTasks[0].Artifacts)
	assert.Equal(t, docB, *runBTasks[0].Artifacts)
}
