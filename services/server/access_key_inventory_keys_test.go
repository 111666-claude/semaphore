package server

import (
	"testing"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/db/sql"
	"github.com/semaphoreui/semaphore/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A key an inventory holds as an additional SSH key can not be deleted:
// the inventory would silently lose it from the agent of its next task.
func TestAccessKeyService_Delete_BlockedByInventorySSHKey(t *testing.T) {
	previousConfig := util.Config
	util.Config = &util.ConfigType{}
	t.Cleanup(func() { util.Config = previousConfig })

	store := sql.InitConfigCreateTestStore()
	svc := NewAccessKeyService(store, NewAccessKeyEncryptionService(store, nil, nil, nil), nil, store, store)

	project, err := store.CreateProject(db.Project{Name: "key delete"})
	require.NoError(t, err)

	mkKey := func(name string) db.AccessKey {
		key, err := store.CreateAccessKey(db.AccessKey{
			ProjectID: &project.ID, Name: name, Type: db.AccessKeySSH,
			SshKey: db.SshKey{PrivateKey: "key"},
		})
		require.NoError(t, err)
		return key
	}

	primary := mkKey("primary")
	extra := mkKey("extra")
	unused := mkKey("unused")

	inv, err := store.CreateInventory(db.Inventory{
		ProjectID: project.ID, Name: "inv", Type: db.InventoryStatic,
		Inventory: "localhost",
		SSHKeyIDs: []int{primary.ID, extra.ID},
	})
	require.NoError(t, err)
	assert.NotNil(t, inv.ID)

	err = svc.Delete(project.ID, extra.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "additional SSH key of inventory inv")

	// The primary key is held by the ssh_key_id column, not the join table,
	// so it is not caught by this check; the unused key deletes freely.
	require.NoError(t, svc.Delete(project.ID, unused.ID))

	// Once the inventory drops the key, the delete goes through.
	loaded, err := store.GetInventory(project.ID, inv.ID)
	require.NoError(t, err)
	loaded.SSHKeyIDs = []int{primary.ID}
	require.NoError(t, store.UpdateInventory(loaded))

	require.NoError(t, svc.Delete(project.ID, extra.ID))
}
