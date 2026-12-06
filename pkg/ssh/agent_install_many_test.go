package ssh

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/pkg/task_logger"
	"github.com/semaphoreui/semaphore/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// installManyFixture generates count real SSH keys and points TmpPath at a
// short-lived directory (unix sockets reject long paths).
func installManyFixture(t *testing.T, count int) []db.AccessKey {
	t.Helper()

	tmp, err := os.MkdirTemp("/tmp", "ssh")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(tmp) }) //nolint:errcheck

	previousConfig := util.Config
	util.Config = &util.ConfigType{TmpPath: tmp}
	t.Cleanup(func() { util.Config = previousConfig })

	keys := make([]db.AccessKey, 0, count)
	for i := 0; i < count; i++ {
		dir := t.TempDir()
		require.NoError(t, exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "",
			"-f", filepath.Join(dir, "k")).Run())

		private, err := os.ReadFile(filepath.Join(dir, "k"))
		require.NoError(t, err)

		pub, err := os.ReadFile(filepath.Join(dir, "k.pub"))
		require.NoError(t, err)

		projectID := 1
		keys = append(keys, db.AccessKey{
			ID: i + 1, ProjectID: &projectID, Type: db.AccessKeySSH,
			SshKey: db.SshKey{Login: "root", PrivateKey: string(private)},
			// kept for the assertion only
			Plain: &[]string{string(pub)}[0],
		})
	}

	return keys
}

// The agent of a multi-key inventory holds every key and answers in the
// order the inventory lists them — that order is what a server is offered.
func TestKeyInstaller_InstallMany_AgentHoldsKeysInOrder(t *testing.T) {
	keys := installManyFixture(t, 3)

	installation, err := KeyInstaller{}.InstallMany(keys, db.AccessKeyRoleAnsibleUser, task_logger.NopLogger{})
	require.NoError(t, err)
	require.NotNil(t, installation.SSHAgent)
	t.Cleanup(func() { installation.Destroy() }) //nolint:errcheck

	assert.Equal(t, "root", installation.Login)
	assert.Empty(t, installation.Password)

	conn, err := net.Dial("unix", installation.SSHAgent.SocketFile)
	require.NoError(t, err)
	defer conn.Close() //nolint:errcheck

	listed, err := agent.NewClient(conn).List()
	require.NoError(t, err)
	require.Len(t, listed, 3)

	for i, key := range keys {
		pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(*key.Plain))
		require.NoError(t, err)
		assert.Equal(t, pub.Marshal(), listed[i].Marshal(), "key %d out of order", i)
	}
}

// A login/password primary key keeps its password prompt behavior and the
// SSH keys after it still land in the agent.
func TestKeyInstaller_InstallMany_PasswordPrimaryWithSSHExtras(t *testing.T) {
	keys := installManyFixture(t, 1)

	projectID := 1
	primary := db.AccessKey{
		ID: 100, ProjectID: &projectID, Type: db.AccessKeyLoginPassword,
		LoginPassword: db.LoginPassword{Login: "admin", Password: "pw"},
	}

	installation, err := KeyInstaller{}.InstallMany(
		[]db.AccessKey{primary, keys[0]}, db.AccessKeyRoleAnsibleUser, task_logger.NopLogger{})
	require.NoError(t, err)
	require.NotNil(t, installation.SSHAgent)
	t.Cleanup(func() { installation.Destroy() }) //nolint:errcheck

	assert.Equal(t, "admin", installation.Login)
	assert.Equal(t, "pw", installation.Password)
}

// A single-key list takes the same path a legacy inventory always took.
func TestKeyInstaller_InstallMany_SingleKeyMatchesInstall(t *testing.T) {
	keys := installManyFixture(t, 1)

	single, err := KeyInstaller{}.Install(keys[0], db.AccessKeyRoleAnsibleUser, task_logger.NopLogger{})
	require.NoError(t, err)
	t.Cleanup(func() { single.Destroy() }) //nolint:errcheck

	many, err := KeyInstaller{}.InstallMany(keys[:1], db.AccessKeyRoleAnsibleUser, task_logger.NopLogger{})
	require.NoError(t, err)
	t.Cleanup(func() { many.Destroy() }) //nolint:errcheck

	require.NotNil(t, single.SSHAgent)
	require.NotNil(t, many.SSHAgent)
	assert.Equal(t, single.Login, many.Login)
	assert.Equal(t, single.Password, many.Password)
}

func TestKeyInstaller_InstallMany_RejectsOtherUsages(t *testing.T) {
	keys := installManyFixture(t, 2)

	_, err := KeyInstaller{}.InstallMany(keys, db.AccessKeyRoleAnsibleBecomeUser, task_logger.NopLogger{})
	assert.Error(t, err)
}
