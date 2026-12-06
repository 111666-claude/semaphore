package runners

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/services/tasks"
	"github.com/semaphoreui/semaphore/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveExecutorType_Default(t *testing.T) {
	tests := []struct {
		name string
		cfg  *util.ExecutorConfig
		want util.ExecutorType
	}{
		{"nil config falls back to local", nil, util.ExecutorTypeLocal},
		{"empty type falls back to local", &util.ExecutorConfig{Type: ""}, util.ExecutorTypeLocal},
		{"explicit local is honored", &util.ExecutorConfig{Type: util.ExecutorTypeLocal}, util.ExecutorTypeLocal},
		{"kubernetes is honored", &util.ExecutorConfig{Type: util.ExecutorTypeKubernetes}, util.ExecutorTypeKubernetes},
		{"docker is honored", &util.ExecutorConfig{Type: util.ExecutorTypeDocker}, util.ExecutorTypeDocker},
		{"unknown values pass through (factory rejects them)", &util.ExecutorConfig{Type: util.ExecutorType("nomad")}, util.ExecutorType("nomad")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, resolveExecutorType(tt.cfg))
		})
	}
}

func TestNewExecutorProvider_Local(t *testing.T) {
	provider, err := newExecutorProvider(&util.ExecutorConfig{Type: util.ExecutorTypeLocal}, nil)
	require.NoError(t, err)
	_, ok := provider.(*tasks.LocalExecutorProvider)
	assert.True(t, ok, "local executor type must yield a LocalExecutorProvider")
}

func TestNewExecutorProvider_NilConfigDefaultsToLocal(t *testing.T) {
	// Old runner deployments may have no Executor block at all; we must not refuse
	// to start them — that would be a silent regression.
	provider, err := newExecutorProvider(nil, nil)
	require.NoError(t, err)
	_, ok := provider.(*tasks.LocalExecutorProvider)
	assert.True(t, ok)
}

func TestNewExecutorProvider_UnknownType(t *testing.T) {
	provider, err := newExecutorProvider(&util.ExecutorConfig{Type: util.ExecutorType("nomad")}, nil)
	assert.Nil(t, provider)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "nomad", "error must name the offending type")
}

func TestNewExecutor_DispatchesToProvider(t *testing.T) {
	provider, err := newExecutorProvider(&util.ExecutorConfig{Type: util.ExecutorTypeLocal}, nil)
	require.NoError(t, err)

	jobData := JobData{
		Task:       db.Task{ID: 42, Secret: `{"passwd":"123456"}`},
		Template:   db.Template{ID: 7, App: db.AppAnsible},
		Inventory:  db.Inventory{ID: 3},
		Repository: db.Repository{ID: 5},
	}

	exec, err := newExecutor(jobData, nil, provider)
	require.NoError(t, err)
	require.NotNil(t, exec)

	local, ok := exec.(*tasks.LocalExecutor)
	require.True(t, ok, "local provider must return a *LocalExecutor")
	assert.Equal(t, 42, local.Task.ID)
	assert.Equal(t, 7, local.Template.ID)
	assert.Equal(t, 3, local.Inventory.ID)
	assert.Equal(t, 5, local.Repository.ID)
	assert.NotNil(t, local.App, "provider must populate App so Prepare has somewhere to install requirements")
	assert.Equal(t, `{"passwd":"123456"}`, local.Secret,
		"survey secrets delivered in the job payload must reach the executor")
}

func TestNewExecutor_RejectsNilProvider(t *testing.T) {
	// JobPool may end up with a nil provider when the runner config is malformed at
	// startup. Dispatch must refuse cleanly with a useful message instead of
	// panicking on a nil-interface call.
	exec, err := newExecutor(JobData{}, nil, nil)
	assert.Nil(t, exec)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "provider")
}

