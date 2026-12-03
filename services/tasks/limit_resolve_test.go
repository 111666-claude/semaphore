package tasks

import (
	"testing"

	"github.com/semaphoreui/semaphore/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// nineHostYAMLInventory is the fixed nine-host inventory of the acceptance
// criteria: web01..web03, app01..app03 and db01..db03.
const nineHostYAMLInventory = `
all:
  children:
    web:
      hosts:
        web01.example.com:
        web02.example.com:
        web03.example.com:
    app:
      hosts:
        app01.example.com:
        app02.example.com:
        app03.example.com:
    db:
      hosts:
        db01.example.com:
        db02.example.com:
        db03.example.com:
`

func nineHostInventory() db.Inventory {
	return db.Inventory{Type: db.InventoryStaticYaml, Inventory: nineHostYAMLInventory}
}

func TestResolveLimit_RangeExpandsToRealHosts(t *testing.T) {
	limit, err := resolveLimit(
		[]string{"web[01:03].example.com"},
		nineHostInventory(),
		"",
	)
	require.NoError(t, err)
	assert.Equal(t, "web01.example.com,web02.example.com,web03.example.com", limit)
}

func TestResolveLimit_AcceptanceNineHosts(t *testing.T) {
	tests := []struct {
		name     string
		patterns []string
		expected string
	}{
		{
			name:     "one range hits all three web hosts, not only the ends",
			patterns: []string{"web[01:03].example.com"},
			expected: "web01.example.com,web02.example.com,web03.example.com",
		},
		{
			name:     "two ranges cover two groups",
			patterns: []string{"web[01:02].example.com", "db[02:03].example.com"},
			expected: "web01.example.com,web02.example.com,db02.example.com,db03.example.com",
		},
		{
			name:     "a range and a literal host together",
			patterns: []string{"app[01:02].example.com", "db03.example.com"},
			expected: "app01.example.com,app02.example.com,db03.example.com",
		},
		{
			name:     "the full inventory through three ranges",
			patterns: []string{"web[01:03].example.com", "app[01:03].example.com", "db[01:03].example.com"},
			expected: "web01.example.com,web02.example.com,web03.example.com," +
				"app01.example.com,app02.example.com,app03.example.com," +
				"db01.example.com,db02.example.com,db03.example.com",
		},
		{
			name:     "single-element range",
			patterns: []string{"web[02:02].example.com"},
			expected: "web02.example.com",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveLimit(tt.patterns, nineHostInventory(), "")
			require.NoError(t, err)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestResolveLimit_OutOfRangeIsRejected(t *testing.T) {
	// The reported bug: web0[1:3] style range whose end host does not exist.
	_, err := resolveLimit([]string{"web[01:09].example.com"}, nineHostInventory(), "")
	require.Error(t, err)
	assert.ErrorContains(t, err, "web04.example.com")
	assert.ErrorContains(t, err, "web[01:09].example.com")
}

func TestResolveLimit_InvalidRangeIsRejected(t *testing.T) {
	tests := []struct {
		name    string
		pattern string
	}{
		{"unclosed bracket", "web[01:03"},
		{"reversed range", "web[03:01].example.com"},
		{"non-numeric", "web[aa:bb].example.com"},
		{"dangling bracket", "web01]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := resolveLimit([]string{tt.pattern}, nineHostInventory(), "")
			require.Error(t, err)
		})
	}
}

func TestResolveLimit_PlainPatternsStayUnchanged(t *testing.T) {
	tests := []struct {
		name    string
		pattern string
	}{
		{"literal host", "web01.example.com"},
		{"group name", "web"},
		{"wildcard", "web*.example.com"},
		{"intersection", "web:&db"},
		{"exclusion", "all,!web03.example.com"},
		{"regex with bracket character class", "~web0[12]\\.example\\.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveLimit([]string{tt.pattern}, nineHostInventory(), "")
			require.NoError(t, err)
			assert.Equal(t, tt.pattern, got)
		})
	}
}

func TestResolveLimit_DeduplicatesExpandedHosts(t *testing.T) {
	got, err := resolveLimit(
		[]string{"web[01:02].example.com", "web[02:03].example.com"},
		nineHostInventory(),
		"",
	)
	require.NoError(t, err)
	assert.Equal(t, "web01.example.com,web02.example.com,web03.example.com", got)
}

func TestResolveLimit_EmptyPatterns(t *testing.T) {
	got, err := resolveLimit(nil, nineHostInventory(), "")
	require.NoError(t, err)
	assert.Empty(t, got)

	got, err = resolveLimit([]string{"  ", ""}, nineHostInventory(), "")
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestResolveLimit_INIInventory(t *testing.T) {
	inventory := db.Inventory{Type: db.InventoryStatic, Inventory: iniInventory}

	got, err := resolveLimit([]string{"web0[1:3].example.com"}, inventory, "")
	require.NoError(t, err)
	assert.Equal(t, "web01.example.com,web02.example.com,web03.example.com", got)

	_, err = resolveLimit([]string{"web0[1:9].example.com"}, inventory, "")
	require.Error(t, err)
}

func TestResolveLimit_PartialMatchIsRejected(t *testing.T) {
	// A range where some hosts exist must fail instead of running on the subset.
	_, err := resolveLimit([]string{"db[02:05].example.com"}, nineHostInventory(), "")
	require.Error(t, err)
	assert.ErrorContains(t, err, "db04.example.com")
}

func TestResolveLimit_InventoryRangeEntryMatchesLimitRange(t *testing.T) {
	// The inventory itself uses Ansible range notation: both the YAML and INI
	// parsers expand it, so a limit range over the same hosts resolves.
	inventory := db.Inventory{
		Type:      db.InventoryStaticYaml,
		Inventory: "all:\n  hosts:\n    web[01:03].example.com:\n",
	}

	got, err := resolveLimit([]string{"web[01:03].example.com"}, inventory, "")
	require.NoError(t, err)
	assert.Equal(t, "web01.example.com,web02.example.com,web03.example.com", got)
}

func TestResolveLimit_ManagedInventoryRenderedAsStaticYAML(t *testing.T) {
	// TaskRunner.populateDetails renders a managed inventory with
	// buildManagedInventory and changes its type to static-yaml; the resolver
	// must read the rendered text and see the enabled hosts only.
	rendered, err := buildManagedInventory("", nil,
		[]db.InventoryHost{
			{Name: "web01"},
			{Name: "web02"},
			{Name: "web03"},
		}, nil, nil)
	require.NoError(t, err)

	inventory := db.Inventory{Type: db.InventoryStaticYaml, Inventory: rendered}

	got, err := resolveLimit([]string{"web[01:03]"}, inventory, "")
	require.NoError(t, err)
	assert.Equal(t, "web01,web02,web03", got)

	_, err = resolveLimit([]string{"web[01:09]"}, inventory, "")
	require.Error(t, err)
}
