package projects

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	"github.com/semaphoreui/semaphore/api/helpers"
	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type allowedInventoryAPIFixture struct {
	taskControlFixture
	invA db.Inventory
	invB db.Inventory
}

func newAllowedInventoryAPIFixture(t *testing.T) allowedInventoryAPIFixture {
	t.Helper()

	// Template.Validate and UpdateTemplate's app check read the whitelist.
	if util.Config == nil {
		util.Config = &util.ConfigType{}
	}
	prevApps := util.Config.Apps
	t.Cleanup(func() { util.Config.Apps = prevApps })
	util.Config.Apps = map[string]util.App{string(db.AppAnsible): {Active: true}}

	base := newTaskControlFixture(t)

	// Both inventories are Ansible-compatible so the app type checks and the
	// ?app=ansible list filter accept them.
	first, err := base.store.GetInventory(base.project.ID, *base.template.InventoryID)
	require.NoError(t, err)
	first.Type = db.InventoryStatic
	first.Inventory = "all"
	require.NoError(t, base.store.UpdateInventory(first))

	second, err := base.store.CreateInventory(db.Inventory{
		ProjectID: base.project.ID,
		Name:      "prod",
		Type:      db.InventoryStatic,
		Inventory: "prod",
	})
	require.NoError(t, err)

	tpl := base.template
	tpl.App = db.AppAnsible
	require.NoError(t, base.store.UpdateTemplate(tpl))
	base.template = tpl

	return allowedInventoryAPIFixture{taskControlFixture: base, invA: first, invB: second}
}

// jsonRequest builds the request context a project-scoped handler expects,
// mirroring what ProjectMiddleware and the router would set.
func (f allowedInventoryAPIFixture) jsonRequest(method, body string, values map[string]any, vars map[string]string) *http.Request {
	r := httptest.NewRequest(method, "/api/project/"+strconv.Itoa(f.project.ID)+"/x", strings.NewReader(body))
	r = helpers.SetContextValue(r, "store", f.store)
	r = helpers.SetContextValue(r, "user", &db.User{ID: 1, Admin: true})
	r = helpers.SetContextValue(r, "project", f.project)
	r = helpers.SetContextValue(r, "log_writer", nopLogWriter{})
	for key, value := range values {
		r = helpers.SetContextValue(r, key, value)
	}
	if vars != nil {
		r = mux.SetURLVars(r, vars)
	}
	return r
}

func (f allowedInventoryAPIFixture) templateRequest(method string, body string, tpl db.Template) *http.Request {
	r := f.jsonRequest(method, body, map[string]any{"template": tpl},
		map[string]string{"template_id": strconv.Itoa(tpl.ID)})
	return r
}

func TestAddTemplate_AllowedInventorySetIsStored(t *testing.T) {
	f := newAllowedInventoryAPIFixture(t)

	body := `{"name":"restricted","playbook":"site.yml","repository_id":` + strconv.Itoa(f.template.RepositoryID) +
		`,"inventory_id":` + strconv.Itoa(f.invA.ID) +
		`,"allowed_inventory_ids":[` + strconv.Itoa(f.invA.ID) + `]}`

	r := f.jsonRequest(http.MethodPost, body, nil, nil)
	w := httptest.NewRecorder()
	AddTemplate(w, r)

	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	var created db.Template
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	assert.Equal(t, []int{f.invA.ID}, created.AllowedInventoryIDs)
}

func TestAddTemplate_RejectsAllowedInventoryOutsideProject(t *testing.T) {
	f := newAllowedInventoryAPIFixture(t)

	body := `{"name":"bad","playbook":"site.yml","repository_id":` + strconv.Itoa(f.template.RepositoryID) +
		`,"inventory_id":` + strconv.Itoa(f.invA.ID) +
		`,"allowed_inventory_ids":[` + strconv.Itoa(f.invA.ID) + `,999999]}`

	r := f.jsonRequest(http.MethodPost, body, nil, nil)
	w := httptest.NewRecorder()
	AddTemplate(w, r)

	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "does not exist in this project")
}