func TestHydrateJobAccessKeys_WiresKeysIntoJobData(t *testing.T) {
	sshKeyID := 11
	becomeKeyID := 22
	vaultKeyID := 33
	inventoryRepoID := 44
	inventoryRepoSSHKeyID := 55

	accessKeys := map[int]db.AccessKey{
		7:                     {ID: 7, Type: db.AccessKeySSH}, // template repo
		sshKeyID:              {ID: sshKeyID, Type: db.AccessKeySSH},
		becomeKeyID:           {ID: becomeKeyID, Type: db.AccessKeyLoginPassword},
		vaultKeyID:            {ID: vaultKeyID, Type: db.AccessKeyLoginPassword},
		inventoryRepoSSHKeyID: {ID: inventoryRepoSSHKeyID, Type: db.AccessKeySSH},
	}

	jobData := JobData{
		Repository: db.Repository{SSHKeyID: 7},
		Inventory: db.Inventory{
			SSHKeyID:     &sshKeyID,
			BecomeKeyID:  &becomeKeyID,
			RepositoryID: &inventoryRepoID,
			Repository: &db.Repository{
				ID:       inventoryRepoID,
				SSHKeyID: inventoryRepoSSHKeyID,
			},
		},
		Template: db.Template{
			Vaults: []db.TemplateVault{{VaultKeyID: &vaultKeyID}},
		},
	}

	hydrateJobAccessKeys(&jobData, accessKeys)

	assert.Equal(t, 7, jobData.Repository.SSHKey.ID, "template repo SSH key wired")
	assert.Equal(t, sshKeyID, jobData.Inventory.SSHKey.ID, "inventory SSH key wired")
	assert.Equal(t, becomeKeyID, jobData.Inventory.BecomeKey.ID, "inventory become key wired")
	require.Len(t, jobData.Template.Vaults, 1)
	require.NotNil(t, jobData.Template.Vaults[0].Vault)
	assert.Equal(t, vaultKeyID, jobData.Template.Vaults[0].Vault.ID, "vault key wired")
	assert.Equal(t, inventoryRepoSSHKeyID, jobData.Inventory.Repository.SSHKey.ID, "inventory repo SSH key wired")
}

// The additional SSH keys of an inventory travel as an ordered ID list; the
// runner resolves them against the decrypted keys of its own response and
// the order survives.
func TestHydrateJobAccessKeys_InventorySSHKeysInOrder(t *testing.T) {
	primaryID := 11
	jobData := JobData{
		Inventory: db.Inventory{
			SSHKeyID:  &primaryID,
			SSHKeyIDs: []int{primaryID, 12, 13},
		},
	}

	accessKeys := map[int]db.AccessKey{
		primaryID: {ID: primaryID, Type: db.AccessKeySSH, SshKey: db.SshKey{PrivateKey: "k1"}},
		12:        {ID: 12, Type: db.AccessKeySSH, SshKey: db.SshKey{PrivateKey: "k2"}},
		13:        {ID: 13, Type: db.AccessKeySSH, SshKey: db.SshKey{PrivateKey: "k3"}},
	}

	hydrateJobAccessKeys(&jobData, accessKeys)

	require.Len(t, jobData.Inventory.SSHKeys, 3)
	assert.Equal(t, "k1", jobData.Inventory.SSHKeys[0].SshKey.PrivateKey)
	assert.Equal(t, "k2", jobData.Inventory.SSHKeys[1].SshKey.PrivateKey)
	assert.Equal(t, "k3", jobData.Inventory.SSHKeys[2].SshKey.PrivateKey)
}

// The serialized inventory carries the key IDs but never the key material.
func TestHydrateJobAccessKeys_InventoryJSONHasNoKeyMaterial(t *testing.T) {
	primaryID := 11
	jobData := JobData{
		Inventory: db.Inventory{
			SSHKeyID:  &primaryID,
			SSHKeyIDs: []int{primaryID, 12},
			SSHKeys: []db.AccessKey{
				{ID: primaryID, Type: db.AccessKeySSH, SshKey: db.SshKey{PrivateKey: "k1"}},
				{ID: 12, Type: db.AccessKeySSH, SshKey: db.SshKey{PrivateKey: "k2"}},
			},
		},
	}

	payload, err := json.Marshal(jobData.Inventory)
	require.NoError(t, err)
	assert.NotContains(t, string(payload), "k1")
	assert.NotContains(t, string(payload), "k2")
	assert.Contains(t, string(payload), `"ssh_key_ids":[11,12]`)
}

