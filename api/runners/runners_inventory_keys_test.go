package runners

import (
	"testing"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/db/sql"
	"github.com/semaphoreui/semaphore/services/server"
	"github.com/semaphoreui/semaphore/services/tasks"
	"github.com/semaphoreui/semaphore/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every SSH key of the inventory — the primary and each additional one — is
// decrypted at dispatch time and staged for the runner under its key ID.
func TestCollectTaskAccessKeys_InventorySSHKeys(t *testing.T) {
	store := sql.InitConfigCreateTestStore()
	encryption := server.NewAccessKeyEncryptionService(store, store, store, store)
	c := &RunnerController{encryptionService: encryption}

	util.Config = &util.ConfigType{}

	mkKey := func(id int, private string) db.AccessKey {
		key := db.AccessKey{ID: id, Name: "k", Type: db.AccessKeySSH,
			SshKey: db.SshKey{Login: "root", PrivateKey: private}}
		require.NoError(t, encryption.SerializeSecret(&key))
		return key
	}

	primaryID := 11
	tr := tasks.NewTaskRunner(db.Task{ID: 5, ProjectID: 3}, nil, "", nil)
	tr.Inventory = db.Inventory{
		ID: 9, ProjectID: 3, Type: db.InventoryStatic,
		SSHKeyID:  &primaryID,
		SSHKeyIDs: []int{primaryID, 12, 13},
		SSHKeys: []db.AccessKey{
			mkKey(primaryID, "private-1"),
			mkKey(12, "private-2"),
			mkKey(13, "private-3"),
		},
	}
	tr.Inventory.SSHKey = tr.Inventory.SSHKeys[0]

	keys := make(map[int]db.AccessKey)
	require.NoError(t, c.collectTaskAccessKeys(tr, 1, keys))

	assert.Equal(t, "private-1", keys[primaryID].SshKey.PrivateKey)
	assert.Equal(t, "private-2", keys[12].SshKey.PrivateKey)
	assert.Equal(t, "private-3", keys[13].SshKey.PrivateKey)
}
