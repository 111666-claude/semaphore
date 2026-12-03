package tasks

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExpandLimitRange_TableDriven(t *testing.T) {
	tests := []struct {
		name     string
		pattern  string
		expected []string
	}{
		{
			name:     "plain pattern passes through",
			pattern:  "web",
			expected: []string{"web"},
		},
		{
			name:     "wildcard pattern passes through",
			pattern:  "web*.example.com",
			expected: []string{"web*.example.com"},
		},
		{
			name:     "group intersection passes through",
			pattern:  "web:&dc1",
			expected: []string{"web:&dc1"},
		},
		{
			name:     "exclusion passes through",
			pattern:  "web,!web1",
			expected: []string{"web,!web1"},
		},
		{
			name:     "unpadded range",
			pattern:  "web[1:3].example.com",
			expected: []string{"web1.example.com", "web2.example.com", "web3.example.com"},
		},
		{
			name:     "padded range keeps width",
			pattern:  "web[01:03].example.com",
			expected: []string{"web01.example.com", "web02.example.com", "web03.example.com"},
		},
		{
			name:     "padded range crossing a decade",
			pattern:  "web[08:11]",
			expected: []string{"web08", "web09", "web10", "web11"},
		},
		{
			name:     "range starting at zero",
			pattern:  "web[0:2]",
			expected: []string{"web0", "web1", "web2"},
		},
		{
			name:     "single value range",
			pattern:  "web[5:5]",
			expected: []string{"web5"},
		},
		{
			name:     "two nested ranges",
			pattern:  "srv[1:2][1:2]",
			expected: []string{"srv11", "srv12", "srv21", "srv22"},
		},
		{
			name:     "nested ranges with fixed middle segment",
			pattern:  "srv[1:2]-dc[1:2]",
			expected: []string{"srv1-dc1", "srv1-dc2", "srv2-dc1", "srv2-dc2"},
		},
		{
			name:     "range without suffix",
			pattern:  "web[1:2]",
			expected: []string{"web1", "web2"},
		},
		{
			name:     "range without prefix",
			pattern:  "[1:3].example.com",
			expected: []string{"1.example.com", "2.example.com", "3.example.com"},
		},
		{
			name:     "range with step",
			pattern:  "web[1:6:2]",
			expected: []string{"web1", "web3", "web5"},
		},
		{
			name:     "padded range with step",
			pattern:  "www[01:10:3].example.com",
			expected: []string{"www01.example.com", "www04.example.com", "www07.example.com", "www10.example.com"},
		},
		{
			name:     "empty start defaults to zero",
			pattern:  "web[:2]",
			expected: []string{"web0", "web1", "web2"},
		},
		{
			name:     "single digit zero is not padded",
			pattern:  "web[0:10]",
			expected: []string{"web0", "web1", "web2", "web3", "web4", "web5", "web6", "web7", "web8", "web9", "web10"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := expandLimitRange(tt.pattern)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestExpandLimitRange_Invalid(t *testing.T) {
	tests := []struct {
		name    string
		pattern string
	}{
		{"empty", ""},
		{"whitespace only", "   "},
		{"missing closing bracket", "web[1:3"},
		{"missing opening bracket", "web1:3]"},
		{"missing colon", "web[13]"},
		{"four parts", "web[1:2:3:4]"},
		{"empty end", "web[1:]"},
		{"non-numeric start", "web[a:3]"},
		{"negative start", "web[-1:3]"},
		{"end smaller than start", "web[9:3]"},
		{"float bounds", "web[1.0:3.0]"},
		{"zero step", "web[1:3:0]"},
		{"negative step", "web[1:3:-1]"},
		{"non-numeric step", "web[1:3:x]"},
		{"padded start and end differ in width", "web[01:100]"},
		{"dangling closing bracket", "web1]"},
		{"dangling closing bracket in middle", "web1].example.com"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := expandLimitRange(tt.pattern)
			require.Error(t, err)
		})
	}
}

func TestExpandLimitRange_ExpansionBound(t *testing.T) {
	_, err := expandLimitRange("host[0:999999999]")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "100000")
}
