package review

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// RepoConfigPath is the settings file read from a repository's base branch.
const RepoConfigPath = ".mergemind.yml"

// maxRepoConfigBytes stops a huge file from being parsed.
const maxRepoConfigBytes = 64 << 10

// Where an effective setting came from.
const (
	SourceDefault   = "default"
	SourceDashboard = "dashboard"
	SourceFile      = "file"
)

// settingKeys are the JSON names of every setting.
var settingKeys = []string{
	"ignore_paths", "min_severity", "min_confidence", "max_comments",
	"instructions", "fail_check_on", "post_summary_when_clean",
}

// FieldError is one invalid setting.
type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

func (e FieldError) Error() string { return e.Field + ": " + e.Message }

// ValidateSettings checks settings strictly, as written by a person: unknown
// keys and out-of-range values are errors. Stored settings are read with the
// lenient ParseSettings instead, so an old bad value never stops reviews.
func ValidateSettings(values map[string]any) []FieldError {
	var errs []FieldError
	add := func(field, format string, args ...any) {
		errs = append(errs, FieldError{field, fmt.Sprintf(format, args...)})
	}

	for key, v := range values {
		switch key {
		case "ignore_paths":
			list, ok := v.([]any)
			if !ok {
				add(key, "must be a list of path globs")
				continue
			}
			if len(list) > 100 {
				add(key, "must have at most 100 entries")
			}
			for i, item := range list {
				glob, ok := item.(string)
				if !ok || glob == "" || len(glob) > 200 {
					add(fmt.Sprintf("%s[%d]", key, i), "must be a glob of 1 to 200 characters")
					continue
				}
				for _, seg := range strings.Split(glob, "/") {
					if _, err := path.Match(seg, ""); err != nil {
						add(fmt.Sprintf("%s[%d]", key, i), "is not a valid glob")
						break
					}
				}
			}
		case "min_severity":
			if s, ok := v.(string); !ok || severityRank[s] == 0 {
				add(key, "must be low, medium, high or critical")
			}
		case "fail_check_on":
			if s, ok := v.(string); !ok || (s != "none" && severityRank[s] == 0) {
				add(key, "must be none, low, medium, high or critical")
			}
		case "min_confidence":
			if f, ok := number(v); !ok || f <= 0 || f > 1 {
				add(key, "must be a number greater than 0 and at most 1")
			}
		case "max_comments":
			if f, ok := number(v); !ok || f != float64(int(f)) || f < 1 || f > 50 {
				add(key, "must be a whole number from 1 to 50")
			}
		case "instructions":
			if s, ok := v.(string); !ok || len(s) > maxInstructions {
				add(key, "must be text of at most %d characters", maxInstructions)
			}
		case "post_summary_when_clean":
			if _, ok := v.(bool); !ok {
				add(key, "must be true or false")
			}
		default:
			add(key, "is not a setting")
		}
	}

	sort.Slice(errs, func(i, j int) bool { return errs[i].Field < errs[j].Field })
	return errs
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

// DecodeSettings reads stored dashboard settings as a map.
func DecodeSettings(raw []byte) map[string]any {
	values := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		_ = json.Unmarshal(raw, &values)
	}
	return values
}

// ParseRepoConfig reads a .mergemind.yml file. An invalid file is an error
// whose message can be shown to the repository's users.
func ParseRepoConfig(content []byte) (map[string]any, error) {
	if len(content) > maxRepoConfigBytes {
		return nil, fmt.Errorf("the file is larger than %d KB", maxRepoConfigBytes>>10)
	}
	values := map[string]any{}
	if err := yaml.Unmarshal(content, &values); err != nil {
		return nil, fmt.Errorf("it is not valid YAML: %s", firstLine(err.Error()))
	}
	if errs := ValidateSettings(values); len(errs) > 0 {
		return nil, fmt.Errorf("%s", errs[0].Error())
	}
	return values, nil
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

// EffectiveSettings combines the layers: the repository file wins over the
// dashboard, which wins over the defaults, setting by setting. Sources says
// where each setting came from.
func EffectiveSettings(dashboard, file map[string]any) (Settings, map[string]string) {
	merged := map[string]any{}
	sources := map[string]string{}
	for _, key := range settingKeys {
		sources[key] = SourceDefault
		if v, ok := dashboard[key]; ok {
			merged[key], sources[key] = v, SourceDashboard
		}
		if v, ok := file[key]; ok {
			merged[key], sources[key] = v, SourceFile
		}
	}

	raw, _ := json.Marshal(merged)
	return ParseSettings(raw), sources
}

// MergePatch applies a JSON merge patch to dashboard settings: a null value
// removes a setting, so it falls back to its default.
func MergePatch(current, patch map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range current {
		out[k] = v
	}
	for k, v := range patch {
		if v == nil {
			delete(out, k)
		} else {
			out[k] = v
		}
	}
	return out
}
