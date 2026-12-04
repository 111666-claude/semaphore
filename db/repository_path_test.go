package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestValidateRepositoryRelativePath(t *testing.T) {
	tests := []struct {
		name    string
		path    string
		wantErr bool
	}{
		{"file at root", "ansible.cfg", false},
		{"nested file", "group-a/ansible.cfg", false},
		{"dot segment stays inside", "group-a/../ansible.cfg", false},
		{"current directory", "./ansible.cfg", false},
		{"nested dot segments stay inside", "a/b/../../ansible.cfg", false},

		{"empty string", "", true},
		{"whitespace only", "   ", true},
		{"posix absolute", "/etc/ansible.cfg", true},
		{"windows drive absolute", "C:/ansible.cfg", true},
		{"windows drive backslash", `C:\ansible.cfg`, true},
		{"windows UNC path", `\\server\share\ansible.cfg`, true},
		{"parent escape", "../ansible.cfg", true},
		{"nested parent escape", "a/../../ansible.cfg", true},
		{"parent only", "..", true},
		{"backslash parent escape", `..\ansible.cfg`, true},
		{"nested backslash escape", `a\..\..\ansible.cfg`, true},
		{"windows drive in subdirectory", "a/C:/ansible.cfg", true},
		{"alternate data drive style", "a:ansible.cfg", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateRepositoryRelativePath(tt.path, "test object")
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}