// The runner gets the MCP server tokens back from the job's own access keys:
// the inventory itself went over the wire without them.
func TestHydrateJobAccessKeys_McpTokensAfterJSON(t *testing.T) {
	keyID := 41
	sent := JobData{
		Inventory: db.Inventory{Type: db.InventoryMcp, McpServers: []db.McpServer{
			{ID: 1, Name: "github", Enabled: true, HasToken: true, Token: "mcp-tok-8d2e41", TokenKeyID: &keyID},
			{ID: 2, Name: "docs", Enabled: true},
		}},
		AccessKeys: map[int]db.AccessKey{keyID: {ID: keyID, Type: db.AccessKeyString, String: "mcp-tok-8d2e41"}},
	}

	body, err := json.Marshal(sent)
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(string(body), "mcp-tok-8d2e41"), "the token travels once, as the job's key")

	var jobData JobData
	require.NoError(t, json.Unmarshal(body, &jobData))
	assert.Empty(t, jobData.Inventory.McpServers[0].Token)

	hydrateJobAccessKeys(&jobData, map[int]db.AccessKey{})

	assert.Equal(t, "mcp-tok-8d2e41", jobData.Inventory.McpServers[0].Token)
	assert.Empty(t, jobData.Inventory.McpServers[1].Token)
}

// Two jobs of one response hold different tokens under the same key ID (the
// server was edited between the two tasks). Each job gets its own token.
func TestHydrateJobAccessKeys_McpTokensOfTwoJobsStayApart(t *testing.T) {
	keyID := 41
	newJob := func(url, token string) JobData {
		return JobData{
			Inventory: db.Inventory{Type: db.InventoryMcp, McpServers: []db.McpServer{
				{ID: 1, Name: "github", URL: url, Enabled: true, HasToken: true, TokenKeyID: &keyID},
			}},
			AccessKeys: map[int]db.AccessKey{keyID: {ID: keyID, Type: db.AccessKeyString, String: token}},
		}
	}

	jobs := []JobData{
		newJob("https://old.example.com/mcp", "mcp-tok-old-51c7"),
		newJob("https://new.example.com/mcp", "mcp-tok-new-a94f"),
	}
	shared := map[int]db.AccessKey{}

	for i := range jobs {
		hydrateJobAccessKeys(&jobs[i], shared)
	}

	assert.Equal(t, "mcp-tok-old-51c7", jobs[0].Inventory.McpServers[0].Token)
	assert.Equal(t, "mcp-tok-new-a94f", jobs[1].Inventory.McpServers[0].Token)
}

// A key of the shared runner state is never taken for an MCP token, even
// under the right ID: it is not the snapshot of this job.
func TestHydrateJobAccessKeys_McpTokenNotTakenFromSharedKeys(t *testing.T) {
	keyID := 41
	jobData := JobData{Inventory: db.Inventory{Type: db.InventoryMcp, McpServers: []db.McpServer{
		{ID: 1, Name: "github", URL: "https://old.example.com/mcp", Enabled: true, HasToken: true, TokenKeyID: &keyID},
	}}}

	hydrateJobAccessKeys(&jobData, map[int]db.AccessKey{keyID: {ID: keyID, Type: db.AccessKeyString, String: "mcp-tok-new-a94f"}})

	assert.Empty(t, jobData.Inventory.McpServers[0].Token)
}

// Without the key in the runner state the token stays empty, so AgentApp
// refuses to start the agent rather than run it unauthenticated.
func TestHydrateJobAccessKeys_McpTokenNotSent(t *testing.T) {
	keyID := 41
	jobData := JobData{Inventory: db.Inventory{Type: db.InventoryMcp, McpServers: []db.McpServer{
		{ID: 1, Name: "github", Enabled: true, HasToken: true, TokenKeyID: &keyID},
	}}}

	hydrateJobAccessKeys(&jobData, map[int]db.AccessKey{})

	assert.Empty(t, jobData.Inventory.McpServers[0].Token)
}
