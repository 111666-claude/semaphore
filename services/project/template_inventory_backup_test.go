package project

import (
	"testing"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/db/sql"
	proFactory "github.com/semaphoreui/semaphore/pro/db/factory"
	"github.com/semaphoreui/semaphore/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A template's allowed-inventory set travels through a backup and restore by
// inventory name, so a cloned project keeps the restriction while its
// inventories get new ids.
func TestBackupRestore_KeepsAllowedInventorySet(t *testing.T) {
	previousConfig := util.Config
	t.Cleanup(func() { util.Config = previousConfig })
	util.Config = &util.ConfigType{TmpPath: "/tmp"}

	store := sql.InitConfigCreateTestStore()

	proj, err := store.CreateProject(db.Project{Name: "allowed-set"})
	require.NoError(t, err)

	key, err := store.CreateAccessKey(db.AccessKey{ProjectID: &proj.ID, Type: db.AccessKeyNone})
	require.NoError(t, err)

	repo, err := store.CreateRepository(db.Repository{
		ProjectID: proj.ID,
		SSHKeyID:  key.ID,
		Name:      "repo",
		GitURL:    "git@example.com:r.git",
		GitBranch: "main",
	})
	require.NoError(t, err)

	invTest, err := store.CreateInventory(db.Inventory{
		ProjectID: proj.ID,
		Name:      "test",
		Type:      db.InventoryStatic,
		Inventory: "all",
	})
	require.NoError(t, err)

	invProd, err := store.CreateInventory(db.Inventory{
		ProjectID: proj.ID,
		Name:      "prod",
		Type:      db.InventoryStatic,
		Inventory: "prod",
	})
	require.NoError(t, err)

	_, err = store.CreateTemplate(db.Template{
		Name:                "restricted",
		Playbook:            "site.yml",
		ProjectID:           proj.ID,
		RepositoryID:        repo.ID,
		InventoryID:         &invTest.ID,
		AllowedInventoryIDs: []int{invTest.ID, invProd.ID},
	})
	require.NoError(t, err)

	backup, err := GetBackup(proj.ID, store, proFactory.NewWorkflowStore(store))
	require.NoError(t, err)
	require.Len(t, backup.Templates, 1)
	// The junction is read ordered by inventory id, so the names follow that order.
	assert.Equal(t, []string{"test", "prod"}, backup.Templates[0].AllowedInventories)

	str, err := backup.Marshal()
	require.NoError(t, err)

	restoredBackup := &BackupFormat{}
	require.NoError(t, restoredBackup.Unmarshal(str))
	restoredBackup.Meta.Name = "allowed-set-clone"

	user, err := store.CreateUser(db.UserWithPwd{
		Pwd:  "3412341234123",
		User: db.User{Username: "cloner", Name: "Cloner", Email: "c@example.com", Admin: true},
	})
	require.NoError(t, err)

	restoredProj, err := restoredBackup.Restore(user, store, proFactory.NewWorkflowStore(store))
	require.NoError(t, err)

	restoredInventories, err := store.GetInventories(restoredProj.ID, db.RetrieveQueryParams{}, nil)
	require.NoError(t, err)
	require.Len(t, restoredInventories, 2)

	restoredTemplates, err := store.GetTemplates(restoredProj.ID, db.TemplateFilter{}, db.RetrieveQueryParams{})
	require.NoError(t, err)
	require.Len(t, restoredTemplates, 1)

	// The set survives with the new inventory ids and still contains both.
	assert.Len(t, restoredTemplates[0].AllowedInventoryIDs, 2)
	for _, inv := range restoredInventories {
		assert.Contains(t, restoredTemplates[0].AllowedInventoryIDs, inv.ID)
	}
}

// A template without a configured set stays unrestricted after a round trip:
// the legacy behaviour must not be turned into an empty restriction.
func TestBackupRestore_LegacyTemplateStaysUnrestricted(t *testing.T) {
	previousConfig := util.Config
	t.Cleanup(func() { util.Config = previousConfig })
	util.Config = &util.ConfigType{TmpPath: "/tmp"}

	store := sql.InitConfigCreateTestStore()

	proj, err := store.CreateProject(db.Project{Name: "legacy"})
	require.NoError(t, err)

	key, err := store.CreateAccessKey(db.AccessKey{ProjectID: &proj.ID, Type: db.AccessKeyNone})
	require.NoError(t, err)

	repo, err := store.CreateRepository(db.Repository{
		ProjectID: proj.ID,
		SSHKeyID:  key.ID,
		Name:      "repo",
		GitURL:    "git@example.com:r.git",
		GitBranch: "main",
	})
	require.NoError(t, err)

	inv, err := store.CreateInventory(db.Inventory{ProjectID: proj.ID, Name: "only"})
	require.NoError(t, err)

	_, err = store.CreateTemplate(db.Template{
		Name:         "old",
		Playbook:     "site.yml",
		ProjectID:    proj.ID,
		RepositoryID: repo.ID,
		InventoryID:  &inv.ID,
	})
	require.NoError(t, err)

	backup, err := GetBackup(proj.ID, store, proFactory.NewWorkflowStore(store))
	require.NoError(t, err)
	require.Len(t, backup.Templates, 1)
	assert.Empty(t, backup.Templates[0].AllowedInventories)

	str, err := backup.Marshal()
	require.NoError(t, err)

	restoredBackup := &BackupFormat{}
	require.NoError(t, restoredBackup.Unmarshal(str))
	restoredBackup.Meta.Name = "legacy-clone"

	user, err := store.CreateUser(db.UserWithPwd{
		Pwd:  "3412341234123",
		User: db.User{Username: "cloner2", Name: "Cloner2", Email: "c2@example.com", Admin: true},
	})
	require.NoError(t, err)

	restoredProj, err := restoredBackup.Restore(user, store, proFactory.NewWorkflowStore(store))
	require.NoError(t, err)

	restoredTemplates, err := store.GetTemplates(restoredProj.ID, db.TemplateFilter{}, db.RetrieveQueryParams{})
	require.NoError(t, err)
	require.Len(t, restoredTemplates, 1)
	assert.Empty(t, restoredTemplates[0].AllowedInventoryIDs)
}
