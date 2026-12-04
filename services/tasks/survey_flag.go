package tasks

import (
	"fmt"
	"strings"

	"github.com/semaphoreui/semaphore/db"
)

// surveyBoolEnabled resolves the effective boolean state of a bool-flag
// survey variable from the merged task variables — template variable-group
// JSON, the task's own environment overrides and survey secrets, exactly the
// map getEnvironmentExtraVars builds and the same payload a remote runner
// receives in JobData. Precedence, highest to lowest:
//
//  1. the value carried by the task run (API override or the run dialog);
//  2. the template variable's default_value;
//  3. false (the flag is omitted).
//
// A missing key or a JSON null is treated as "no override".
func surveyBoolEnabled(v db.SurveyVar, vars map[string]any) (bool, error) {
	if raw, ok := vars[v.Name]; ok && raw != nil {
		return surveyBoolFromAny(raw)
	}

	if v.DefaultValue != nil && len(v.DefaultValue.Values) > 0 {
		if dv := strings.TrimSpace(v.DefaultValue.String()); dv != "" {
			enabled, err := db.ParseSurveyBool(dv)
			if err != nil {
				return false, err
			}
			return enabled, nil
		}
	}

	return false, nil
}

// surveyBoolFromAny coerces a decoded JSON/task-environment value to bool.
// JSON booleans arrive as bool, JSON numbers as float64, and survey answers
// from API clients or forms as strings.
func surveyBoolFromAny(raw any) (bool, error) {
	switch val := raw.(type) {
	case bool:
		return val, nil
	case string:
		enabled, err := db.ParseSurveyBool(val)
		if err != nil {
			return false, err
		}
		return enabled, nil
	case float64:
		return val != 0, nil
	case int:
		return val != 0, nil
	case int64:
		return val != 0, nil
	case nil:
		return false, nil
	default:
		return false, fmt.Errorf("unsupported boolean value type %T", raw)
	}
}

// surveyFlagArgs builds the standalone CLI flag tokens for every bool-flag
// survey variable, in template declaration order. Each enabled variable
// contributes exactly its validated Flag as one argv element; a disabled
// variable or one whose effective value is false contributes nothing — the
// flag is not passed as "--dry-run=false" or any other form. An invalid
// declared flag or an unparseable run value is an error so the task fails
// loudly instead of silently running with the wrong switch state.
func surveyFlagArgs(surveyVars []db.SurveyVar, vars map[string]any) ([]string, error) {
	var args []string

	for _, v := range surveyVars {
		if v.Type != db.SurveyVarBool {
			continue
		}

		if err := db.ValidateSurveyFlag(v.Flag); err != nil {
			return nil, fmt.Errorf("survey variable %q: %w", v.Name, err)
		}

		enabled, err := surveyBoolEnabled(v, vars)
		if err != nil {
			return nil, fmt.Errorf("survey variable %q: %w", v.Name, err)
		}

		if enabled {
			args = append(args, v.Flag)
		}
	}

	return args, nil
}

// boolFlagSurveyNames returns the names of the bool-flag survey variables so
// the generic NAME=value survey argument loop can skip them: they are
// delivered as bare flags by surveyFlagArgs instead.
func boolFlagSurveyNames(surveyVars []db.SurveyVar) map[string]struct{} {
	names := make(map[string]struct{})
	for _, v := range surveyVars {
		if v.Type == db.SurveyVarBool {
			names[v.Name] = struct{}{}
		}
	}
	return names
}
