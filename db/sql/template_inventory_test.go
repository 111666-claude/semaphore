package sql

import (
	"testing"

	"github.com/semaphoreui/semaphore/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newAllowedInventoryFixture creates one project with a repository and the two
// inventories the scenario needs: invA ("test") is the template default, invB
// ("prod") is the restricted one.
func newAllowedInventoryFixture(t *testing.T, store *SqlDb) (projectID, repositoryID, invA, invB int) {
	t.Helper()

	projectID, repositoryID = newTemplateTestProject(t, store)

	first, err := store.CreateInventory(db.Inventory{ProjectID: projectID, Name: "test", Type: db.InventoryStatic, Inventory: "all"})
	require.NoError(t, err)
	second, err := store.CreateInventory(db.Inventory{ProjectID: projectID, Name: "prod", Type: db.InventoryStatic, Inventory: "prod"})
	require.NoError(t, err)

	return projectID, repositoryID, first.ID, second.ID
}

func TestTemplateAllowedInventories_PersistedAndReadBack(t *testing.T) {
	store := InitConfigCreateTestStore()
	projectID, repositoryID, invA, invB := newAllowedInventoryFixture(t, store)

	created, err := store.CreateTemplate(db.Template{
		ProjectID:           projectID,
		RepositoryID:        repositoryID,
		Name:                "restricted",
		Playbook:            "site.yml",
		InventoryID:         &invA,
		AllowedInventoryIDs: []int{invB, invA, invA}, // unsorted and duplicated on purpose
	})
	require.NoError(t, err)

	assert.Equal(t, []int{invA, invB}, created.AllowedInventoryIDs, "the stored set is sorted and deduplicated")

	loaded, err := store.GetTemplate(projectID, created.ID)
	require.NoError(t, err)
	assert.Equal(t, []int{invA, invB}, loaded.AllowedInventoryIDs)

	ids, err := store.GetTemplateAllowedInventories(projectID, created.ID)
	require.NoError(t, err)
	assert.Equal(t, []int{invA, invB}, ids)
}

func TestTemplateAllowedInventories_LegacyTemplateStaysUnrestricted(t *testing.T) {
	store := InitConfigCreateTestStore()
	projectID, repositoryID, invA, invB := newAllowedInventoryFixture(t, store)

	created, err := store.CreateTemplate(db.Template{
		ProjectID:    projectID,
		RepositoryID: repositoryID,
		Name:         "legacy",
		Playbook:     "site.yml",
		InventoryID:  &invA,
	})
	require.NoError(t, err)

	assert.Empty(t, created.AllowedInventoryIDs, "no set means no restriction")

	// Every project inventory remains runnable, including one the template never
	// named explicitly.
	loaded, err := store.GetTemplate(projectID, created.ID)
	require.NoError(t, err)
	assert.True(t, loaded.IsInventoryAllowed(&invA))
	assert.True(t, loaded.IsInventoryAllowed(&invB))
}

func TestCreateTemplate_RejectsInventoryOutsideTheProject(t *testing.T) {
	store := InitConfigCreateTestStore()
	projectID, repositoryID, invA, _ := newAllowedInventoryFixture(t, store)

	otherProject, _ := newTemplateTestProject(t, store)
	otherInv, err := store.CreateInventory(db.Inventory{ProjectID: otherProject, Name: "foreign", Type: db.InventoryStatic})
	require.NoError(t, err)

	_, err = store.CreateTemplate(db.Template{
		ProjectID:           projectID,
		RepositoryID:        repositoryID,
		Name:                "cross-project",
		Playbook:            "site.yml",
		InventoryID:         &invA,
		AllowedInventoryIDs: []int{invA, otherInv.ID},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not exist in this project")
}

func TestCreateTemplate_RejectsSetMissingDefaultInventory(t *testing.T) {
	store := InitConfigCreateTestStore()
	projectID, repositoryID, invA, invB := newAllowedInventoryFixture(t, store)

	_, err := store.CreateTemplate(db.Template{
		ProjectID:           projectID,
		RepositoryID:        repositoryID,
		Name:                "no-default",
		Playbook:            "site.yml",
		InventoryID:         &invA,
		AllowedInventoryIDs: []int{invB},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "default inventory must be in the allowed inventory set")
}

func TestUpdateTemplate_ReplacesAndClearsTheSet(t *testing.T) {
	store := InitConfigCreateTestStore()
	projectID, repositoryID, invA, invB := newAllowedInventoryFixture(t, store)

	created, err := store.CreateTemplate(db.Template{
		ProjectID:           projectID,
		RepositoryID:        repositoryID,
		Name:                "restricted",
		Playbook:            "site.yml",
		InventoryID:         &invA,
		AllowedInventoryIDs: []int{invA},
	})
	require.NoError(t, err)

	created.AllowedInventoryIDs = []int{invA, invB}
	require.NoError(t, store.UpdateTemplate(created))

	loaded, err := store.GetTemplate(projectID, created.ID)
	require.NoError(t, err)
	assert.Equal(t, []int{invA, invB}, loaded.AllowedInventoryIDs)

	// Clearing the restriction restores the legacy behaviour.
	loaded.AllowedInventoryIDs = nil
	require.NoError(t, store.UpdateTemplate(loaded))
	loaded, err = store.GetTemplate(projectID, created.ID)
	require.NoError(t, err)
	assert.Empty(t, loaded.AllowedInventoryIDs)
	assert.True(t, loaded.IsInventoryAllowed(&invB))
}

func TestDeleteInventory_RemovesItsJunctionRows(t *testing.T) {
	store := InitConfigCreateTestStore()
	projectID, repositoryID, invA, invB := newAllowedInventoryFixture(t, store)

	created, err := store.CreateTemplate(db.Template{
		ProjectID:           projectID,
		RepositoryID:        repositoryID,
		Name:                "restricted",
		Playbook:            "site.yml",
		InventoryID:         &invA,
		AllowedInventoryIDs: []int{invA, invB},
	})
	require.NoError(t, err)

	// Removing an inventory that still is a template default is refused, so point
	// the template at invA only and then delete invB.
	created.AllowedInventoryIDs = []int{invA}
	require.NoError(t, store.UpdateTemplate(created))
	require.NoError(t, store.DeleteInventory(projectID, invB))

	ids, err := store.GetTemplateAllowedInventories(projectID, created.ID)
	require.NoError(t, err)
	assert.Equal(t, []int{invA}, ids, "the cascade removed the deleted inventory's row")
}

func TestGetTemplates_FillsAllowedInventoryIDs(t *testing.T) {
	store := InitConfigCreateTestStore()
	projectID, repositoryID, invA, invB := newAllowedInventoryFixture(t, store)

	_, err := store.CreateTemplate(db.Template{
		ProjectID:           projectID,
		RepositoryID:        repositoryID,
		Name:                "restricted",
		Playbook:            "site.yml",
		InventoryID:         &invA,
		AllowedInventoryIDs: []int{invA, invB},
	})
	require.NoError(t, err)

	templates, err := store.GetTemplates(projectID, db.TemplateFilter{}, db.RetrieveQueryParams{})
	require.NoError(t, err)
	require.Len(t, templates, 1)
	assert.Equal(t, []int{invA, invB}, templates[0].AllowedInventoryIDs)
}
