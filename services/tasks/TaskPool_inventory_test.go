package tasks

import (
	"context"
	"testing"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/pkg/common_errors"
	"github.com/semaphoreui/semaphore/services/audit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// allowedInventoryTaskFixture extends the standard runner fixture with a second
// inventory: the template default stays invA, invB is the restricted one.
func allowedInventoryTaskFixture(t *testing.T) (taskRunnerRunFixture, db.Inventory) {
	t.Helper()

	fixture := newTaskRunnerRunFixture(t)

	second, err := fixture.store.CreateInventory(db.Inventory{
		ProjectID: fixture.template.ProjectID,
		Name:      "prod",
		Type:      db.InventoryStatic,
		Inventory: "prod",
	})
	require.NoError(t, err)

	return fixture, second
}

// Every trigger queues through AddTaskFrom, so the check here is what keeps a
// direct API call, a schedule, an integration and a re-run from picking a
// disallowed inventory.
func TestAddTaskFrom_RejectsInventoryOutsideTheAllowedSet(t *testing.T) {
	fixture, invB := allowedInventoryTaskFixture(t)

	defaultID := *fixture.template.InventoryID
	tpl := fixture.template
	tpl.AllowedInventoryIDs = []int{defaultID}
	require.NoError(t, fixture.store.UpdateTemplate(tpl))

	before, err := fixture.store.GetProjectTasks(tpl.ProjectID, db.RetrieveQueryParams{})
	require.NoError(t, err)

	_, err = fixture.pool.AddTaskFrom(
		context.Background(),
		audit.TriggerAPI,
		db.Task{TemplateID: tpl.ID, InventoryID: &invB.ID},
		nil,
		"",
		tpl.ProjectID,
		false,
	)
	require.Error(t, err)

	var validationErr *common_errors.ValidationError
	require.ErrorAs(t, err, &validationErr)
	assert.Contains(t, err.Error(), "allowed inventory set")

	after, err := fixture.store.GetProjectTasks(tpl.ProjectID, db.RetrieveQueryParams{})
	require.NoError(t, err)
	assert.Len(t, after, len(before), "a rejected task must not be persisted")
}

func TestAddTaskFrom_AcceptsInventoryInTheAllowedSetAndNoOverride(t *testing.T) {
	fixture, invB := allowedInventoryTaskFixture(t)
	fixture.pool.register = make(chan *TaskRunner, 2)

	defaultID := *fixture.template.InventoryID
	tpl := fixture.template
	tpl.AllowedInventoryIDs = []int{defaultID, invB.ID}
	require.NoError(t, fixture.store.UpdateTemplate(tpl))

	// An explicit override to an allowed inventory passes.
	taskAllowed, err := fixture.pool.AddTaskFrom(
		context.Background(),
		audit.TriggerAPI,
		db.Task{TemplateID: tpl.ID, InventoryID: &invB.ID},
		nil,
		"",
		tpl.ProjectID,
		false,
	)
	require.NoError(t, err)
	require.NotNil(t, taskAllowed.InventoryID)
	assert.Equal(t, invB.ID, *taskAllowed.InventoryID)

	// No override always passes: the task runs with the template default.
	taskDefault, err := fixture.pool.AddTaskFrom(
		context.Background(),
		audit.TriggerSchedule,
		db.Task{TemplateID: tpl.ID},
		nil,
		"",
		tpl.ProjectID,
		false,
	)
	require.NoError(t, err)
	assert.Nil(t, taskDefault.InventoryID)
}

// A template with no configured set keeps the legacy behaviour: any project
// inventory is selectable, including one created after the template.
func TestAddTaskFrom_LegacyTemplateAllowsEveryInventory(t *testing.T) {
	fixture, invB := allowedInventoryTaskFixture(t)
	fixture.pool.register = make(chan *TaskRunner, 1)

	task, err := fixture.pool.AddTaskFrom(
		context.Background(),
		audit.TriggerSchedule,
		db.Task{TemplateID: fixture.template.ID, InventoryID: &invB.ID},
		nil,
		"",
		fixture.template.ProjectID,
		false,
	)
	require.NoError(t, err)
	require.NotNil(t, task.InventoryID)
	assert.Equal(t, invB.ID, *task.InventoryID)
}

// TestAddTaskFrom_AllowedInventoryAcceptance mirrors the acceptance scenario:
// two templates sharing two inventories, plus an old schedule. The restricted
// template only permits the test inventory; the legacy template and the old
// schedule keep every inventory selectable.
func TestAddTaskFrom_AllowedInventoryAcceptance(t *testing.T) {
	fixture, prodInv := allowedInventoryTaskFixture(t)
	fixture.pool.register = make(chan *TaskRunner, 4)

	testInvID := *fixture.template.InventoryID

	// Template 1: restricted to the test inventory.
	restricted := fixture.template
	restricted.Name = "restricted"
	restricted.AllowedInventoryIDs = []int{testInvID}
	require.NoError(t, fixture.store.UpdateTemplate(restricted))

	// Template 2: a legacy template without any configured set, sharing the
	// same two inventories.
	legacy, err := fixture.store.CreateTemplate(db.Template{
		Name:         "legacy",
		Playbook:     "legacy.yml",
		ProjectID:    fixture.template.ProjectID,
		RepositoryID: fixture.template.RepositoryID,
		InventoryID:  &testInvID,
	})
	require.NoError(t, err)

	// An old scheduled task of the legacy template, overriding to prod.
	schedule, err := fixture.store.CreateSchedule(db.Schedule{
		ProjectID:  fixture.template.ProjectID,
		TemplateID: &legacy.ID,
		CronFormat: "* * * * *",
		Name:       "old-nightly",
		TaskParams: &db.TaskParams{InventoryID: &prodInv.ID},
	})
	require.NoError(t, err)

	// 1. The restricted template refuses the production inventory.
	_, err = fixture.pool.AddTaskFrom(
		context.Background(),
		audit.TriggerAPI,
		db.Task{TemplateID: restricted.ID, InventoryID: &prodInv.ID},
		nil, "", restricted.ProjectID, false,
	)
	require.Error(t, err)
	var validationErr *common_errors.ValidationError
	require.ErrorAs(t, err, &validationErr)

	// 2. The restricted template accepts its allowed test inventory.
	okTask, err := fixture.pool.AddTaskFrom(
		context.Background(),
		audit.TriggerAPI,
		db.Task{TemplateID: restricted.ID, InventoryID: &testInvID},
		nil, "", restricted.ProjectID, false,
	)
	require.NoError(t, err)
	require.NotNil(t, okTask.InventoryID)
	assert.Equal(t, testInvID, *okTask.InventoryID)

	// 3. The legacy template keeps every inventory, including prod.
	legacyTask, err := fixture.pool.AddTaskFrom(
		context.Background(),
		audit.TriggerAPI,
		db.Task{TemplateID: legacy.ID, InventoryID: &prodInv.ID},
		nil, "", legacy.ProjectID, false,
	)
	require.NoError(t, err)
	require.NotNil(t, legacyTask.InventoryID)
	assert.Equal(t, prodInv.ID, *legacyTask.InventoryID)

	// 4. The old schedule fires through the same entry point with its saved
	//    prod inventory and is not blocked by the restriction of another
	//    template.
	scheduledTask := schedule.TaskParams.CreateTask(legacy.ID)
	scheduledTask.ScheduleID = &schedule.ID
	scheduledTask.ProjectID = fixture.template.ProjectID
	_, err = fixture.pool.AddTaskFrom(
		context.Background(),
		audit.TriggerSchedule,
		scheduledTask,
		nil, "", fixture.template.ProjectID, false,
	)
	require.NoError(t, err)
}
