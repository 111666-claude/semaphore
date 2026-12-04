package db

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func boolDefaultValue(t *testing.T, raw string) *SurveyVarDefaultValue {
	t.Helper()
	var d SurveyVarDefaultValue
	require.NoError(t, json.Unmarshal([]byte(raw), &d))
	return &d
}

func TestValidateSurveyFlag(t *testing.T) {
	valid := []string{
		"--dry-run",
		"--verbose",
		"--dry_run",
		"--flag2",
		"-n",
		"-v",
		"--A",
	}
	for _, flag := range valid {
		t.Run("valid "+flag, func(t *testing.T) {
			assert.NoError(t, ValidateSurveyFlag(flag))
		})
	}

	invalid := []string{
		"",
		"dry-run",            // no leading dash
		"-",                  // dash only
		"--",                 // dashes only
		"--dry run",          // space inside the token
		"--dry-run ",         // trailing space
		" --dry-run",         // leading space
		"--dry-run=true",     // inline value / '='
		"--dry-run;rm -rf /", // command fragment
		"--dry-run|whoami",   // pipe
		"--dry-run$(id)",     // command substitution
		"--dry-run`id`",      // backticks
		"--dry-run&&id",      // shell operator
		"/usr/bin/python3",   // path
		"--dry\trun",         // tab
		"--dry\nrun",         // newline
		"--dry/run",          // slash
		"--dry.run",          // dot
		"--dry:run",          // colon
		"--dry#run",          // hash
	}
	for _, flag := range invalid {
		t.Run("invalid "+flag, func(t *testing.T) {
			err := ValidateSurveyFlag(flag)
			assert.Error(t, err)
			assert.Contains(t, err.Error(), "invalid")
		})
	}
}

func TestValidateSurveyVar_BoolFlag(t *testing.T) {
	t.Run("valid with string default true", func(t *testing.T) {
		v := SurveyVar{
			Name:         "dry_run",
			Title:        "Dry run",
			Type:         SurveyVarBool,
			Flag:         "--dry-run",
			DefaultValue: boolDefaultValue(t, `"true"`),
		}
		assert.NoError(t, ValidateSurveyVar(v))
	})

	t.Run("valid without default", func(t *testing.T) {
		v := SurveyVar{Name: "dry_run", Type: SurveyVarBool, Flag: "--dry-run"}
		assert.NoError(t, ValidateSurveyVar(v))
	})

	t.Run("accepts boolean-ish default spellings", func(t *testing.T) {
		for _, def := range []string{`"false"`, `"1"`, `"0"`, `"yes"`, `"NO"`, `"on"`, `"off"`} {
			v := SurveyVar{
				Name:         "flag",
				Type:         SurveyVarBool,
				Flag:         "--flag",
				DefaultValue: boolDefaultValue(t, def),
			}
			assert.NoError(t, ValidateSurveyVar(v), "default %s", def)
		}
	})

	t.Run("missing flag is rejected", func(t *testing.T) {
		v := SurveyVar{Name: "dry_run", Type: SurveyVarBool}
		err := ValidateSurveyVar(v)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "dry_run")
		assert.Contains(t, err.Error(), "flag")
	})

	t.Run("illegal flag fragment is rejected", func(t *testing.T) {
		v := SurveyVar{Name: "dry_run", Type: SurveyVarBool, Flag: "--dry-run; touch /tmp/pwned"}
		err := ValidateSurveyVar(v)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid")
	})

	t.Run("env target is rejected", func(t *testing.T) {
		v := SurveyVar{
			Name:   "dry_run",
			Type:   SurveyVarBool,
			Target: SurveyVarTargetEnv,
			Flag:   "--dry-run",
		}
		err := ValidateSurveyVar(v)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "CLI flag")
	})

	t.Run("non-boolean default is rejected", func(t *testing.T) {
		v := SurveyVar{
			Name:         "dry_run",
			Type:         SurveyVarBool,
			Flag:         "--dry-run",
			DefaultValue: boolDefaultValue(t, `"maybe"`),
		}
		err := ValidateSurveyVar(v)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "default_value")
	})

	t.Run("array default with more than one element is rejected", func(t *testing.T) {
		v := SurveyVar{
			Name:         "dry_run",
			Type:         SurveyVarBool,
			Flag:         "--dry-run",
			DefaultValue: boolDefaultValue(t, `["true","false"]`),
		}
		assert.Error(t, ValidateSurveyVar(v))
	})
}

// TestTemplateValidate_BoolFlagEndToEnd pins that a Python-style template
// carrying a bool flag survey var passes Template.Validate, while a template
// whose declared flag is a command fragment is rejected with a validation
// error (the API maps *common_errors.ValidationError to HTTP 400).
func TestTemplateValidate_BoolFlagEndToEnd(t *testing.T) {
	good := Template{
		Name:     "python-writer",
		Playbook: "write_report.py",
		// App left empty so the test does not need the administrator app whitelist;
		// survey validation runs for every app.
		SurveyVars: []SurveyVar{
			{
				Name:         "dry_run",
				Title:        "Dry run",
				Type:         SurveyVarBool,
				Flag:         "--dry-run",
				DefaultValue: boolDefaultValue(t, `"false"`),
			},
			{Name: "output", Title: "Output path", Type: SurveyVarStr},
		},
	}
	assert.NoError(t, good.Validate())

	bad := Template{
		Name:     "python-writer-bad",
		Playbook: "write_report.py",
		SurveyVars: []SurveyVar{
			{Name: "dry_run", Type: SurveyVarBool, Flag: "--dry-run; echo pwned"},
		},
	}
	err := bad.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid")
}

func TestSurveyVar_BoolFlag_JSONRoundTrip(t *testing.T) {
	v := SurveyVar{
		Name: "dry_run",
		Type: SurveyVarBool,
		Flag: "--dry-run",
	}
	data, err := json.Marshal(v)
	require.NoError(t, err)
	assert.Contains(t, string(data), `"type":"bool"`)
	assert.Contains(t, string(data), `"flag":"--dry-run"`)

	var parsed SurveyVar
	require.NoError(t, json.Unmarshal(data, &parsed))
	assert.Equal(t, SurveyVarBool, parsed.Type)
	assert.Equal(t, "--dry-run", parsed.Flag)

	// A legacy template without the flag field still decodes.
	var legacy SurveyVar
	require.NoError(t, json.Unmarshal([]byte(`{"name":"x","type":"enum","values":[]}`), &legacy))
	assert.Empty(t, legacy.Flag)
}

func TestParseSurveyBool(t *testing.T) {
	tests := []struct {
		input   string
		want    bool
		wantErr bool
	}{
		{"true", true, false},
		{"TRUE", true, false},
		{"  yes ", true, false},
		{"1", true, false},
		{"on", true, false},
		{"false", false, false},
		{"False", false, false},
		{"no", false, false},
		{"0", false, false},
		{"off", false, false},
		{"maybe", false, true},
		{"", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, err := ParseSurveyBool(tt.input)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
