package tasks

import (
	"testing"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/pkg/ssh"
	"github.com/semaphoreui/semaphore/pkg/task_logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// installInventoryRecordingInstaller captures the keys installInventory hands
// to the key installer.
type installInventoryRecordingInstaller struct {
	keys [][]db.AccessKey
}

func (r *installInventoryRecordingInstaller) Install(key db.AccessKey, usage db.AccessKeyRole, logger task_logger.Logger) (ssh.AccessKeyInstallation, error) {
	r.keys = append(r.keys, []db.AccessKey{key})
	return ssh.AccessKeyInstallation{}, nil
}

func (r *installInventoryRecordingInstaller) InstallMany(keys []db.AccessKey, usage db.AccessKeyRole, logger task_logger.Logger) (ssh.AccessKeyInstallation, error) {
	r.keys = append(r.keys, keys)
	return ssh.AccessKeyInstallation{}, nil
}

// The ordered key list of the inventory reaches the installer as one call:
// the primary key first, then every additional key. A legacy inventory
// without a resolved list falls back to its single primary key.
func TestInstallInventory_PassesOrderedKeysToInstaller(t *testing.T) {
	sshKeyID := 11

	tests := []struct {
		name      string
		inventory db.Inventory
		want      []int
	}{
		{
			name: "resolved list keeps its order",
			inventory: db.Inventory{
				SSHKeyID: &sshKeyID,
				SSHKeys: []db.AccessKey{
					{ID: 11, Type: db.AccessKeySSH},
					{ID: 12, Type: db.AccessKeySSH},
					{ID: 13, Type: db.AccessKeySSH},
				},
			},
			want: []int{11, 12, 13},
		},
		{
			name: "legacy inventory installs the single primary key",
			inventory: db.Inventory{
				SSHKeyID: &sshKeyID,
				SSHKey:   db.AccessKey{ID: 11, Type: db.AccessKeySSH},
			},
			want: []int{11},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			installer := &installInventoryRecordingInstaller{}
			exec := &LocalExecutor{
				KeyInstaller: installer,
				Logger:       task_logger.NopLogger{},
				Inventory:    tt.inventory,
			}

			require.NoError(t, exec.installInventory())
			require.Len(t, installer.keys, 1)

			got := make([]int, 0, len(installer.keys[0]))
			for _, k := range installer.keys[0] {
				got = append(got, k.ID)
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

// The agent environment is published whenever the installation produced an
// agent, including a login/password primary key with additional SSH keys.
func TestGetSSHAgentEnv_AgentDecides(t *testing.T) {
	sshKeyID := 11
	passwordKeyID := 12

	withAgent := &LocalExecutor{
		Inventory: db.Inventory{SSHKeyID: &passwordKeyID},
		sshKeyInstallation: ssh.AccessKeyInstallation{
			SSHAgent: &ssh.Agent{SocketFile: "/tmp/agent.sock"},
		},
	}
	assert.Equal(t, "SSH_AUTH_SOCK=/tmp/agent.sock", withAgent.getSSHAgentEnv())

	withoutAgent := &LocalExecutor{
		Inventory:          db.Inventory{SSHKeyID: &sshKeyID},
		sshKeyInstallation: ssh.AccessKeyInstallation{},
	}
	assert.Empty(t, withoutAgent.getSSHAgentEnv())

	noKey := &LocalExecutor{}
	assert.Empty(t, noKey.getSSHAgentEnv())
}
