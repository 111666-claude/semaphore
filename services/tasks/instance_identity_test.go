package tasks

import (
	"testing"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/db/sql"
	"github.com/semaphoreui/semaphore/pkg/task_logger"
	"github.com/semaphoreui/semaphore/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestResolvePoolInstanceID_HAUsesNodeID locks the HA safety boundary: when HA
// is enabled the pool identity is the per-node id (namespaced), never the
// cluster-shared option-table id, so nodes sharing one database stamp their
// local runs with distinct owners.
func TestResolvePoolInstanceID_HAUsesNodeID(t *testing.T) {
	prevCfg := util.Config
	t.Cleanup(func() { util.Config = prevCfg })

	store := sql.InitConfigCreateTestStore()

	// HA enabled with an explicit stable node id (the recommended deployment).
	util.Config.HA = &util.HAConfig{Enabled: true, NodeID: "node-7"}
	assert.Equal(t, "ha-node:node-7", resolvePoolInstanceID(store))

	pool := CreateTaskPool(store, NewMemoryTaskStateStore(), nil, nil, nil, nil, nil, nil, nil)
	assert.Equal(t, "ha-node:node-7", pool.PoolInstanceID())

	// A second node over the same database resolves a different identity and
	// must not recognize the first node's stamps.
	util.Config.HA.NodeID = "node-8"
	poolOther := CreateTaskPool(store, NewMemoryTaskStateStore(), nil, nil, nil, nil, nil, nil, nil)
	assert.Equal(t, "ha-node:node-8", poolOther.PoolInstanceID())

	row := db.Task{ID: 1, Status: task_logger.TaskRunningStatus, ExecutionInstance: "ha-node:node-7"}
	action, _ := DecideLocalRecovery(row, poolOther.PoolInstanceID(), true)
	assert.Equal(t, LocalRecoveryKeep, action, "node 8 must not reclaim node 7's live local run")

	// The owning node recognizes its own stamped run after a restart with the
	// same configured node id.
	util.Config.HA.NodeID = "node-7"
	poolRestarted := CreateTaskPool(store, NewMemoryTaskStateStore(), nil, nil, nil, nil, nil, nil, nil)
	action, _ = DecideLocalRecovery(row, poolRestarted.PoolInstanceID(), true)
	assert.Equal(t, LocalRecoveryFail, action)
}

// TestResolvePoolInstanceID_StandalonePersistsStableID verifies the non-HA
// identity is persisted in the option table and stable across pool instances
// over the same store (the simulated-restart guarantee).
func TestResolvePoolInstanceID_StandalonePersistsStableID(t *testing.T) {
	prevCfg := util.Config
	t.Cleanup(func() { util.Config = prevCfg })

	store := sql.InitConfigCreateTestStore()
	util.Config.HA = nil

	id1 := resolvePoolInstanceID(store)
	require.NotEmpty(t, id1)
	id2 := resolvePoolInstanceID(store)
	assert.Equal(t, id1, id2, "standalone instance id must be stable in the option table")

	stored, err := store.GetOption(InstanceIDOptionKey)
	require.NoError(t, err)
	assert.Equal(t, id1, stored)
}
