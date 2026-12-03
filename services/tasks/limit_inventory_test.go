package tasks

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/semaphoreui/semaphore/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const yamlInventory = `
all:
  hosts:
    web01.example.com:
    web02.example.com:
    web03.example.com:
  children:
    web:
      hosts:
        web01.example.com:
        web02.example.com:
        web03.example.com:
    db:
      hosts:
        db01.example.com:
        db02.example.com:
      children:
        db_primary:
          hosts:
            db01.example.com:
`

const iniInventory = `# top comment
web01.example.com
web02.example.com ansible_host=10.0.0.2

[web]
web01.example.com
web02.example.com
web03.example.com

[db]
db01.example.com ansible_user=root
db02.example.com

[db:children]
db_primary

[web:vars]
http_port=8080
`

func TestParseYAMLInventoryHosts(t *testing.T) {
	hosts, err := parseYAMLInventoryHosts(yamlInventory)
	require.NoError(t, err)

	expected := []string{
		"web01.example.com", "web02.example.com", "web03.example.com",
		"db01.example.com", "db02.example.com",
	}
	for _, name := range expected {
		assert.True(t, hosts[name], "expected host %s", name)
	}
	// Group names and variables are not hosts.
	assert.False(t, hosts["web"])
	assert.False(t, hosts["db"])
	assert.False(t, hosts["db_primary"])
	assert.Len(t, hosts, len(expected))
}

func TestParseYAMLInventoryHosts_TopLevelShortcut(t *testing.T) {
	text := `
hosts:
  web01:
  web02:
children:
  web:
    hosts:
      web01:
`
	hosts, err := parseYAMLInventoryHosts(text)
	require.NoError(t, err)
	assert.True(t, hosts["web01"])
	assert.True(t, hosts["web02"])
}

func TestParseInventoryHosts_RangeEntriesAreExpanded(t *testing.T) {
	t.Run("yaml", func(t *testing.T) {
		text := `
all:
  hosts:
    web[01:03].example.com:
`
		hosts, err := parseYAMLInventoryHosts(text)
		require.NoError(t, err)
		for _, name := range []string{"web01.example.com", "web02.example.com", "web03.example.com"} {
			assert.True(t, hosts[name], "expected expanded host %s", name)
		}
		assert.False(t, hosts["web[01:03].example.com"])
	})

	t.Run("ini", func(t *testing.T) {
		text := "[web]\nweb[01:03].example.com\n"
		hosts := parseINIInventoryHosts(text)
		for _, name := range []string{"web01.example.com", "web02.example.com", "web03.example.com"} {
			assert.True(t, hosts[name], "expected expanded host %s", name)
		}
	})

	t.Run("malformed range keeps the literal name", func(t *testing.T) {
		hosts := parseINIInventoryHosts("web[99:01].example.com\n")
		assert.True(t, hosts["web[99:01].example.com"])
	})
}

func TestParseYAMLInventoryHosts_SequenceHosts(t *testing.T) {
	text := `
all:
  hosts:
    - web01
    - web02
  children:
    web:
      hosts:
        - web01
`
	hosts, err := parseYAMLInventoryHosts(text)
	require.NoError(t, err)
	assert.True(t, hosts["web01"])
	assert.True(t, hosts["web02"])
}

func TestParseYAMLInventoryHosts_NumericNamesAreKept(t *testing.T) {
	text := `
all:
  hosts:
    "01":
    02:
`
	hosts, err := parseYAMLInventoryHosts(text)
	require.NoError(t, err)
	assert.True(t, hosts["01"])
	assert.True(t, hosts["02"])
}

func TestParseINIInventoryHosts(t *testing.T) {
	hosts := parseINIInventoryHosts(iniInventory)

	expected := []string{
		"web01.example.com", "web02.example.com", "web03.example.com",
		"db01.example.com", "db02.example.com",
	}
	for _, name := range expected {
		assert.True(t, hosts[name], "expected host %s", name)
	}
	// Group sections, child references and vars are not hosts.
	assert.False(t, hosts["web"])
	assert.False(t, hosts["db_primary"])
	assert.False(t, hosts["http_port=8080"])
	assert.Len(t, hosts, len(expected))
}

func TestParseYAMLInventoryHosts_Invalid(t *testing.T) {
	_, err := parseYAMLInventoryHosts("all: [unterminated")
	require.Error(t, err)

	_, err = parseYAMLInventoryHosts("- just\n- a\n- sequence\n")
	require.Error(t, err)
}

func TestParseINIInventoryHosts_EdgeCases(t *testing.T) {
	text := `; semicolon comment
   # indented hash comment
ungrouped1

[web]
web1 # this is not an inline comment in Ansible INI, the name is the token before the space
web2;not-a-comment

[web:vars]
ansible_user=root

[web:children]
edge
`
	hosts := parseINIInventoryHosts(iniInventory)
	require.NotNil(t, hosts)

	edge := parseINIInventoryHosts(text)
	assert.True(t, edge["ungrouped1"])
	assert.True(t, edge["web1"])
	assert.True(t, edge["web2;not-a-comment"])
	// Group and vars sections never contribute hosts.
	assert.False(t, edge["edge"])
	assert.False(t, edge["ansible_user=root"])
}

func TestParseInventoryHosts_DetectsFormat(t *testing.T) {
	t.Run("yaml", func(t *testing.T) {
		hosts, err := parseInventoryHosts(yamlInventory, detectInventoryType(yamlInventory))
		require.NoError(t, err)
		assert.True(t, hosts["web03.example.com"])
	})

	t.Run("ini", func(t *testing.T) {
		hosts, err := parseInventoryHosts(iniInventory, detectInventoryType(iniInventory))
		require.NoError(t, err)
		assert.True(t, hosts["db02.example.com"])
	})
}

func TestInventoryHosts_StaticUsesEmbeddedText(t *testing.T) {
	inventory := db.Inventory{Type: db.InventoryStaticYaml, Inventory: yamlInventory}

	hosts, err := inventoryHosts(inventory, "/nonexistent/path/does/not/matter")
	require.NoError(t, err)
	assert.Len(t, hosts, 5)
}

func TestInventoryHosts_FileReadsTheClonedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hosts.ini")
	require.NoError(t, os.WriteFile(path, []byte(iniInventory), 0o600))

	inventory := db.Inventory{Type: db.InventoryFile, Inventory: "hosts.ini"}

	hosts, err := inventoryHosts(inventory, path)
	require.NoError(t, err)
	assert.Len(t, hosts, 5)
	assert.True(t, hosts["web01.example.com"])
}
