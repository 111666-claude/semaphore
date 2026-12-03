package tasks

import (
	"fmt"
	"os"
	"strings"

	"github.com/semaphoreui/semaphore/db"
	"gopkg.in/yaml.v3"
)

// inventoryHosts returns the set of host names defined in an inventory that is
// already materialised on the executor. Managed inventories reach this point
// rendered as static YAML (see TaskRunner.populateDetails), so static INI and
// static YAML cover every local and remote run. A file inventory is read from
// the cloned repository file the playbook itself uses.
//
// The names are extracted without ansible-inventory: limit resolution runs
// before the playbook and must not depend on an extra Ansible invocation.
func inventoryHosts(inventory db.Inventory, inventoryFile string) (map[string]bool, error) {
	switch inventory.Type {
	case db.InventoryStatic, db.InventoryStaticYaml:
		return parseInventoryHosts(inventory.Inventory, inventory.Type)
	case db.InventoryFile:
		data, err := os.ReadFile(inventoryFile)
		if err != nil {
			return nil, err
		}
		text := string(data)
		return parseInventoryHosts(text, detectInventoryType(text))
	default:
		return nil, fmt.Errorf("limit ranges are supported for static and file inventories, inventory type %q has none", inventory.Type)
	}
}

// detectInventoryType tells an INI inventory from a YAML one the same way
// Ansible does: a YAML document starts with a mapping whose top-level keys are
// inventory sections. Everything else is parsed as INI.
func detectInventoryType(text string) db.InventoryType {
	var node yaml.Node
	if err := yaml.Unmarshal([]byte(text), &node); err != nil {
		return db.InventoryStatic
	}
	if node.Kind != yaml.DocumentNode || len(node.Content) != 1 || node.Content[0].Kind != yaml.MappingNode {
		return db.InventoryStatic
	}
	return db.InventoryStaticYaml
}

// parseInventoryHosts extracts the host names of an INI or YAML static
// inventory. Only names that can be limit targets are returned: group names
// and variables are not hosts.
func parseInventoryHosts(text string, inventoryType db.InventoryType) (map[string]bool, error) {
	if inventoryType == db.InventoryStaticYaml {
		return parseYAMLInventoryHosts(text)
	}
	return parseINIInventoryHosts(text), nil
}

// parseYAMLInventoryHosts walks the YAML inventory structure
// (all/groups -> hosts -> name) without decoding host names into typed
// values, so numeric-looking names such as "01" keep their written form.
func parseYAMLInventoryHosts(text string) (map[string]bool, error) {
	var node yaml.Node
	if err := yaml.Unmarshal([]byte(text), &node); err != nil {
		return nil, fmt.Errorf("inventory is not valid YAML: %w", err)
	}
	if node.Kind != yaml.DocumentNode || len(node.Content) != 1 {
		return nil, fmt.Errorf("inventory YAML must be one mapping")
	}
	root := node.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("inventory YAML must be a mapping of groups")
	}

	hosts := map[string]bool{}
	collectYAMLMapping(root, hosts)
	return hosts, nil
}

// collectYAMLMapping walks every mapping of an Ansible YAML inventory and
// collects the keys of every "hosts" mapping, at any depth: the root may be the
// "all" group, a top-level hosts:/children: shortcut, or a mapping of named
// groups whose bodies carry hosts and nested children.
func collectYAMLMapping(mapping *yaml.Node, hosts map[string]bool) {
	for i := 0; i < len(mapping.Content); i += 2 {
		keyNode := mapping.Content[i]
		valueNode := mapping.Content[i+1]
		if keyNode.Value == "hosts" {
			collectYAMLHostsNode(valueNode, hosts)
			continue
		}
		if valueNode.Kind != yaml.MappingNode {
			continue
		}
		// Group bodies ("all", named groups, "children") are mappings: recurse
		// so nested groups at every depth contribute their hosts too.
		collectYAMLMapping(valueNode, hosts)
	}
}

// collectYAMLHostsNode reads a "hosts" node in either of the two Ansible YAML
// forms: a mapping of host name to variables, or a sequence of bare names.
func collectYAMLHostsNode(node *yaml.Node, hosts map[string]bool) {
	switch node.Kind {
	case yaml.MappingNode:
		for j := 0; j < len(node.Content); j += 2 {
			addInventoryHost(node.Content[j].Value, hosts)
		}
	case yaml.SequenceNode:
		for _, entry := range node.Content {
			if entry.Kind == yaml.ScalarNode {
				addInventoryHost(entry.Value, hosts)
			}
		}
	}
}

// addInventoryHost records one inventory host name. A name carrying square
// brackets is Ansible's own range notation (web[01:03].example.com): the
// inventory plugins expand it at parse time, so the resolver expands it too
// and records the concrete hosts Ansible will actually contain.
func addInventoryHost(name string, hosts map[string]bool) {
	if name == "" {
		return
	}
	if !strings.Contains(name, "[") {
		hosts[name] = true
		return
	}
	expanded, err := expandLimitRange(name)
	if err != nil {
		// Ansible itself would reject this inventory entry; keep the literal
		// name so a later limit resolution reports a concrete, explainable
		// mismatch rather than failing inventory parsing for every other task.
		hosts[name] = true
		return
	}
	for _, expandedName := range expanded {
		hosts[expandedName] = true
	}
}

// parseINIInventoryHosts extracts host names from an Ansible INI inventory.
//
// INI layout: group sections start with [name], ungrouped hosts precede the
// first section, a line is "host[ key=value ...]", and a ":children" section
// names groups rather than hosts. Comments start with # or ;.
func parseINIInventoryHosts(text string) map[string]bool {
	hosts := map[string]bool{}
	section := ""
	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		if strings.HasSuffix(section, ":children") || strings.HasSuffix(section, ":vars") {
			continue
		}
		name := line
		if space := strings.IndexAny(line, " \t"); space >= 0 {
			name = line[:space]
		}
		addInventoryHost(name, hosts)
	}
	return hosts
}
