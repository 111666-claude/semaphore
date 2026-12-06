package sql

import (
	"testing"

	"github.com/semaphoreui/semaphore/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func createSSHKey(t *testing.T, store *SqlDb, projectID int, name string) db.AccessKey {
	t.Helper()
	key, err := store.CreateAccessKey(db.AccessKey{
		ProjectID: &projectID, Name: name, Type: db.AccessKeySSH,
		SshKey: db.SshKey{Login: "root", PrivateKey: "key"},
	})
	require.NoError(t, err)
	return key
}

// The ordered key list of an inventory: the primary key stays in the
// ssh_key_id column, the rest land in project__inventory_ssh_key in the
// user's order, and a read computes the effective list back.
func TestInventorySSHKeys_RoundTrip(t *testing.T) {
	store := InitConfigCreateTestStore()

	project, err := store.CreateProject(db.Project{Name: "multi key"})
	require.NoError(t, err)

	primary := createSSHKey(t, store, project.ID, "primary")
	second := createSSHKey(t, store, project.ID, "second")
	third := createSSHKey(t, store, project.ID, "third")

	inv, err := store.CreateInventory(db.Inventory{
		ProjectID: project.ID,
		Name:      "inv",
		Type:      db.InventoryStatic,
		Inventory: "localhost",
		SSHKeyIDs: []int{primary.ID, third.ID, second.ID},
	})
	require.NoError(t, err)

	// The first element is the primary key, the rest keep their order.
	require.NotNil(t, inv.SSHKeyID)
	assert.Equal(t, primary.ID, *inv.SSHKeyID)

	extra, err := store.GetInventorySSHKeyIDs(project.ID, inv.ID)
	require.NoError(t, err)
	assert.Equal(t, []int{third.ID, second.ID}, extra)

	loaded, err := store.GetInventory(project.ID, inv.ID)
	require.NoError(t, err)
	assert.Equal(t, []int{primary.ID, third.ID, second.ID}, loaded.SSHKeyIDs)
}

// A caller that does not know about additional keys (a nil list) must not
// touch them; a non-nil list is authoritative.
func TestInventorySSHKeys_UpdateRules(t *testing.T) {
	store := InitConfigCreateTestStore()

	project, err := store.CreateProject(db.Project{Name: "multi key update"})
	require.NoError(t, err)

	primary := createSSHKey(t, store, project.ID, "primary")
	extra := createSSHKey(t, store, project.ID, "extra")

	inv, err := store.CreateInventory(db.Inventory{
		ProjectID: project.ID,
		Name:      "inv",
		Type:      db.InventoryStatic,
		Inventory: "localhost",
		SSHKeyIDs: []int{primary.ID, extra.ID},
	})
	require.NoError(t, err)

	t.Run("nil list leaves the keys untouched", func(t *testing.T) {
		loaded, err := store.GetInventory(project.ID, inv.ID)
		require.NoError(t, err)

		loaded.Name = "renamed"
		loaded.SSHKeyIDs = nil
		require.NoError(t, store.UpdateInventory(loaded))

		extraKeys, err := store.GetInventorySSHKeyIDs(project.ID, inv.ID)
		require.NoError(t, err)
		assert.Equal(t, []int{extra.ID}, extraKeys)
	})

	t.Run("empty list clears every key", func(t *testing.T) {
		loaded, err := store.GetInventory(project.ID, inv.ID)
		require.NoError(t, err)

		loaded.SSHKeyIDs = []int{}
		require.NoError(t, store.UpdateInventory(loaded))

		loaded, err = store.GetInventory(project.ID, inv.ID)
		require.NoError(t, err)
		assert.Nil(t, loaded.SSHKeyID)
		assert.Empty(t, loaded.SSHKeyIDs)
	})

	t.Run("a new order is stored exactly", func(t *testing.T) {
		loaded, err := store.GetInventory(project.ID, inv.ID)
		require.NoError(t, err)

		loaded.SSHKeyIDs = []int{extra.ID, primary.ID}
		require.NoError(t, store.UpdateInventory(loaded))

		loaded, err = store.GetInventory(project.ID, inv.ID)
		require.NoError(t, err)
		require.NotNil(t, loaded.SSHKeyID)
		assert.Equal(t, extra.ID, *loaded.SSHKeyID)
		assert.Equal(t, []int{extra.ID, primary.ID}, loaded.SSHKeyIDs)
	})
}