func TestUpdateTemplate_RejectsSetMissingDefaultInventory(t *testing.T) {
	f := newAllowedInventoryAPIFixture(t)

	tpl := f.template
	tpl.AllowedInventoryIDs = []int{f.invA.ID, f.invB.ID}
	require.NoError(t, f.store.UpdateTemplate(tpl))

	// The body keeps invA as the default but names only invB as allowed.
	body := `{"id":` + strconv.Itoa(tpl.ID) +
		`,"project_id":` + strconv.Itoa(f.project.ID) +
		`,"name":"` + tpl.Name + `","playbook":"site.yml","app":"ansible","repository_id":` + strconv.Itoa(tpl.RepositoryID) +
		`,"inventory_id":` + strconv.Itoa(f.invA.ID) +
		`,"allowed_inventory_ids":[` + strconv.Itoa(f.invB.ID) + `]}`

	r := f.templateRequest(http.MethodPut, body, tpl)
	w := httptest.NewRecorder()
	UpdateTemplate(w, r)

	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "default inventory must be in the allowed inventory set")
}

func TestSetTemplateInventory_RejectsDefaultOutsideAllowedSet(t *testing.T) {
	f := newAllowedInventoryAPIFixture(t)

	tpl := f.template
	tpl.AllowedInventoryIDs = []int{f.invA.ID}
	require.NoError(t, f.store.UpdateTemplate(tpl))

	r := f.templateRequest(http.MethodPost, "", tpl)
	r = helpers.SetContextValue(r, "inventory", f.invB)
	w := httptest.NewRecorder()
	SetTemplateInventory(w, r)

	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "allowed inventory set")
}

// The direct API path is the one the report names: an operator picking the
// production inventory in the run dialog must be refused at task creation.
func TestAddTask_DirectAPIRejectsDisallowedInventory(t *testing.T) {
	f := newAllowedInventoryAPIFixture(t)

	tpl := f.template
	tpl.AllowedInventoryIDs = []int{f.invA.ID}
	require.NoError(t, f.store.UpdateTemplate(tpl))

	controller := NewTaskController(f.store, nil)

	r := f.jsonRequest(http.MethodPost,
		`{"template_id":`+strconv.Itoa(tpl.ID)+`,"inventory_id":`+strconv.Itoa(f.invB.ID)+`}`,
		map[string]any{"task": db.Task{TemplateID: tpl.ID, InventoryID: &f.invB.ID}}, nil)
	r = helpers.SetContextValue(r, "task_pool", f.pool)
	w := httptest.NewRecorder()
	controller.AddTask(w, r)

	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "allowed inventory set")
}

func TestAddSchedule_RejectsTaskParamsInventoryOutsideAllowedSet(t *testing.T) {
	f := newAllowedInventoryAPIFixture(t)

	tpl := f.template
	tpl.AllowedInventoryIDs = []int{f.invA.ID}
	require.NoError(t, f.store.UpdateTemplate(tpl))

	schedule := db.Schedule{
		ProjectID:  f.project.ID,
		TemplateID: &tpl.ID,
		CronFormat: "* * * * *",
		Name:       "nightly",
		TaskParams: &db.TaskParams{InventoryID: &f.invB.ID},
	}
	err := validateScheduleInventory(f.store, schedule)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "allowed inventory set")

	// The same schedule with an allowed inventory passes.
	schedule.TaskParams.InventoryID = &f.invA.ID
	assert.NoError(t, validateScheduleInventory(f.store, schedule))

	// A legacy template (no set) keeps the old schedule working.
	require.NoError(t, f.store.UpdateTemplate(f.template))
	schedule.TemplateID = &f.template.ID
	schedule.TaskParams.InventoryID = &f.invB.ID
	assert.NoError(t, validateScheduleInventory(f.store, schedule))
}