// Deleting the inventory removes its additional keys; deleting the project
// does too. A key used as an additional key is reported as referenced.
func TestInventorySSHKeys_RefsAndCascade(t *testing.T) {
	store := InitConfigCreateTestStore()

	project, err := store.CreateProject(db.Project{Name: "multi key refs"})
	require.NoError(t, err)

	primary := createSSHKey(t, store, project.ID, "primary")
	extra := createSSHKey(t, store, project.ID, "extra")
	unused := createSSHKey(t, store, project.ID, "unused")

	inv, err := store.CreateInventory(db.Inventory{
		ProjectID: project.ID,
		Name:      "inv",
		Type:      db.InventoryStatic,
		Inventory: "localhost",
		SSHKeyIDs: []int{primary.ID, extra.ID},
	})
	require.NoError(t, err)

	t.Run("the key is reported as used by the inventory", func(t *testing.T) {
		refs, err := store.GetAccessKeyRefs(project.ID, extra.ID)
		require.NoError(t, err)
		require.Len(t, refs.Inventories, 1)
		assert.Equal(t, inv.ID, refs.Inventories[0].ID)

		invs, err := store.GetInventoriesWithSSHKey(project.ID, extra.ID)
		require.NoError(t, err)
		require.Len(t, invs, 1)
		assert.Equal(t, inv.ID, invs[0].ID)
	})

	t.Run("the primary key is not double-counted", func(t *testing.T) {
		refs, err := store.GetAccessKeyRefs(project.ID, primary.ID)
		require.NoError(t, err)
		require.Len(t, refs.Inventories, 1)
	})

	t.Run("an unused key has no references", func(t *testing.T) {
		refs, err := store.GetAccessKeyRefs(project.ID, unused.ID)
		require.NoError(t, err)
		assert.Empty(t, refs.Inventories)
	})

	t.Run("deleting the inventory removes its key rows", func(t *testing.T) {
		require.NoError(t, store.DeleteInventory(project.ID, inv.ID))

		extraKeys, err := store.GetInventorySSHKeyIDs(project.ID, inv.ID)
		require.NoError(t, err)
		assert.Empty(t, extraKeys)

		refs, err := store.GetAccessKeyRefs(project.ID, extra.ID)
		require.NoError(t, err)
		assert.Empty(t, refs.Inventories)
	})
}

// Validation of the ordered list: every key must belong to the project,
// additional keys must be SSH keys and a key may appear only once.
func TestValidateInventory_SSHKeyIDs(t *testing.T) {
	store := InitConfigCreateTestStore()

	project, err := store.CreateProject(db.Project{Name: "multi key validation"})
	require.NoError(t, err)

	other, err := store.CreateProject(db.Project{Name: "other project"})
	require.NoError(t, err)

	primary := createSSHKey(t, store, project.ID, "primary")
	extra := createSSHKey(t, store, project.ID, "extra")
	foreign := createSSHKey(t, store, other.ID, "foreign")

	password, err := store.CreateAccessKey(db.AccessKey{
		ProjectID: &project.ID, Name: "password", Type: db.AccessKeyLoginPassword,
		LoginPassword: db.LoginPassword{Login: "root", Password: "secret"},
	})
	require.NoError(t, err)

	tests := []struct {
		name    string
		ids     []int
		wantErr bool
	}{
		{name: "single primary", ids: []int{primary.ID}},
		{name: "ordered extras", ids: []int{primary.ID, extra.ID}},
		{name: "password primary with ssh extra", ids: []int{password.ID, extra.ID}},
		{name: "duplicate", ids: []int{primary.ID, extra.ID, primary.ID}, wantErr: true},
		{name: "non-ssh extra", ids: []int{primary.ID, password.ID}, wantErr: true},
		{name: "key of another project", ids: []int{primary.ID, foreign.ID}, wantErr: true},
		{name: "unknown key", ids: []int{primary.ID, extra.ID + 10000}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inv := db.Inventory{
				ProjectID: project.ID,
				Type:      db.InventoryStatic,
				SSHKeyIDs: tt.ids,
			}
			err := db.ValidateInventory(store, &inv)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}
